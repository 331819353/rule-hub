#!/usr/bin/env python3
"""实测分析单元与数据集单独对外：发布发行版、签发临时凭据、调用接口，结束时撤销凭据并恢复原来的对外状态。

覆盖对外路径、公开字段、参数拒绝、字段筛选、翻页一致、授权隔离、删除保护与接口文档。不调用结论接口，因此不使用模型。
从未对外的对象会留下一条已停止的发行版记录，再次运行时沿用；已对外的对象直接使用当前发行版。
用法：python3 -B scripts/smoke_subject_release_api.py --unit 单元编码 --dataset 数据集编码 [--param 参数名=值]
"""
import argparse
import json
from uuid import uuid4

from smoke import Client, exchange_ticket, require

URL = "http://127.0.0.1:18080"


def ensure_release(admin, path, extra):
    """没有生效的发行版时启用最近一个，从未发布过则发布一个。返回发行版状态与是否由本次开放。"""
    state = admin.admin("GET", path + "/releases")
    if state["currentVersion"]:
        return state, False
    if state["items"]:
        admin.admin("POST", f"{path}/releases/{state['items'][0]['version']}/activate", {"expectedCurrentVersion": None})
        return admin.admin("GET", path + "/releases"), True
    require(not state["candidate"].get("problems"), f"{path} 可以发布：{state['candidate'].get('problems')}")
    admin.admin("POST", path + "/releases", {"expectedCurrentVersion": None, "digest": state["candidate"]["digest"],
                "changeNote": "本机接口实测", **extra(state["candidate"])}, key=uuid4().hex)
    return admin.admin("GET", path + "/releases"), True


def call(client, method, path, ticket, payload=None, **kwargs):
    """携带票据调用对外接口，状态码与错误码由 smoke.Client 核对。"""
    return client.request(method, path, payload, token=ticket, timeout=120, **kwargs)[0]


