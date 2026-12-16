#!/usr/bin/env python3
"""在已有的本机 Rule Hub 登记四个只读 HTTP 示例。复跑核验已登记的来源，不覆盖修改。"""

import argparse
import hashlib
import json
from pathlib import Path
import secrets
import subprocess

from smoke import Client, require

BASE = "http://127.0.0.1:8080/api/v1/local-demo/"


def examples():
    """列出请求契约。样例数据由四个接口实时查询共享 PostgreSQL，脚本只提供连接参数。"""
    yield dict(code="rulehub_http_stores", name="HTTP 示例 · 门店清单", method="GET",
               baseUrl=BASE + "stores", queryParams="region=", recordsPath="$")
    yield dict(code="rulehub_http_orders", name="HTTP 示例 · 订单明细", method="GET",
               baseUrl=BASE + "orders", queryParams="storeId=&status=", recordsPath="data.records",
               options=dict(nextCursorPath="page.next", cursorParameter="after",
                            pagination=dict(mode="cursor", sizeKey="size", size=12, key="orderId")))
    yield dict(code="rulehub_http_store_sales", name="HTTP 示例 · 门店销售汇总", method="POST",
               baseUrl=BASE + "store-sales", queryParams="region=", recordsPath="result.items",
               requestBody=json.dumps(dict(startDate="2026-10-01", endDate="2026-11-30")),
               options=dict(cursorParameter="page", pagination=dict(mode="page", sizeKey="size", size=2,
                            total="result.total", key="storeId", immutable=True, strict=True)))
    yield dict(code="rulehub_http_product_ranking", name="HTTP 示例 · 商品销售排行", method="POST",
               baseUrl=BASE + "product-ranking", queryParams="category=", recordsPath="rows",
               requestBody=json.dumps(dict(limit=5)), authType="standard", authHeader="X-API-Key")


def shared_query(sql):
    """仅调用已有的共享库运行器，失败时不回显 SQL、环境或凭据。"""
    runner = Path.home() / ".config/local-mock-db/sql"
    result = subprocess.run([runner, "pgvector"], input=sql, text=True, capture_output=True, timeout=30)
    require(result.returncode == 0, "shared PostgreSQL query")
    return result.stdout.split()


def ranking_key():
    """首次安装时生成独立随机密钥。共享库只额外保存验证摘要，令牌原文交给连接自身加密存储。"""
    key = secrets.token_urlsafe(32)
    digest = hashlib.sha256(key.encode()).hexdigest()
    result = shared_query(f"""INSERT INTO rulehub.rulehub_local_settings (name, value)
        VALUES ('http_demo_ranking_sha256', decode('{digest}', 'hex'))
        ON CONFLICT (name) DO NOTHING RETURNING 'inserted';""")
    require("inserted" in result, "ranking key already exists, refusing to replace it")
    return key


def check_example(client, base, config):
    """从保存的配置测试请求并完整扫描，核对总行数、字段登记和摘要脱敏。"""
    code = config["code"]
    path = f"{base}/sources/{code}"
    saved = client.admin("GET", path)
    require(saved["apiAuthorized"] and saved["status"] == "active" and
            saved["requestBodyConfigured"] == ("requestBody" in config) and
            all(saved.get(k) == config[k] for k in ("connectorType", "method", "authType", "baseUrl", "recordsPath")),
            code + " source settings")
    check = client.admin("POST", path + "/test", {})
    require(check["status"] == "passed" and check["request"].startswith(config["method"] + " " + config["baseUrl"]),
            code + " connection test")
    require(not {"requestBody", "headers", "token", "queryParams"}.intersection(saved), code + " hidden credentials")
    info = client.admin("GET", base + "/result-table-registrations/discover?sourceId=" + code)
    datasets = client.admin("GET", path + "/datasets")["items"]
    require(len(datasets) == 1 and len(datasets[0]["fields"]) == len(info["columns"]) > 0, code + " dataset")
    expected = {"rulehub_http_stores": 6, "rulehub_http_orders": 72, "rulehub_http_store_sales": 6,
                "rulehub_http_product_ranking": 5}
    require(info["rowCount"] == expected[code], code + " complete scan")
    print("PASS", code, saved["method"], info["rowCount"], "rows,", len(info["columns"]), "fields")


def main():
    """先检查本地管理员、基址授权、共享表和保留编码，全部通过后才按需新增，不删除任何对象。"""
    parser = argparse.ArgumentParser()
    parser.add_argument("--apply", action="store_true", help="register missing examples")
    args = parser.parse_args()
    client = Client("http://127.0.0.1:18080")
    session = client.login()
    require(session["httpApiEnabled"] and not session["haierIAMConfigured"] and session["user"]["role"] == "admin"
            and session["contentScope"] == "tenant_support_a", "local Rule Hub test profile")
    base = "/records/" + session["contentScope"]
    collection = base + "/sources"
    require("ready" in shared_query("""SELECT 'ready' WHERE current_database()='mock_data' AND current_user='mock_app'
        AND current_setting('server_version_num')::int / 10000=17
        AND EXISTS (SELECT FROM pg_extension WHERE extname='vector' AND extnamespace='public'::regnamespace)
        AND (SELECT count(*) FROM rulehub.rulehub_http_demo_stores)=6
        AND (SELECT count(*) FROM rulehub.rulehub_http_demo_orders)=72;"""), "shared demo schema")
    current = {s["sourceId"]: s for s in client.admin("GET", collection)["items"]}
    configs = [dict({"connectorType": "api", "authType": "none"}, **settings) for settings in examples()]
    for config in configs:
        code = config["code"]
        if code in current:
            require(all(current[code].get(k) == config[k] for k in ("connectorType", "method", "baseUrl", "name")),
                    "reserved code in use: " + code)
        else:
            require(args.apply, "missing source " + code)
        probe = client.admin("POST", collection + "/test-base-url", {"baseUrl": config["baseUrl"]})
        status = 401 if config["authType"] == "standard" else 204
        require(probe["reachable"] and probe["httpStatus"] == status, code + " base URL")
    for config in configs:
        if config["code"] not in current:
            if config["authType"] == "standard":
                config["token"] = ranking_key()
            client.admin("POST", collection, config, status=201)
            config.pop("token", None)
        check_example(client, base, config)


if __name__ == "__main__":
    main()
