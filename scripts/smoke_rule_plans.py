#!/usr/bin/env python3
"""只针对本机跨源试点的独立验收副本，测试规则编制、发布、主题切换与回退。"""
import argparse
import json
from time import perf_counter
from uuid import uuid4

from shared_pilots import CROSS, cross_rule, local_pilot, temporary_cross_rule, temporary_resource
from smoke import require, save
from smoke_compiled import NOTE, check_delivery
from smoke_rulehub_review import verify_rules


def verify_group_chain(client, base):
    """对试点单元副本使用一个数据集，分别核对链尾分组、显式求和和追加排名。只在独立草稿上试算。"""
    cfg = cross_rule(client, base)
    cfg["ruleName"] = "本机验收 · 算子链按组汇总"
    cfg["agentLogicRules"][0].update(
        name="分组汇总", datasetIds=["mysql"],
        instruction="只使用 mysql 数据集。筛选 scenario 等于 factory，按 objectKey 分组，对每组的 actualAmt 字段求和。"
                    "只计算分组汇总这一个指标，单位元，保留零位小数，不额外排序。")
    with temporary_cross_rule(client, base, cfg) as (path, obj, _):
        body = dict(draftRevision=obj["draftRevision"])
        review = client.admin("POST", path + "/validate", body)["ruleReview"]
        require(review["rules"][0]["applied"] == ["mysql"], "single dataset only")
        body["ruleReviewDigest"] = review["digest"]
        plan = client.admin("POST", path + "/rule-compile", body, timeout=135)
        prefix = 'datasource("mysql").filter("scenario","factory").group("objectKey")'
        # 每次都以初次编制的同一候选为起点。预期值由共享库的分组查询独立核对。
        for suffix, expected in (("", ["2条", "2条"]), ('.sum("actualAmt")', ["180元", "190元"]),
                                 ('.sum("actualAmt").rank("desc").limit(1,true)', ["190元"])):
            args = dict(body, candidateDigest=plan["candidateDigest"], edit=dict(metric=0, chain=prefix + suffix))
            changed = client.admin("POST", path + "/rule-adjust", args)
            expression = changed["operators"]["metrics"][0]["expression"]
            require(expression.endswith(suffix or ".count()"), "canonical grouping expression")
            result = client.admin("POST", path + "/rule-verify", dict(body, candidateDigest=changed["candidateDigest"]), timeout=45)
            require(sorted(row["rate"] for row in result["rows"]) == expected, "grouping result")
            print("PASS", expression, expected, flush=True)


def verify_operators(client, path, rev, review, publish):
    """只对本次验收副本试算和编辑。原值为 100/12，展示 8.33，严格大于 8.33 时须命中提示。"""
    args = dict(draftRevision=rev, ruleReviewDigest=review["digest"])
    plan = client.admin("POST", path + "/rule-compile", args, timeout=135)
    require(plan["roles"] == 2 and plan["operators"]["format"] == "rule-plan/v2", "operator proposal")
    expression = plan["operators"]["metrics"][0]["expression"]
    require(expression.startswith("datasource(") and ".ratio(datasource(" in expression, "cross source chain")
    require(any(op["application"] == '.filter("地区","eq","华东")' for op in plan["operators"]["library"]), "filter example")
    base = dict(args, candidateDigest=plan["candidateDigest"])
    first = client.admin("POST", path + "/rule-verify", base, timeout=45)
    require(first["matches"] == 1 and first["rows"][0]["rate"] == "8.33天", "initial result")
    edit = dict(metric=0, fork="住院日预警", step=dict(op="threshold", compare="gt", value="8.33",
                                                     notice="高于核对值", tone="warning"))
    fork = client.admin("POST", path + "/rule-adjust", dict(base, edit=edit))
    require(fork["blocks"] == 2 and fork["operators"]["shared"] > 0, "shared branch")
    client.admin("POST", path + "/publish", dict(publish, verifiedDigest=first["verifiedDigest"]),
                 key=uuid4().hex, status=409, error="COMPILATION_STALE")
    changed = dict(args, candidateDigest=fork["candidateDigest"])
    result = client.admin("POST", path + "/rule-verify", changed, timeout=45)
    stats = result["operators"]
    require(result["matches"] == 2 and stats["sqlBlocks"] == 2 and stats["reads"] == 2 and stats["groups"] == 2,
            "exactly one authorized detail scan per source")
    require(result["rows"][0] == first["rows"][0] and result["rows"][1]["notice"] == "高于核对值"
            and result["rows"][1]["rate"] == "8.33天", "exact value before rounding")
    prior = client.admin("POST", path + "/rule-adjust", dict(changed, undo=True))
    require(prior["candidateDigest"] == plan["candidateDigest"], "undo did not recover original digest")
    client.admin("POST", path + "/publish", dict(publish, verifiedDigest=result["verifiedDigest"]),
                 key=uuid4().hex, status=409, error="COMPILATION_STALE")
    final = client.admin("POST", path + "/rule-verify", base, timeout=45)
    require(first["rows"] == final["rows"], "undo changed report")
    print("PASS v2 fork, stale confirmation, undo, exact threshold and retrial", stats, flush=True)
    return final["verifiedDigest"]