def check_pages(client, base, ticket, params):
    """逐页读取保存的结果，与一次取回的首页比对，确认各页来自同一份数据。返回首次响应。"""
    first = call(client, "POST", base + "/data", ticket, {"params": params, "pageSize": 1000})
    for data in first["datasets"]:
        rows, size = data["rows"], max(1, len(data["rows"]) // 3)
        paged = []
        for number in range(1, 4):
            page = call(client, "GET", f"{base}/data/{first['executionId']}?resultId={data['resultId']}&page={number}&pageSize={size}", ticket)
            paged += page["datasets"][0]["rows"]
        require(paged == rows[:3 * size], f"{base} 翻页与原结果一致（{data['name']}，共 {data['total']} 行）")
    return first


def check_dataset(client, base, ticket, params, hidden):
    """核对数据集只返回公开字段，未公开字段不能用作参数，字段筛选与完整数据一致。"""
    contract = call(client, "GET", base + "/data/parameters", ticket)
    first = check_pages(client, base, ticket, params)
    data = first["datasets"][0]
    require(first["datasetVersion"] and "topicVersion" not in first, "响应使用数据集的版本名称")
    fields = {c["field"] for c in data["columns"]}
    require(data["rows"] and all(set(row) == fields for row in data["rows"]) and hidden not in fields, f"只返回公开字段：{sorted(fields)}")
    declared = {p["name"] for p in contract["parameters"]}
    # 与接口入参同名的字段即使不公开，该入参仍可传入。
    for name in {hidden, "not_public"} - declared | {"unknown_" + uuid4().hex[:6]}:
        call(client, "POST", base + "/data", ticket, {"params": {**params, name: "1"}}, status=400, error="INVALID_PARAMETERS")
    for item in contract["parameters"]:
        name = item["name"]
        if item["source"] != "field" or data["rows"][0][name] is None or data["total"] > 1000:
            continue
        value = data["rows"][0][name]
        expected = sum(row[name] == value for row in data["rows"])
        got = call(client, "POST", base + "/data", ticket, {"params": {**params, name: [value]}, "pageSize": 1000})["datasets"][0]
        require(got["total"] == expected and all(row[name] == value for row in got["rows"]), f"按 {name} 筛选得到 {got['total']} 行，与完整数据一致")
        break
    call(client, "POST", base + "/conclusions", ticket, {"params": {}}, status=409, error="OUTPUT_TYPE_UNAVAILABLE")


def main():
    """发布、签发、实测，无论是否失败都撤销凭据并停止本次开放的对象。"""
    parser = argparse.ArgumentParser()
    parser.add_argument("--unit", required=True)
    parser.add_argument("--dataset", required=True)
    parser.add_argument("--scope", default="tenant_support_a")
    parser.add_argument("--param", action="append", default=[], help="数据集参数，参数名=值，可重复")
    args = parser.parse_args()
    admin = Client(URL)
    admin.login("primary")
    root, opened, key = "/records/" + args.scope, [], None

    def choose(candidate):
        """公开除最后一个以外的字段，用来确认未公开的字段不会返回。"""
        fields = candidate["dataset"]["fields"]
        require(len(fields) > 1, "数据集至少有两个字段")
        public = [f["id"] for f in fields[:-1]]
        return {"dataset": {"publicFieldIds": public, "filterFieldIds": [f["id"] for f in fields if f["id"] in public and f["canFilter"]]}}

    unit, dataset = f"{root}/scenes/{args.unit}", f"{root}/datasets/{args.dataset}"
    try:
        for path, extra in ((unit, lambda _: {"outputTypes": ["conclusion", "data", "chart"]}), (dataset, choose)):
            state, mine = ensure_release(admin, path, extra)
            if mine:
                opened.append(path)
            print(f"PASS {path} 对外生效 R{state['currentVersion']}", flush=True)
        issued = admin.admin("POST", "/api-keys", {"name": "单独对外实测 " + uuid4().hex[:8], "topics": [
            {"kind": "unit", "scope": args.scope, "code": args.unit}, {"kind": "dataset", "scope": args.scope, "code": args.dataset}]}, status=201)
        key = "/api-keys/" + issued["keyId"]
        ticket = exchange_ticket(admin, issued["username"], issued["password"])
        units, datasets = "/api/v1/units/" + args.unit, "/api/v1/datasets/" + args.dataset
        for base, field in ((units, "unitCode"), (datasets, "datasetCode")):
            collection, code = base.rsplit("/", 1)
            items = call(admin, "GET", collection, ticket)["items"]
            require([i[field] for i in items] == [code], f"{collection} 只列出已授权对象")
            spec = call(admin, "GET", base + "/openapi.json", ticket)
            require(base + "/data" in spec["paths"] and '"topicCode"' not in json.dumps(spec), f"{base} 的 OpenAPI 使用自身名称")
        require(not call(admin, "GET", "/api/v1/topics", ticket)["items"], "没有连带授权主题")
        call(admin, "POST", "/api/v1/topics/" + args.unit + "/data", ticket, {"params": {}}, status=403, error="FORBIDDEN")
        first = check_pages(admin, units, ticket, {})
        require(first["unitVersion"] and "topicVersion" not in first and first["datasets"], "单元返回加工后的数据集合")
        charts = call(admin, "POST", units + "/charts", ticket, {"params": {}})["charts"]
        require(all(c["html"] for c in charts), f"单元返回 {len(charts)} 张图形卡片")
        release = admin.admin("GET", dataset + "/releases")
        public = next(i for i in release["items"] if i["current"])["dataset"]["publicFieldIds"]
        hidden = [f["field"] for f in release["candidate"]["dataset"]["fields"] if f["id"] not in public]
        check_dataset(admin, datasets, ticket, dict(p.split("=", 1) for p in args.param), hidden[0] if hidden else "not_public")
        for path in (unit, dataset):
            require(admin.admin("GET", path + "/api-document")["document"]["operations"], f"{path} 有接口文档")
        print("PASS 对外路径、公开字段、参数、筛选、翻页、授权隔离与接口文档", flush=True)
    finally:
        if key:
            admin.admin("DELETE", key)
        for path in opened:
            current = admin.admin("GET", path + "/releases")["currentVersion"]
            admin.admin("POST", path + "/releases/deactivate", {"expectedCurrentVersion": current})
    print("PASS 已撤销凭据并恢复原来的对外状态", flush=True)


if __name__ == "__main__":
    main()
