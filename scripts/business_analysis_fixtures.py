"""经营分析模拟数据：家电公司 2025-01 至 2026-11 的销售、预算与费用。

销售明细与期间费用写入共享 MySQL，预算目标写入共享 StarRocks，用于跨源关联、单位换算（预算为万元、
明细为元）、同比、趋势与大结果分页。数据由固定公式生成，重复运行结果一致；只处理 rulehub_biz_ 前缀的表。

    python3 scripts/business_analysis_fixtures.py --apply      写入两个共享实例并核对行数
    python3 scripts/business_analysis_fixtures.py --expected   输出独立计算的期望值（不经过平台）
"""

import json
import subprocess
import sys
import zlib
from decimal import ROUND_HALF_UP, Decimal
from pathlib import Path

SQL = Path.home() / ".config/local-mock-db/sql"
PERIODS = [f"{y}-{m:02d}" for y in (2025, 2026) for m in range(1, 13) if (y, m) <= (2026, 11)]
REGIONS = {"华东": 1.35, "华南": 1.05, "华北": 0.9, "西南": 0.6}
# 产品线：基准单价（元）、成本率、月基准销量
LINES = {"冰箱": (3200, 0.70, 420), "空调": (2800, 0.74, 520), "洗衣机": (2300, 0.72, 380), "厨电": (1900, 0.62, 260)}
CHANNELS = {"线下门店": 0.5, "电商平台": 0.35, "工程渠道": 0.15}
EXPENSES = {"销售费用": 0.085, "管理费用": 0.045, "物流费用": 0.032}
# 各月季节系数；空调在夏季另有加成。
SEASON = [0.92, 0.78, 0.95, 1.0, 1.08, 1.2, 1.12, 1.0, 0.98, 1.06, 1.25, 1.1]


def cents(value):
    """按分四舍五入。"""
    return Decimal(str(value)).quantize(Decimal("0.01"), rounding=ROUND_HALF_UP)


def jitter(*key):
    """由键确定的 0.94–1.06 波动，不使用随机数，保证可重复。"""
    return 0.94 + zlib.crc32("|".join(key).encode()) % 1201 / 10000


