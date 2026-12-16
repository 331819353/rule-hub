#!/usr/bin/env python3
"""只针对本机跨源试点的独立验收副本，测试规则编制、发布、主题切换与回退。"""
from uuid import uuid4

from shared_pilots import cross_rule, local_pilot, temporary_resource
from smoke import require, save
from smoke_compiled import NOTE
from smoke_rulehub_review import verify_rules


def publish_rule(client, path, rev):
    """先拒绝缺失或过期的确认，再通过双路编制、试算比对和幂等发布。"""
    review = client.admin("POST", path + "/validate", dict(draftRevision=rev))["ruleReview"]
    require(len(review["rules"]) == 1 and set(review["rules"][0]["applied"]) == {"mysql", "starrocks"},
            "cross-source rule scope")
    args = dict(draftRevision=rev, expectedCurrentVersion=None, expectedAnalysisUnitVersion=1, changeNote=NOTE)
    client.admin("POST", path + "/publish", args, key=uuid4().hex, status=422, error="RULE_REVIEW_REQUIRED")
    args["ruleReviewDigest"] = review["digest"]
    client.admin("POST", path + "/publish", args, key=uuid4().hex, status=409, error="COMPILATION_STALE")
    args["verifiedDigest"] = verify_rules(client, path, rev, review)
    key = uuid4().hex
    result = client.admin("POST", path + "/publish", args, key=key)
    require(result["version"] == 1 and client.admin("POST", path + "/publish", args, key=key) == result, "idempotent publish")


def exercise_topic(client, path, cfg):
    """在同一临时主题上核对版本、启停及回切。两种固定模式都要得到同一跨库计算结果。"""
    for version, mode in enumerate(("direct", "template"), 1):
        if version > 1:
            save(client, path, 1, dict(cfg, executionMode=mode))
        review = client.admin("POST", path + "/validate", dict(draftRevision=version))["topicReview"]
        require(review["mode"] == mode and review["maxCalls"] == 0, "fixed mode")
        payload = dict(draftRevision=version, expectedCurrentVersion=version - 1 or None, changeNote=NOTE)
        client.admin("POST", path + "/publish", payload, key=uuid4().hex, status=409, error="TOPIC_REVIEW_STALE")
        payload["topicReviewDigest"] = review["digest"]
        result = client.admin("POST", path + "/publish", payload, key=uuid4().hex)
        require(result["version"] == version, "release version")
        report = client.admin("POST", path + "/effect-preview", dict(params={}, version=version))["topicConclusion"]
        require(report["method"] == mode and report["sections"][-1]["rows"][0][3] == "8.33天", "weighted average")
    endpoint = path + "/versions/1/switch"
    check = client.admin("GET", endpoint)
    require(not check["blocked"] and not check["draftChanged"] and check["currentVersion"] == 2, "switch preflight")
    client.admin("POST", endpoint, dict(expectedCurrentVersion=2, expectedDraftRevision=check["draftRevision"]))
    for action in ("disable", "enable"):
        client.admin("POST", path + "/" + action, {})
    current = client.admin("GET", path)
    require(current["currentVersion"] == 1 and current["config"]["executionMode"] == "direct", "restored topic")
    require(len(client.admin("GET", path + "/versions")["items"]) == 2, "immutable history")


def main():
    """仅创建验收规则和主题，在退出时先释放主题引用，再移除本次规则。"""
    client, base, _ = local_pilot()
    with temporary_resource(client, base + "/rule-configurations", cross_rule(client, base)) as (rule, obj):
        publish_rule(client, rule, obj["draftRevision"])
        section = dict(sectionCode="cross", title="平均住院日", sceneCode=obj["code"], sceneVersion=1, ruleConfiguration=True)
        cfg = dict(name="本机验收 · 版本切换回归", sections=[section], executionMode="direct", outputs={"conclusions": True})
        with temporary_resource(client, base + "/topics", cfg) as (path, _):
            exercise_topic(client, path, cfg)
    print("PASS rule confirmations, idempotent release, topic versions, disable/enable and rollback")


if __name__ == "__main__":
    main()
