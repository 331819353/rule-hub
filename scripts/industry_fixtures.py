"""Synthetic multi-industry tables for cross-scene regression of rule conclusions.

The sbase budget fixture (sbase_budget_fixtures.py) covers one domain. This
script adds five more, each with a different data shape, so that the rule
pipeline (polish → processing → statement assertions → number ledger →
independent recompute → arbitration) is exercised beyond one scene:

    RT_*  零售连锁  门店 × 品类明细，目标表单位为万元而明细为元（单位换算），
                    门店面积在每个品类行重复（不可求和），新店不参与考核
    MF_*  制造工厂  产线月报带「合计」行（不可与明细混算），缺陷明细另表，
                    本月与上月停机工时在同一行
    BK_*  银行信贷  总行 → 分行 → 支行三级，上级行即下级之和（不可跨层级求和），
                    比率须由余额重新计算
    EC_*  电商渠道  周报，部分渠道无投放（ROI 无定义），占比须合计 100%，
                    本周与上周数据在同一行
    HS_*  医院科室  平均住院日为科室比率（全院值须按出院人次加权），
                    科室标准住院日另表

Every rule branch described in SCENES is hit at least once in the current
period; expected() computes the figures and branches each conclusion should
contain, for checking previews independently of the platform's own checks.

Usage:
    python3 scripts/industry_fixtures.py               rewrite scripts/industry-scenes.sql
    python3 scripts/industry_fixtures.py --expected    print expected results as JSON
"""

import json
import sys
from decimal import ROUND_HALF_UP, Decimal
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
OUTPUT = ROOT / "scripts" / "industry-scenes.sql"
PREFIXES = ("RT", "MF", "BK", "EC", "HS")


def d(value):
    """Decimal from an int, float or string without binary rounding noise."""
    return Decimal(str(value))


def r2(value):
    """Round half up to 2 decimals (how the rules ask figures to be shown)."""
    return d(value).quantize(Decimal("0.01"), rounding=ROUND_HALF_UP)


def pct(num, den):
    """num / den as a percentage rounded to 2 decimals; None when den is 0."""
    return None if d(den) == 0 else r2(d(num) * 100 / d(den))


# ---------------------------------------------------------------- 零售连锁
# Stores: code, name, region, area (㎡, the same on every category row), same-store flag.
RT_STORES = [
    ("S01", "上海徐汇店", "华东", 1200, "Y"),
    ("S02", "杭州西湖店", "华东", 900, "Y"),
    ("S03", "南京新街口店", "华东", 1500, "N"),
    ("S04", "广州天河店", "华南", 1100, "Y"),
    ("S05", "深圳福田店", "华南", 1300, "Y"),
    ("S06", "北京朝阳店", "华北", 1000, "Y"),
    ("S07", "天津和平店", "华北", 800, "Y"),
]
RT_CATEGORIES = ("生鲜", "食品", "日化")
# 2026-11 per store and category: sales (元), gross profit (元), customers.
RT_SALES = {
    "S01": [(1800000, 360000, 21000), (1500000, 330000, 16000), (700000, 196000, 7000)],
    "S02": [(900000, 171000, 11000), (800000, 168000, 9000), (300000, 81000, 3500)],
    "S03": [(1300000, 247000, 15000), (1100000, 231000, 12000), (600000, 162000, 6000)],
    "S04": [(1250000, 237500, 14000), (1000000, 210000, 11000), (450000, 126000, 4800)],
    "S05": [(2100000, 420000, 24000), (1700000, 374000, 18000), (800000, 232000, 8200)],
    "S06": [(1200000, 168000, 15000), (900000, 144000, 10000), (400000, 84000, 4200)],
    "S07": [(700000, 98000, 9000), (550000, 82500, 6500), (250000, 50000, 2600)],
}
# Monthly sales target per store in 万元 (the detail table is in 元).
RT_TARGETS = {"S01": 400, "S02": 250, "S03": 350, "S04": 300, "S05": 400, "S06": 280, "S07": 190}

