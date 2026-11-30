"""Synthetic records and disposable services for the five-source regression."""

import json
import os
import re
import subprocess
import threading
import time
from contextlib import contextmanager
from datetime import date, datetime, timedelta, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.error import URLError
from urllib.parse import parse_qs, urlsplit
from urllib.request import ProxyHandler, build_opener


ROOT = Path(__file__).resolve().parents[1]
ROW_COUNT = 12004
FILLER = {"label": "padding", "day_value": "2026-11-28", "time": "00:00:00", "amount": "1"}
SPECIAL = {
    1: {"label": "华东"},
    11999: {"text_day_override": "2026-12-01", "time": "23:59:59"},
    12000: {"label": "East, Inc.", "day_value": "2026-11-29", "amount": "1234.125"},
    12001: {"label": "WEST", "day_value": "2026-11-29", "time": "00:00:01", "amount": "1235.500"},
    12002: {"label": "east", "day_value": "2026-11-30", "amount": None},
    12003: {"label": "East, Inc.", "day_value": "2026-11-29", "amount": "1234.125"},
    12004: {"label": "EAST", "day_value": "2026-11-29", "amount": "1234.500"},
}
FIELDS = {
    "id": "integer",
    "org_code": "string",
    "label": "string",
    "day_value": "date",
    "event_at": "timestamp",
    "alternate_event_at": "timestamp",
    "display_day": "string",
    "amount": "decimal",
    "active": "boolean",
    "active_flag": "integer",
    "lookup_code": "string",
}
API_TOKEN = "five-sources-http-fixture"
DB_PASSWORD = "FiveSourcesFixture_93"
READER = "rulehub_reader"
DB_NAME = "rulehub_qa"

# Pin the multi-platform manifests used for this regression.
IMAGES = {
    "postgresql": "pgvector/pgvector@sha256:b513c48566e4777cd3370451400000c78eda6a08131d68f4c31d4a76f27bd8fd",
    "oracle": "gvenzl/oracle-free@sha256:cebd977833411a42170777d8e9ccf616a028a2bb137ae96498354ab6c7510268",
    "mysql": "mysql@sha256:8c233bad33d520a7aae1c1e619c3a9775f4a1ba2d463d692fada04ec7f40be00",
    "starrocks": "starrocks/allin1-ubuntu@sha256:9e529a11d3cfa878cf95b025376bb7cce06db56a9e3854537a33a52c7af568a4",
}
PORTS = {"postgresql": 5432, "oracle": 1521, "mysql": 3306, "starrocks": 9030}
STARROCKS_SCHEMA = f"""
CREATE DATABASE IF NOT EXISTS {DB_NAME};
USE {DB_NAME};
CREATE TABLE IF NOT EXISTS events (
    id BIGINT NOT NULL, org_code VARCHAR(20) NOT NULL, label VARCHAR(90),
    day_value DATE, event_at DATETIME, alternate_event_at DATETIME, display_day VARCHAR(45), amount DECIMAL(20,4), active BOOLEAN, active_flag BIGINT,
    lookup_code VARCHAR(12)
) PRIMARY KEY(id) DISTRIBUTED BY HASH(id) BUCKETS 1 PROPERTIES ('replication_num'='1');
"""


def command(args, *, stdin=None, timeout=60, check=True):
    result = subprocess.run(args, input=stdin, text=True, capture_output=True, timeout=timeout, cwd=ROOT)
    if check and result.returncode:
        raise RuntimeError(f"{args[0]} {args[1]} failed\n{result.stdout.strip()}\n{result.stderr.strip()}")
    return result


def wait_for(label, ready, timeout=120):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if ready():
            return
        time.sleep(1)
    raise RuntimeError(f"{label} did not become ready within {timeout} seconds")


@contextmanager
def database_containers(prefix, kinds=IMAGES):
    options = {
        "postgresql": ["-e", f"POSTGRES_PASSWORD={DB_PASSWORD}", "-e", f"POSTGRES_DB={DB_NAME}"],
        "oracle": ["-e", f"ORACLE_PASSWORD={DB_PASSWORD}"],
        "mysql": ["-e", f"MYSQL_ROOT_PASSWORD={DB_PASSWORD}", "-e", f"MYSQL_DATABASE={DB_NAME}"],
        "starrocks": ["--ulimit", "nofile=65536:65536"],
    }
    names = {}
    try:
        for kind in kinds:
            name = f"{prefix}-{kind}"
            print(f"Starting {kind} fixture", flush=True)
            command(["docker", "create", "--name", name, "-p", f"127.0.0.1::{PORTS[kind]}", "-e", "TZ=UTC", *options[kind], IMAGES[kind]], timeout=900)
            names[kind] = name
            command(["docker", "start", name])
        yield names
    except BaseException:
        for name in names.values():
            logs = command(["docker", "logs", "--tail", "15", name], check=False)
            print(f"Last container logs for {name}\n{logs.stdout}{logs.stderr}", flush=True)
        raise
    finally:
        if names:
            result = command(["docker", "rm", "-f", "-v", *names.values()], check=False)
            if result.returncode:
                print(f"Could not remove all fixture containers\n{result.stderr.strip()}", flush=True)


