"""单元承载测试的模拟数据：家电公司 18 张互不相同的业务明细表，写入项目 MySQL 库。

每张表都有统计月份、区域、数据状态等公共字段，另有各自的指标字段。数据由 CRC32 公式在库内生成，
不使用随机数，重复运行结果一致。只处理 rulehub_cap_ 前缀的表，不影响其他对象。

    python3 scripts/unit_capacity_fixtures.py --plan      只显示各表行数
    python3 scripts/unit_capacity_fixtures.py --apply     重建 18 张表并核对行数
"""

import subprocess
import sys
from pathlib import Path

SQL = Path.home() / ".config/local-mock-db/sql"
DATABASE = "p_rulehub__local"
PREFIX = "rulehub_cap_"
MONTHS = [f"{y}-{m:02d}" for y in (2025, 2026) for m in range(1, 13) if (y, m) <= (2026, 11)]

# 表名：（中文名, 每月行数, 是否有产品线, 数量字段（名, 注释, 基数）, 金额字段（名, 注释, 单价）, 是否有「是否超时」字段）
# 没有对应内容时填 None。每月行数乘以 23 个月即全表行数。
TABLES = {
    "dealer_order": ("经销订单", 2600, True, ("sales_qty", "销售数量(台)", 9), ("sales_amt", "销售金额(元)", 2600), False),
    "online_order": ("电商订单", 3000, True, ("sales_qty", "销售数量(台)", 4), ("sales_amt", "销售金额(元)", 2300), False),
    "store_order": ("门店零售", 2400, True, ("sales_qty", "销售数量(台)", 3), ("sales_amt", "销售金额(元)", 2900), False),
    "project_order": ("工程订单", 800, True, ("sales_qty", "销售数量(台)", 30), ("sales_amt", "销售金额(元)", 2100), False),
    "return_order": ("退货单", 700, True, ("return_qty", "退货数量(台)", 2), ("return_amt", "退货金额(元)", 2400), False),
    "promotion": ("促销费用", 500, True, ("activity_cnt", "活动场次(场)", 3), ("promo_amt", "促销费用(元)", 1800), False),
    "stock": ("成品库存", 900, True, ("stock_qty", "库存数量(台)", 60), ("stock_amt", "库存金额(元)", 1700), False),
    "purchase": ("采购入库", 1000, True, ("inbound_qty", "入库数量(件)", 80), ("inbound_amt", "入库金额(元)", 45), False),
    "production": ("生产产量", 900, True, ("output_qty", "产量(台)", 50), ("output_cost", "生产成本(元)", 1500), False),
    "shipment": ("物流发运", 1800, True, ("ship_qty", "发运数量(台)", 12), ("freight_amt", "运费(元)", 60), False),
    "transfer": ("调拨单", 500, True, ("transfer_qty", "调拨数量(台)", 20), ("transfer_amt", "调拨运费(元)", 40), False),
    "shortage": ("缺货记录", 400, True, ("shortage_qty", "缺货数量(台)", 5), None, False),
    "repair_ticket": ("售后工单", 2000, True, ("ticket_cnt", "工单数(单)", 0), ("repair_amt", "维修费用(元)", 150), True),
    "install_ticket": ("安装工单", 1800, True, ("ticket_cnt", "工单数(单)", 0), ("install_amt", "安装费用(元)", 120), True),
    "complaint": ("投诉记录", 500, True, ("ticket_cnt", "工单数(单)", 0), None, True),
    "spare_part": ("备件消耗", 1100, True, ("part_qty", "消耗数量(件)", 4), ("part_amt", "备件金额(元)", 85), False),
    "member": ("会员新增", 800, False, ("member_cnt", "新增会员数(人)", 6), None, False),
    "budget": ("预算目标", 16, True, None, ("budget_wan", "收入预算(万元)", 0), False),
}
REGIONS = ("华东", "华南", "华北", "西南")
LINES = ("冰箱", "空调", "洗衣机", "厨电")


