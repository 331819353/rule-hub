#!/usr/bin/env python3
"""为依赖 RULEHUB_E2E_DATA 的浏览器用例准备数据，并在结束后清理。

只使用已运行的本机应用和共享 MySQL 中的项目表 rulehub_e2e_events，不启动数据库，也不新增数据源。

    python3 -B scripts/browser_fixture.py --prepare   建表、登记并输出 RULEHUB_E2E_DATA 的内容
    python3 -B scripts/browser_fixture.py --cleanup   删除用例留下的对象和本次登记，保留数据表供复跑
"""
import json
import subprocess
import sys
from datetime import datetime, timedelta
from pathlib import Path

from smoke import Client, require

SQL = Path.home() / ".config/local-mock-db/sql"
SOURCE = "rulehub_v3_mysql"
TABLE = "rulehub_e2e_events"
NAME = "浏览器验收事件"
CODE = "ds_rulehub_e2e_events"
ROW_COUNT = 12004
FIELDS = {
    "id": "BIGINT NOT NULL PRIMARY KEY", "org_code": "VARCHAR(20) NOT NULL", "label": "VARCHAR(90)",
    "day_value": "DATE", "event_at": "TIMESTAMP NULL", "alternate_event_at": "DATETIME", "display_day": "VARCHAR(45)",
    "amount": "DECIMAL(20,4)", "active": "BOOLEAN", "active_flag": "BIGINT", "lookup_code": "VARCHAR(12)",
}
# 一万行之后的特殊记录：大小写、含逗号的文本、空金额，以及属于其他组织的 12003。
SPECIAL = {
    1: {"label": "华东"},
    11999: {"text_day": "2026-12-01", "time": "23:59:59"},
    12000: {"label": "East, Inc.", "day": "2026-11-29", "amount": "1234.125"},
    12001: {"label": "WEST", "day": "2026-11-29", "time": "00:00:01", "amount": "1235.500"},
    12002: {"label": "east", "day": "2026-11-30", "amount": None},
    12003: {"label": "East, Inc.", "day": "2026-11-29", "amount": "1234.125"},
    12004: {"label": "EAST", "day": "2026-11-29", "amount": "1234.500"},
}
# 用例按固定编码建立的参数与主题。准备前要求不存在，清理时才能确认是用例所建。
PARAMETERS = {
    "operation_day", "event_day", "operation_time", "local_event_time", "exact_label", "label_code", "selected_labels",
    "excluded_label_codes", "lookup_choice", "min_amount", "enabled", "ownership_parameter", "inventory_label",
    "inventory_day", "binding_scope", "unused_scope",
}
TOPICS = {"ownership_admin", "ownership_member"}
MEMBER = "user_support_b"


def run_sql(statement):
    """用本机既有客户端在共享 MySQL 中执行语句，返回以制表符分隔的结果行。"""
    done = subprocess.run([str(SQL), "mysql"], input=statement, text=True, capture_output=True)
    require(done.returncode == 0, "mysql: " + done.stderr.strip()[-400:])
    return [line.split("\t") for line in done.stdout.splitlines()]


def records():
    """逐行生成固定内容。event_at 为 UTC 时刻，对应东八区的业务时间。"""
    def quote(value):
        return "NULL" if value is None else "'" + str(value).replace("'", "''") + "'"

    for n in range(1, ROW_COUNT + 1):
        row = {"label": "padding", "day": "2026-11-28", "time": "00:00:00", "amount": "1", **SPECIAL.get(n, {})}
        local = datetime.fromisoformat(row["day"] + " " + row["time"])
        values = [n, "hidden" if n == 12003 else "visible", row["label"], row["day"], local - timedelta(hours=8), local,
                  row.get("text_day", row["day"]), row["amount"], 1 - n % 2, 1 - n % 2, f"C-{n % 103:03d}"]
        yield "(" + ",".join(quote(v) for v in values) + ")"


def ensure_table():
    """首次运行时建表并写入。已有内容行数相符则沿用；不符时停止，不覆盖。"""
    columns = ", ".join(f"{name} {kind}" for name, kind in FIELDS.items())
    count = f"SELECT COUNT(*) FROM {TABLE};"
    found = int(run_sql(f"CREATE TABLE IF NOT EXISTS {TABLE} ({columns}) DEFAULT CHARSET=utf8mb4;\n{count}")[-1][0])
    if not found:
        rows = list(records())
        batches = [f"INSERT INTO {TABLE} VALUES " + ",".join(rows[i:i + 1000]) + ";" for i in range(0, len(rows), 1000)]
        found = int(run_sql("SET time_zone='+00:00';\nSTART TRANSACTION;\n" + "\n".join(batches) + "\nCOMMIT;\n" + count)[-1][0])
    require(found == ROW_COUNT, f"{TABLE} 应有 {ROW_COUNT} 行，实际 {found} 行")


