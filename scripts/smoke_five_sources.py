#!/usr/bin/env python3
"""核对现有 PostgreSQL、Redis 和三个业务库。仅调用本机工具和已登记数据源，不启动服务。"""
import os
import re
import subprocess
from pathlib import Path

from shared_pilots import CROSS, local_pilot
from smoke import ADMIN, require


def check_platform():
    """只读检查平台库身份、Schema、扩展和共享 Redis，不输出连接设置。"""
    tools = Path.home() / ".config/local-mock-db"
    # 只读取项目 Schema 名。校验为单个标识符后，核对相同 Schema 中的管理会话表。
    schema = os.environ.get("RULEHUB_DB_SCHEMA")
    if schema is None:
        settings = Path(__file__).resolve().parents[1] / ".env"
        schema = next((line.split("=", 1)[1].strip() for line in settings.read_text().splitlines()
                       if line.startswith("RULEHUB_DB_SCHEMA=")), "")
    require(re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]{0,62}", schema), "project schema")
    sql = f"""SELECT 'rulehub_ready' WHERE current_database() = 'mock_data' AND current_user = 'mock_app'
        AND current_setting('server_version_num')::int / 10000 = 17
        AND to_regclass(format('%I.rulehub_sessions', '{schema}')) IS NOT NULL
        AND EXISTS (SELECT FROM pg_extension WHERE extname='vector' AND extnamespace='public'::regnamespace);"""
    pg = subprocess.run([tools / "sql", "pgvector"], input=sql, text=True, capture_output=True, timeout=120)
    require(pg.returncode == 0 and "rulehub_ready" in pg.stdout.split(), "shared PostgreSQL 17 and configured project schema")
    redis = subprocess.run([tools / "redis", "PING"], text=True, capture_output=True, timeout=10)
    require(redis.returncode == 0 and redis.stdout.strip() == "PONG", "shared Redis")
    print("PASS shared PostgreSQL 17 + pgvector and Redis")


def check_business(client, base):
    """检查每个预留连接的目标，再逐表用当前授权查询已发布版本的实际样本。"""
    sources = base + "/sources"
    registered = {s["sourceId"]: s for s in client.admin("GET", sources)["items"]}
    targets = [("oracle", 1521, "FREEPDB1", "MOCK_APP"), ("mysql", 3306, "mock_data", "mock_app"),
               ("starrocks", 9030, "mock_data", "mock_app")]
    for kind, port, database, user in targets:
        code = "rulehub_v3_" + kind
        src = registered.get(code, {})
        require((src.get("connectorType"), src.get("host"), src.get("port"), src.get("database"), src.get("username"))
                == (kind, "mock-" + kind, port, database, user), "shared " + kind + " identity")
        require(client.admin("POST", sources + "/" + code + "/test", {})["status"] == "passed", kind)
    for code, count in (("rulehub_v3_retail", 2), ("rulehub_v3_budget", 3), (CROSS, 2)):
        path = base + "/scenes/" + code
        cfg = client.admin("GET", path + "/versions/1")["config"]
        require(len(cfg["datasets"]) == count and cfg["name"].startswith("本机验收"), "local pilot")
        for dataset in cfg["datasets"]:
            sample = client.admin("POST", path + "/preview", dict(version=1, datasetId=dataset["datasetId"],
                                                                  params={}, limit=3), timeout=30)
            require(0 < len(sample["rows"]) <= 3 and sample["columns"], "authorized sample")
        print("PASS", code, count, "datasets")


def check_cache(client, base):
    """相同样本预览应命中 Redis。正式报告独立取数，不能复用样本缓存。"""
    path = ADMIN + base + "/topics/" + CROSS
    args = dict(version=1, params={}, limit=3)
    first, headers = client.request("POST", path + "/preview", args)
    second, again = client.request("POST", path + "/preview", args)
    require(headers.get("X-RuleHub-Cache") in ("MISS", "HIT") and again.get("X-RuleHub-Cache") == "HIT"
            and first["data"]["sections"] == second["data"]["sections"], "Redis sample replay")
    result, headers = client.request("POST", path + "/effect-preview", dict(version=1, params={}))
    rows = result["data"]["topicConclusion"]["sections"][0]["rows"]
    require(headers.get("X-RuleHub-Cache") is None and rows[0][3] == "8.33天", "live compiled report")
    print("PASS shared sample cache HIT and uncached report")


def main():
    """只在已初始化的本机试点运行，缺少连接或版本时立即报告。"""
    check_platform()
    client, base, _ = local_pilot()
    check_business(client, base)
    check_cache(client, base)


if __name__ == "__main__":
    main()
