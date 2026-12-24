#!/usr/bin/env python3
"""实测对外 MCP：临时指定一份共用授权，以 Haier token 一次调用多个对象并分别传参，核对说明书、隔离、翻页与后台任务。
结束时撤销临时授权，并恢复原来的共用授权。

对象须已有发行版；尚未生效的由本脚本临时启用，结束时停止。默认不调用结论，因此不使用模型；加 --conclusions 时实测结论的后台任务。
实测期间其他人的 MCP 调用会使用临时授权，请避开使用时段。
用法：HAIER_TOKEN=… python3 -B scripts/smoke_public_mcp.py --unit 单元编码 --dataset 数据集编码 [--param 数据集参数名=值] [--conclusions]
"""
import argparse
import base64
import json
import os
from urllib.error import HTTPError
from urllib.request import ProxyHandler, Request, build_opener
from uuid import uuid4

from smoke import Client, exchange_ticket, require
from smoke_subject_release_api import URL, ensure_release

OPENER = build_opener(ProxyHandler({}))
# MCP 服务地址，默认与管理端相同。
MCP_URL = os.environ.get("RULEHUB_MCP_URL", URL)


def rpc(authorization, method, params=None, status=200):
    """发送一条 JSON-RPC 请求，兼容 JSON 与事件流两种响应。"""
    headers = {"Content-Type": "application/json", "Accept": "application/json, text/event-stream"}
    if authorization:
        headers["Authorization"] = authorization
    data = json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": params or {}}).encode()
    try:
        response = OPENER.open(Request(MCP_URL + "/api/v1/mcp", data=data, headers=headers), timeout=120)
    except HTTPError as exc:
        response = exc
    with response:
        text = response.read().decode()
        require(response.status == status, f"{method} 返回 {response.status}，预期 {status}")
    if text.startswith(":") or text.startswith("data:"):
        text = next(line[5:] for line in text.splitlines() if line.startswith("data:"))
    return json.loads(text)


def tool(authorization, name, arguments, failed=False):
    """调用工具并返回结构化结果。"""
    result = rpc(authorization, "tools/call", {"name": name, "arguments": arguments})["result"]
    require(bool(result.get("isError")) == failed, f"{name} isError={failed}：{result['content'][0]['text'][:300]}")
    return result.get("structuredContent") or result["content"][0]["text"]


