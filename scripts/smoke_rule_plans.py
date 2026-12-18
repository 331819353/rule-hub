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


def verify_agent(client, path, base, publish, created, base_expression):
    """让当前配置的设计 Agent 生成精确数值算子。先试算，再注册引用，使用逆运算还原原业务值。"""
    ref = dict(code="check_" + uuid4().hex[:16], version=1)
    agent = dict(code=ref["code"], name="本机验收翻倍", instruction="仅定义一步 compute，将上一步数值 value 乘以 2。保持单位，不做筛选、排名、舍入或提示。")
    draft = client.admin("POST", path + "/rule-adjust", dict(base, edit=dict(metric=0, agent=agent)), timeout=115)
    require(draft["operators"]["draft"]["code"] == ref["code"], "Agent draft")
    args = dict(base, candidateDigest=draft["candidateDigest"])
    trial = client.admin("POST", path + "/rule-verify", args, timeout=45)
    require(trial["rows"][0]["rate"] == "16.67天", "Agent formula")
    client.admin("POST", path + "/publish", dict(publish, verifiedDigest=trial["verifiedDigest"]),
                 key=uuid4().hex, status=422, error="PLAN_VERIFICATION_FAILED")
    pinned = client.admin("POST", path + "/rule-register", dict(args, verifiedDigest=trial["verifiedDigest"]))
    created.append(ref)
    require(not pinned["operators"]["draft"] and
            any(d["code"] == ref["code"] and d["version"] == 1 for d in pinned["operators"]["catalog"]),
            "published operator reference")
    # 串接 Agent 仅按目录挑选上一步发布的固定版本，不能复制草稿实现来绕过注册。
    invocation = '.use("' + ref["code"] + '",1)'
    require(any(d["application"] == invocation and d["description"] and d["parameters"] and d["name"] == agent["name"]
                for d in pinned["operators"]["library"]), "published operator card")
    link = "只在当前算子链末尾调用已发布的 " + ref["code"] + " 第 1 版一次，保留全部原计算，不增加其他步骤。"
    reused = client.admin("POST", path + "/rule-adjust", dict(base, edit=dict(metric=0, link=link)), timeout=115)
    require(reused["operators"]["metrics"][0]["expression"] == base_expression + invocation, "Agent selected the wrong chain")
    step = dict(metric=0, step=dict(op="compute", expression="value / 2"))
    chain = client.admin("POST", path + "/rule-adjust", dict(base, candidateDigest=reused["candidateDigest"], edit=step))
    before = dict(metric=0, at=0, step=dict(op="compute", expression="value + 1"))
    inserted = client.admin("POST", path + "/rule-adjust", dict(base, candidateDigest=chain["candidateDigest"], edit=before))
    checks = client.admin("POST", path + "/rule-verify", dict(base, candidateDigest=inserted["candidateDigest"]), timeout=45)
    require(checks["rows"][0]["rate"] == "9.33天", "inserted step failed")
    restored = client.admin("POST", path + "/rule-adjust", dict(base, candidateDigest=inserted["candidateDigest"],
                                                               edit=dict(metric=0, remove=0)))
    final = client.admin("POST", path + "/rule-verify", dict(base, candidateDigest=restored["candidateDigest"]), timeout=45)
    require(final["rows"][0]["rate"] == "8.33天", "restored exact value")
    print("PASS Agent draft 16.67, registration, Agent version selection, insertion 9.33, removal 8.33", flush=True)
    return final["verifiedDigest"]


def verify_operators(client, path, rev, review, publish, created):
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
    if created is not None:
        return verify_agent(client, path, base, publish, created, expression)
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


def publish_rule(client, path, rev, operators=False, agent=False):
    """先拒绝缺失或过期的确认，再通过双路编制、试算比对和幂等发布。"""
    review = client.admin("POST", path + "/validate", dict(draftRevision=rev))["ruleReview"]
    require(len(review["rules"]) == 1 and set(review["rules"][0]["applied"]) == {"mysql", "starrocks"},
            "cross-source rule scope")
    args = dict(draftRevision=rev, expectedCurrentVersion=None, expectedAnalysisUnitVersion=1, changeNote=NOTE)
    client.admin("POST", path + "/publish", args, key=uuid4().hex, status=422, error="RULE_REVIEW_REQUIRED")
    args["ruleReviewDigest"] = review["digest"]
    client.admin("POST", path + "/publish", args, key=uuid4().hex, status=409, error="COMPILATION_STALE")
    created = [] if agent else None
    try:
        args["verifiedDigest"] = (verify_operators(client, path, rev, review, args, created) if operators
                                  else verify_rules(client, path, rev, review))
        key = uuid4().hex
        result = client.admin("POST", path + "/publish", args, key=key)
        require(result["version"] == 1 and client.admin("POST", path + "/publish", args, key=key) == result, "idempotent publish")
    finally:
        # 只停用本次成功发布的唯一版本，后面的正式交付必须使用随规则固定的实现。
        for ref in created or []:
            current = client.admin("GET", path)
            fresh = dict(draftRevision=current["draftRevision"])
            digest = client.admin("POST", path + "/validate", fresh)["ruleReview"]["digest"]
            retired = client.admin("POST", path + "/rule-retire", dict(fresh, ruleReviewDigest=digest, retire=ref))
            require(retired["retired"], "retirement failed")
            print("PASS operator retired, testing pinned release next", flush=True)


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
    parser.add_argument("--agent", action="store_true", help="额外设计、发布、复用并停用验收算子")
    parser.add_argument("--count", type=int, choices=range(1, 101), default=10)
    args = parser.parse_args()
    if args.agent:
        args.operators = True
    client, base, _ = local_pilot()
    if args.group_chain:
        verify_group_chain(client, base)
        return
    with temporary_cross_rule(client, base, cross_rule(client, base)) as (rule, obj, binding):
        publish_rule(client, rule, obj["draftRevision"], args.operators, args.agent)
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
