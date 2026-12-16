#!/usr/bin/env python3
"""仅在本地测试账号验证两个试点。只绑定已有 Oracle 试点表，不创建库或对外服务。"""

import json
import os
from pathlib import Path
from uuid import uuid4

from smoke import Client, create, require, save


# 测试装配与后端共享业务输入定义，期望的数值和判断另行从 Oracle 核对。
RULES = json.loads((Path(__file__).resolve().parents[1] / "internal/platform/oracle_pilot_rules.json").read_text())


def register(client, base):
    """检查目标身份后复用现有 Oracle 连接，首次用应用的加密凭证接口登记。"""
    path = base + "/sources"
    source = "rulehub_v3_oracle"
    settings = dict(connectorType="oracle", host="mock-oracle", port=1521, database="FREEPDB1",
                    username="MOCK_APP", schema="MOCK_APP", oracleProtocol="tcp")
    current = next((s for s in client.admin("GET", path)["items"] if s["sourceId"] == source), None)
    if current is None:
        current = client.admin("POST", path, {**settings, "name": "本机验收 · 共享 Oracle", "code": source,
                                              "password": os.environ["RULEHUB_ORACLE_PASSWORD"]}, status=201)
    require(all(str(current.get(k)).lower() == str(v).lower() for k, v in settings.items()), "shared Oracle identity")
    check = client.admin("POST", path + "/" + source + "/test", {})
    require(check["status"] == "passed", "shared Oracle connection")
    return source


def exercise(client, base, source, code, title, tables, rules):
    """只初始化空白验收对象。重跑只读已发布口径，不覆盖人工修改或反复增加版本。"""
    scenes = base + "/scenes"
    path = scenes + "/" + code
    name = "本机验收 · " + title
    if not any(item["code"] == code for item in client.admin("GET", scenes)["items"]):
        items = [{"schema": "MOCK_APP", "table": "RULEHUB_V3_" + table, "name": label} for _, table, label in tables]
        result = client.admin("POST", base + "/sources/" + source + "/datasets/ensure", {"items": items}, timeout=30)
        ids = {d["table"]: d["tableId"] for d in result["items"]}
        datasets = [{"datasetId": key, "tableId": ids["RULEHUB_V3_" + table], "sourceId": source, "name": label}
                    for key, table, label in tables]
        create(client, scenes, code, {"name": name, "datasets": datasets})
    unit = client.admin("GET", path)
    require(unit["config"]["name"] == name, "reserved pilot code in use")
    payload = {"expectedCurrentVersion": None, "changeNote": "本机接口验收专用，不代表正式业务签核"}
    if unit["currentVersion"] is None:
        require(unit["draftRevision"] == 1, "do not overwrite edited unit")
        client.admin("POST", path + "/publish", {**payload, "draftRevision": 1}, key=uuid4().hex)
    else:
        require(unit["currentVersion"] == 1, "unit version changed")

    path = base + "/rule-configurations/" + code
    draft = client.admin("GET", path)
    rev = draft["draftRevision"]
    if draft["currentVersion"] is None and not draft["config"].get("agentLogicRules"):
        require(rev <= 1, "do not overwrite edited rules")
        rev = save(client, path, rev, {"analysisUnitCode": code, "analysisUnitVersion": 1,
                                       "agentLogicRules": rules[:-1], "agentStyleRules": rules[-1:]})
    review = client.admin("POST", path + "/validate", {"draftRevision": rev})["ruleReview"]
    require(review["unitVersion"] == 1 and len(review["rules"]) == len(rules), "rule count and unit version")
    for scope, original in zip(review["rules"], rules):
        expected = set(original["datasetIds"] or review["datasets"]) - set(original["excludedDatasetIds"])
        require(scope["ruleId"] == original["ruleId"] and scope["instruction"] == original["instruction"]
                and set(scope["applied"]) == expected and set(scope.get("excluded", [])) == set(original["excludedDatasetIds"]),
                "rule content and per-dataset coverage")
    if draft["currentVersion"] is None:
        endpoint = path + "/publish"
        body = {**payload, "draftRevision": rev, "expectedAnalysisUnitVersion": 1}
        client.admin("POST", endpoint, body, key=uuid4().hex, status=422, error="RULE_REVIEW_REQUIRED")
        client.admin("POST", endpoint, {**body, "ruleReviewDigest": "stale"}, key=uuid4().hex,
                     status=409, error="RULE_REVIEW_CHANGED")
        key = uuid4().hex
        body["ruleReviewDigest"] = review["digest"]
        body["verifiedDigest"] = verify_rules(client, path, rev, review)
        response = client.admin("POST", endpoint, body, key=key)
        require(client.admin("POST", endpoint, body, key=key) == response, "idempotent retry")
    # 校验试算与确认摘要绑定，两个月均由同一实例查询，模板与直接组装都不需要模型。
    current = client.admin("POST", path + "/validate", {"draftRevision": rev})["ruleReview"]
    retail = code == "rulehub_v3_retail"
    require(current.get("pilot") == ("retail" if retail else "domestic"), "trial eligibility")
    trial = {"draftRevision": rev, "ruleReviewDigest": current["digest"], "period": "2026-11", "scope": "华东" if retail else "BU01"}
    client.admin("POST", path + "/rule-trial", {**trial, "ruleReviewDigest": "old"}, status=409, error="RULE_REVIEW_CHANGED")
    client.admin("POST", path + "/rule-trial", {**trial, "scope": "*"}, status=400, error="INVALID_REQUEST")
    for period in ("2026-10", "2026-11"):
        count = 0
        for area in (("华东", "华南", "华北") if retail else ("BU01",)):
            result = client.admin("POST", path + "/rule-trial", {**trial, "period": period, "scope": area}, timeout=15)
            require(result["mode"] == ("direct" if retail else "template") and result["ruleReviewDigest"] == current["digest"], "fixed mode")
            require(all(set(row) == {"name", "values", "notice", "rate", "tone"} for row in result["rows"]), "business fields only")
            count += len(result["rows"])
        require(count == (7 if retail else 8), "reference and candidate matched")
    versions = client.admin("GET", path + "/versions")["items"]
    require(len(versions) >= 1 and versions[0]["ruleReview"]["rules"] == review["rules"], "saved review")
    print("PASS", path, len(review["rules"]), "rules", len(review["datasets"]), "datasets")