def compare_releases(client, old, new, count):
    """交错串行读取同一单元的两个版本。只统计本机请求耗时和报告 JSON 字节数，不打印明细。"""
    samples = {"original": [], "operators": []}
    sizes = {}
    for _ in range(count):
        for label, path in (("original", old), ("operators", new)):
            start = perf_counter()
            result = client.admin("POST", path + "/effect-preview", dict(params={}, version=1), timeout=45)
            samples[label].append(round((perf_counter() - start) * 1000))
            report = result["topicConclusion"]
            rows = report["sections"][-1]["rows"]
            require(len(rows) == 1 and rows[0][3] == "8.33天" and report["method"] == "direct", "fixed result")
            sizes[label] = len(json.dumps(rows, ensure_ascii=False, separators=(",", ":")).encode())
            if label == "original":
                baseline = rows
            else:
                require(rows == baseline, "original and operator rows differ")
    for label, values in samples.items():
        values.sort()
        print("PASS", label, count, "runs, ms P50", values[(count - 1) // 2], "P95",
              values[(95 * count - 1) // 100], "row JSON bytes", sizes[label], flush=True)


def publish_rule(client, path, rev, operators=False):
    """先拒绝缺失或过期的确认，再通过双路编制、试算比对和幂等发布。"""
    review = client.admin("POST", path + "/validate", dict(draftRevision=rev))["ruleReview"]
    require(len(review["rules"]) == 1 and set(review["rules"][0]["applied"]) == {"mysql", "starrocks"},
            "cross-source rule scope")
    args = dict(draftRevision=rev, expectedCurrentVersion=None, expectedAnalysisUnitVersion=1, changeNote=NOTE)
    client.admin("POST", path + "/publish", args, key=uuid4().hex, status=422, error="RULE_REVIEW_REQUIRED")
    args["ruleReviewDigest"] = review["digest"]
    client.admin("POST", path + "/publish", args, key=uuid4().hex, status=409, error="COMPILATION_STALE")
    args["verifiedDigest"] = (verify_operators(client, path, rev, review, args) if operators
                              else verify_rules(client, path, rev, review))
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
    parser = argparse.ArgumentParser()
    parser.add_argument("--group-chain", action="store_true", help="仅试算本机分组链，不发布规则或主题")
    parser.add_argument("--operators", action="store_true", help="额外测试编辑、发布后服务和版本对照")
    parser.add_argument("--count", type=int, choices=range(1, 101), default=10)
    args = parser.parse_args()
    client, base, _ = local_pilot()
    if args.group_chain:
        verify_group_chain(client, base)
        return
    with temporary_cross_rule(client, base, cross_rule(client, base)) as (rule, obj, binding):
        publish_rule(client, rule, obj["draftRevision"], args.operators)
        section = dict(sectionCode="cross", title="平均住院日", sceneCode=binding["analysisUnitCode"],
                       sceneVersion=binding["analysisUnitVersion"])
        cfg = dict(name="本机验收 · 版本切换回归", sections=[section], executionMode="direct", outputs={"conclusions": True})
        with temporary_resource(client, base + "/topics", cfg) as (path, _):
            exercise_topic(client, path, cfg)
            if args.operators:
                compare_releases(client, base + "/topics/" + CROSS, path, args.count)
                check_delivery(client, base.rsplit("/", 1)[1], path.rsplit("/", 1)[1],
                               section_code="cross", expected="8.33天")
    print("PASS rule confirmations, idempotent release, topic versions, disable/enable and rollback")


if __name__ == "__main__":
    main()