def sql_command(kind, name):
    base = ["docker", "exec", "-i"]
    if kind == "postgresql":
        return base + ["-e", f"PGPASSWORD={DB_PASSWORD}", name, "psql", "-h", "127.0.0.1", "-U", "postgres",
                       "-d", DB_NAME, "-qAt", "-v", "ON_ERROR_STOP=1"]
    if kind == "oracle":
        return base + ["-e", "NLS_LANG=AMERICAN_AMERICA.AL32UTF8", name, "sqlplus", "-L", "-s", "/", "as", "sysdba"]
    if kind == "mysql":
        return base + ["-e", f"MYSQL_PWD={DB_PASSWORD}", name, "mysql", "--default-character-set=utf8mb4", "-B", "-h", "127.0.0.1", "-uroot", DB_NAME]
    return base + [name, "mysql", "--default-character-set=utf8mb4", "-B", "-h", "127.0.0.1", "-P9030", "-uroot"]


def ready_database(kind, name):
    statement = "SELECT 1;\n"
    args = sql_command(kind, name)
    if kind == "oracle":
        # SYS can select from DUAL in the mounted PDB before it allows writes.
        args = args[:-3] + [f"system/{DB_PASSWORD}@//127.0.0.1:1521/FREEPDB1"]
        statement = "WHENEVER SQLERROR EXIT SQL.SQLCODE\nSELECT 1 FROM DUAL;\nEXIT\n"
    if kind == "starrocks":
        statement = "SHOW BACKENDS;\n"
    try:
        result = command(args, stdin=statement, timeout=5, check=False)
    except subprocess.TimeoutExpired:
        return False
    if result.returncode:
        return False
    if kind == "starrocks":
        if not result.stdout.strip():
            return False
        columns, *values = [line.split("\t") for line in result.stdout.splitlines()]
        return "Alive" in columns and any(row[columns.index("Alive")] == "true" for row in values)
    return "1" in result.stdout.split()


def create_starrocks_table(name):
    result = command(sql_command("starrocks", name), stdin=STARROCKS_SCHEMA, timeout=20, check=False)
    if result.returncode == 0:
        return True
    # The backend can report Alive before the first disk report reaches the frontend.
    if "Current available backends: [], backends without enough disk space:" in result.stderr:
        return False
    raise RuntimeError(f"StarRocks fixture table setup failed\n{result.stderr.strip()}")


def sql_literal(value):
    return "NULL" if value is None else "'" + value.replace("'", "''") + "'"


def display_day(kind, row):
    day = row.get("text_day_override", row.get("day_value", FILLER["day_value"]))
    layout = {"postgresql": "%Y-%m-%d", "oracle": "%d/%m/%Y", "mysql": "%m.%d.%Y", "starrocks": "%Y%m%d"}
    if kind == "api":
        return day + "T" + row.get("time", FILLER["time"]) + "Z"
    return date.fromisoformat(day).strftime(layout[kind])


