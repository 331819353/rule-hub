#!/usr/bin/env python3
"""以一组临时 API 凭据实测已发布主题的对外接口，结束时撤销凭据并确认票据随即失效。

覆盖换票与拒绝、参数契约、数据分页、图形卡片、结论流、异步幂等与历史取回、备用结论识别、越权主题、密码重置和撤销。
凭据只授权指定主题，用户名、密码与票据都不输出也不写盘。会调用配置的模型。
用法：python3 -B scripts/smoke_release_api.py [--topic biz_monthly_review] [--param 参数名=值] [--variant 参数名=值] [--expect 文本] [--save 目录]
"""
import argparse
import json
import re
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from urllib.request import Request
from uuid import uuid4

from smoke import Client, exchange_ticket, require

URL = "http://127.0.0.1:18080"
SCOPE = "tenant_support_a"


def stream(client, path, ticket, payload=None):
    """读取一次结论流，核对只有 message 事件，返回拼接后的 HTML、首段等待与总耗时。"""
    headers = {"Authorization": "Bearer " + ticket, "Accept": "text/event-stream", "Content-Type": "application/json"}
    data = None if payload is None else json.dumps(payload).encode()
    start, first, parts = time.perf_counter(), None, []
    with client.caller.open(Request(URL + path, data=data, headers=headers), timeout=600) as response:
        require(response.headers.get_content_type() == "text/event-stream", "结论以事件流返回")
        for raw in response:
            line = raw.decode().strip()
            if not line.startswith("data:"):
                continue
            event = json.loads(line[5:])
            require(event.get("event") == "message" and set(event) <= {"event", "answer"}, f"事件只含正文：{sorted(event)}")
            first = first or time.perf_counter() - start
            parts.append(event["answer"])
    return "".join(parts), len(parts), first, time.perf_counter() - start


def call(client, method, path, ticket, payload=None, **kwargs):
    """发出一次 JSON 请求并返回响应正文，状态码与错误码由 smoke.Client 核对。"""
    return client.request(method, path, payload, token=ticket, timeout=120, **kwargs)[0]


def history_json(client, path, ticket):
    """取回历史结论。契约规定正文只有标题与章节，请求编号仅在响应头中，因此不经 smoke.Client 的正文编号核对。"""
    request = Request(URL + path, headers={"Authorization": "Bearer " + ticket, "Accept": "application/json"})
    with client.caller.open(request, timeout=60) as response:
        require(response.status == 200 and response.headers.get("X-Request-ID"), "历史结论带请求编号响应头")
        return json.load(response)


def omitted_matches_default(client, topic, ticket, params):
    """省略参数应等于显式传入默认值。返回两次结果不一致的数据名称，由调用处在撤销凭据后报告。"""
    both = [call(client, "POST", topic + "/data", ticket, {"params": p, "pageSize": 1000})["datasets"] for p in ({}, params)]
    return [a["name"] for a, b in zip(*both) if a["rows"] != b["rows"]]


def check_data(client, topic, ticket, params, variant, save):
    """首页、翻页与整页结果逐行一致；图形卡片序列与类目等长，并附可嵌入的卡片；各次返回不带内部凭据字段。"""
    first = call(client, "POST", topic + "/data", ticket, {"params": params, "pageSize": 50})
    whole = call(client, "POST", topic + "/data", ticket, {"params": params, "pageSize": 1000})
    for part, full in zip(first["datasets"], whole["datasets"]):
        rows = list(part["rows"])
        for page in range(2, part["totalPages"] + 1):
            more = call(client, "GET", f"{topic}/data/{first['executionId']}?resultId={part['resultId']}&page={page}&pageSize=50", ticket)
            rows += more["datasets"][0]["rows"]
        require(len(rows) == part["total"] and rows == full["rows"], part["resultId"] + " 分页与整页一致")
    if save:
        (save / "data.json").write_text(json.dumps(whole["datasets"], ensure_ascii=False))
    result = call(client, "POST", topic + "/charts", ticket, {"params": params})
    charts = result["charts"]
    require(charts and all(len(s.get("values", s.get("data", []))) == len(c["categories"]) for c in charts for s in c["series"]), "图形卡片序列与类目等长")
    for chart in charts:
        card = chart["html"]
        require(card.startswith("<section") and card.endswith("</section>") and "<table" in card and "<script" not in card.lower() and "http" not in card, "每张图附可独立嵌入的完整卡片")
    saved = call(client, "GET", f"{topic}/executions/{result['executionId']}", ticket)["charts"]
    require([c["html"] for c in saved] == [c["html"] for c in charts], "按执行编号取回的卡片与首次返回一致")
    if save:
        (save / "charts.json").write_text(json.dumps(charts, ensure_ascii=False))
    if variant:
        other = call(client, "POST", topic + "/data", ticket, {"params": variant, "pageSize": 1000})
        require([d["rows"] for d in other["datasets"]] != [d["rows"] for d in whole["datasets"]], "更换参数后数据随之变化")
    print(f"PASS 数据 {len(first['datasets'])} 份（最多 {max(d['totalPages'] for d in first['datasets'])} 页），图形卡片 {len(charts)} 张", flush=True)