def sales():
    """逐月、区域、产品线、渠道的销售明细。"""
    rows = []
    for period in PERIODS:
        year, month = int(period[:4]), int(period[5:])
        for region, rf in REGIONS.items():
            for line, (price, cost_rate, base) in LINES.items():
                for channel, cf in CHANNELS.items():
                    growth = 1.0 if year == 2025 else 1.09
                    if line == "空调" and month in (5, 6, 7, 8):
                        growth *= 1.35
                    if period >= "2026-09" and region == "华南" and line == "冰箱":
                        growth *= 0.62  # 预设问题：华南冰箱自 9 月起下滑
                    if year == 2026 and region == "西南" and channel == "电商平台":
                        growth *= 1.3  # 预设机会：西南电商增长
                    qty = round(base * rf * cf * SEASON[month - 1] * growth * jitter(period, region, line, channel))
                    unit = price * (0.94 if channel == "电商平台" else 0.88 if channel == "工程渠道" else 1.0)
                    revenue = cents(qty * unit)
                    rate = cost_rate + (0.30 if period >= "2026-10" and region == "西南" and line == "厨电" else 0)  # 预设问题：西南厨电毛利转低
                    rows.append((period, region, line, channel, max(1, qty // 2), qty, revenue, cents(float(revenue) * rate)))
    return rows


def budget():
    """预算目标，单位为万元，保留两位小数。"""
    base = {}
    for period, region, line, _, _, _, revenue, _ in sales():
        base[(period, region, line)] = base.get((period, region, line), Decimal(0)) + revenue
    rows = []
    for (period, region, line), revenue in base.items():
        factor = 1.02 if jitter("b", period, region, line) > 1 else 0.96
        if period >= "2026-09" and region == "华南" and line == "冰箱":
            factor = 1.6
        if period == "2026-08" and region == "西南" and line == "空调":
            factor = 1.7  # 换一个未达标的区域与产品线，用来发现把「华南」写死的加工步骤
        target = (revenue * Decimal(str(factor)) / 10000).quantize(Decimal("0.01"), rounding=ROUND_HALF_UP)
        rows.append((period, region, line, target, (target * Decimal("0.27")).quantize(Decimal("0.01"), rounding=ROUND_HALF_UP)))
    return rows


def yoy():
    """2026 年各月、区域、产品线的本期与去年同期，供按统计月份取数的同比分析。"""
    total = {}
    for period, region, line, _, _, _, revenue, cost in sales():
        r, c = total.get((period, region, line), (Decimal(0), Decimal(0)))
        total[(period, region, line)] = (r + revenue, c + cost)
    return [(p, r, l, rev, cost, total[(f"2025{p[4:]}", r, l)][0]) for (p, r, l), (rev, cost) in total.items() if p >= "2026"]


def trend_ytd():
    """报表月份快照：2026 年每个报表月份对应年初至该月的各月收入与成本，供按报表月份取累计走势。"""
    total = {}
    for period, _, _, _, _, _, revenue, cost in sales():
        if period >= "2026":
            r, c = total.get(period, (Decimal(0), Decimal(0)))
            total[period] = (r + revenue, c + cost)
    return [(report, p, *total[p]) for report in total for p in total if p <= report]


def expense():
    """各区域期间费用（元）。"""
    total = {}
    for period, region, _, _, _, _, revenue, _ in sales():
        total[(period, region)] = total.get((period, region), Decimal(0)) + revenue
    return [(p, r, kind, cents(float(rev) * rate * jitter("e", p, r, kind))) for (p, r), rev in total.items() for kind, rate in EXPENSES.items()]


MYSQL_DDL = """
DROP TABLE IF EXISTS rulehub_biz_sales_detail;
CREATE TABLE rulehub_biz_sales_detail (
  period CHAR(7) NOT NULL COMMENT '统计月份(YYYY-MM)', region VARCHAR(16) NOT NULL COMMENT '区域',
  product_line VARCHAR(16) NOT NULL COMMENT '产品线', channel VARCHAR(16) NOT NULL COMMENT '渠道',
  order_count INT NOT NULL COMMENT '订单数', sales_qty INT NOT NULL COMMENT '销量(台)',
  revenue DECIMAL(16,2) NOT NULL COMMENT '营业收入(元)', cost DECIMAL(16,2) NOT NULL COMMENT '营业成本(元)',
  PRIMARY KEY (period, region, product_line, channel)) COMMENT='经营分析模拟：销售经营明细' DEFAULT CHARSET=utf8mb4;
DROP TABLE IF EXISTS rulehub_biz_expense;
CREATE TABLE rulehub_biz_expense (
  period CHAR(7) NOT NULL COMMENT '统计月份(YYYY-MM)', region VARCHAR(16) NOT NULL COMMENT '区域',
  expense_type VARCHAR(16) NOT NULL COMMENT '费用类型', amount DECIMAL(16,2) NOT NULL COMMENT '费用金额(元)',
  PRIMARY KEY (period, region, expense_type)) COMMENT='经营分析模拟：期间费用' DEFAULT CHARSET=utf8mb4;
DROP TABLE IF EXISTS rulehub_biz_sales_yoy;
CREATE TABLE rulehub_biz_sales_yoy (
  period CHAR(7) NOT NULL COMMENT '统计月份(YYYY-MM)', region VARCHAR(16) NOT NULL COMMENT '区域',
  product_line VARCHAR(16) NOT NULL COMMENT '产品线', revenue DECIMAL(16,2) NOT NULL COMMENT '本期营业收入(元)',
  cost DECIMAL(16,2) NOT NULL COMMENT '本期营业成本(元)', last_year_revenue DECIMAL(16,2) NOT NULL COMMENT '去年同期营业收入(元)',
  PRIMARY KEY (period, region, product_line)) COMMENT='经营分析模拟：同比汇总' DEFAULT CHARSET=utf8mb4;
DROP TABLE IF EXISTS rulehub_biz_trend_ytd;
CREATE TABLE rulehub_biz_trend_ytd (
  report_period CHAR(7) NOT NULL COMMENT '报表月份(YYYY-MM)', period CHAR(7) NOT NULL COMMENT '统计月份(YYYY-MM)',
  revenue DECIMAL(16,2) NOT NULL COMMENT '营业收入(元)', cost DECIMAL(16,2) NOT NULL COMMENT '营业成本(元)',
  PRIMARY KEY (report_period, period)) COMMENT='经营分析模拟：年初至报表月份的各月走势' DEFAULT CHARSET=utf8mb4;
"""
STARROCKS_DDL = """
DROP TABLE IF EXISTS rulehub_biz_budget;
CREATE TABLE rulehub_biz_budget (
  period VARCHAR(7) NOT NULL COMMENT '统计月份(YYYY-MM)', region VARCHAR(48) NOT NULL COMMENT '区域',
  product_line VARCHAR(48) NOT NULL COMMENT '产品线', revenue_target DECIMAL(16,2) NOT NULL COMMENT '收入预算(万元)',
  gross_profit_target DECIMAL(16,2) NOT NULL COMMENT '毛利预算(万元)')
PRIMARY KEY (period, region, product_line) COMMENT '经营分析模拟：预算目标'
DISTRIBUTED BY HASH(period) BUCKETS 1 PROPERTIES ("replication_num" = "1");
"""


def insert(table, rows):
    """分批写入语句，文本只来自本文件的常量。"""
    def literal(v):
        return str(v) if isinstance(v, (int, Decimal)) else "'" + v + "'"
    return "".join(f"INSERT INTO {table} VALUES " + ",".join("(" + ",".join(map(literal, r)) + ")" for r in rows[i:i + 400]) + ";\n"
                   for i in range(0, len(rows), 400))


def run(engine, sql):
    """经既有脚本连接共享实例，凭据不出现在命令行与输出中。"""
    done = subprocess.run([str(SQL), engine], input=sql, text=True, capture_output=True)
    if done.returncode:
        sys.exit(f"{engine} 写入失败：{done.stderr[-800:]}")
    return done.stdout


def expected(period="2026-11"):
    """独立计算的期望值，用于与平台结论、数据和图表对账。"""
    data, plan, fees = sales(), budget(), expense()
    last = f"{int(period[:4]) - 1}{period[4:]}"
    def two(v):
        return str(Decimal(v).quantize(Decimal("0.01"), rounding=ROUND_HALF_UP))
    out = {"period": period, "detailRows": sum(r[0].startswith(period[:4]) for r in data), "region": {}, "line": {}, "trend": {}}
    for region in REGIONS:
        rev = sum(r[6] for r in data if r[0] == period and r[1] == region)
        gross = rev - sum(r[7] for r in data if r[0] == period and r[1] == region)
        fee = sum(r[3] for r in fees if r[0] == period and r[1] == region)
        target = sum(r[3] for r in plan if r[0] == period and r[1] == region) * 10000
        out["region"][region] = {"revenue": two(rev), "target": two(target), "rate": two(rev * 100 / target), "expense": two(fee), "profit": two(gross - fee)}
    for line in LINES:
        rev = sum(r[6] for r in data if r[0] == period and r[2] == line)
        prev = sum(r[6] for r in data if r[0] == last and r[2] == line)
        gross = rev - sum(r[7] for r in data if r[0] == period and r[2] == line)
        out["line"][line] = {"revenue": two(rev), "lastYear": two(prev), "yoy": two((rev - prev) * 100 / prev), "margin": two(gross * 100 / rev)}
    for p in PERIODS:
        if p[:4] == period[:4] and p <= period:
            out["trend"][p] = two(sum(r[6] for r in data if r[0] == p))
    return out


def main():
    if "--expected" in sys.argv:
        print(json.dumps(expected(), ensure_ascii=False, indent=1))
    elif "--apply" in sys.argv:
        detail, fees, plan = sales(), expense(), budget()
        run("mysql", MYSQL_DDL + insert("rulehub_biz_sales_detail", detail) + insert("rulehub_biz_expense", fees) + insert("rulehub_biz_sales_yoy", yoy())
            + insert("rulehub_biz_trend_ytd", trend_ytd()))
        run("starrocks", STARROCKS_DDL + insert("rulehub_biz_budget", plan))
        print(run("mysql", "SELECT COUNT(*),SUM(revenue) FROM rulehub_biz_sales_detail; SELECT COUNT(*),SUM(amount) FROM rulehub_biz_expense; SELECT COUNT(*),SUM(revenue),SUM(last_year_revenue) FROM rulehub_biz_sales_yoy; SELECT COUNT(*),SUM(revenue) FROM rulehub_biz_trend_ytd;"))
        print(run("starrocks", "SELECT COUNT(*),SUM(revenue_target) FROM rulehub_biz_budget;"))
        print("期望行数", len(detail), len(fees), len(plan), "收入", sum(r[6] for r in detail), "费用", sum(r[3] for r in fees), "预算", sum(r[3] for r in plan))
    else:
        sys.exit(__doc__)


if __name__ == "__main__":
    main()