def check(login, rejected, args):
    """按智能体的使用顺序实测：握手、说明书、对象说明、多对象调用、翻页、后台任务。"""
    rpc(None, "tools/list", status=401)
    for value in rejected:
        rpc(value, "tools/list", status=401)
    hello = rpc(login, "initialize", {"protocolVersion": "2025-06-18"})["result"]
    require(args.unit in hello["instructions"] and args.dataset in hello["instructions"], "握手说明列出可用对象")
    require(len(rpc(login, "tools/list")["result"]["tools"]) == 4, "共 4 个工具")
    require({(o["kind"], o["code"]) for o in tool(login, "list_objects", {})["objects"]} == {("unit", args.unit), ("dataset", args.dataset)}, "只列出已授权对象")
    unit, dataset = {"kind": "unit", "code": args.unit}, {"kind": "dataset", "code": args.dataset}
    tool(login, "get_manual", {}, failed=True)
    manuals = [c["text"] for c in rpc(login, "tools/call", {"name": "get_manual", "arguments": {"objects": [unit, dataset]}})["result"]["content"]]
    require(len(manuals) == 2 and args.unit in manuals[0] and args.dataset not in manuals[0] and args.dataset in manuals[1] and args.unit not in manuals[1], "每个对象各有一份说明书，只写自己")
    uris = [r["uri"] for r in rpc(login, "resources/list")["result"]["resources"]]
    require(sorted(uris) == sorted(f"rulehub://manual/{o['kind']}/{o['code']}" for o in (unit, dataset)), "每个对象一个说明书资源")
    require(rpc(login, "resources/read", {"uri": f"rulehub://manual/dataset/{args.dataset}"})["result"]["contents"][0]["text"] == manuals[1], "资源与工具内容一致")
    # 参数名取自说明书的参数表，确认只凭说明书就能调用。
    names = [line.split("`")[1] for line in manuals[1].split("## 调用方法")[0].splitlines() if line.startswith("| `")]
    print("PASS 数据集说明书列出参数", names, flush=True)
    params = dict(p.split("=", 1) for p in args.param)
    base = tool(login, "query_objects", {"calls": [{**dataset, "output": "data", "params": params, "pageSize": 1000}]})["results"][0]
    full = base["result"]["datasets"][0]
    # 找到取值不止一种的字段，用两个不同的值同时调用同一数据集，确认参数互不影响。
    name, values = next(((n, v) for n in names if n not in params and len(v := list(dict.fromkeys(r[n] for r in full["rows"] if r.get(n) is not None))[:2]) == 2), (None, []))
    require(name, "数据集有可用于对比的筛选字段")
    out = tool(login, "query_objects", {"calls": [
        *({**dataset, "id": f"v{i}", "output": "data", "params": {**params, name: [v]}, "pageSize": 1000} for i, v in enumerate(values)),
        {**unit, "id": "unit", "output": "data"}, {**unit, "id": "cards", "output": "charts"},
        {**dataset, "id": "bad", "output": "data", "params": {**params, "no_such": 1}},
        {"kind": "topic", "code": args.unit, "id": "denied", "output": "data"}]})
    got = {r["id"]: r for r in out["results"]}
    for i, value in enumerate(values):
        page = got[f"v{i}"]["result"]["datasets"][0]
        require(page["rows"] and all(r[name] == value for r in page["rows"]), f"{name} 第 {i + 1} 个取值得到 {page['total']} 行，只含该值")
        if full["total"] <= 1000:
            require(page["total"] == sum(r[name] == value for r in full["rows"]), "行数与完整数据一致")
    require(got["unit"]["status"] == got["cards"]["status"] == "succeeded", "单元的数据与图形卡片正常返回")
    require(all("html" not in c for c in got["cards"]["result"]["charts"]), "图形卡片默认不含 HTML")
    require(got["bad"]["error"]["code"] == "INVALID_PARAMETERS" and got["denied"]["error"]["code"] == "FORBIDDEN", "错误参数与未授权对象单独失败")
    paged = tool(login, "get_results", {"items": [{**dataset, "executionId": base["result"]["executionId"], "resultId": full["resultId"], "page": 2, "pageSize": 1}]})
    require(paged["results"][0]["result"]["datasets"][0]["rows"] == full["rows"][1:2], "翻页读取同一份数据")
    tool(login, "get_results", {"items": [{**unit, "executionId": base["result"]["executionId"]}]}, failed=True)
    print("PASS 执行编号不能用于其他对象", flush=True)
    calls = [{**dataset, "id": "job", "output": "data", "params": params, "async": True}, {**dataset, "id": "wrong", "output": "data", "params": {"no_such": 1}, "async": True}]
    if args.conclusions:
        calls.append({**unit, "id": "text", "output": "conclusions"})
    pending = {r["id"]: r for r in tool(login, "query_objects", {"calls": calls, "waitSeconds": 0})["results"]}
    require(all(r["status"] in ("running", "failed") and r.get("jobId", "job_") for r in pending.values()), "不等待时返回任务编号")
    for _ in range(12 if args.conclusions else 2):
        waiting = [r for r in pending.values() if r["status"] == "running"]
        if not waiting:
            break
        result = rpc(login, "tools/call", {"name": "get_results", "arguments": {"items": [{k: r[k] for k in ("id", "kind", "code", "jobId")} for r in waiting]}})["result"]
        pending.update({r["id"]: r for r in result["structuredContent"]["results"]})
    require(pending["job"]["status"] == "succeeded" and pending["job"]["result"]["datasets"][0]["total"] == full["total"], "后台任务结果与直接调用一致")
    require("no_such" in pending["wrong"]["error"]["message"], "后台任务失败时说明具体原因")
    if args.conclusions:
        require(pending["text"]["status"] == "succeeded" and pending["text"]["result"]["sections"], f"结论返回：{pending['text'].get('result', {}).get('title')}")


