#!/usr/bin/env python3
"""用独立 SQL 求出经营分析矩阵回归的期望值，供 frontend/e2e/business-matrix.spec.ts 比对。

只读查询共享 MySQL 与 StarRocks 中的 rulehub_biz_ 项目表，不经过 Rule Hub。期望值只用于核对，不提供给智能体。
用法：python3 -B scripts/business_matrix_reference.py > reference.json
"""
import json
import pathlib
import subprocess

SQL = pathlib.Path.home() / ".config/local-mock-db/sql"
QUARTER = "period BETWEEN '2026-01' AND '2026-03'"
# 编号 → (引擎, 键列, 指标列, 查询)。查询的列顺序为键列在前、指标列在后，行顺序即规则要求的顺序。
QUERIES = {
    "margin": ("mysql", ["产品线"], ["销量", "营业收入", "毛利率"],
               f"SELECT product_line, SUM(sales_qty), SUM(revenue), (SUM(revenue)-SUM(cost))/SUM(revenue)*100 r FROM rulehub_biz_sales_detail WHERE {QUARTER} GROUP BY 1 ORDER BY r DESC"),
    "expense": ("mysql", ["费用类型"], ["费用金额", "占比"],
                f"SELECT expense_type, SUM(amount) a, SUM(amount)*100/(SELECT SUM(amount) FROM rulehub_biz_expense WHERE {QUARTER}) FROM rulehub_biz_expense WHERE {QUARTER} GROUP BY 1 ORDER BY a DESC"),
    "budget": ("starrocks", ["区域"], ["收入预算"],
               f"SELECT region, SUM(revenue_target) a FROM rulehub_biz_budget WHERE {QUARTER} GROUP BY 1 ORDER BY a DESC"),
    "combo": ("mysql", ["区域", "产品线"], ["营业收入"],
              "SELECT region, product_line, SUM(revenue) a FROM rulehub_biz_sales_detail WHERE period='2026-03' AND channel<>'工程渠道' GROUP BY 1,2 HAVING a>1000000 ORDER BY a DESC"),
    "ticket": ("mysql", ["渠道"], ["订单数", "营业收入", "单均收入"],
               "SELECT channel, SUM(order_count), SUM(revenue), SUM(revenue)/SUM(order_count) a FROM rulehub_biz_sales_detail WHERE period='2026-02' AND region='华南' GROUP BY 1 ORDER BY a DESC"),
    "growth": ("mysql", ["区域"], ["本期营业收入", "去年同期营业收入", "同比"],
               f"SELECT region, SUM(revenue) a, SUM(last_year_revenue), (SUM(revenue)-SUM(last_year_revenue))/SUM(last_year_revenue)*100 FROM rulehub_biz_sales_yoy WHERE {QUARTER} GROUP BY 1 ORDER BY a DESC"),
}


def query(engine, sql):
    """执行一条只读查询，返回去掉表头的单元格文本。"""
    out = subprocess.run([str(SQL), engine], input=sql + ";\n", capture_output=True, text=True, check=True, timeout=60).stdout
    return [line.split("\t") for line in out.splitlines()[1:] if line.strip()]


def main():
    """逐项查询并输出 JSON，结果为空时直接报错，避免空对空的假通过。"""
    result = {}
    for code, (engine, keys, measures, sql) in QUERIES.items():
        rows = query(engine, sql)
        if not rows or any(len(r) != len(keys) + len(measures) for r in rows):
            raise SystemExit(f"{code} 没有取得完整的期望值：{rows[:2]}")
        result[code] = {"keys": keys, "measures": measures,
                        "rows": [{"keys": r[:len(keys)], "values": [float(v) for v in r[len(keys):]]} for r in rows]}
    print(json.dumps(result, ensure_ascii=False, indent=1))


if __name__ == "__main__":
    main()