def check_stream(client, topic, ticket, params, expected, save):
    """同步结论流：正文完整，包含期望数字，不泄露证据编号、执行编号等内部信息。"""
    answer, events, first, total = stream(client, topic + "/conclusions", ticket, {"params": params})
    text = re.sub(r"<[^>]+>", "", answer).replace(",", "")
    if save:
        (save / "conclusion-stream.html").write_text(answer)
    require(len(text) > 200 and "<script" not in answer.lower(), "结论正文完整，实际返回：" + text[:200])
    for word in expected:
        require(word in text, f"结论缺少 {word}")
    for leak in ("executionId", "datasetId", "evidence", "ds_", "tbl_", "fld_"):
        require(leak not in answer, f"结论泄露内部信息 {leak}")
    print(f"PASS 结论流 {events} 段，首段 {first:.1f} 秒，共 {total:.1f} 秒，{len(text)} 字", flush=True)


def check_async(client, topic, ticket, params, save):
    """异步提交可幂等重投；完成后按执行编号取回的 JSON 与事件流内容一致。"""
    options = {"status": 202, "key": uuid4().hex, "extra_headers": {"Prefer": "respond-async"}}
    job = call(client, "POST", topic + "/conclusions", ticket, {"params": params}, **options)
    require(call(client, "POST", topic + "/conclusions", ticket, {"params": params}, **options)["jobId"] == job["jobId"], "同一幂等键只有一个任务")
    start = time.perf_counter()
    while True:
        state = call(client, "GET", f"{topic}/jobs/{job['jobId']}", ticket)
        if state["status"] in ("succeeded", "failed"):
            break
        require(time.perf_counter() - start < 600, "异步任务超时")
        time.sleep(2)
    require(state["status"] == "succeeded", "异步任务 " + str(state.get("errorCode")))
    history = f"{topic}/executions/{state['executionId']}"
    result = history_json(client, history, ticket)
    require(set(result) == {"title", "sections"} and result["title"] and result["sections"], f"历史结论只含标题与章节：{sorted(result)}")
    again, *_ = stream(client, history, ticket)
    require(re.sub(r"<[^>]+>", "", result["title"]) in re.sub(r"<[^>]+>", "", again), "历史事件流与 JSON 一致")
    if save:
        (save / "conclusion-async.html").write_text(again)
    print(f"PASS 异步任务 {time.perf_counter() - start:.1f} 秒，幂等重投与历史取回", flush=True)
    return history


def check_log(admin, key):
    """改用备用结论的调用仍返回成功，须从调用日志中识别，不能算通过。按接口筛选，避免被大量翻页记录挤出首页。"""
    logged = [c for c in admin.admin("GET", key + "/logs?q=conclusions&statusGroup=2xx")["items"] if c["operation"] == "conclusions"]
    require(any(c["status"] == 200 for c in logged), "调用日志包含本次结论调用")
    degraded = [f"{c['method']}：{c['degraded']}" for c in logged if c.get("degraded")]
    require(not degraded, f"改用了备用结论：{degraded}")
    print("PASS 同步与异步结论均按设计思路完成，没有改用备用结论", flush=True)