# ---------------------------------------------------------------- 制造工厂
# Lines per plant: code, name, plan qty, actual qty, good qty, downtime h,
# planned h, last month downtime h, last month planned h.
MF_PLANTS = {"P1": "苏州工厂", "P2": "武汉工厂"}
MF_LINES = {
    "P1": [
        ("L11", "总装一线", 50000, 48600, 48100, 42, 600, 30, 600),
        ("L12", "总装二线", 40000, 37000, 36260, 60, 600, 36, 600),
        ("L13", "钣金线", 30000, 30300, 30030, 18, 560, 20, 560),
    ],
    "P2": [
        ("L21", "注塑线", 60000, 61200, 60800, 24, 620, 26, 620),
        ("L22", "喷涂线", 45000, 42300, 41500, 55, 600, 40, 600),
        ("L23", "包装线", 52000, 50440, 50300, 12, 620, 14, 620),
    ],
}
# Defects per line and type.
MF_DEFECTS = {
    "L11": {"焊接不良": 240, "装配错漏": 180, "外观划伤": 80},
    "L12": {"焊接不良": 210, "装配错漏": 420, "外观划伤": 110},
    "L13": {"尺寸超差": 190, "外观划伤": 80},
    "L21": {"缩痕": 260, "飞边": 140},
    "L22": {"色差": 520, "流挂": 210, "颗粒": 70},
    "L23": {"封箱不良": 90, "标签错贴": 50},
}

# ---------------------------------------------------------------- 银行信贷
# Sub-branches: code, name, branch, loan, NPL, special mention, provision,
# 90-day overdue, last month loan, last month NPL (亿元).
BK_BRANCHES = {"BJ": "北京分行", "SH": "上海分行", "GZ": "广州分行"}
BK_SUBS = [
    ("BJ01", "北京海淀支行", "BJ", 320.00, 5.12, 8.40, 9.20, 4.30, 318.00, 4.45),
    ("BJ02", "北京朝阳支行", "BJ", 280.00, 7.28, 9.10, 9.80, 8.10, 279.00, 6.98),
    ("SH01", "上海浦东支行", "SH", 410.00, 5.33, 6.20, 10.40, 4.90, 405.00, 5.27),
    ("SH02", "上海静安支行", "SH", 260.00, 4.80, 4.10, 6.10, 2.60, 258.00, 3.10),
    ("GZ01", "广州天河支行", "GZ", 230.00, 5.06, 7.80, 6.30, 5.70, 228.00, 4.10),
    ("GZ02", "广州越秀支行", "GZ", 150.00, 2.70, 3.60, 3.90, 2.20, 149.00, 2.62),
]

# ---------------------------------------------------------------- 电商渠道
# Channel rows for week 2026-W48: visitors, order users, pay users, GMV,
# refund, ad cost (元), and last week visitors, pay users, GMV.
EC_CHANNELS = [
    ("搜索广告", 180000, 6100, 4320, 1296000, 64800, 420000, 175000, 4550, 1310000),
    ("信息流", 260000, 5200, 3380, 845000, 93000, 520000, 240000, 4500, 1080000),
    ("直播", 120000, 4800, 3960, 1584000, 158400, 380000, 110000, 3300, 1290000),
    ("私域社群", 40000, 2300, 1960, 588000, 23520, 0, 38000, 1860, 560000),
    ("自然流量", 300000, 6900, 5100, 1275000, 51000, 0, 310000, 5300, 1340000),
]
EC_WEEKS = ("2026-W47", "2026-W48")

# ---------------------------------------------------------------- 医院科室
# Departments: code, name, outpatient visits, discharges, occupied bed days,
# open beds, total revenue, drug revenue (万元), average LOS (days).
HS_DEPTS = [
    ("D01", "心内科", 18200, 1260, 2950, 98, 2860.00, 1001.00, 7.8),
    ("D02", "骨科", 9600, 820, 2460, 90, 2310.00, 438.90, 10.6),
    ("D03", "儿科", 26400, 940, 1380, 60, 980.00, 352.80, 4.9),
    ("D04", "呼吸内科", 15800, 1100, 2520, 80, 1620.00, 551.00, 8.6),
    ("D05", "眼科", 12100, 610, 760, 40, 720.00, 93.60, 2.1),
    ("D06", "肿瘤科", 7400, 690, 2240, 70, 3150.00, 1291.50, 12.4),
]
HS_STANDARD = {"D01": 7.5, "D02": 9.0, "D03": 5.0, "D04": 7.5, "D05": 2.5, "D06": 11.0}
HS_DAYS = 30  # days in 2026-11

