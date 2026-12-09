"""Synthetic sbase comprehensive-budget (全面预算) tables for rule regression.

The script writes scripts/sbase-budget.sql, which creates six tables in the
owning Oracle schema (run with CURRENT_SCHEMA set, e.g. HA_ANALYST):

    SB_REV_DOMESTIC           全球收入-国内       industry level, domestic scope
    SB_PROFIT_DOMESTIC        全球利润-国内
    SB_REV_OVERSEAS           产品收入-海外       product group × industry, overseas
    SB_PROFIT_OVERSEAS        产品利润-海外
    SB_PROFIT_TREND_DOMESTIC  产业利润趋势-国内   monthly single-month profit series
    SB_PROFIT_TREND_OVERSEAS  产业利润趋势-海外

Like sbase, rows are organisation nodes: ENTITY (产业/组织编码) and
PARENT_ENTITY (父产业编码) form the dimension tree, and ENTITY_NAME is the
node title (e.g. "GEA-制冷"). There is deliberately no column naming the
industry a row belongs to: an analyst works the hierarchy out from the two
codes. Only the trend tables carry PART_OF_ROW_CODE, the industry BU code an
sbase trend request is made with (partOfRowCode).

Units: amounts in 万元; YL_TB / NL_TB (同比) and YL_WCL / NL_WCL (完成率) are
percentages (2.13 means 2.13%). YL_* is the month value of the period,
NL_* the year to date. Profit 完成率 against a negative target is reported
as (2 - 实际/目标) × 100, so beating a loss target scores above 100.

Every branch of the A1/A2 (完成率) and C1–C3 (亏损) rules is hit at least
once in period 2026-11, including the boundaries 80.00 and 100.00; the
CASES table below records which object exercises which branch.

Usage: python3 scripts/sbase_budget_fixtures.py   (rewrites the SQL file)
"""

from decimal import ROUND_HALF_UP, Decimal
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
OUTPUT = ROOT / "scripts" / "sbase-budget.sql"
PERIODS = ("2026-10", "2026-11")
CURRENT = "2026-11"
MONTHS = ("JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC")

# Industries (产业): BU code and name.
INDUSTRIES = {"BU0102": "制冷", "BU0103": "洗涤", "BU0105": "热水器", "BU0107": "净水"}

# Domestic tree: group → domestic platform → industry → product lines.
DOMESTIC = [
    ("HAIER", "海尔集团", None),
    ("BU01", "智家国内", "HAIER"),
    ("BU0102", "制冷", "BU01"), ("BU010201", "冰箱", "BU0102"), ("BU010202", "冷柜", "BU0102"),
    ("BU0103", "洗涤", "BU01"), ("BU010301", "洗衣机", "BU0103"), ("BU010302", "干衣机", "BU0103"),
    ("BU0105", "热水器", "BU01"), ("BU010501", "电热水器", "BU0105"), ("BU010502", "燃气热水器", "BU0105"),
    ("BU0107", "净水", "BU01"), ("BU010701", "净水器", "BU0107"),
]

# Overseas tree: overseas total → industry → product group (brand) rows.
# Kwikot/Ferroli exist only under 热水器, Kwikot also under 净水; 热水器 has no
# FPA/Candy and 净水 has no FPA/Candy/Ferroli.
BRANDS = {"HR": "Haier", "GE": "GEA", "FP": "FPA", "CA": "Candy", "KW": "Kwikot", "FE": "Ferroli"}
OVERSEAS_GROUPS = {
    "BU0102": ("HR", "GE", "FP", "CA"),
    "BU0103": ("HR", "GE", "FP", "CA"),
    "BU0105": ("HR", "GE", "KW", "FE"),
    "BU0107": ("HR", "GE", "KW"),
}

