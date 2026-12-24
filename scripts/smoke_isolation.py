#!/usr/bin/env python3
"""核对本机两个测试账号之间的隔离：普通成员看不到、改不动、也执行不了他人的单元与主题，且清单不泄露他人内容。

只操作本次新建的临时对象，结束时由创建者删除。越权写入若意外成功，也只会影响这些临时对象。
用法：python3 -B scripts/smoke_isolation.py
"""
import json
from urllib.error import HTTPError
from urllib.request import Request

from shared_pilots import temporary_resource
from smoke import ADMIN, Client, require

URL = "http://127.0.0.1:18080"
SCOPE = "/tenants/tenant_support_a"


def send(client, method, path, payload=None, *, anonymous=False, csrf=True):
    """发出一次管理请求，返回状态码与响应，不把非 2xx 视为异常，便于核对拒绝结果。"""
    headers = {"Accept": "application/json"}
    data = None
    if payload is not None:
        data, headers["Content-Type"] = json.dumps(payload).encode(), "application/json"
    if method != "GET":
        headers["Origin"] = URL
        if csrf:
            headers["X-CSRF-Token"] = client.csrf
    opener = client.caller if anonymous else client.browser
    try:
        response = opener.open(Request(URL + ADMIN + path, data=data, headers=headers, method=method), timeout=60)
    except HTTPError as exc:
        response = exc
    with response:
        raw = response.read()
        return response.status, json.loads(raw) if raw else {}


def refused(client, calls, label):
    """每个请求都须以 401、403 或 404 拒绝，且不带业务数据。"""
    for method, path, payload in calls:
        status, body = send(client, method, path, payload)
        require(status in (401, 403, 404) and "data" not in body, f"{label}：{method} {path} 返回 {status}")


def check_private_objects(owner, member):
    """成员不能读取、预览、修改、发布、转移或删除他人的单元与主题，拒绝后原对象不变。"""
    config = {"name": "隔离核对单元"}
    with temporary_resource(owner, SCOPE + "/scenes", config) as (unit, _), \
            temporary_resource(owner, SCOPE + "/topics", {"name": "隔离核对主题"}) as (topic, _):
        for path, previews in ((unit, ["rule-conclusion-preview", "rule-optimization"]), (topic, ["effect-preview"])):
            before = owner.admin("GET", path)
            kind, code = path.split("/")[-2:]
            user = member.admin("GET", "/session")["user"]["userId"]
            calls = [("GET", path, None), ("GET", path + "/versions", None),
                     ("PUT", path + "/draft", {"draftRevision": before["draftRevision"], "config": {"name": "越权修改"}}),
                     ("POST", path + "/publish", {"draftRevision": 1, "expectedCurrentVersion": None, "changeNote": "越权"}),
                     ("PUT", SCOPE + f"/owners/{kind}/{code}", {"ownerId": user}), ("DELETE", path, None)]
            for name in previews:
                calls += [("GET", f"{path}/{name}", None), ("GET", f"{path}/{name}/run", None), ("POST", f"{path}/{name}", {"params": {}} if name == "effect-preview" else {"drafts": {"logic": [], "style": []}})]
            refused(member, calls, "成员访问他人对象")
            require(send(member, "GET", path, anonymous=True)[0] == 401, "未登录访问")
            after = owner.admin("GET", path)
            require(after["config"] == before["config"] and after["draftRevision"] == before["draftRevision"] and after["ownerId"] == before["ownerId"],
                    "被拒绝的写入没有改变对象")
            for listing in ("/scenes", "/topics", "/chains", "/versions", "/chain-runs"):
                require(code not in json.dumps(member.admin("GET", SCOPE + listing)), f"{listing} 不含他人对象")
    print("PASS 私有单元与主题的读取、预览、写入、转移和删除")


def check_lists(owner, member):
    """成员的清单只含自己的内容；管理清单整体拒绝。"""
    user = member.admin("GET", "/session")["user"]
    require(user["role"] == "user", "第二个账号为普通成员")
    for listing in ("/scenes", "/topics"):
        items = member.admin("GET", SCOPE + listing)["items"]
        require(all(item["ownerId"] == user["userId"] for item in items), f"{listing} 只含自己的内容")
    refused(member, [("GET", path, None) for path in ("/api-keys", "/users", SCOPE + "/call-logs", SCOPE + "/audit-logs", SCOPE + "/callers", SCOPE + "/conclusion-services")]
            + [("POST", "/api-keys", {})], "成员访问管理功能")
    visible = {t["tableId"] for t in member.admin("GET", SCOPE + "/result-tables")["items"]}
    hidden = [t for t in owner.admin("GET", SCOPE + "/result-tables")["items"] if t["tableId"] not in visible]
    for table in hidden[:3]:
        config = {"name": "越权取数", "datasets": [{"datasetId": "d", "tableId": table["tableId"], "sourceId": table["sourceId"]}]}
        refused(member, [("POST", SCOPE + "/scenes/preview", {"config": config, "datasetId": "d", "params": {}})], "成员读取未授权的表")
    note = f"未授权数据 {min(len(hidden), 3)} 张表" if hidden else "成员已获授权全部登记表，未授权取数由单元测试覆盖"
    print(f"PASS 清单与管理功能（{note}）")


def check_preview_history(owner, member):
    """预览结论由数据授权相同的协作者共用：其他账号要么读不到，要么读到同一份，不会改变成员自己的结论。"""
    for item in member.admin("GET", SCOPE + "/scenes")["items"]:
        path = f"{SCOPE}/scenes/{item['code']}/rule-conclusion-preview"
        mine = send(member, "GET", path)[1].get("data", {})
        if not mine.get("exists"):
            continue
        status, other = send(owner, "GET", path)
        shared = other.get("data", {})
        require(status in (200, 403, 404), "其他账号读取预览结论出现异常")
        after = send(member, "GET", path)[1].get("data", {})
        require(after.get("generatedAt") == mine.get("generatedAt"), "其他账号的读取改变了成员的预览结论")
        print("PASS 预览结论" + ("由授权相同的协作者共用" if shared.get("exists") else "未向授权不同的账号展示"))
        return
    raise SystemExit("没有可核对的成员预览")


def check_forgery(member):
    """缺少防伪令牌的写入须拒绝。"""
    require(send(member, "POST", SCOPE + "/scenes", {"code": "forged", "config": {"name": "x"}}, csrf=False)[0] == 403, "缺少防伪令牌的写入")
    print("PASS 跨站写入防护")


def main():
    """依次登录两个本机测试账号并执行全部核对，任何一项不符即以非零状态退出。"""
    owner, member = Client(URL), Client(URL)
    owner.login("primary")
    member.login("secondary")
    check_lists(owner, member)
    check_private_objects(owner, member)
    check_preview_history(owner, member)
    check_forgery(member)


if __name__ == "__main__":
    main()