CURRENT_MONTH, PRIOR_MONTH = "2026-11", "2026-10"


def sql_value(value):
    """Render a Python value as an Oracle literal."""
    if value is None:
        return "NULL"
    if isinstance(value, str):
        return "'" + value.replace("'", "''") + "'"
    return str(value)


def table(name, comment, columns, rows, key):
    """CREATE TABLE with column comments, then one INSERT per row.

    columns is a list of (column, oracle type, comment); key lists the
    primary key columns.
    """
    lines = [f"CREATE TABLE {name} ("]
    lines += [f"    {col} {typ}," for col, typ, _ in columns]
    lines.append(f"    CONSTRAINT PK_{name} PRIMARY KEY ({', '.join(key)})")
    lines += [");", f"COMMENT ON TABLE {name} IS '{comment}';"]
    lines += [f"COMMENT ON COLUMN {name}.{col} IS '{text}';" for col, _, text in columns]
    lines += [f"INSERT INTO {name} VALUES ({', '.join(sql_value(v) for v in row)});" for row in rows]
    return lines


def prior(value, factor):
    """A plausible prior-month value: value scaled by factor, rounded like the source."""
    scaled = d(value) * d(factor)
    return int(scaled) if isinstance(value, int) else float(r2(scaled))


def retail_tables():
    """RT_STORE_SALES (元, 门店×品类) and RT_STORE_TARGET (万元)."""
    columns = [
        ("PERIOD", "VARCHAR2(7) NOT NULL", "期间(YYYY-MM)"),
        ("REGION", "VARCHAR2(16) NOT NULL", "大区"),
        ("STORE_CODE", "VARCHAR2(8) NOT NULL", "门店编码"),
        ("STORE_NAME", "VARCHAR2(32) NOT NULL", "门店名称"),
        ("CATEGORY", "VARCHAR2(16) NOT NULL", "品类"),
        ("SALES_AMT", "NUMBER(16,2)", "销售额(元)"),
        ("GROSS_PROFIT", "NUMBER(16,2)", "毛利额(元)"),
        ("CUSTOMER_COUNT", "NUMBER(12)", "客流(人次)"),
        ("STORE_AREA", "NUMBER(10,2)", "门店经营面积(平方米，门店属性，每个品类行重复)"),
        ("SAME_STORE_FLAG", "VARCHAR2(1)", "同店标识(Y=开业满一年的同店，N=新店)"),
    ]
    rows = []
    for period, factor in ((PRIOR_MONTH, "0.96"), (CURRENT_MONTH, "1")):
        for code, name, region, area, flag in RT_STORES:
            for cat, (sales, gp, cust) in zip(RT_CATEGORIES, RT_SALES[code]):
                rows.append([period, region, code, name, cat, prior(sales, factor), prior(gp, factor),
                             prior(cust, factor), area, flag])
    target_cols = [
        ("PERIOD", "VARCHAR2(7) NOT NULL", "期间(YYYY-MM)"),
        ("STORE_CODE", "VARCHAR2(8) NOT NULL", "门店编码"),
        ("SALES_TARGET", "NUMBER(12,2)", "月销售目标(万元)"),
    ]
    targets = [[p, code, t] for p in (PRIOR_MONTH, CURRENT_MONTH) for code, t in RT_TARGETS.items()]
    return [table("RT_STORE_SALES", "门店品类销售明细", columns, rows, ["PERIOD", "STORE_CODE", "CATEGORY"]),
            table("RT_STORE_TARGET", "门店月度销售目标", target_cols, targets, ["PERIOD", "STORE_CODE"])]