# Period 2026-11 figures per object: revenue (收入, 万元) with its 同比 and
# 完成率, and profit (利润, 万元) current / same period / target. "trend"
# describes Jan–Oct single-month profit: "positive" (all ≥ 0, so a current
# loss is the first loss of the year) or "dip" (one earlier loss month).
# The comment on each line names the rule branch it exercises.
CASES = {
    # 制冷
    "BU0102": dict(rev=1250000, rev_tb=2.13, rev_wcl=78.40, nl_tb=3.20, profit=18500, profit_tq=17000, profit_wcl=102.80, trend="positive"),  # A1 收入≤80 仅78.4%；A2 利润≥100 完成目标；C 盈利不输出
    "HR0102": dict(rev=86000, rev_tb=12.00, rev_wcl=95.20, nl_tb=8.10, profit=-5980, profit_tq=-5761, profit_mb=-5000, nl_profit=-1777, trend="dip"),  # C②a 较目标增亏 980
    "GE0102": dict(rev=420000, rev_tb=-1.00, rev_wcl=101.50, nl_tb=-6.00, profit=-6563, profit_tq=-7000, profit_mb=-6000, nl_profit=-74000, trend="dip"),  # A1 完成目标；C②b 较同期减亏 6.24%，但较目标增亏 563
    "FP0102": dict(rev=152000, rev_tb=-19.00, rev_wcl=88.00, nl_tb=-6.00, profit=1200, profit_tq=1090, profit_wcl=70.00, nl_profit=9800, trend="positive"),  # A2 利润≤80 仅70%
    "CA0102": dict(rev=61000, rev_tb=23.00, rev_wcl=112.00, nl_tb=12.00, profit=-981, profit_tq=450, profit_mb=300, nl_profit=-29000, trend="positive"),  # C① 年内首次亏损（优先于③）
    # 洗涤
    "BU0103": dict(rev=980000, rev_tb=4.50, rev_wcl=85.00, nl_tb=5.10, profit=15200, profit_tq=14800, profit_wcl=80.00, trend="positive"),  # A1 中间不输出；A2 边界 80.00 → 仅80%
    "HR0103": dict(rev=45000, rev_tb=6.30, rev_wcl=92.00, nl_tb=4.00, profit=-300, profit_tq=500, profit_mb=200, nl_profit=900, trend="dip"),  # C③ 亏损额未超同期盈利 → 不输出
    "GE0103": dict(rev=210000, rev_tb=-3.40, rev_wcl=97.00, nl_tb=-2.20, profit=-2000, profit_tq=-1500, profit_mb=500, nl_profit=-15000, trend="dip"),  # C②a 目标为正 → 增亏 500
    "FP0103": dict(rev=98000, rev_tb=1.10, rev_wcl=99.00, nl_tb=0.80, profit=-800, profit_tq=-1000, profit_mb=-900, nl_profit=-6400, trend="dip"),  # C②b 未超目标 → 减亏 20%
    "CA0103": dict(rev=37000, rev_tb=-8.00, rev_wcl=76.00, nl_tb=-5.00, profit=-1500, profit_tq=1000, profit_mb=200, nl_profit=-4200, trend="dip"),  # A1 仅76%；C③ 增亏 1500（同期盈利）
    # 热水器
    "BU0105": dict(rev=310000, rev_tb=7.80, rev_wcl=100.00, nl_tb=6.60, profit=9100, profit_tq=8700, profit_wcl=96.00, trend="positive"),  # A1 边界 100.00 → 完成目标
    "HR0105": dict(rev=22000, rev_tb=9.00, rev_wcl=103.00, nl_tb=7.00, profit=450, profit_tq=400, profit_wcl=104.00, nl_profit=4100, trend="positive"),  # A1/A2 完成目标
    "GE0105": dict(rev=64000, rev_tb=-2.00, rev_wcl=91.00, nl_tb=-1.00, profit=-1250, profit_tq=-1200, profit_mb=-1300, nl_profit=-9800, trend="dip"),  # C②a 未超目标 → 增亏 50
    "KW0105": dict(rev=18000, rev_tb=5.00, rev_wcl=89.00, nl_tb=4.00, profit=-420, profit_tq=-600, profit_mb=-380, nl_profit=-3100, trend="dip"),  # C②b 较同期减亏 30%，但较目标增亏 40
    "FE0105": dict(rev=26000, rev_tb=-12.00, rev_wcl=74.00, nl_tb=-9.00, profit=-350, profit_tq=200, profit_mb=150, nl_profit=-350, trend="positive"),  # A1 仅74%；C① 年内首次亏损
    # 净水
    "BU0107": dict(rev=120000, rev_tb=10.20, rev_wcl=75.50, nl_tb=9.40, profit=6100, profit_tq=5200, profit_wcl=110.00, trend="positive"),  # A1 仅75.5%；A2 完成目标
    "HR0107": dict(rev=9000, rev_tb=15.00, rev_wcl=96.00, nl_tb=13.00, profit=210, profit_tq=180, profit_wcl=92.00, nl_profit=1900, trend="positive"),
    "GE0107": dict(rev=15000, rev_tb=4.00, rev_wcl=94.00, nl_tb=3.00, profit=320, profit_tq=300, profit_wcl=97.00, nl_profit=2800, trend="positive"),
    "KW0107": dict(rev=5200, rev_tb=-6.00, rev_wcl=82.00, nl_tb=-4.00, profit=-150, profit_tq=-100, profit_mb=50, nl_profit=-600, trend="dip"),  # C②a 目标为正 → 增亏 50
}