def main():
    """签发、实测、重置、撤销。无论中途是否失败都会撤销凭据。"""
    parser = argparse.ArgumentParser()
    parser.add_argument("--topic", default="biz_monthly_review")
    parser.add_argument("--param", action="append", default=[], help="参数名=默认值，可重复；同时用于核对省略参数的结果")
    parser.add_argument("--variant", action="append", default=[], help="另一组参数值，用于确认数据随参数变化")
    parser.add_argument("--expect", action="append", default=[], help="结论流中必须出现的文字，不含千分位")
    parser.add_argument("--save", type=Path, help="保存结论正文的目录")
    args = parser.parse_args()
    params = dict(item.split("=", 1) for item in args.param)
    admin = Client(URL)
    admin.login("primary")
    topic = "/api/v1/topics/" + args.topic
    # 凭据只订阅结论；数据与图形卡片接口随发行版开放，无需也不能单独订阅。
    issued = admin.admin("POST", "/api-keys", {"name": "本机对外接口实测 " + uuid4().hex[:8],
                         "topics": [{"scope": SCOPE, "code": args.topic, "outputTypes": ["conclusions"]}]}, status=201)
    key = "/api-keys/" + issued["keyId"]
    ticket, history = None, topic + "/parameters"
    try:
        credentials = issued["username"], issued["password"]
        admin.request("POST", "/api/v1/auth/token", {"username": credentials[0], "password": "wrong-" + uuid4().hex}, status=401, error="INVALID_CREDENTIALS")
        ticket = exchange_ticket(admin, *credentials)
        call(admin, "GET", topic + "/openapi.json", credentials[1], status=401, error="INVALID_TICKET")
        print("PASS 换票，错误密码与直接使用密码均被拒绝", flush=True)
        document = call(admin, "GET", topic + "/openapi.json", ticket)
        listed = [t["code"] if "code" in t else t["topicCode"] for t in call(admin, "GET", "/api/v1/topics", ticket)["items"]]
        require(listed == [args.topic] and all(topic + "/" + name in document["paths"] for name in ("conclusions", "data", "charts")), f"只列出已授权主题：{listed}")
        # 未授权与不存在的主题须得到相同的拒绝，调用方无法借此探测主题是否存在。
        for other in ("rulehub_v3_budget", "missing_" + uuid4().hex[:8]):
            for name in ("data", "conclusions"):
                call(admin, "POST", f"/api/v1/topics/{other}/{name}", ticket, {"params": {}}, status=403, error="FORBIDDEN")
        call(admin, "POST", topic + "/data", ticket, {"params": {"unknown_input": "1"}}, status=400, error="INVALID_PARAMETERS")
        print("PASS 授权范围、接口契约与未知参数", flush=True)
        # 结论流省略参数，异步任务显式传参，两种调用方式都产出结论供核对。
        with ThreadPoolExecutor(3) as pool:
            jobs = [pool.submit(check_data, admin, topic, ticket, params, dict(item.split("=", 1) for item in args.variant), args.save), pool.submit(check_stream, admin, topic, ticket, {}, args.expect, args.save)]
            history = pool.submit(check_async, admin, topic, ticket, params, args.save).result()
            for job in jobs:
                job.result()
        differing = omitted_matches_default(admin, topic, ticket, params) if params else []
        renewed = admin.admin("POST", key + "/reset-password", {})
        call(admin, "GET", history, ticket, status=401, error="INVALID_TICKET")
        admin.request("POST", "/api/v1/auth/token", {"username": credentials[0], "password": credentials[1]}, status=401, error="INVALID_CREDENTIALS")
        credentials = renewed.get("username", credentials[0]), renewed["password"]
        ticket = exchange_ticket(admin, *credentials)
        history_json(admin, history, ticket)
        print("PASS 重置密码后旧票据与旧密码立即失效", flush=True)
    finally:
        admin.admin("DELETE", key)
    if ticket:
        call(admin, "GET", history, ticket, status=401, error="INVALID_TICKET")
        admin.request("POST", "/api/v1/auth/token", {"username": credentials[0], "password": credentials[1]}, status=401, error="INVALID_CREDENTIALS")
    print("PASS 撤销后票据与密码均失效", flush=True)
    check_log(admin, key)
    require(not differing, f"省略参数与显式传入默认值的结果不同：{differing}")


if __name__ == "__main__":
    main()
