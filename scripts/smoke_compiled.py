#!/usr/bin/env python3
"""在本地预留的验收编号验证两次确认、发布和预览。不会覆盖业务草稿或旧版本。"""
import argparse
import json
import time
from uuid import uuid4
from urllib.request import Request

from smoke import Client, create, exchange_ticket, require
from smoke_rulehub_review import RULES, verify_rules

NOTE = "本机编译验收专用，不代表业务人员签核"


def release_rule(c, base, kind):
    """只允许从已核对的 v1 试点迁移，重复执行不再发布。"""
    path = base + "/rule-configurations/rulehub_v3_" + kind
    obj = c.admin("GET", path)
    rev, current = obj["draftRevision"], obj["currentVersion"]
    versions = c.admin("GET", path + "/versions")["items"]
    if any(v.get("rulePackage") and v["version"] == current for v in versions):
        return current
    require(current == 1 and len(versions) == 1, "unexpected migration target")
    review = c.admin("POST", path + "/validate", {"draftRevision": rev})["ruleReview"]
    profile = "retail" if kind == "retail" else "domestic"
    require(review.get("pilot") == profile and len(review["rules"]) == len(RULES[profile]), "pilot definition")
    publish = dict(draftRevision=rev, expectedCurrentVersion=current, ruleReviewDigest=review["digest"],
                   expectedAnalysisUnitVersion=1, changeNote=NOTE)
    c.admin("POST", path + "/publish", publish, key=uuid4().hex, status=409, error="COMPILATION_STALE")
    publish["verifiedDigest"] = verify_rules(c, path, rev, review)
    key = uuid4().hex
    result = c.admin("POST", path + "/publish", publish, key=key)
    require(c.admin("POST", path + "/publish", publish, key=key) == result, "idempotent release")
    versions = c.admin("GET", path + "/versions")["items"]
    require(len(versions) == 2 and result["version"] == 2, "prior release retained")
    return result["version"]


def release_topic(c, base, kind, version, mode):
    """按测试名称和绑定版本发布本地固定报告，检查伪造主题确认会被拒绝。"""
    code = "rulehub_v3_" + kind
    collection = base + "/topics"
    path = collection + "/" + code
    name = "本机验收 · " + ("门店明细" if kind == "retail" else "国内预算月报")
    section = dict(sectionCode=kind, title=name, sceneCode=code, sceneVersion=version, ruleConfiguration=True)
    # 已发布的 v1 保留旧方式；新建或重新发布的主题一律为深度分析。
    cfg = dict(name=name, executionMode=mode, sections=[section], outputs={"conclusions": True})
    if not any(item["code"] == code for item in c.admin("GET", collection)["items"]):
        create(c, collection, code, cfg)
    obj = c.admin("GET", path)
    require(obj["config"]["name"] == name and obj["config"]["sections"] == [section], "topic scope")
    if not obj["currentVersion"]:
        rev = obj["draftRevision"]
        require(rev == 1, "do not replace edited topic")
        review = c.admin("POST", path + "/validate", {"draftRevision": rev})["topicReview"]
        require(review["mode"] == "deep", "deep analysis plan")
        payload = dict(draftRevision=rev, expectedCurrentVersion=None, changeNote=NOTE)
        c.admin("POST", path + "/publish", payload, key=uuid4().hex, status=409, error="TOPIC_REVIEW_STALE")
        c.admin("POST", path + "/publish", {**payload, "topicReviewDigest": review["digest"]}, key=uuid4().hex)
    return path, cfg


