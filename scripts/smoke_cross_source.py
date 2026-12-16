#!/usr/bin/env python3
"""使用已核对的两张验收表，通过正式 API 验证通用跨源计划和两次确认。"""
import os
from uuid import uuid4

from smoke import Client, create, require, save
from smoke_compiled import NOTE, verify_rules


def register(c, base, kind, label):
    """复用共用实例和已有项目表，仅首次登记时加载对应凭证。"""
    name = "rulehub_v3_" + kind
    cfg = dict(host="mock-" + kind, connectorType=kind, database="mock_data", username="mock_app",
               port=3306 if kind == "mysql" else 9030)
    collection = base + "/sources"
    current = next((x for x in c.admin("GET", collection)["items"] if x["sourceId"] == name), None)
    if not current:
        current = c.admin("POST", collection, {**cfg, "name": "本机验收 · " + kind, "code": name,
                                               "password": os.environ["RULEHUB_" + kind.upper() + "_PASSWORD"]}, status=201)
    require(all(str(current[k]) == str(value) for k, value in cfg.items()), "shared connection identity")
    path = collection + "/" + name
    item = dict(schema="mock_data", table="rulehub_v3_metrics", name=label)
    entry = c.admin("POST", path + "/datasets/ensure", dict(items=[item]))["items"][0]
    return dict(name=label, sourceId=name, tableId=entry["tableId"], datasetId=kind)


def main():
    """按实际表的 ward 明细汇总，验证 100 床日与 12 人次的加权比值及服务端冻结。"""
    c = Client("http://127.0.0.1:18080")
    base = "/records/" + c.login()["contentScope"]
    code = "rulehub_v3_cross"
    scenes = base + "/scenes"
    title = "本机验收 · 跨源住院日"
    if not any(item["code"] == code for item in c.admin("GET", scenes)["items"]):
        sources = [register(c, base, "mysql", "床日总数"), register(c, base, "starrocks", "出院人次")]
        create(c, scenes, code, dict(name=title, datasets=sources))
    unit = c.admin("GET", scenes + "/" + code)
    require(unit["config"]["name"] == title and unit["draftRevision"] == 1, "reserved scope")
    if unit["currentVersion"] is None:
        c.admin("POST", scenes + "/" + code + "/publish", dict(draftRevision=1, expectedCurrentVersion=None,
                                                              changeNote=NOTE), key=uuid4().hex)
    rule = base + "/rule-configurations/" + code
    obj = c.admin("GET", rule)
    rev = obj["draftRevision"]
    text = ("只计算一个指标，名称为平均住院日。左侧仅用 mysql 数据集，筛选 scenario 等于 hospital，"
            "合计 actual_amt 床日数。右侧仅用 starrocks 数据集，筛选 scenario 等于 hospital，"
            "合计 base_amt 出院人次。两边都不分组，用左侧合计除以右侧合计，保留两位小数，单位为天。")
    if not obj["config"].get("agentLogicRules"):
        require(obj["currentVersion"] is None and rev <= 1, "new acceptance rule only")
        logic = dict(ruleId="H1", type="other", weight=50, enabled=True, name="平均住院日", instruction=text,
                     datasetIds=[], excludedDatasetIds=[])
        rev = save(c, rule, rev, dict(analysisUnitCode=code, analysisUnitVersion=1, agentLogicRules=[logic], agentStyleRules=[]))
    if not obj["currentVersion"]:
        review = c.admin("POST", rule + "/validate", dict(draftRevision=rev))["ruleReview"]
        require(len(review["rules"]) == 1 and review["rules"][0]["instruction"] == text, "scope")
        verified = verify_rules(c, rule, rev, review)
        c.admin("POST", rule + "/publish", dict(draftRevision=rev, expectedCurrentVersion=None, changeNote=NOTE,
                ruleReviewDigest=review["digest"], verifiedDigest=verified, expectedAnalysisUnitVersion=1), key=uuid4().hex)
    topics = base + "/topics"
    if not any(item["code"] == code for item in c.admin("GET", topics)["items"]):
        section = dict(sectionCode="cross", title=title, sceneCode=code, sceneVersion=1, ruleConfiguration=True)
        create(c, topics, code, dict(name=title, executionMode="direct", sections=[section], outputs={"conclusions": True}))
    path = topics + "/" + code
    topic = c.admin("GET", path)
    require(topic["draftRevision"] == 1 and topic["config"]["name"] == title, "reserved topic")
    preview = c.admin("POST", path + "/effect-preview", dict(params={}, draftRevision=1))
    rows = preview["topicConclusion"]["sections"][0]["rows"]
    require(len(rows) == 1 and rows[0][3] == "8.33天", "independent weighted average")
    if not topic["currentVersion"]:
        review = c.admin("POST", path + "/validate", dict(draftRevision=1))["topicReview"]
        c.admin("POST", path + "/publish", dict(draftRevision=1, expectedCurrentVersion=None, changeNote=NOTE,
                topicReviewDigest=review["digest"]), key=uuid4().hex)
    report = c.admin("POST", path + "/effect-preview", dict(params={}, version=1))
    require(report["topicConclusion"]["sections"][0]["rows"] == rows, "approved cross-source report")
    print("PASS MySQL + StarRocks weighted average 8.33 days")


if __name__ == "__main__":
    main()