def verify_rules(client, path, rev, review):
    """仅对本机验收规则做双路核对。输入来自已保存的业务规则，不接受外部 SQL。"""
    args = dict(draftRevision=rev, ruleReviewDigest=review["digest"])
    if review.get("pilot"):
        args.update(period="2026-11", scope="华东" if review["pilot"] == "retail" else "BU01")
    plan = client.admin("POST", path + "/rule-compile", args, timeout=135)
    require(plan["roles"] == 2 and plan["blocks"] > 0 and plan["checks"], "two independent proposals")
    result = client.admin("POST", path + "/rule-verify", {**args, "candidateDigest": plan["candidateDigest"]}, timeout=40)
    require(len(result["rows"]) == result["matches"] > 0, "verified outputs")
    print("PASS", path.rsplit("/", 1)[1], plan["blocks"], "blocks", result["matches"], "verified results", flush=True)
    return result["verifiedDigest"]


def main():
    """使用本机开发登录，只访问两个预留编号的验收单元。"""
    client = Client("http://127.0.0.1:18080")
    base = "/records/" + client.login()["contentScope"]
    source = register(client, base)
    exercise(client, base, source, "rulehub_v3_retail", "零售门店", [
        ("sales", "RT_STORE_SALES", "门店销售"), ("targets", "RT_STORE_TARGET", "门店目标")], RULES["retail"])
    exercise(client, base, source, "rulehub_v3_budget", "国内预算", [
        ("revenue", "SB_REV_DOMESTIC", "国内收入"), ("profit", "SB_PROFIT_DOMESTIC", "国内利润"),
        ("trend", "SB_PROFIT_TREND_DOMESTIC", "年度利润趋势")], RULES["domestic"])


if __name__ == "__main__":
    main()