def fixture_sql(kind):
    table = "FIXTURE_OWNER.events" if kind == "oracle" else "events"
    integer = "NUMBER(12,0)" if kind == "oracle" else "BIGINT"
    varchar = "VARCHAR2" if kind == "oracle" else "VARCHAR"
    timestamp = {"postgresql": "TIMESTAMPTZ", "oracle": "TIMESTAMP", "mysql": "TIMESTAMP", "starrocks": "DATETIME"}[kind]
    alternate_timestamp = {"postgresql": "TIMESTAMP", "oracle": "TIMESTAMP WITH TIME ZONE",
                           "mysql": "DATETIME", "starrocks": "DATETIME"}[kind]
    declarations = (f"id {integer} NOT NULL, org_code {varchar}(20) NOT NULL, label {varchar}(90), "
                    f"day_value DATE, event_at {timestamp}, alternate_event_at {alternate_timestamp}, "
                    f"display_day {varchar}(45), amount DECIMAL(20,4), active BOOLEAN, "
                    f"active_flag {integer}, lookup_code {varchar}(12)")

    def expression(key, field=None):
        overrides = []
        for number, row in SPECIAL.items():
            if key == "event_at":
                value = row.get("day_value", FILLER["day_value"]) + " " + row.get("time", FILLER["time"])
            elif key == "display_day":
                value = display_day(kind, row)
            elif key in row:
                value = row[key]
            else:
                continue
            overrides.append(f"WHEN {number} THEN {sql_literal(value)}")
        if key == "event_at":
            default = FILLER["day_value"] + " " + FILLER["time"]
        else:
            default = display_day(kind, FILLER) if key == "display_day" else FILLER[key]
        value = "CASE n " + " ".join(overrides) + f" ELSE {sql_literal(default)} END"
        if key == "day_value" and kind == "oracle":
            return f"TO_DATE({value}, 'YYYY-MM-DD')"
        return f"CAST({value} AS {field})" if field else value

    source = {
        "postgresql": f"generate_series(1, {ROW_COUNT}) AS numbers(n)",
        "oracle": f"(SELECT LEVEL AS n FROM DUAL CONNECT BY LEVEL <= {ROW_COUNT}) numbers",
        "mysql": "numbers",
        "starrocks": f"(SELECT generate_series AS n FROM TABLE(generate_series(1, {ROW_COUNT}))) numbers",
    }[kind]
    wall_clock = expression("event_at")
    event_at, alternate_event_at = {
        "postgresql": (f"CAST(({wall_clock}) || '+08:00' AS TIMESTAMPTZ)", f"CAST({wall_clock} AS TIMESTAMP)"),
        "oracle": (f"TO_TIMESTAMP({wall_clock}, 'YYYY-MM-DD HH24:MI:SS')",
                   f"TO_TIMESTAMP_TZ(({wall_clock}) || ' +08:00', 'YYYY-MM-DD HH24:MI:SS TZH:TZM')"),
        "mysql": (f"CONVERT_TZ(CAST({wall_clock} AS DATETIME), '+08:00', '+00:00')", f"CAST({wall_clock} AS DATETIME)"),
        "starrocks": (f"CAST({wall_clock} AS DATETIME)", f"CAST({wall_clock} AS DATETIME)"),
    }[kind]
    lookup = {
        "postgresql": "'C-' || LPAD(CAST(MOD(n, 103) AS TEXT), 3, '0')",
        "oracle": "'C-' || TO_CHAR(MOD(n, 103), 'FM000')",
        "mysql": "CONCAT('C-', LPAD(CAST(MOD(n, 103) AS CHAR), 3, '0'))",
        "starrocks": "CONCAT('C-', LPAD(CAST(MOD(n, 103) AS VARCHAR), 3, '0'))",
    }[kind]
    select = ("SELECT n, CASE WHEN n=12003 THEN 'hidden' ELSE 'visible' END, " + expression("label") + ", " +
              expression("day_value", "DATE") + f", {event_at}, {alternate_event_at}, " +
              expression("display_day") + ", " + expression("amount", "DECIMAL(20,4)") +
              f", CASE WHEN MOD(n, 2)=0 THEN TRUE ELSE FALSE END, 1 - MOD(n, 2), {lookup} FROM {source};")
    if kind == "starrocks":
        return (f"USE {DB_NAME};\nINSERT INTO events\n{select}\n"
                f"CREATE USER '{READER}'@'%' IDENTIFIED BY '{DB_PASSWORD}';\n"
                f"GRANT SELECT ON ALL TABLES IN DATABASE {DB_NAME} TO USER '{READER}'@'%';\n")
    ddl = f"CREATE TABLE {table} ({declarations}, PRIMARY KEY(id));\n"
    if kind == "oracle":
        return ("WHENEVER SQLERROR EXIT SQL.SQLCODE\nALTER SESSION SET CONTAINER=FREEPDB1;\n"
                f'CREATE USER FIXTURE_OWNER IDENTIFIED BY "{DB_PASSWORD}" DEFAULT TABLESPACE USERS QUOTA 32M ON USERS;\n'
                f'CREATE USER {READER} IDENTIFIED BY "{DB_PASSWORD}";\nGRANT CREATE SESSION TO {READER};\n'
                f"{ddl}INSERT INTO {table}\n{select}\nGRANT SELECT ON {table} TO {READER};\nCOMMIT;\nEXIT\n")
    if kind == "mysql":
        return (f"SET SESSION time_zone='+00:00';\nSET SESSION cte_max_recursion_depth={ROW_COUNT + 1};\n{ddl}INSERT INTO events\n"
                f"WITH RECURSIVE numbers(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM numbers WHERE n<{ROW_COUNT})\n{select}\n"
                f"CREATE USER '{READER}'@'%' IDENTIFIED BY '{DB_PASSWORD}';\nGRANT SELECT ON {DB_NAME}.events TO '{READER}'@'%';\n")
    return (f"{ddl}INSERT INTO events\n{select}\nCREATE ROLE {READER} LOGIN PASSWORD '{DB_PASSWORD}';\n"
            f"ALTER ROLE {READER} SET default_transaction_read_only = on;\nGRANT SELECT ON events TO {READER};\n")