def manufacturing_tables():
    """MF_LINE_OUTPUT (with a 合计 row per plant) and MF_DEFECT."""
    columns = [
        ("PERIOD", "VARCHAR2(7) NOT NULL", "期间(YYYY-MM)"),
        ("PLANT_CODE", "VARCHAR2(8) NOT NULL", "工厂编码"),
        ("PLANT_NAME", "VARCHAR2(32) NOT NULL", "工厂名称"),
        ("LINE_CODE", "VARCHAR2(8) NOT NULL", "产线编码(TOTAL 为全厂合计行)"),
        ("LINE_NAME", "VARCHAR2(32) NOT NULL", "产线名称"),
        ("PLAN_QTY", "NUMBER(12)", "计划产量(台)"),
        ("ACTUAL_QTY", "NUMBER(12)", "实际产量(台)"),
        ("GOOD_QTY", "NUMBER(12)", "良品数(台)"),
        ("DOWNTIME_HRS", "NUMBER(10,2)", "本月停机时长(小时)"),
        ("PLANNED_HRS", "NUMBER(10,2)", "本月计划工时(小时)"),
        ("LM_DOWNTIME_HRS", "NUMBER(10,2)", "上月停机时长(小时)"),
        ("LM_PLANNED_HRS", "NUMBER(10,2)", "上月计划工时(小时)"),
    ]
    rows = []
    for plant, lines in MF_LINES.items():
        for code, name, *values in lines:
            rows.append([CURRENT_MONTH, plant, MF_PLANTS[plant], code, name, *values])
        total = [sum(d(line[i]) for line in lines) for i in range(2, 9)]
        rows.append([CURRENT_MONTH, plant, MF_PLANTS[plant], "TOTAL", "合计",
                     *[int(v) if i < 3 else float(v) for i, v in enumerate(total)]])
    defect_cols = [
        ("PERIOD", "VARCHAR2(7) NOT NULL", "期间(YYYY-MM)"),
        ("PLANT_CODE", "VARCHAR2(8) NOT NULL", "工厂编码"),
        ("LINE_CODE", "VARCHAR2(8) NOT NULL", "产线编码"),
        ("DEFECT_TYPE", "VARCHAR2(16) NOT NULL", "缺陷类型"),
        ("DEFECT_QTY", "NUMBER(10)", "缺陷数量(台)"),
    ]
    plant_of = {code: plant for plant, lines in MF_LINES.items() for code, *_ in lines}
    defects = [[CURRENT_MONTH, plant_of[line], line, kind, qty]
               for line, kinds in MF_DEFECTS.items() for kind, qty in kinds.items()]
    return [table("MF_LINE_OUTPUT", "产线生产月报", columns, rows, ["PERIOD", "PLANT_CODE", "LINE_CODE"]),
            table("MF_DEFECT", "产线缺陷明细", defect_cols, defects, ["PERIOD", "LINE_CODE", "DEFECT_TYPE"])]


def bank_rows():
    """All organisation rows: sub-branches, branches (sums) and head office (sum)."""
    def summed(members):
        return [float(r2(sum(d(m[i]) for m in members))) for i in range(3, 10)]
    rows = [[code, name, "支行", branch, *values] for code, name, branch, *values in BK_SUBS]
    branches = []
    for code, name in BK_BRANCHES.items():
        members = [s for s in BK_SUBS if s[2] == code]
        branches.append([code, name, "分行", "HQ", *summed(members)])
    head = ["HQ", "总行", "总行", None, *summed([[None, None, None, *b[4:]] for b in branches])]
    return [head, *branches, *rows]