def preview(c, path, cfg, mode, count):
    """逐次读取实际服务。用同一期间和对象核对已发布输出。可选模式只在草稿中评测。"""
    samples = []
    payload = {"version": 1, "params": {}}
    if mode != cfg["executionMode"]:
        payload = {"draftRevision": c.admin("GET", path)["draftRevision"], "params": {}, "config": {**cfg, "executionMode": mode}}
    for _ in range(count):
        start = time.perf_counter()
        data = c.admin("POST", path + "/effect-preview", payload, timeout=900)
        samples.append(round((time.perf_counter() - start) * 1000))
        report = data["topicConclusion"]
        if mode == "deep":
            require(report["method"] == "topic-analysis" and report["sections"], "unexpected fallback for " + mode)
            continue
        require(report["method"] == mode, "unexpected fallback for " + mode)
        require(report["sections"][-1]["layout"] == "table" and report["evidence"], "complete report")
        require(len(report["sections"][-1]["rows"]) == (3 if path.endswith("retail") else 8), "complete pilot rows")
    samples.sort()
    print("PASS", path.rsplit("/", 1)[1], mode, len(samples), "runs, ms P50", samples[(count-1)//2],
          "P95", samples[(95*count-1)//100], flush=True)


def check_delivery(c, scope, code, *, section_code=None, expected="完成率", before_replay=None, limit_parameter=None):
    """只创建短暂的本机验收凭据，最终撤销。核对流式响应、异步重投和历史结果。"""
    issued = c.admin("POST", "/api-keys", {
        "name": "本机编译验收 " + uuid4().hex[:10],
        "topics": [{"scope": scope, "code": code, "outputTypes": ["conclusions"]}]}, status=201)
    try:
        ticket = exchange_ticket(c, issued["username"], issued["password"])
        topic = "/api/v1/topics/" + code
        headers = {"Authorization": "Bearer " + ticket, "Accept": "text/event-stream", "Content-Type": "application/json"}
        payload = {"params": {}}
        if limit_parameter:
            contract, _ = c.request("GET", topic + "/conclusions/parameters", token=ticket)
            entry = next(p for p in contract["parameters"] if p["name"] == limit_parameter)
            require(entry["type"] == "integer" and entry["required"], "published operator parameter")
            document, _ = c.request("GET", topic + "/openapi.json", token=ticket)
            body = document["paths"][topic + "/conclusions"]["post"]["requestBody"]
            schema = body["content"]["application/json"]["schema"]["properties"]["params"]
            require(limit_parameter in schema["required"] and limit_parameter in schema["properties"], "OpenAPI input")
            value = schema["properties"][limit_parameter]
            require(entry["min"] == value["minimum"] == 1 and entry["max"] == value["maximum"] == 500,
                    "consistent parameter bounds")
            for invalid in ({}, {limit_parameter: 0}, {limit_parameter: 501}, {limit_parameter: "invalid"},
                            {limit_parameter: 1, "unbound": 1}):
                c.request("POST", topic + "/conclusions", {"params": invalid}, token=ticket, status=400,
                          error="INVALID_PARAMETERS", extra_headers={"Accept": "text/event-stream"})
            payload["params"][limit_parameter] = 1
            print("PASS service parameters, OpenAPI, mandatory input, unknown, type and bounds")
        selections = [{}, {"sectionCode": section_code or code.removeprefix("rulehub_v3_")}]
        if code.endswith("budget"):
            selections.append({"sectionCode": "budget", "datasetId": "revenue"})
        for selection in selections:
            req = Request(c.base_url + topic + "/conclusions", data=json.dumps({**payload, **selection}).encode(), headers=headers)
            with c.caller.open(req, timeout=30) as response:
                stream = response.read().decode()
                answers = [json.loads(line[5:]).get("answer", "") for line in stream.splitlines() if line.startswith("data:")]
                answer = "".join(answers)
                require("<table>" in answer and expected in answer, "SSE complete report")
                if limit_parameter:
                    require("180.00元" not in answer, "dynamic top 1 in SSE")
                if selection.get("datasetId"):
                    require("当月收入" in answer and "当月利润" not in answer, "dataset authorization boundary")
        opts = dict(token=ticket, status=202, key=uuid4().hex, extra_headers={"Prefer": "respond-async"})
        first, _ = c.request("POST", topic + "/conclusions", payload, **opts)
        second, _ = c.request("POST", topic + "/conclusions", payload, **opts)
        require(first["jobId"] == second["jobId"], "job deduplication")
        for _ in range(30):
            state, _ = c.request("GET", topic + "/jobs/" + first["jobId"], token=ticket)
            if state["status"] in ["succeeded", "failed"]:
                break
            time.sleep(0.25)
        require(state["status"] == "succeeded", "job status " + state.get("errorCode", state["status"]))
        if before_replay is not None:
            before_replay()
        history = Request(c.base_url + topic + "/executions/" + state["executionId"], headers=headers)
        with c.caller.open(history, timeout=30) as response:
            stream = response.read().decode()
            answer = "".join(json.loads(line[5:]).get("answer", "") for line in stream.splitlines()
                             if line.startswith("data:"))
            require("<table>" in answer and expected in answer, "replay")
            if limit_parameter:
                require("180.00元" not in answer, "dynamic top 1 in replay")
        print("PASS", code, "SSE, section, idempotent job and authorized history")
    finally:
        c.admin("DELETE", "/api-keys/" + issued["keyId"])


def main():
    """限定本机开发账户和验收资源。可选模式需显式指定，避免日常检查产生模型费用。"""
    parser = argparse.ArgumentParser()
    parser.add_argument("--kind", choices=["retail", "budget", "both"], default="both")
    parser.add_argument("--optional", action="store_true")
    parser.add_argument("--delivery", action="store_true")
    parser.add_argument("--count", type=int, choices=range(1, 101), default=1)
    args = parser.parse_args()
    c = Client("http://127.0.0.1:18080")
    base = "/records/" + c.login()["contentScope"]
    for kind, mode in [("retail", "direct"), ("budget", "template")]:
        if args.kind in (kind, "both"):
            v = release_rule(c, base, kind)
            path, cfg = release_topic(c, base, kind, v, mode)
            preview(c, path, cfg, mode, args.count)
            if args.delivery:
                check_delivery(c, base.rsplit("/", 1)[1], path.rsplit("/", 1)[1])
            if args.optional:
                preview(c, path, cfg, "deep", 1)


if __name__ == "__main__":
    main()