def main():
    """签发、实测，无论是否失败都撤销凭据并停止本次开放的对象。"""
    parser = argparse.ArgumentParser()
    parser.add_argument("--unit", required=True)
    parser.add_argument("--dataset", required=True)
    parser.add_argument("--scope", default="tenant_support_a")
    parser.add_argument("--param", action="append", default=[], help="数据集参数，参数名=值，可重复")
    parser.add_argument("--conclusions", action="store_true", help="同时实测结论，会使用模型")
    args = parser.parse_args()
    token = os.environ.get("HAIER_TOKEN", "")
    require(token, "请以环境变量 HAIER_TOKEN 提供有效的 Haier token")
    login = "Bearer " + token
    admin = Client(URL)
    admin.login("primary")
    root, opened, key, previous = "/records/" + args.scope, [], None, None
    try:
        for path in (f"{root}/scenes/{args.unit}", f"{root}/datasets/{args.dataset}"):
            require(admin.admin("GET", path + "/releases")["items"], f"{path} 已有发行版")
            if ensure_release(admin, path, None)[1]:
                opened.append(path)
        issued = admin.admin("POST", "/api-keys", {"name": "MCP 实测 " + uuid4().hex[:8], "topics": [
            {"kind": "unit", "scope": args.scope, "code": args.unit}, {"kind": "dataset", "scope": args.scope, "code": args.dataset}]}, status=201)
        key = "/api-keys/" + issued["keyId"]
        previous = next((k["keyId"] for k in admin.admin("GET", "/api-keys")["items"] if k.get("mcpShared") and not k.get("revokedAt")), None)
        access = admin.admin("GET", key + "/mcp")
        require(access["endpoint"] == "/api/v1/mcp" and not access["shared"] and {o["code"] for o in access["objects"]} == {args.unit, args.dataset}, "管理页可以取得接入信息与可用对象")
        require(args.dataset in admin.admin("GET", f"{key}/mcp/dataset/{args.dataset}")["manual"], "管理页可以按对象查看说明书")
        if not previous:
            rpc(login, "tools/list", status=403)
        admin.admin("POST", key + "/mcp")
        keys = [k["keyId"] for k in admin.admin("GET", "/api-keys")["items"] if k.get("mcpShared") and not k.get("revokedAt")]
        require(keys == [issued["keyId"]], "只有一份共用授权生效")
        # 长期账号密码与访问票据都不能用于 MCP。
        basic = "Basic " + base64.b64encode(f"{issued['username']}:{issued['password']}".encode()).decode()
        check(login, [basic, "Bearer " + exchange_ticket(admin, issued["username"], issued["password"])], args)
        logs = admin.admin("GET", key + "/logs")["items"]
        called = [item for item in logs if item["method"] == "MCP"]
        require(called and all(item["callerAccount"] for item in called), "调用记录标明来自 MCP 与调用人账号")
        admin.admin("DELETE", key + "/mcp")
        rpc(login, "tools/list", status=403)
        print("PASS 停止共用授权后立即失效，调用人", {item["callerAccount"] for item in called}, flush=True)
    finally:
        if key:
            admin.admin("DELETE", key)
        if previous:
            admin.admin("POST", f"/api-keys/{previous}/mcp")
        for path in opened:
            current = admin.admin("GET", path + "/releases")["currentVersion"]
            admin.admin("POST", path + "/releases/deactivate", {"expectedCurrentVersion": current})
    print("PASS 已撤销临时授权并恢复原来的对外状态", flush=True)


if __name__ == "__main__":
    main()