def bank_tables():
    """BK_LOAN_QUALITY: one row per organisation of the three-level tree."""
    columns = [
        ("PERIOD", "VARCHAR2(7) NOT NULL", "期间(YYYY-MM)"),
        ("ORG_CODE", "VARCHAR2(8) NOT NULL", "机构编码"),
        ("ORG_NAME", "VARCHAR2(32) NOT NULL", "机构名称"),
        ("ORG_LEVEL", "VARCHAR2(8) NOT NULL", "机构层级(总行/分行/支行)"),
        ("PARENT_ORG", "VARCHAR2(8)", "上级机构编码"),
        ("LOAN_BAL", "NUMBER(14,2)", "贷款余额(亿元)"),
        ("NPL_BAL", "NUMBER(14,2)", "不良贷款余额(亿元)"),
        ("SPECIAL_MENTION", "NUMBER(14,2)", "关注类贷款余额(亿元)"),
        ("PROVISION", "NUMBER(14,2)", "贷款损失准备(亿元)"),
        ("OVERDUE_90", "NUMBER(14,2)", "逾期90天以上贷款(亿元)"),
        ("LM_LOAN_BAL", "NUMBER(14,2)", "上月末贷款余额(亿元)"),
        ("LM_NPL_BAL", "NUMBER(14,2)", "上月末不良贷款余额(亿元)"),
    ]
    rows = [[CURRENT_MONTH, *row] for row in bank_rows()]
    return [table("BK_LOAN_QUALITY", "机构信贷资产质量月报", columns, rows, ["PERIOD", "ORG_CODE"])]


def ecommerce_tables():
    """EC_CHANNEL_WEEKLY: one row per week and channel, last week inline."""
    columns = [
        ("WEEK_CODE", "VARCHAR2(8) NOT NULL", "周次(YYYY-Www)"),
        ("CHANNEL", "VARCHAR2(16) NOT NULL", "流量渠道"),
        ("VISITORS", "NUMBER(12)", "访客数"),
        ("ORDER_USERS", "NUMBER(12)", "下单用户数"),
        ("PAY_USERS", "NUMBER(12)", "支付用户数"),
        ("GMV", "NUMBER(16,2)", "支付金额GMV(元)"),
        ("REFUND_AMT", "NUMBER(16,2)", "退款金额(元)"),
        ("AD_COST", "NUMBER(16,2)", "投放花费(元，0 表示无投放)"),
        ("LW_VISITORS", "NUMBER(12)", "上周访客数"),
        ("LW_PAY_USERS", "NUMBER(12)", "上周支付用户数"),
        ("LW_GMV", "NUMBER(16,2)", "上周支付金额GMV(元)"),
    ]
    rows = []
    for week, factor in ((EC_WEEKS[0], "0.97"), (EC_WEEKS[1], "1")):
        for name, *values in EC_CHANNELS:
            rows.append([week, name, *[prior(v, factor) for v in values]])
    return [table("EC_CHANNEL_WEEKLY", "渠道流量转化周报", columns, rows, ["WEEK_CODE", "CHANNEL"])]


def hospital_tables():
    """HS_DEPT_MONTHLY and HS_DEPT_STANDARD."""
    columns = [
        ("PERIOD", "VARCHAR2(7) NOT NULL", "期间(YYYY-MM)"),
        ("DEPT_CODE", "VARCHAR2(8) NOT NULL", "科室编码"),
        ("DEPT_NAME", "VARCHAR2(32) NOT NULL", "科室名称"),
        ("OUTPATIENT_VISITS", "NUMBER(12)", "门急诊人次"),
        ("DISCHARGES", "NUMBER(12)", "出院人次"),
        ("OCCUPIED_BED_DAYS", "NUMBER(12)", "实际占用总床日数"),
        ("OPEN_BEDS", "NUMBER(8)", "实际开放床位数"),
        ("TOTAL_REVENUE", "NUMBER(14,2)", "医疗总收入(万元)"),
        ("DRUG_REVENUE", "NUMBER(14,2)", "药品收入(万元)"),
        ("AVG_LOS", "NUMBER(6,2)", "平均住院日(天，本科室出院者平均)"),
        ("DAYS_IN_MONTH", "NUMBER(2)", "当月天数"),
    ]
    rows = [[CURRENT_MONTH, *row, HS_DAYS] for row in HS_DEPTS]
    standard_cols = [
        ("DEPT_CODE", "VARCHAR2(8) NOT NULL", "科室编码"),
        ("LOS_STANDARD", "NUMBER(6,2)", "标准平均住院日(天)"),
    ]
    standards = [[code, value] for code, value in HS_STANDARD.items()]
    return [table("HS_DEPT_MONTHLY", "科室运营月报", columns, rows, ["PERIOD", "DEPT_CODE"]),
            table("HS_DEPT_STANDARD", "科室标准住院日", standard_cols, standards, ["DEPT_CODE"])]