def money(value):
    """Round to 2 decimals half-up, the precision every amount is stored at."""
    return Decimal(str(value)).quantize(Decimal("0.01"), rounding=ROUND_HALF_UP)


def pct(value):
    """Round a percentage to 2 decimals half-up."""
    return Decimal(str(value)).quantize(Decimal("0.01"), rounding=ROUND_HALF_UP)


def profit_wcl(actual, target):
    """完成率 of a profit: actual/target, or (2 - actual/target) for a loss target."""
    ratio = Decimal(str(actual)) / Decimal(str(target))
    return pct((ratio if target > 0 else 2 - ratio) * 100)


def overseas_nodes():
    """The overseas tree as (entity, name, parent) rows."""
    nodes = [("OVS", "海外合计", None)]
    for bu, groups in OVERSEAS_GROUPS.items():
        industry = INDUSTRIES[bu]
        nodes.append(("OVS" + bu[2:], "海外-" + industry, "OVS"))
        for code in groups:
            nodes.append((code + bu[2:], f"{BRANDS[code]}-{industry}", "OVS" + bu[2:]))
    return nodes


def industry_of(entity, tree):
    """The BU code of the industry a node belongs to (walking up the tree)."""
    parents = {e: p for e, _, p in tree}
    node = entity
    while node is not None:
        if node in INDUSTRIES:
            return node
        if node.startswith("OVS") and "BU" + node[3:] in INDUSTRIES:
            return "BU" + node[3:]
        node = parents.get(node)
    return None


def leaf_case(entity, share, parent_case):
    """A product line's figures: a fixed share of its industry, same rates."""
    case = dict(parent_case)
    for key in ("rev", "profit", "profit_tq"):
        case[key] = parent_case[key] * share
    return case


def all_cases(tree):
    """Figures for every node: explicit CASES, product lines as shares of their
    industry, and totals as sums of their children."""
    cases = dict(CASES)
    children = {}
    for e, _, p in tree:
        children.setdefault(p, []).append(e)
    for e, _, p in tree:
        if e not in cases and p in CASES:
            siblings = children[p]
            share = Decimal("0.6") if siblings.index(e) == 0 else Decimal("0.4") / max(1, len(siblings) - 1)
            cases[e] = leaf_case(e, share, CASES[p])

    def total(entity):
        if entity in cases:
            return cases[entity]
        parts = [total(c) for c in children.get(entity, [])]
        merged = {key: sum(Decimal(str(p[key])) for p in parts) for key in ("rev", "profit", "profit_tq")}
        merged.update(rev_tb=5.00, rev_wcl=96.00, nl_tb=4.00, profit_wcl=98.00, trend="positive")
        cases[entity] = merged
        return merged

    for e, _, _ in tree:
        total(e)
    return cases


