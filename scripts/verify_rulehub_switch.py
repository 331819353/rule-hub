#!/usr/bin/env python3
"""仅在本机验收主题上预检、回切并核实固定版本。默认只盘点，不改动任何版本。"""
import argparse
from uuid import uuid4

from smoke import Client, require, save
from smoke_compiled import NOTE


def inventory(c, base):
    """逐项核对当前发布版本和草稿，旧版留在原位。只输出对象编号和迁移状态。"""
    for kind in ("rule-configurations", "topics"):
        path = base + "/" + kind
        for item in c.admin("GET", path)["items"]:
            num = item["currentVersion"]
            if not num:
                print(kind, item["code"], "draft")
                continue
            v = c.admin("GET", path + "/" + item["code"] + "/versions/" + str(num))
            ready = v.get("rulePackage") if kind == "rule-configurations" else v["config"].get("compiledTopicPlan")
            print(kind, item["code"], "v" + str(num), "compiled" if ready else "legacy, review required")


def drill(c, base):
    """用本机零售验收主题固定 v1，试发一次 v2，然后按预期修订和版本切回 v1。"""
    path = base + "/topics/rulehub_v3_retail"
    obj = c.admin("GET", path)
    cfg = obj["config"]
    require(cfg["name"] == "本机验收 · 门店明细" and len(cfg["sections"]) == 1 and
            cfg["sections"][0]["sceneCode"] == "rulehub_v3_retail", "local pilot only")
    v1 = c.admin("GET", path + "/versions/1")
    require(v1["changeNote"] == NOTE and v1["config"]["executionMode"] == "direct", "known good release")
    before = c.admin("POST", path + "/effect-preview", {"version": 1, "params": {}})["topicConclusion"]
    versions = c.admin("GET", path + "/versions")["items"]
    if len(versions) == 1:
        require(obj["draftRevision"] == 1 and obj["currentVersion"] == 1 and cfg["executionMode"] == "direct",
                "no pending edits")
        rev = save(c, path, 1, {**cfg, "executionMode": "template"})
        review = c.admin("POST", path + "/validate", {"draftRevision": rev})["topicReview"]
        require(review["mode"] == "template" and review["maxCalls"] == 0, "zero model switch")
        result = c.admin("POST", path + "/publish", dict(draftRevision=rev, expectedCurrentVersion=1, changeNote=NOTE,
                         topicReviewDigest=review["digest"]), key=uuid4().hex)
        require(result["version"] == 2, "new immutable version")
    v2 = c.admin("GET", path + "/versions/2")
    require(v2["changeNote"] == NOTE and v2["config"]["executionMode"] == "template", "known rollback source")
    candidate = c.admin("POST", path + "/effect-preview", {"version": 2, "params": {}})["topicConclusion"]
    require(candidate["sections"][-1] == before["sections"][-1], "same underlying facts")
    if c.admin("GET", path)["currentVersion"] == 2:
        endpoint = path + "/versions/1/switch"
        checks = c.admin("GET", endpoint)
        require(not checks["blocked"] and not checks["draftChanged"] and checks["currentVersion"] == 2, "switch preflight")
        c.admin("POST", endpoint, dict(expectedCurrentVersion=2, expectedDraftRevision=checks["draftRevision"]))
    current = c.admin("GET", path)
    require(current["currentVersion"] == 1 and current["config"]["executionMode"] == "direct", "rollback pointer")
    after = c.admin("POST", path + "/effect-preview", {"version": 1, "params": {}})["topicConclusion"]
    require(after == before and c.admin("GET", path + "/versions/1")["config"] == v1["config"], "unchanged v1 and output")
    print("PASS local switch v1 / v2 / v1, immutable versions and report")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--drill", action="store_true")
    client = Client("http://127.0.0.1:18080")
    scope = "/records/" + client.login()["contentScope"]
    inventory(client, scope)
    if parser.parse_args().drill:
        drill(client, scope)