def expected():
    """The figures and branches each scene's conclusion should contain (2026-11 / 2026-W48 / P1)."""
    out = {}

    # 零售：区域毛利率，同店完成率，坪效排名。
    regions = {}
    for code, _, region, _, _ in RT_STORES:
        s = regions.setdefault(region, [d(0), d(0)])
        s[0] += sum(d(x[0]) for x in RT_SALES[code])
        s[1] += sum(d(x[1]) for x in RT_SALES[code])
    stores = {}
    for code, name, region, area, flag in RT_STORES:
        sales = sum(d(x[0]) for x in RT_SALES[code])
        rate = pct(sales / 10000, RT_TARGETS[code])
        branch = "新店不考核" if flag == "N" else ("未达标" if rate < 90 else "超额完成" if rate >= 110 else "不输出")
        stores[name] = {"销售额万元": str(r2(sales / 10000)), "完成率": str(rate), "分支": branch,
                        "坪效元每平方米": str(r2(sales / area))}
    ranked = sorted(stores, key=lambda n: -d(stores[n]["坪效元每平方米"]))
    out["retail"] = {
        "区域": {k: {"销售额万元": str(r2(v[0] / 10000)), "毛利率": str(pct(v[1], v[0])),
                   "分支": "毛利率偏低" if pct(v[1], v[0]) < 18 else "不输出"} for k, v in regions.items()},
        "门店": stores, "坪效前3": ranked[:3], "坪效后2": ranked[-2:],
    }

    # 制造（P1 苏州工厂）：达成率、良率、停机率与环比。
    lines = {}
    for code, name, plan, actual, good, down, hrs, lm_down, lm_hrs in MF_LINES["P1"]:
        kinds = MF_DEFECTS[code]
        top = max(kinds, key=kinds.get)
        rate_now, rate_lm = pct(down, hrs), pct(lm_down, lm_hrs)
        lines[name] = {
            "达成率": str(pct(actual, plan)), "达成分支": "产量未达成" if pct(actual, plan) < 95 else "不输出",
            "良率": str(pct(good, actual)), "良率分支": "良率预警" if pct(good, actual) < 98.5 else "不输出",
            "主要缺陷": top, "主要缺陷占比": str(pct(kinds[top], sum(kinds.values()))),
            "停机率": str(rate_now), "上月停机率": str(rate_lm),
            "停机分支": ("停机异常" if rate_now > 8 else "") + ("停机恶化" if rate_now - rate_lm > 2 else ""),
        }
    plant = [line for line in MF_LINES["P1"]]
    out["manufacturing"] = {"产线": lines, "全厂达成率": str(pct(sum(l[3] for l in plant), sum(l[2] for l in plant))),
                            "全厂良率": str(pct(sum(l[4] for l in plant), sum(l[3] for l in plant)))}

    # 银行：分行不良率、拨备覆盖率、支行不良率变动、偏离度。
    orgs = {row[0]: row for row in bank_rows()}
    branches = {}
    for code, name in BK_BRANCHES.items():
        row = orgs[code]
        npl_rate = pct(row[5], row[4])
        coverage = pct(row[7], row[5])
        branches[name] = {"不良率": str(npl_rate), "拨备覆盖率": str(coverage),
                          "不良率分支": "超警戒线" if npl_rate > 2 else "关注" if npl_rate >= 1.5 else "不输出",
                          "拨备分支": "拨备不足" if coverage < 150 else "不输出"}
    subs = {}
    for code, name, *_ in BK_SUBS:
        row = orgs[code]
        now, lm = pct(row[5], row[4]), pct(row[10], row[9])
        dev = pct(row[8], row[5])
        subs[name] = {"不良率": str(now), "上月不良率": str(lm), "变动百分点": str(r2(now - lm)),
                      "上升预警": now - lm >= d("0.2"), "偏离度": str(dev), "偏离分支": "不良认定偏松" if dev > 100 else "不输出"}
    out["bank"] = {"全行不良率": str(pct(orgs["HQ"][5], orgs["HQ"][4])), "分行": branches, "支行": subs}

    # 电商（2026-W48）：GMV 占比、转化率、ROI、退款率。
    total_gmv = sum(d(c[4]) for c in EC_CHANNELS)
    channels = {}
    for name, visitors, _, pay, gmv, refund, cost, lw_vis, lw_pay, lw_gmv in EC_CHANNELS:
        conv, lw_conv = pct(pay, visitors), pct(lw_pay, lw_vis)
        change = r2((conv - lw_conv) * 100 / lw_conv)
        roi = None if cost == 0 else r2(d(gmv) / d(cost))
        channels[name] = {
            "GMV占比": str(pct(gmv, total_gmv)), "GMV环比": str(pct(d(gmv) - d(lw_gmv), lw_gmv)),
            "转化率": str(conv), "上周转化率": str(lw_conv), "转化率环比变化": str(change),
            "转化分支": ("转化偏低" if conv < d("1.5") else "") + ("转化下滑" if change <= -20 else ""),
            "ROI": None if roi is None else str(roi),
            "ROI分支": "无投放不评价" if roi is None else ("投放亏损" if roi < 2 else "不输出"),
            "退款率": str(pct(refund, gmv)), "退款分支": "退款率偏高" if pct(refund, gmv) > 8 else "不输出",
        }
    out["ecommerce"] = {"总GMV元": str(r2(total_gmv)), "渠道": channels}

    # 医院：药占比、床位使用率、平均住院日与标准、全院加权平均住院日。
    depts = {}
    for code, name, _, discharges, bed_days, beds, revenue, drug, los in HS_DEPTS:
        share = pct(drug, revenue)
        usage = pct(bed_days, beds * HS_DAYS)
        over = r2(d(los) - d(HS_STANDARD[code]))
        depts[name] = {"药占比": str(share), "药占比分支": "药占比超标" if share > 30 else "不输出",
                       "床位使用率": str(usage),
                       "床位分支": "超负荷运行" if usage > 95 else "床位闲置" if usage < 70 else "不输出",
                       "超标准天数": str(over), "住院日分支": "住院日超标" if over >= 1 else "不输出"}
    weighted = r2(sum(d(x[3]) * d(x[8]) for x in HS_DEPTS) / sum(d(x[3]) for x in HS_DEPTS))
    simple = r2(sum(d(x[8]) for x in HS_DEPTS) / len(HS_DEPTS))
    out["hospital"] = {"科室": depts, "全院平均住院日(加权)": str(weighted), "简单平均(错误口径)": str(simple)}
    return out