def period_figures(case, period):
    """Revenue and profit columns of one node for one period. 2026-10 is a
    scaled, all-profitable month so that the period filter matters."""
    current = period == CURRENT
    scale = Decimal("1") if current else Decimal("0.93")
    rev = money(Decimal(str(case["rev"])) * scale)
    rev_tb = pct(case["rev_tb"]) if current else pct(Decimal(str(case["rev_tb"])) - 1)
    rev_wcl = pct(case["rev_wcl"]) if current else pct(Decimal(str(case["rev_wcl"])) + 2)
    rev_tq = money(rev / (1 + rev_tb / 100))
    rev_mb = money(rev / (rev_wcl / 100))
    nl_tb = pct(case["nl_tb"])
    nl_rev = money(rev * (11 if current else 10) * Decimal("0.97"))
    nl_rev_tq = money(nl_rev / (1 + nl_tb / 100))
    nl_rev_mb = money(nl_rev / Decimal("0.97"))

    profit = Decimal(str(case["profit"])) if current else money(abs(Decimal(str(case["profit"]))) * Decimal("0.8") + 100)
    profit = money(profit)
    profit_tq = money(Decimal(str(case["profit_tq"])) if current else abs(Decimal(str(case["profit_tq"]))) * Decimal("0.8") + 90)
    if "profit_mb" in case and current:
        profit_mb = money(case["profit_mb"])
        wcl = profit_wcl(profit, profit_mb)
    else:
        wcl = pct(case["profit_wcl"]) if current and "profit_wcl" in case else Decimal("101.00")
        profit_mb = money(profit / (wcl / 100))
    profit_tb = pct((profit - profit_tq) / abs(profit_tq) * 100) if profit_tq else Decimal("0")
    nl_profit = money(case.get("nl_profit", profit * 11)) if current else money(abs(profit) * 10)
    # Year to date keeps the sign of the actual: a profit beat last year by 5%
    # and missed its target by 5%; a loss deepened by 5% and missed its loss
    # target by 5%.
    if nl_profit >= 0:
        nl_profit_tq, nl_profit_mb = money(nl_profit / Decimal("1.05")), money(nl_profit / Decimal("0.95"))
    else:
        nl_profit_tq, nl_profit_mb = money(nl_profit / Decimal("1.05")), money(nl_profit / Decimal("1.05"))
    nl_profit_tb = pct((nl_profit - nl_profit_tq) / abs(nl_profit_tq) * 100)
    return {
        "rev": (rev, rev_tq, rev_tb, rev_mb, rev_wcl, nl_rev, nl_rev_tq, nl_tb, nl_rev_mb, pct(nl_rev / nl_rev_mb * 100)),
        "profit": (profit, profit_tq, profit_tb, profit_mb, wcl, nl_profit, nl_profit_tq, nl_profit_tb, nl_profit_mb,
                   profit_wcl(nl_profit, nl_profit_mb)),
    }


def trend_series(case):
    """Jan–Dec single-month profit for 2026: Nov is the current month value,
    Dec is not yet reported. A "dip" puts one loss in June, so a current loss
    is not the first of the year."""
    current = Decimal(str(case["profit"]))
    base = abs(current) * Decimal("0.8") + 100
    series = [money(base * Decimal(str(1 + (i % 4) * 0.05))) for i in range(10)]
    if case.get("trend") == "dip":
        series[5] = money(-abs(current) * Decimal("0.6") - 50)
    oct_value = money(abs(Decimal(str(case["profit"]))) * Decimal("0.8") + 100)
    series[9] = oct_value
    return series + [money(current), None]


def sql_value(value):
    """An Oracle literal: NULL, a quoted string or a number."""
    if value is None:
        return "NULL"
    if isinstance(value, str):
        return "'" + value.replace("'", "''") + "'"
    return str(value)


METRIC_COLUMNS = ("YL_SJ", "YL_TQ", "YL_TB", "YLJ_MB", "YL_WCL", "NL_SJ", "NL_TQ", "NL_TB", "NL_MB", "NL_WCL")
METRIC_COMMENTS = {
    "YL_SJ": "当月实际(万元)", "YL_TQ": "当月同期(万元)", "YL_TB": "当月同比(%)", "YLJ_MB": "月累计目标(万元)",
    "YL_WCL": "月累计完成率(%)", "NL_SJ": "年累计实际(万元)", "NL_TQ": "年累计同期(万元)", "NL_TB": "年累计同比(%)",
    "NL_MB": "年累计目标(万元)", "NL_WCL": "年累计完成率(%)",
}


def main_table(name, comment, tree, cases, kind):
    """CREATE TABLE plus inserts for one budget table (revenue or profit)."""
    lines = [
        f"CREATE TABLE {name} (",
        "    PERIOD VARCHAR2(7) NOT NULL,",
        "    ENTITY VARCHAR2(32) NOT NULL,",
        "    ENTITY_NAME VARCHAR2(64) NOT NULL,",
        "    PARENT_ENTITY VARCHAR2(32),",
        ",\n".join(f"    {c} NUMBER(16,2)" for c in METRIC_COLUMNS) + ",",
        f"    CONSTRAINT PK_{name} PRIMARY KEY (PERIOD, ENTITY)",
        ");",
        f"COMMENT ON TABLE {name} IS '{comment}';",
        f"COMMENT ON COLUMN {name}.PERIOD IS '期间(YYYY-MM)';",
        f"COMMENT ON COLUMN {name}.ENTITY IS '产业';",
        f"COMMENT ON COLUMN {name}.ENTITY_NAME IS '产业名称';",
        f"COMMENT ON COLUMN {name}.PARENT_ENTITY IS '父产业';",
    ]
    lines += [f"COMMENT ON COLUMN {name}.{c} IS '{METRIC_COMMENTS[c]}';" for c in METRIC_COLUMNS]
    for period in PERIODS:
        for entity, title, parent in tree:
            values = period_figures(cases[entity], period)[kind]
            row = [period, entity, title, parent, *values]
            lines.append(f"INSERT INTO {name} VALUES ({', '.join(sql_value(v) for v in row)});")
    return lines