def table_sql(code):
    """生成一张表的重建语句：数字序列与月份相乘得到行，各字段由表名与行号的 CRC32 决定。"""
    title, per_month, has_line, qty, amt, overtime = TABLES[code]
    name = PREFIX + code
    h = lambda salt: f"CRC32(CONCAT('{code}|{salt}|', m.stat_month, '|', n.n))"
    # 预算每月恰好覆盖 4 个区域与 4 条产品线；其余表按哈希分布，且各区域占比不同，避免汇总结果雷同。
    if code == "budget":
        region = f"ELT(1 + (n.n DIV 4) MOD 4, {', '.join(repr(r) for r in REGIONS)})"
        line = f"ELT(1 + n.n MOD 4, {', '.join(repr(x) for x in LINES)})"
    else:
        region = f"ELT(1 + FLOOR(POW({h('region')} MOD 1000 / 1000, 1.4) * 4), {', '.join(repr(r) for r in REGIONS)})"
        line = f"ELT(1 + FLOOR(POW({h('line')} MOD 1000 / 1000, 1.2) * 4), {', '.join(repr(x) for x in LINES)})"
    # 约 8% 的记录为作废，用来核对「全部数据集」规则是否真正生效；预算没有作废记录以外的差异，同样按此规则。
    status = f"IF({h('status')} MOD 100 < 8, '作废', '有效')" if code != "budget" else "'有效'"
    columns = ["id BIGINT NOT NULL COMMENT '记录编号'", "stat_month CHAR(7) NOT NULL COMMENT '统计月份'",
               "region VARCHAR(16) NOT NULL COMMENT '区域'"]
    values = ["ROW_NUMBER() OVER (ORDER BY m.stat_month, n.n)", "m.stat_month", region]
    if has_line:
        columns.append("product_line VARCHAR(16) NOT NULL COMMENT '产品线'")
        values.append(line)
    columns.append("data_status VARCHAR(8) NOT NULL COMMENT '数据状态'")
    values.append(status)
    if qty:
        columns.append(f"{qty[0]} INT NOT NULL COMMENT '{qty[1]}'")
        values.append("1" if qty[2] == 0 else f"1 + {h('qty')} MOD {qty[2] * 2}")
    if amt and code == "budget":
        columns.append(f"{amt[0]} DECIMAL(16,2) NOT NULL COMMENT '{amt[1]}'")
        values.append(f"ROUND(900 + {h('amt')} MOD 90000 / 100, 2)")
    elif amt:
        base = f"(1 + {h('qty')} MOD {max(qty[2], 1) * 2})"
        columns.append(f"{amt[0]} DECIMAL(16,2) NOT NULL COMMENT '{amt[1]}'")
        values.append(f"ROUND({base} * {amt[2]} * (80 + {h('amt')} MOD 41) / 100, 2)")
    if overtime:
        columns.append("is_overtime VARCHAR(2) NOT NULL COMMENT '是否超时(是/否)'")
        values.append(f"IF({h('overtime')} MOD 100 < 17, '是', '否')")
    return (f"DROP TABLE IF EXISTS {name};\n"
            f"CREATE TABLE {name} (\n  " + ",\n  ".join(columns) +
            f",\n  PRIMARY KEY (id), KEY idx_month (stat_month)) COMMENT='承载测试·{title}' DEFAULT CHARSET=utf8mb4;\n"
            f"INSERT INTO {name}\nSELECT {', '.join(values)}\nFROM tmp_cap_months m CROSS JOIN tmp_cap_numbers n WHERE n.n < {per_month};\n")


def run(sql):
    """经本机 SQL 工具在项目库执行，返回标准输出；出错时抛出异常。"""
    return subprocess.run([SQL, "mysql", DATABASE], input=sql, text=True, check=True, capture_output=True, timeout=110).stdout


def seed_sql(code):
    """单张表的完整脚本。临时表只在本次会话可见，因此各表可以并行装载。"""
    months = " UNION ALL ".join(f"SELECT '{m}' AS stat_month" for m in MONTHS)
    digits = "SELECT 0 d UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9"
    return ("SET NAMES utf8mb4;\n"
            f"CREATE TEMPORARY TABLE tmp_cap_months AS {months};\n"
            f"CREATE TEMPORARY TABLE tmp_cap_numbers AS SELECT a.d + 10*b.d + 100*c.d + 1000*e.d AS n FROM ({digits}) a CROSS JOIN ({digits}) b CROSS JOIN ({digits}) c CROSS JOIN ({digits}) e;\n"
            + table_sql(code) + f"SELECT COUNT(*) FROM {PREFIX}{code};\n")


def main():
    """默认不写库。--apply 时以 4 个并发装载，任一表行数不符即失败。"""
    if "--apply" not in sys.argv:
        for code, spec in TABLES.items():
            print(f"{PREFIX + code:32}{spec[0]:8}{spec[1] * len(MONTHS):>8}")
        print("合计", sum(s[1] for s in TABLES.values()) * len(MONTHS))
        return
    from concurrent.futures import ThreadPoolExecutor
    with ThreadPoolExecutor(4) as pool:
        for code, out in zip(TABLES, pool.map(lambda c: run(seed_sql(c)), TABLES)):
            rows, want = int(out.split()[-1]), TABLES[code][1] * len(MONTHS)
            if rows != want:
                raise SystemExit(f"FAIL {PREFIX + code} 行数 {rows}，应为 {want}")
            print(f"{PREFIX + code} {rows}")


if __name__ == "__main__":
    main()