def render():
    """The whole SQL script."""
    pattern = "|".join(PREFIXES)
    out = [
        "-- Generated by scripts/industry_fixtures.py; do not edit by hand.",
        "-- Run in FREEPDB1 with CURRENT_SCHEMA set to the schema that owns the result tables.",
        "-- Synthetic tables for five industries (retail, manufacturing, banking, e-commerce, hospital).",
        "WHENEVER SQLERROR EXIT SQL.SQLCODE",
        "-- Re-runnable: drop the fixture tables first when they exist.",
        "BEGIN",
        "    FOR t IN (SELECT owner, table_name FROM all_tables",
        "              WHERE owner = SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA')",
        f"                AND REGEXP_LIKE(table_name, '^({pattern})_')) LOOP",
        "        EXECUTE IMMEDIATE 'DROP TABLE \"' || t.owner || '\".\"' || t.table_name || '\" PURGE';",
        "    END LOOP;",
        "END;",
        "/",
    ]
    for group in (retail_tables(), manufacturing_tables(), bank_tables(), ecommerce_tables(), hospital_tables()):
        for lines in group:
            out.append("")
            out.extend(lines)
    out += ["", "COMMIT;", "EXIT"]
    return "\n".join(out) + "\n"


if __name__ == "__main__":
    if sys.argv[1:] == ["--expected"]:
        print(json.dumps(expected(), ensure_ascii=False, indent=1))
    else:
        OUTPUT.write_text(render(), encoding="utf-8")
        print(f"wrote {OUTPUT.relative_to(ROOT)}")
