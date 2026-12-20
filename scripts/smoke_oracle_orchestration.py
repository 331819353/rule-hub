#!/usr/bin/env python3
"""普通成员以共享 Oracle 试点表建立临时单元，经润色与智能体编排后，与直接查询 Oracle 的结果逐格比对。

只读业务数据；临时单元在结束时删除。会调用配置的模型。用法：python3 -B scripts/smoke_oracle_orchestration.py
"""
import json
import subprocess
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from shared_pilots import temporary_resource
from smoke import Client, require

URL = "http://127.0.0.1:18080"
BASE = "/tenants/tenant_support_a"
TABLE = "RULEHUB_V3_RT_STORE_SALES"
CASES = {
    "区域毛利率": ("只取 PERIOD 为 2026-11 的数据，按区域汇总销售额和毛利额，毛利率为毛利额合计除以销售额合计，用百分比并保留两位小数，按销售额从高到低排列。",
              f"SELECT region k, SUM(sales_amt) a, SUM(gross_profit) b, ROUND(SUM(gross_profit)/SUM(sales_amt)*100,2) c FROM {TABLE} WHERE period='2026-11' GROUP BY region ORDER BY a DESC"),
    "品类客流": ("只取 PERIOD 为 2026-10 的数据，按品类汇总销售额和客流，并计算每位顾客的销售额（销售额合计除以客流合计，保留两位小数），按销售额从高到低排列。",
             f"SELECT category k, SUM(sales_amt) a, SUM(customer_count) b, ROUND(SUM(sales_amt)/SUM(customer_count),2) c FROM {TABLE} WHERE period='2026-10' GROUP BY category ORDER BY a DESC"),
}


def oracle(sql):
    """直接查询共享 Oracle，返回 [对象, 数值…]，数值以浮点比较。"""
    query = f"SELECT JSON_ARRAY(k, a, b, c) j FROM ({sql});\n"
    out = subprocess.run([Path.home() / ".config/local-mock-db/sql", "oracle"], input="SET HEADING OFF\nSET LINESIZE 1000\n" + query,
                         capture_output=True, text=True, timeout=60, check=True).stdout
    rows = [json.loads(line) for line in out.splitlines() if line.startswith("[")]
    require(len(rows) > 1, "Oracle 期望值")
    return rows


def check(name):
    """建立单元、润色、编排，核对唯一的正式结果、行序与每个数值。"""
    instruction, sql = CASES[name]
    expected = oracle(sql)
    client = Client(URL)
    client.login("secondary")
    table = next(t for t in client.admin("GET", BASE + "/result-tables")["items"] if t["name"] == "门店销售")
    unit = {"name": "Oracle 编排核对 · " + name, "datasets": [{"datasetId": "sales", "tableId": table["tableId"], "sourceId": table["sourceId"], "name": "门店销售"}]}
    logic = {"ruleId": "R1", "name": name, "enabled": True, "weight": 50, "type": "other", "instruction": instruction, "datasetIds": [], "excludedDatasetIds": []}
    with temporary_resource(client, BASE + "/scenes", unit) as (path, draft):
        drafts = {"logic": [logic], "style": []}
        rules = client.admin("POST", path + "/rule-optimization", {"draftRevision": draft["draftRevision"], "drafts": drafts}, timeout=300)
        require(rules.get("logicCards"), name + " 润色")
        result = client.admin("POST", path + "/rule-conclusion-preview",
                              {"draftRevision": draft["draftRevision"], "drafts": drafts, "optimization": rules, "params": {}, "refresh": True}, timeout=500)
    report = result["unitConclusion"]
    tables = [p for p in report["processedDatasets"] if not p.get("supersededBy")]
    require(len(tables) == 1, f"{name} 只有一份正式结果，实际 {[t['name'] for t in tables]}")
    rows = tables[0]["rows"]
    require(len(rows) == len(expected), f"{name} 行数")
    for row, (key, *values) in zip(rows, expected):
        require(key in row.values(), f"{name} 顺序或对象：{row} 应为 {key}")
        numbers = []
        for value in row.values():
            try:
                numbers.append(float(value))
            except (TypeError, ValueError):
                continue
        for value in values:
            require(any(abs(n - float(value)) < 0.006 or abs(n * 100 - float(value)) < 0.006 for n in numbers), f"{name} {key} 缺少 {value}：{row}")
    check_status = report.get("numberCheck", {}).get("status")
    require(check_status == "passed", f"{name} 数字核对 {check_status}")
    return f"PASS {name}：{len(rows)} 行一致，独立重算 {report.get('chainRecompute', {}).get('status')}"


if __name__ == "__main__":
    with ThreadPoolExecutor(2) as pool:
        for line in pool.map(check, CASES):
            print(line)