def connect():
    """登录本机管理员。只接受测试登录的本机实例。"""
    client = Client("http://127.0.0.1:18080")
    session = client.login()
    require(not session.get("haierIAMConfigured") and session["user"]["role"] == "admin", "local test profile")
    return client, session, "/records/" + session["contentScope"]


def registrations(client, base):
    """返回指向专用表的登记。以来源和物理表名确认，不按显示名称猜测。"""
    return [x for x in client.admin("GET", base + "/result-table-registrations")["items"]
            if x["sourceId"] == SOURCE and x["table"] == TABLE]


def catalog_datasets(client, base):
    """返回由本脚本建立的目录数据集，以固定编码确认。"""
    return [x for x in client.admin("GET", base + "/result-tables")["items"] if x.get("assetCode") == CODE]


def prepare():
    """登记专用表并授权管理员只读 visible 组织，输出用例需要的编号。"""
    ensure_table()
    client, session, base = connect()
    clash = {x["code"] for x in client.admin("GET", base + "/parameter-assets")["items"]} & PARAMETERS
    clash |= {x["code"] for x in client.admin("GET", base + "/topics")["items"]} & TOPICS
    require(not clash, "已有同名编码，请先执行 --cleanup 或改名：" + "、".join(sorted(clash)))
    require(not registrations(client, base), "已有登记，请先执行 --cleanup")
    registry = base + "/result-table-registrations"
    catalog = client.admin("GET", registry + "/catalog?sourceId=" + SOURCE)["items"]
    target = next((x for x in catalog if x["table"] == TABLE), None)
    require(target, "数据源目录中没有 " + TABLE)
    entry = client.admin("POST", registry, {
        "sourceId": SOURCE, "name": NAME, "schema": target["schema"], "table": TABLE,
        "organizationColumn": "org_code", "organizationIds": ["visible", "hidden"],
        "fields": [{"columnName": name, "alias": name} for name in FIELDS],
    }, status=201)
    ids = [field["fieldId"] for field in entry["fields"]]
    client.admin("PUT", f"{registry}/{entry['tableId']}/grants/member/{session['user']['userId']}",
                 {"organizationIds": ["visible"], "usableFieldIds": ids, "readableFieldIds": ids})
    # 页面只能选择数据集目录中的数据集，因此在登记之上再建一份直取数据集，字段名沿用列名。
    client.admin("POST", base + "/datasets", {"spec": {
        "kind": "base", "code": CODE, "name": NAME, "parent": entry["tableId"], "category": "浏览器验收",
        "description": "仅供浏览器用例使用，用后由 browser_fixture.py --cleanup 删除。",
        "fields": [{"id": field["fieldId"], "name": field["alias"]} for field in entry["fields"]],
    }}, status=201)
    dataset = catalog_datasets(client, base)[0]
    print(json.dumps({"tenantId": session["contentScope"], "tableId": dataset["tableId"],
                      "fields": {field["columnName"]: field["fieldId"] for field in dataset["fields"]}}))


def cleanup():
    """依次删除引用专用表的主题与单元、固定编码的参数和登记，并确认普通账号仍是普通用户。"""
    client, _, base = connect()
    registered = {x["tableId"] for x in registrations(client, base)}
    datasets = {x["tableId"] for x in catalog_datasets(client, base)}
    tables = registered | datasets
    units = set()
    for item in client.admin("GET", base + "/scenes")["items"]:
        config = client.admin("GET", base + "/scenes/" + item["code"])["config"]
        if any(d.get("tableId") in tables for d in config.get("datasets") or []):
            units.add(item["code"])
    topics = []
    for item in client.admin("GET", base + "/topics")["items"]:
        sections = client.admin("GET", base + "/topics/" + item["code"])["config"].get("sections") or []
        if item["code"] in TOPICS or any(x.get("sceneCode") in units for x in sections):
            topics.append(item["code"])
    for code in topics:
        client.admin("DELETE", base + "/topics/" + code)
    for code in units:
        client.admin("DELETE", base + "/scenes/" + code)
    parameters = [x for x in client.admin("GET", base + "/parameter-assets")["items"] if x["code"] in PARAMETERS]
    for item in parameters:
        client.admin("DELETE", base + "/parameter-assets/" + item["parameterId"])
    for table in datasets:
        client.admin("DELETE", base + "/datasets/" + table)
    for table in registered:
        client.admin("DELETE", base + "/result-table-registrations/" + table)
    if client.admin("GET", "/users/" + MEMBER)["role"] != "user":
        client.admin("POST", f"/users/{MEMBER}/role", {"role": "user"})
    print(f"已清理 {len(topics)} 个主题、{len(units)} 个单元、{len(parameters)} 个参数、{len(datasets)} 个数据集、{len(registered)} 个登记", file=sys.stderr)


if __name__ == "__main__":
    actions = {"--prepare": prepare, "--cleanup": cleanup}
    require(len(sys.argv) == 2 and sys.argv[1] in actions, "用法：browser_fixture.py --prepare | --cleanup")
    actions[sys.argv[1]]()
