#!/usr/bin/env python3
"""仅在 --database 指定的项目库装载 Rule Hub 方言对照表。已有数据不替换，不使用临时实例。"""
import argparse
from pathlib import Path
import re
import subprocess

TABLE = "rulehub_v3_metrics"
# 固定的边界输入。验收时从数据库重新查，预期结果由独立公式计算。
ROWS = [
    (1, "factory", "2026-10", "A", "line", 80, 100),
    (2, "factory", "2026-11", "A", "line", 100, 100),
    (3, "factory", "2026-10", "B", "line", 100, 100),
    (4, "factory", "2026-11", "B", "line", 90, 100),
    (5, "bank", "2026-11", "HQ", "parent", 150, 200),
    (6, "bank", "2026-11", "B1", "child", 70, 100),
    (7, "bank", "2026-11", "B2", "child", 80, 100),
    (8, "shop", "2026-W45", "web", "channel", 10, 50),
    (9, "shop", "2026-W46", "web", "channel", 11, 100),
    (10, "shop", "2026-W46", "empty", "channel", 0, 0),
    (11, "hospital", "2026-11", "D1", "ward", 10, 2),
    (12, "hospital", "2026-11", "D2", "ward", 90, 10),
]


def query(db, database, sql):
    """只通过已配置的运行器连接两个既有实例中的指定项目库。"""
    return subprocess.run([str(Path.home() / ".config/local-mock-db/sql"), db, database], input=sql + ";\n",
                          text=True, capture_output=True, check=True).stdout.strip()


def ensure(db, database):
    """先核对实际库、表及内容。仅初始化空表，任何不一致留给人工排查。"""
    if query(db, database, "SELECT DATABASE()").splitlines()[-1] != database:
        raise SystemExit("unexpected database")
    known = query(db, database, f"SELECT TABLE_NAME FROM information_schema.tables WHERE TABLE_SCHEMA='{database}' AND TABLE_NAME='{TABLE}'")
    if TABLE not in known.splitlines():
        key = " PRIMARY KEY" if db == "mysql" else ""
        suffix = '' if db == "mysql" else ' PRIMARY KEY(row_id) DISTRIBUTED BY HASH(row_id) BUCKETS 1 PROPERTIES("replication_num"="1")'
        query(db, database, f"""CREATE TABLE {TABLE} (
        row_id INT NOT NULL{key}, scenario VARCHAR(24) NOT NULL, period_key VARCHAR(12) NOT NULL,
        object_key VARCHAR(20) NOT NULL, item_kind VARCHAR(16) NOT NULL,
        actual_amt BIGINT NOT NULL, base_amt BIGINT NOT NULL){suffix}""")
    cols = "row_id,scenario,period_key,object_key,item_kind,actual_amt,base_amt"
    if query(db, database, f"SELECT COUNT(*) FROM {TABLE}").splitlines()[-1] == "0":
        query(db, database, f"INSERT INTO {TABLE} ({cols}) VALUES " + ",".join(repr(row) for row in ROWS))
    check = query(db, database, f"SELECT {cols} FROM {TABLE} ORDER BY row_id").splitlines()
    if check and check[0].startswith("row_id"):
        check = check[1:]
    if [row.split() for row in check] != [list(map(str, row)) for row in ROWS]:
        raise SystemExit(f"unexpected contents in {db} {database}.{TABLE}")
    print(db, database, TABLE, "verified", len(ROWS))


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--apply", action="store_true", required=True)
    parser.add_argument("--database", required=True, help="MySQL 与 StarRocks 中同名的项目库")
    database = parser.parse_args().database
    # 库名会写入 SQL 文本，只接受项目工具生成的命名格式，同时排除系统库。
    if not re.fullmatch(r"p_[a-z][a-z0-9_]*", database):
        parser.error("--database 须为 p_<项目>__<环境> 格式的项目库")
    for source in ("mysql", "starrocks"):
        ensure(source, database)
