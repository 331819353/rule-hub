#!/usr/bin/env python3
"""判定与文案验收：以真实模型走完「润色 → 编排 → 重新润色 → 重新编排」，核对四类问题不再出现。

数据仿照利润质量单元：国内与海外各一份单行表，名称列存的是指标名，范围只由数据集区分。每张表的数值都是模拟值，
存放在项目 MySQL 库的 rulehub_verdict_* 表中，可重复执行。核对内容：
    1. 门槛按未取整的数值判断：海外剔除后同比为 -0.39%，取整为 0，仍须命中；
    2. 文案中的百分数带「%」，金额带「万元」；
    3. 预览证实失效的核对条件在重新润色后不再出现；
    4. 规则要求零文字时，结论不写「数据缺口」。

临时单元在结束时删除。结果写入 --out 目录。用法：smoke_verdict_checks.py --out <目录>
"""

import argparse
import json
import re
import subprocess
from pathlib import Path

from shared_pilots import temporary_resource
from smoke import Client, require, save

SQL = Path.home() / ".config/local-mock-db/sql"
DATABASE, SOURCE, PREFIX = "p_rulehub__local", "rulehub_cap_mysql", "rulehub_verdict_"
# 表名后缀：数据集名称、指标名、当期、同期、同比。金额以万元计，比率为小数。
TABLES = {
    "gross_cn": ("验收·销售毛利率-国内", "销售毛利率", "0.3113", "0.3657", "-0.0544"),
    "gross_os": ("验收·销售毛利率-海外", "销售毛利率", "0.2496", "0.2364", "0.0132"),
    "cost_cn": ("验收·费用率-国内", "费用率", "0.2623", "0.2199", "0.0424"),
    "cost_os": ("验收·费用率-海外", "费用率", "0.3065", "0.2897", "0.0168"),
    "material_cn": ("验收·材料毛利率-国内", "材料毛利率", "0.3932", "0.4367", "-0.0435"),
    "material_os": ("验收·材料毛利率-海外", "材料毛利率", "0.3622", "0.3572", "0.0050"),
    "accrual_cn": ("验收·统筹预提-国内", "统筹预提", "1530", "-867.8", "2.7630"),
    "accrual_os": ("验收·统筹预提-海外", "统筹预提", "-50", "-190", "0.7368"),
    "profit_cn": ("验收·管理利润-国内", "管理利润", "71078.5", "71067.3", "0.0002"),
    "profit_os": ("验收·管理利润-海外", "管理利润", "10100", "10000", "0.0100"),
}
SILENT = "条件不满足、取不到数据或字段为空时本条零文字，禁止输出任何否定性或解释性文字。"
RULES = [
    ("毛利率降幅", "仅【国内】行与【海外】行适用：国内取「销售毛利率-国内」，海外取「销售毛利率-海外」。降幅=(yl_tq−yl_sj)×100，单位为百分点。"
     "降幅≥1 时输出「销售毛利率↓{X}%」，{X} 为降幅四舍五入取整；" + SILENT, ["gross_cn", "gross_os"]),
    ("费用率优化", "仅【国内】行与【海外】行适用，各取对应的费用率与材料毛利率数据集。费用率降幅=(费用率yl_tq−费用率yl_sj)×100。"
     "分支①：降幅>2 且材料毛利率 yl_sj≤yl_tq 时输出「费用率优化{X}%但需关注持续性」。分支②：利润增量主要来自市场费用降低时，"
     "输出「利润增量主要来自市场费用降低，需关注其持续性」；数据集中没有市场费用字段。" + SILENT, ["cost_cn", "cost_os", "material_cn", "material_os"]),
    ("剔除统筹后利润同比", "国内取「管理利润-国内」「统筹预提-国内」，海外取「管理利润-海外」「统筹预提-海外」，先合并再相减。"
     "剔除后当期=管理利润yl_sj−统筹预提yl_sj；剔除后同期=管理利润yl_tq−统筹预提yl_tq；剔除后同比=(剔除后当期−剔除后同期)/|剔除后同期|×100，展示时取整并保留正负号。"
     "前提：管理利润同比 yl_tb>0 且剔除后同比<0（任何负值均命中，包括 -0.01）。①当期统筹预提 yl_sj<0 时输出「利润增长依靠前期统筹空间释放，剔除统筹预提影响后，利润同比{X}」；"
     "②当期统筹预提 yl_sj≥0 且同期 yl_tq<0 时输出「主要受同期负统筹{X1}，剔除统筹预提影响后，利润同比{X2}」，{X1} 为同期负统筹金额绝对值。"
     "数值为万元，不换算，金额单位随值带出。" + SILENT, ["accrual_cn", "accrual_os", "profit_cn", "profit_os"]),
]


DESIGN = """# 设计思路

本单元只输出命中规则的判定文案，不写经营概况，不展示未命中的对象与数值。

- 国内、海外各自判定，命中时写「【国内】」或「【海外】」加规则文案。
- 费用率分支：费用率优化{X}%但需关注持续性；利润增量主要来自市场费用降低，需关注其持续性。
"""


def seed():
    """建立并写入本脚本专用的单行表。已有表沿用，数值按当前配置覆盖。"""
    lines = []
    for code, (_, metric, now, before, change) in TABLES.items():
        table = PREFIX + code
        lines.append(f"CREATE TABLE IF NOT EXISTS {table} (metric_key VARCHAR(20) PRIMARY KEY, entity_name VARCHAR(40), "
                     "yl_sj DECIMAL(20,6), yl_tq DECIMAL(20,6), yl_tb DECIMAL(20,6)) DEFAULT CHARSET=utf8mb4;")
        lines.append(f"REPLACE INTO {table} VALUES ('{code.split('_')[0]}','{metric}',{now},{before},{change});")
    subprocess.run([SQL, "mysql", DATABASE], input="\n".join(lines), text=True, check=True, capture_output=True, timeout=60)