def provision(names):
    ports = {}
    for kind, name in names.items():
        wait_for(f"{kind} fixture", lambda: ready_database(kind, name), timeout=180)
        if kind == "starrocks":
            wait_for("StarRocks fixture table placement", lambda: create_starrocks_table(name), timeout=90)
        command(sql_command(kind, name), stdin=fixture_sql(kind), timeout=90)
        address = command(["docker", "port", name, f"{PORTS[kind]}/tcp"]).stdout.strip()
        if not re.fullmatch(r"127\.0\.0\.1:[0-9]+", address):
            raise RuntimeError(f"{kind} fixture must publish a loopback IPv4 port")
        ports[kind] = int(address.rsplit(":", 1)[1])
    return ports


def api_record(number):
    row = {**FILLER, **SPECIAL.get(number, {})}
    local = f"{row['day_value']}T{row['time']}"
    instant = datetime.fromisoformat(local + "+08:00")
    wire = {11999: instant.astimezone(timezone.utc).isoformat().replace("+00:00", "Z"),
            12001: instant.astimezone(timezone(timedelta(hours=-5))).isoformat(),
            12004: instant.isoformat()}.get(number, local)
    return {"id": number, "org_code": "hidden" if number == 12003 else "visible", "label": row["label"],
            "day_value": row["day_value"], "event_at": wire, "alternate_event_at": local, "amount": row["amount"],
            "active": number % 2 == 0, "active_flag": 1 - number % 2, "display_day": display_day("api", row),
            "lookup_code": f"C-{number % 103:03d}"}


@contextmanager
def api_fixture():
    pages = {}
    cursor = ""
    for start in range(0, ROW_COUNT, 3000):
        end = min(start + 3000, ROW_COUNT)
        next_cursor = f"offset={end}&scope=fixture" if end in (3000, 9000) else end
        if end == ROW_COUNT:
            next_cursor = None
        data = {"result": {"records": [api_record(n) for n in range(start + 1, end + 1)]}, "page": {"next": next_cursor}}
        pages[cursor] = json.dumps(data, separators=(",", ":"), ensure_ascii=False).encode()
        cursor = str(next_cursor)

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            target = urlsplit(self.path)
            query = parse_qs(target.query)
            if target.path != "/v1/events":
                self.send_error(404)
                return
            if self.headers.get("Authorization") != "Bearer " + API_TOKEN or self.headers.get("X-Fixture") != "five-sources":
                self.send_error(401)
                return
            cursor = query.get("after", [""])
            if set(query) - {"after"} or len(cursor) != 1 or cursor[0] not in pages:
                self.send_error(400)
                return
            body = pages[cursor[0]]
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, *_):
            pass

    with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            yield server.server_address[1]
        finally:
            server.shutdown()
            thread.join()


@contextmanager
def platform_fixture(directory, binary, ports, api_port=None, overrides=None):
    log_path = directory / "platform.log"
    env = {key: value for key, value in os.environ.items() if not key.startswith(("RULEHUB_", "HAIER_IAM_"))}
    env.update(RULEHUB_LOCAL_MODE="1", RULEHUB_PORT="0", RULEHUB_CONNECTION_KEY_FILE=str(directory / "connection.key"),
               RULEHUB_DATABASE_URL=f"postgres://postgres:{DB_PASSWORD}@127.0.0.1:{ports['postgresql']}/{DB_NAME}?sslmode=disable")
    if api_port is not None:
        env["RULEHUB_ALLOWED_API_ORIGINS"] = f"http://127.0.0.1:{api_port}"
    env.update(overrides or {})
    with log_path.open("w") as log, subprocess.Popen([str(binary)], cwd=ROOT, env=env, stdout=log, stderr=subprocess.STDOUT) as process:
        opener = build_opener(ProxyHandler({}))
        url = None

        def ready():
            nonlocal url
            if process.poll() is not None:
                raise RuntimeError("the local Rule Hub process exited")
            match = re.search(r"address=(127\.0\.0\.1:\d+)", log_path.read_text())
            if not match:
                return False
            url = "http://" + match[1]
            try:
                with opener.open(url + "/healthz", timeout=2) as response:
                    return json.load(response).get("status") == "ready"
            except (URLError, TimeoutError, ValueError):
                return False

        try:
            wait_for("Rule Hub", ready, timeout=20)
            yield url
        except BaseException:
            print(f"Rule Hub log\n{log_path.read_text().strip()}", flush=True)
            raise
        finally:
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=8)
                except subprocess.TimeoutExpired:
                    process.kill()