def trend_table(name, comment, tree, cases):
    """CREATE TABLE plus inserts for a monthly profit trend table."""
    lines = [
        f"CREATE TABLE {name} (",
        "    PART_OF_ROW_CODE VARCHAR2(16) NOT NULL,",
        "    YEAR_NO NUMBER(4) NOT NULL,",
        "    ENTITY VARCHAR2(32) NOT NULL,",
        "    ENTITY_NAME VARCHAR2(64) NOT NULL,",
        "    PARENT_ENTITY VARCHAR2(32),",
        ",\n".join(f"    {m}_MON NUMBER(16,2)" for m in MONTHS) + ",",
        f"    CONSTRAINT PK_{name} PRIMARY KEY (PART_OF_ROW_CODE, YEAR_NO, ENTITY)",
        ");",
        f"COMMENT ON TABLE {name} IS '{comment}';",
        f"COMMENT ON COLUMN {name}.PART_OF_ROW_CODE IS '产业BU编码(请求参数)';",
        f"COMMENT ON COLUMN {name}.YEAR_NO IS '年度';",
        f"COMMENT ON COLUMN {name}.ENTITY IS '产业';",
        f"COMMENT ON COLUMN {name}.ENTITY_NAME IS '产业名称';",
        f"COMMENT ON COLUMN {name}.PARENT_ENTITY IS '父产业';",
    ]
    lines += [f"COMMENT ON COLUMN {name}.{m}_MON IS '{i + 1}月单月利润(万元)';" for i, m in enumerate(MONTHS)]
    for entity, title, parent in tree:
        bu = industry_of(entity, tree)
        if bu is None:
            continue
        row = [bu, 2026, entity, title, parent, *trend_series(cases[entity])]
        lines.append(f"INSERT INTO {name} VALUES ({', '.join(sql_value(v) for v in row)});")
    return lines


def render():
    """The whole SQL script."""
    overseas = overseas_nodes()
    domestic_cases, overseas_cases = all_cases(DOMESTIC), all_cases(overseas)
    out = [
        "-- Generated by scripts/sbase_budget_fixtures.py; do not edit by hand.",
        "-- Run in FREEPDB1 with CURRENT_SCHEMA set to the schema that owns the result tables.",
        "-- Synthetic sbase comprehensive-budget tables: amounts in 万元, rates in percent.",
        "WHENEVER SQLERROR EXIT SQL.SQLCODE",
        "-- Re-runnable: drop the fixture tables first when they exist.",
        "BEGIN",
        "    FOR t IN (SELECT owner, table_name FROM all_tables",
        "              WHERE owner = SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') AND table_name LIKE 'SB\\_%' ESCAPE '\\') LOOP",
        "        EXECUTE IMMEDIATE 'DROP TABLE \"' || t.owner || '\".\"' || t.table_name || '\" PURGE';",
        "    END LOOP;",
        "END;",
        "/",
    ]
    tables = [
        main_table("SB_REV_DOMESTIC", "全球收入-国内", DOMESTIC, domestic_cases, "rev"),
        main_table("SB_PROFIT_DOMESTIC", "全球利润-国内", DOMESTIC, domestic_cases, "profit"),
        main_table("SB_REV_OVERSEAS", "产品收入-海外", overseas, overseas_cases, "rev"),
        main_table("SB_PROFIT_OVERSEAS", "产品利润-海外", overseas, overseas_cases, "profit"),
        trend_table("SB_PROFIT_TREND_DOMESTIC", "产业利润趋势-国内", DOMESTIC, domestic_cases),
        trend_table("SB_PROFIT_TREND_OVERSEAS", "产业利润趋势-海外", overseas, overseas_cases),
    ]
    for lines in tables:
        out.append("")
        out.extend(lines)
    out += ["", "COMMIT;", "EXIT"]
    return "\n".join(out) + "\n"


if __name__ == "__main__":
    OUTPUT.write_text(render(), encoding="utf-8")
    print(f"wrote {OUTPUT.relative_to(ROOT)}")