def outcome(report):
    """返回结论全文、全部步骤与核验提示。"""
    unit = report["unitConclusion"]
    text = json.dumps(unit["sections"], ensure_ascii=False)
    checks = unit["verification"]
    return unit, text, [w["code"] for w in checks.get("warnings") or []], checks


def plain(text):
    """去掉行内样式标签，只留文字。"""
    return re.sub(r"<[^>]+>", "", text.replace('\\"', '"'))


def check(stage, report):
    """核对一次编排的结论是否符合规则。"""
    unit, raw, codes, _ = outcome(report)
    text = plain(raw)
    print(f"[{stage}] 核验 {unit['verification']['status']} 提示 {sorted(set(codes))}\n[{stage}] 结论 {text}")
    problems = []
    for want in ("销售毛利率↓5%", "利润增长依靠前期统筹空间释放", "主要受同期负统筹", "867.8万元", "利润同比-3%"):
        if want not in text.replace(" ", ""):
            problems.append("缺少 " + want)
    for bad in ("数据缺口", "市场费用", "无法核对", "费用率优化", "不输出", "无提示"):
        if bad in text:
            problems.append("不应出现 " + bad)
    # 关联须真正匹配：费用率与材料毛利率合并后，带入的判定字段不能为空。
    for p in unit["processedDatasets"]:
        for step in [] if p.get("supersededBy") else p["steps"]:
            if step["op"] == "join" and not step["detail"].get("matchedRows"):
                problems.append(f"{p['name']} 的关联没有匹配")
    return problems


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out", type=Path, required=True)
    out = parser.parse_args().out
    out.mkdir(parents=True, exist_ok=True)
    seed()
    c = Client("http://127.0.0.1:18080")
    base = "/records/" + c.login()["contentScope"]
    items = [dict(schema=DATABASE, table=PREFIX + code, name=spec[0]) for code, spec in TABLES.items()]
    tables = c.admin("POST", f"{base}/sources/{SOURCE}/datasets/ensure", dict(items=items), timeout=60)["items"]
    require(len(tables) == len(TABLES), "10 个数据集均已登记")
    datasets = [dict(datasetId=code, name=spec[0].removeprefix("验收·"), sourceId=SOURCE, tableId=t["tableId"]) for (code, spec), t in zip(TABLES.items(), tables)]
    logic = [dict(ruleId=f"R{i + 1}", name=name, type="other", weight=50, enabled=True, instruction=text, datasetIds=ids, excludedDatasetIds=[])
             for i, (name, text, ids) in enumerate(RULES)]
    # 字段名由平台登记时决定，注入断言须用实际名称。
    name_field = next(f["alias"] for f in tables[0]["fields"] if f.get("columnName") == "entity_name")
    drafts = dict(logic=logic, style=[])
    config = dict(name="验收 · 判定与文案", analysisMarkdown=DESIGN, datasets=datasets, agentLogicRules=logic, agentStyleRules=[])
    problems = []
    with temporary_resource(c, base + "/scenes", config) as (path, unit):
        revision = unit["draftRevision"]

        def polish(refresh):
            return c.admin("POST", path + "/rule-optimization", dict(draftRevision=revision, drafts=drafts, refresh=refresh), timeout=400)

        def preview(optimization, name):
            report = c.admin("POST", path + "/rule-conclusion-preview", dict(draftRevision=revision, drafts=drafts, optimization=optimization, params={}, refresh=True), timeout=560)
            (out / (name + ".json")).write_text(json.dumps(report, ensure_ascii=False))
            return report

        first = polish(False)
        require("logicCards" in first, "润色成功")
        # 接口数据集没有登记取值时，润色会把数据集范围写成名称列的取值。这里直接写入这种断言，重现失效的核对条件。
        card = next(x for x in first["logicCards"] if "gross_cn" in (x.get("datasetIds") or ["gross_cn"]) and "毛利率↓" in x["instruction"])
        wrong = [dict(field=name_field, op="eq", value="国内")]
        card["assertions"] = [dict(id="a1", kind="rows_match", match="all", datasetId="gross_cn", description="仅国内对象行参与判定", conditions=wrong)]
        revision = save(c, path, revision, config | dict(ruleOptimization=first))
        require(c.admin("GET", path)["config"].get("ruleOptimization"), "带失效断言的润色已保存")
        report = preview(first, "first")
        problems += ["首次编排：" + p for p in check("首次编排", report)]
        require("ASSERTION_UNSATISFIABLE" in outcome(report)[2], "预览指出断言条件不成立")

        second = polish(True)
        (out / "polish.json").write_text(json.dumps(second, ensure_ascii=False))
        stale = [a for x in second["logicCards"] for a in (x.get("assertions") or []) + [o for s in x.get("statements") or [] for o in s.get("objects") or []]
                 if any(k["field"] == name_field and k.get("value") == "国内" for k in a.get("conditions") or [])]
        if stale:
            problems.append("重新润色仍沿用失效条件")
        same = [x["instruction"] for x in second["logicCards"]] == [x["instruction"] for x in first["logicCards"]]
        print("[重新润色] 失效条件", len(stale), "卡片文字沿用", same)
        revision = save(c, path, revision, config | dict(ruleOptimization=second))
        report = preview(second, "second")
        problems += ["重新编排：" + p for p in check("重新编排", report)]
        if "ASSERTION_UNSATISFIABLE" in outcome(report)[2]:
            problems.append("重新编排后仍有失效断言")
    require(not problems, "；".join(problems))
    print("验收通过")


if __name__ == "__main__":
    main()
