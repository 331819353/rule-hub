#!/usr/bin/env python3
"""Run the ticket workflow against a running local development server."""

import argparse
from contextlib import contextmanager
import subprocess
import json
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta, timezone
from http.cookiejar import CookieJar
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode, urlsplit
from urllib.request import HTTPCookieProcessor, ProxyHandler, Request, build_opener
from uuid import uuid4


ADMIN = "/api/v1/admin"
PARAMS = {"region": "east", "startDate": "2026-11-01", "endDateExclusive": "2026-11-08"}
PARAMETERS = [
    {"name": "region", "type": "string", "required": True, "enum": ["east", "west"]},
    {"name": "startDate", "type": "date", "required": True},
    {"name": "endDateExclusive", "type": "date", "required": True},
]
CONSTRAINTS = [{"left": "startDate", "operator": "lt", "right": "endDateExclusive"}]


def require(condition, label):
    if not condition:
        raise SystemExit(f"FAIL {label}")


def require_reason(response, reason, label):
    require(response["error"].get("details", {}).get("reason") == reason, label)


class Client:
    def __init__(self, base_url):
        self.base_url = base_url.rstrip("/")
        origin = urlsplit(self.base_url)
        if (
            origin.scheme not in ("http", "https")
            or origin.hostname not in ("localhost", "127.0.0.1", "::1")
            or origin.path or origin.query or origin.fragment or origin.username is not None
        ):
            raise SystemExit("Use a loopback HTTP origin for the local ticket smoke test.")
        self.browser = build_opener(ProxyHandler({}), HTTPCookieProcessor(CookieJar()))
        self.caller = build_opener(ProxyHandler({}))
        self.csrf = None

    def request(self, method, path, payload=None, *, status=200, error=None, token=None, key=None, extra_headers=None, timeout=10):
        admin = path.startswith(ADMIN + "/")
        headers = {"Accept": "application/json", **(extra_headers or {})}
        data = json.dumps(payload).encode() if payload is not None else None
        if data is not None:
            headers["Content-Type"] = "application/json"
        if admin and method != "GET":
            headers.update({"Origin": self.base_url, "X-CSRF-Token": self.csrf})
        if token:
            headers["Authorization"] = f"Bearer {token}"
        if key:
            headers["Idempotency-Key"] = key
        request = Request(self.base_url + path, data=data, headers=headers, method=method)
        try:
            response = (self.browser if admin else self.caller).open(request, timeout=timeout)
        except HTTPError as exc:
            response = exc
        except URLError as exc:
            raise SystemExit(f"FAIL could not reach the local development server ({exc.reason})") from None
        with response:
            actual = response.status
            response_headers = response.headers
            try:
                result = json.load(response)
            except ValueError:
                raise SystemExit(f"FAIL {method} {path} returned non-JSON status {actual}") from None
        problem = result.get("error", {})
        code = problem.get("code")
        require(actual == status and code == error,
                f"{method} {path} expected {status} {error or ''}, got {actual} {code or ''}"
                f" (request {result.get('requestId', 'unknown')}): {problem.get('message', '')}"
                f" {problem.get('details', '')}")
        id_field = "x-request-id" if "openapi" in result else "requestId"
        require(result.get(id_field) and result[id_field] == response_headers.get("X-Request-ID"),
                f"{method} {path} includes the request ID returned in the HTTP header")
        return result, response_headers

    def admin(self, method, path, payload=None, **kwargs):
        result, _ = self.request(method, ADMIN + path, payload, **kwargs)
        return result.get("data", result)

    def login(self, account="primary"):
        query = urlencode({"account": account, "returnTo": ADMIN + "/session"})
        session = self.admin("GET", "/auth/login?" + query)
        self.csrf = session["csrfToken"]
        return session


def check_source_test(client, path, payload, expected_status, secret):
    result = client.admin("POST", path, payload)
    require(result["status"] == expected_status, f"{path} connection test reports {expected_status}")
    require_connection_secrets_hidden(result, secret)


def require_connection_secrets_hidden(result, secret):
    serialized = json.dumps(result)
    secret_keys = ('"password"', '"credential"', '"credentialRef"', '"credentialId"', '"passwordRef"', '"secretRef"',
                   '"dsn"', '"connectionString"')
    require(secret not in serialized and not any(key in serialized for key in secret_keys),
            "connection metadata and diagnostics omit the password and secret references")


def result_tables(client, tenant):
    items = client.admin("GET", tenant + "/result-tables")["items"]
    return {table["tableId"]: table for table in items}


@contextmanager
def ephemeral_smoke_databases(client, tenant, suffix):
    details_db = f"rulehub_smoke_details_{suffix}"
    daily_db = f"rulehub_smoke_daily_{suffix}"
    details_user = f"smoke_details_{suffix}"
    daily_user = f"smoke_daily_{suffix}"
    details_pw = "ticket-details-local"
    daily_pw = "ticket-daily-local"
    setup_sql = f"""
CREATE ROLE {details_user} LOGIN PASSWORD '{details_pw}';
CREATE ROLE {daily_user} LOGIN PASSWORD '{daily_pw}';
CREATE DATABASE {details_db};
CREATE DATABASE {daily_db};
GRANT CONNECT ON DATABASE {details_db} TO {details_user};
GRANT CONNECT ON DATABASE {daily_db} TO {daily_user};
ALTER ROLE {details_user} SET default_transaction_read_only = on;
ALTER ROLE {daily_user} SET default_transaction_read_only = on;
\\connect {details_db}
CREATE SCHEMA fixture;
CREATE TABLE fixture.ticket_details (
    ticket_id text PRIMARY KEY,
    organization_id text NOT NULL,
    region_code text NOT NULL,
    created_at timestamptz NOT NULL,
    priority text NOT NULL,
    is_test boolean NOT NULL
);
INSERT INTO fixture.ticket_details VALUES
    ('T100', 'org_a', 'east', '2026-11-03 10:15:00+08', 'P1', false),
    ('T101', 'org_a', 'east', '2026-11-03 11:00:00+08', 'P2', false),
    ('T102', 'org_a', 'west', '2026-11-03 12:00:00+08', 'P1', false),
    ('T103', 'org_a', 'east', '2026-11-03 13:00:00+08', 'P1', true),
    ('T104', 'org_b', 'east', '2026-11-03 14:00:00+08', 'P1', false),
    ('T105', 'org_a', 'east', '2026-11-08 00:00:00+08', 'P1', false),
    ('T106', 'org_a', 'east', '2026-11-01 00:00:00+08', 'P2', false);
GRANT USAGE ON SCHEMA fixture TO {details_user};
GRANT SELECT ON fixture.ticket_details TO {details_user};
\\connect {daily_db}
CREATE SCHEMA fixture;
CREATE TABLE fixture.ticket_daily (
    stat_date date NOT NULL,
    organization_id text NOT NULL,
    area text NOT NULL,
    is_test boolean NOT NULL,
    ticket_count bigint NOT NULL CHECK (ticket_count > 0),
    PRIMARY KEY (stat_date, organization_id, area, is_test)
);
INSERT INTO fixture.ticket_daily VALUES
    ('2026-11-01', 'org_a', 'east', false, 1),
    ('2026-11-03', 'org_a', 'east', false, 2),
    ('2026-11-03', 'org_a', 'east', true, 1),
    ('2026-11-03', 'org_a', 'west', false, 1),
    ('2026-11-03', 'org_b', 'east', false, 1),
    ('2026-11-08', 'org_a', 'east', false, 1);
GRANT USAGE ON SCHEMA fixture TO {daily_user};
GRANT SELECT ON fixture.ticket_daily TO {daily_user};
"""
    subprocess.run(["docker", "compose", "exec", "-T", "postgres", "psql", "-v", "ON_ERROR_STOP=1", "-U", "postgres"],
                   input=setup_sql, text=True, check=True, stdout=subprocess.DEVNULL)
    try:
        sources = tenant + "/sources"
        host, port = "127.0.0.1", 55432
        probe = client.admin("POST", sources + "/test", {
            "connectorType": "postgresql", "host": host, "port": port,
            "database": details_db, "username": details_user, "password": details_pw,
        })
        if probe["status"] != "passed":
            host, port = "postgres", 5432
        details_settings = {"connectorType": "postgresql", "host": host, "port": port, "database": details_db, "username": details_user}
        daily_settings = {"connectorType": "postgresql", "host": host, "port": port, "database": daily_db, "username": daily_user}
        yield (details_settings, details_pw), (daily_settings, daily_pw)
    finally:
        cleanup_sql = f"""
DROP DATABASE IF EXISTS {details_db} WITH (FORCE);
DROP DATABASE IF EXISTS {daily_db} WITH (FORCE);
DROP ROLE IF EXISTS {details_user};
DROP ROLE IF EXISTS {daily_user};
"""
        subprocess.run(["docker", "compose", "exec", "-T", "postgres", "psql", "-U", "postgres"],
                       input=cleanup_sql, text=True, check=False, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def check_connection_settings(client, tenant, suffix, details_conn, daily_conn):
    sources = tenant + "/sources"
    settings, password = details_conn
    daily_settings, daily_password = daily_conn
    wrong_password = "invalid-local-fixture-password-" + suffix

    check_source_test(client, sources + "/test", {**settings, "password": password}, "passed", password)
    check_source_test(client, sources + "/test", {**settings, "password": wrong_password}, "failed", wrong_password)
    unresolved = "rulehub-source.invalid"
    check_source_test(client, sources + "/test", {**settings, "host": unresolved, "password": wrong_password},
                      "failed", wrong_password)

    tables_before = result_tables(client, tenant)
    name = f"工单数据库连接 {suffix}"
    created = client.admin("POST", sources, {"name": name, **settings, "password": password}, status=201)
    source_id = created["sourceId"]
    path = sources + "/" + source_id
    require(created["name"] == name, "saving creates a distinct connection")
    require_connection_secrets_hidden(created, password)
    check_source_test(client, path + "/test", {}, "passed", password)

    updated_name = f"已更新工单数据库连接 {suffix}"
    updated = client.admin("PATCH", path, {"name": updated_name, **settings, "password": ""})
    require(updated["sourceId"] == source_id and updated["name"] == updated_name,
            "editing keeps the connection identity and updates its name")
    require_connection_secrets_hidden(updated, password)
    check_source_test(client, path + "/test", {}, "passed", password)
    new_target = client.admin("PATCH", path, {"name": updated_name, **daily_settings},
                              status=400, error="INVALID_REQUEST")
    require(new_target["error"]["field"] == "/password", "a changed database requires an explicit credential")

    invalid_update = client.admin("PATCH", path, {"name": updated_name, **settings, "password": wrong_password})
    require_connection_secrets_hidden(invalid_update, wrong_password)
    check_source_test(client, path + "/test", {}, "failed", wrong_password)
    daily_update = client.admin("PATCH", path, {"name": updated_name, **daily_settings, "password": daily_password})
    require_connection_secrets_hidden(daily_update, daily_password)
    remote = client.admin("PATCH", path, {"name": updated_name, **daily_settings, "host": unresolved, "password": wrong_password})
    require("source.registerResults" in remote["capabilities"], "registered connections support result registration at their configured address")
    check_source_test(client, path + "/test", {}, "failed", wrong_password)
    client.admin("PATCH", path, {"name": updated_name, **daily_settings, "password": daily_password})
    client.admin("PATCH", path, {"name": updated_name, **daily_settings})
    check_source_test(client, path + "/test", {}, "passed", daily_password)

    detail = client.admin("GET", path)
    require(detail["name"] == updated_name and detail["credentialConfigured"]
            and all(detail[key] == value for key, value in daily_settings.items()),
            "connection detail retains the saved settings and reports configured credentials")
    require(all(key not in detail for key in ("datasetId", "tableId", "fields", "sortKeyFieldIds")),
            "connection detail leaves dataset and result-table configuration in their own endpoint")
    require_connection_secrets_hidden(detail, daily_password)
    listing = client.admin("GET", sources + "?" + urlencode({"name": updated_name}))["items"]
    require(any(item["sourceId"] == source_id and item["name"] == updated_name for item in listing),
            "connection listing reflects the updated name")
    require_connection_secrets_hidden(listing, daily_password)
    require(result_tables(client, tenant) == tables_before, "connection writes leave approved result tables intact")
    client.admin("GET", sources + "/catalog", status=404, error="RESOURCE_NOT_FOUND")
    client.admin("GET", path + "/tables", status=404, error="RESOURCE_NOT_FOUND")
    return source_id, {**settings, "password": password}


def scene(table_id, fields, *, daily=False):
    date_field = "stat_date" if daily else "created_at"
    region_field = "area" if daily else "region_code"
    bindings = [
        {**PARAMETERS[0], "fieldId": fields[region_field], "operator": "eq"},
        {**PARAMETERS[1], "fieldId": fields[date_field], "operator": "gte"},
        {**PARAMETERS[2], "fieldId": fields[date_field], "operator": "lt"},
    ]
    scope = {"tableId": table_id,
             "fixedFilter": {"fieldId": fields["is_test"], "operator": "eq", "value": False}}
    if not daily:
        for binding in bindings[1:]:
            binding["transform"] = "dateStartOfDay"
    columns = [(fields["stat_date"], "统计日期"), (fields["ticket_count"], "工单量")] if daily else [
        (fields["ticket_id"], "工单号"), (fields["priority"], "优先级"), ("derived_urgency", "紧急程度"),
    ]
    config = {
        "name": "每日工单量" if daily else "工单明细",
        "description": "工单样例冒烟",
        "analysisNotes": [{"title": "核对范围", "description": "排除测试工单，按业务日期过滤"}],
        "tags": ["工单"],
        "dataScope": scope,
        "parameterBindings": bindings,
        "parameterConstraints": CONSTRAINTS,
        "columns": [{"fieldId": field_id, "label": label, "visible": True} for field_id, label in columns],
        "derivedFields": [], "logicRules": [], "styleRules": [],
    }
    if not daily:
        config.update({
            "derivedFields": [{"fieldId": "derived_urgency", "alias": "urgency", "type": "string", "default": "normal"}],
            "logicRules": [{
                "ruleId": "logic_urgency", "name": "识别紧急工单", "enabled": True, "order": 1,
                "condition": {"fieldId": fields["priority"], "operator": "eq", "value": "P1"},
                "action": {"type": "setField", "fieldId": "derived_urgency", "value": "high"},
            }],
            "styleRules": [{
                "ruleId": "style_urgency", "name": "高亮紧急程度", "enabled": True, "order": 1,
                "condition": {"fieldId": "derived_urgency", "operator": "eq", "value": "high"},
                "action": {"type": "setCellStyle", "fieldId": "derived_urgency", "style": {"highlight": "warning"}},
            }],
        })
    return config


def create(client, collection, code, config):
    obj = client.admin("POST", collection, {"code": code, "config": config}, status=201)
    require(obj["draftRevision"] == 1 and obj["currentVersion"] is None, f"{code} starts as draft 1")
    return collection + "/" + code, obj["draftRevision"]


def save(client, path, revision, config):
    saved = client.admin("PUT", path + "/draft", {"draftRevision": revision, "config": config})
    require(saved["draftRevision"] == revision + 1, f"{path} advances the draft revision")
    return saved["draftRevision"]


def publish(client, path, revision, previous=None, *, retry=False):
    payload = {"draftRevision": revision, "expectedCurrentVersion": previous, "changeNote": "工单冒烟验收"}
    key = uuid4().hex
    endpoint = path + "/publish"
    if retry:
        with ThreadPoolExecutor(max_workers=2) as executor:
            first = executor.submit(client.admin, "POST", endpoint, payload, key=key)
            second = executor.submit(client.admin, "POST", endpoint, payload, key=key)
            published = first.result()
            require(second.result() == published, f"{path} returns the same version on overlapping retry")
        client.admin("POST", endpoint, payload, key=uuid4().hex, status=409, error="VERSION_CONFLICT")
    else:
        published = client.admin("POST", endpoint, payload, key=key)
    version = (previous or 0) + 1
    require(published["currentVersion"] == version, f"{path} advances the published version")
    return version


def issue(client, caller):
    expires = (datetime.now(timezone.utc) + timedelta(days=30)).isoformat(timespec="seconds")
    response, headers = client.request("POST", ADMIN + caller + "/tokens", {"expiresAt": expires}, status=201)
    require(headers.get("Cache-Control") == "no-store", "token issuance is uncached")
    return response["data"]


def ticket_ids(rows):
    return [row["data"]["ticketId"] for row in rows]


def daily_values(rows):
    return [(row["data"]["statDate"], row["data"]["ticketCount"]) for row in rows]


def check_temporary_sample(client, tenant, prefix, details_config, daily_config):
    details = client.admin("POST", tenant + "/scenes/preview", {"config": details_config, "params": PARAMS})
    require(ticket_ids(details["rows"]) == [prefix + ticket for ticket in ("T100", "T101", "T106")],
            f"{tenant} only reads its own synthetic detail rows")
    daily = client.admin("POST", tenant + "/scenes/preview", {"config": daily_config, "params": PARAMS})
    require(daily_values(daily["rows"]) == [("2026-11-01", 1), ("2026-11-03", 2)],
            f"{tenant} only reads its own synthetic aggregates")


def exchange_ticket(client, username, password):
    result, _ = client.request("POST", "/api/v1/auth/token", {"username": username, "password": password})
    token = result.get("accessToken", "")
    require(result.get("tokenType") == "Bearer" and token.startswith("rht_") and result.get("expiresIn", 0) > 0,
            "ticket exchange returns a short-lived Bearer rht_ ticket")
    return token


def query(client, path, token, payload, **kwargs):
    return client.request("POST", path, payload, token=token, **kwargs)[0]


def check_ownership(client, other, scope, suffix):
    user = other.admin("GET", "/session")["user"]
    require(user["role"] == "user", "secondary account is an ordinary user")
    code = "owner_scene_" + suffix
    object_path, _ = create(client, scope + "/scenes", code, {"name": "归属权限验证"})
    transfer = scope + "/owners/scenes/" + code
    other.admin("GET", object_path, status=404, error="RESOURCE_NOT_FOUND")
    other.admin("PUT", transfer, {"ownerId": user["userId"]}, status=403, error="FORBIDDEN")
    require(client.admin("PUT", transfer, {"ownerId": user["userId"]})["ownerId"] == user["userId"],
            "an administrator can transfer content")
    require(other.admin("GET", object_path)["ownerId"] == user["userId"], "recipient can manage the content")
    client.admin("PUT", transfer, {"ownerId": "user_support_a"})
    other.admin("GET", object_path, status=404, error="RESOURCE_NOT_FOUND")
    client.admin("DELETE", object_path)
    print("PASS account roles, ownership isolation and administrator transfers")


def check_registered_result(client, tenant, suffix, user_id, details_conn, daily_db):
    sources = tenant + "/sources"
    settings, password = details_conn
    connection = client.admin("POST", sources, {
        "name": "本地结果表验收 " + suffix, **settings, "password": password,
    }, status=201)
    source_id = connection["sourceId"]
    source = sources + "/" + source_id
    check_source_test(client, source + "/test", {}, "passed", password)
    registry = tenant + "/result-table-registrations"
    catalog = registry + "/catalog?" + urlencode({"sourceId": source_id})
    relation = {"schema": "fixture", "table": "ticket_details"}
    require(relation in client.admin("GET", catalog)["items"], "database catalog uses the saved connection")
    descriptor = client.admin("GET", catalog + "&" + urlencode(relation))
    require(descriptor["sortKeyColumnNames"] == ["ticket_id"] and descriptor["columns"],
            "PostgreSQL catalog supplies the real primary key and columns")
    registration = client.admin("POST", registry, {
        **relation, "name": "登记工单明细 " + suffix, "sourceId": source_id,
        "organizationColumn": "organization_id", "organizationIds": ["org_a"],
    }, status=201)
    reg_id = registration["tableId"]
    reg_path = registry + "/" + reg_id
    grant_path = reg_path + "/grants/member/" + user_id
    fields = {field["columnName"]: field["fieldId"] for field in registration["fields"]}
    field_values = tenant + "/result-tables/" + reg_id + "/values?"
    ticket_values = field_values + urlencode({"fieldId": fields["ticket_id"]})
    require(reg_id in result_tables(client, tenant), "the source owner inherits the registered scope")
    unassigned = Client(client.base_url)
    unassigned.login("secondary")
    unassigned.admin("GET", ticket_values, status=404, error="RESOURCE_NOT_FOUND")
    client.admin("DELETE", grant_path)
    client.admin("GET", ticket_values, status=404, error="RESOURCE_NOT_FOUND")
    require(reg_id not in result_tables(client, tenant), "explicit revocation overrides source ownership")
    config = scene(reg_id, fields)
    try_preview = tenant + "/scenes/preview"
    client.admin("POST", try_preview, {"config": config, "params": PARAMS}, status=403, error="FORBIDDEN")
    scope = {"organizationIds": ["org_a"],
             "usableFieldIds": [fields[key] for key in ("ticket_id", "is_test", "region_code", "created_at", "priority")],
             "readableFieldIds": [fields[key] for key in ("ticket_id", "priority")]}
    bad = client.admin("PUT", grant_path, {**scope, "organizationIds": ["org_b"]}, status=403, error="FORBIDDEN")
    require_reason(bad, "DATA_GRANT_OUT_OF_SCOPE", "grants cannot widen a registration's scope")
    client.admin("PUT", grant_path, scope)
    granted = result_tables(client, tenant)[reg_id]
    require(granted["sourceId"] == source_id and granted["name"] == registration["name"],
            "authorized registration appears in the normal scene picker")
    require({field["fieldId"] for field in granted["fields"]} == set(scope["usableFieldIds"] + scope["readableFieldIds"]),
            "the picker shows only granted fields")
    require(client.admin("GET", ticket_values)["values"] == ["T100", "T101", "T102", "T103", "T105", "T106"],
            "field values are distinct and restricted to the member's organization")
    region_values = field_values + urlencode({"fieldId": fields["region_code"]})
    client.admin("GET", region_values, status=404, error="RESOURCE_NOT_FOUND")
    scene_path, revision = create(client, tenant + "/scenes", "dynamic_" + suffix, config)
    preview = client.admin("POST", scene_path + "/preview", {"draftRevision": revision, "params": PARAMS})
    require(ticket_ids(preview["rows"]) == ["T100", "T101", "T106"], "real PostgreSQL rows honor organization, parameters and stable ordering")
    require(all(set(row["data"]) == {"ticketId", "priority", "urgency"} for row in preview["rows"]),
            "preview returns only authorized display fields")
    require(client.admin("POST", source + "/disable")["status"] == "disabled", "a registered connection can be disabled")
    require(reg_id not in result_tables(client, tenant), "disabled connection is hidden from the scene picker")
    client.admin("POST", scene_path + "/preview", {"draftRevision": revision, "params": PARAMS},
                 status=409, error="CONFIGURATION_UNAVAILABLE")
    require(client.admin("POST", source + "/enable")["status"] == "active", "the same registration can be enabled")
    client.admin("PATCH", source, {"database": daily_db, "password": password},
                 status=409, error="DEPENDENCY_CONFLICT")
    client.admin("PATCH", source, {"password": "invalid-registered-table-password"})
    client.admin("POST", scene_path + "/preview", {"draftRevision": revision, "params": PARAMS},
                 status=503, error="SOURCE_UNAVAILABLE")
    client.admin("PATCH", source, {"password": password})
    released = publish(client, scene_path, revision)
    published = client.admin("POST", scene_path + "/preview", {"version": released, "params": PARAMS})
    require(published["rows"] == preview["rows"], "published snapshot reads with the same registered connection")
    client.admin("DELETE", source, status=409, error="DEPENDENCY_CONFLICT")
    client.admin("DELETE", reg_path, status=409, error="DEPENDENCY_CONFLICT")
    client.admin("DELETE", grant_path)
    client.admin("GET", ticket_values, status=404, error="RESOURCE_NOT_FOUND")
    client.admin("POST", scene_path + "/preview", {"version": released, "params": PARAMS},
                 status=403, error="FORBIDDEN")
    require(reg_id not in result_tables(client, tenant), "revocation affects published preview and the picker")
    client.admin("DELETE", scene_path)
    client.admin("DELETE", reg_path)
    client.admin("DELETE", source)
    print("PASS saved PostgreSQL connection, result registration, scoped field values, preview, publication and revocation")


def run(base_url):
    client = Client(base_url)
    session = client.login()
    scope = session["contentScope"]
    tenant = "/records/" + scope
    suffix = uuid4().hex[:10]
    with ephemeral_smoke_databases(client, tenant, suffix) as (details_conn, daily_conn):
        run_with_databases(client, session, scope, tenant, suffix, details_conn, daily_conn)


def run_with_databases(client, session, scope, tenant, suffix, details_conn, daily_conn):
    sources = tenant + "/sources"
    registry = tenant + "/result-table-registrations"
    check_registered_result(client, tenant, suffix, session["user"]["userId"], details_conn, daily_conn[0]["database"])
    registered_source, _ = check_connection_settings(client, tenant, suffix, details_conn, daily_conn)

    details_src = client.admin("POST", sources, {"name": f"工单明细连接 {suffix}", **details_conn[0], "password": details_conn[1]}, status=201)["sourceId"]
    daily_src = client.admin("POST", sources, {"name": f"每日工单连接 {suffix}", **daily_conn[0], "password": daily_conn[1]}, status=201)["sourceId"]
    details_reg = client.admin("POST", registry, {
        "schema": "fixture", "table": "ticket_details", "name": f"工单明细 {suffix}", "sourceId": details_src,
        "organizationColumn": "organization_id", "organizationIds": ["org_a"],
    }, status=201)
    daily_reg = client.admin("POST", registry, {
        "schema": "fixture", "table": "ticket_daily", "name": f"每日工单量 {suffix}", "sourceId": daily_src,
        "organizationColumn": "organization_id", "organizationIds": ["org_a"],
    }, status=201)
    details_table_id = details_reg["tableId"]
    daily_table_id = daily_reg["tableId"]
    details_fields = {field["columnName"]: field["fieldId"] for field in details_reg["fields"]}
    daily_fields = {field["columnName"]: field["fieldId"] for field in daily_reg["fields"]}
    print("PASS database connections, credential replacement, unreachable hosts and independent result tables")

    # Workspace troubleshooting assistant is removed.
    client.admin("POST", tenant + "/assistant/contexts", {
        "pageInstanceId": uuid4().hex, "page": {"kind": "project"},
    }, status=404, error="RESOURCE_NOT_FOUND")

    details_code, daily_code, topic_code = [
        f"{code}_{suffix}" for code in ("ticket_list", "ticket_daily", "ticket_ops")
    ]
    details_config = scene(details_table_id, details_fields)
    daily_config = scene(daily_table_id, daily_fields, daily=True)
    details, details_rev = create(client, tenant + "/scenes", details_code, details_config)
    daily, daily_rev = create(client, tenant + "/scenes", daily_code, daily_config)
    details_config["description"] = "已保存业务日期与规则配置"
    details_rev = save(client, details, details_rev, details_config)
    preview = client.admin("POST", details + "/preview", {"draftRevision": details_rev, "params": PARAMS})
    require(ticket_ids(preview["rows"]) == ["T100", "T101", "T106"], "details preview matches the fixture")
    require([row["data"]["urgency"] for row in preview["rows"]] == ["high", "normal", "normal"],
            "detail logic runs in preview")
    require([hit["kind"] for hit in preview["rows"][0]["hits"]] == ["logic", "style"],
            "preview reports both rule hits")
    details_v = publish(client, details, details_rev, retry=True)
    daily_v = publish(client, daily, daily_rev)

    # Rule configuration publishes deterministically without precompiled JS scripts.
    rule_path = tenant + "/rule-configurations/" + details_code
    rule_draft = client.admin("GET", rule_path)
    rule_cfg = {
        "analysisUnitCode": details_code,
        "analysisUnitVersion": details_v,
        "agentLogicRules": [{
            "ruleId": "urgent_p1", "type": "aggregation", "name": "紧急工单提示", "weight": 80, "enabled": True,
            "instruction": "统计 P1 级别工单数量并标出优先级分布",
        }],
    }
    client.admin("POST", rule_path + "/execution-plan", {"config": rule_cfg}, status=404, error="RESOURCE_NOT_FOUND")
    rule_rev = save(client, rule_path, rule_draft["draftRevision"], rule_cfg)
    rule_v = publish(client, rule_path, rule_rev)

    topic_config = {
        "name": "工单运营",
        "description": "工单明细与每日工单量",
        "outputs": {"conclusions": True},
        "sections": [
            {"sectionCode": "details", "title": "工单明细", "sceneCode": details_code,
             "sceneVersion": rule_v, "ruleConfiguration": True},
            {"sectionCode": "daily", "title": "每日工单量", "sceneCode": daily_code, "sceneVersion": daily_v},
        ],
    }
    topic, topic_rev = create(client, tenant + "/topics", topic_code, topic_config)
    topic_preview = client.admin("POST", topic + "/preview", {"draftRevision": topic_rev, "params": PARAMS})
    require([item["sectionCode"] for item in topic_preview["sections"]] == ["details", "daily"],
            "topic preview returns both registered sources in section order")
    require(daily_values(topic_preview["sections"][1]["rows"]) == [("2026-11-01", 1), ("2026-11-03", 2)],
            "daily preview matches the fixture")
    topic_v = publish(client, topic, topic_rev)
    print("PASS saved draft, deterministic rule-configuration release, and conclusion-only topic release")

    blocked_scene = client.admin("DELETE", details, status=409, error="DEPENDENCY_CONFLICT")
    require(blocked_scene["error"]["details"]["dependents"], "scene deletion reports referencing resources")

    # External API uses long-lived username/password ticket exchange and SSE conclusions only.
    issued = client.admin("POST", "/api-keys", {
        "name": f"工单结论冒烟 {suffix}",
        "topics": [{"scope": scope, "code": topic_code, "outputTypes": ["conclusions"]}],
    }, status=201)
    key_id = issued["keyId"]
    username = issued["username"]
    password = issued["password"]
    require(username and password and issued.get("expiresAt") is None,
            "issued API key is long-lived with username and one-time password")
    client.request("POST", "/api/v1/auth/token", {"username": username, "password": "wrong-password-123"},
                   status=401, error="INVALID_CREDENTIALS")
    ticket = exchange_ticket(client, username, password)
    # Raw password is rejected on topic routes.
    client.request("GET", "/api/v1/topics", token=password, status=401, error="INVALID_TICKET")

    topic_api = f"/api/v1/topics/{topic_code}"
    discovered, _ = client.request("GET", "/api/v1/topics", token=ticket)
    matched = [item for item in discovered["items"] if item["topicCode"] == topic_code]
    require(len(matched) == 1 and matched[0]["outputs"] == {"conclusions": topic_v},
            "topic discovery exposes conclusions output only")
    contract, _ = client.request("GET", topic_api + f"/openapi.json?serviceVersion={topic_v}", token=ticket)
    require("/api/v1/auth/token" in contract["paths"]
            and topic_api + "/conclusions" in contract["paths"]
            and topic_api + "/rules" not in contract["paths"]
            and topic_api + "/data" not in contract["paths"],
            "OpenAPI contract exposes ticket exchange and conclusions endpoint only")
    conclusions_200 = contract["paths"][topic_api + "/conclusions"]["post"]["responses"]["200"]["content"]
    require("text/event-stream" in conclusions_200, "OpenAPI conclusions endpoint advertises SSE text/event-stream")
    params_doc, _ = client.request("GET", topic_api + f"/conclusions/parameters?serviceVersion={topic_v}", token=ticket)
    require(params_doc["serviceVersion"] == topic_v, "conclusions parameters report pinned service version")
    client.request("POST", topic_api + "/conclusions", {"params": PARAMS}, status=401, error="UNAUTHENTICATED")
    client.request("POST", topic_api + "/conclusions",
                   {"params": {**PARAMS, "endDateExclusive": PARAMS["startDate"]}},
                   token=ticket, status=400, error="INVALID_PARAMETERS")
    client.request("GET", topic_api + "/rules", token=ticket, status=404, error="RESOURCE_NOT_FOUND")
    client.request("POST", topic_api + "/data", {"params": PARAMS}, token=ticket, status=404, error="RESOURCE_NOT_FOUND")

    # Resetting password immediately invalidates previously exchanged tickets.
    rotated = client.admin("POST", f"/api-keys/{key_id}/reset-password", {})
    require(rotated["username"] == username and rotated["password"] and rotated["password"] != password,
            "reset-password rotates credential secret")
    client.request("GET", "/api/v1/topics", token=ticket, status=401, error="INVALID_TICKET")
    new_ticket = exchange_ticket(client, username, rotated["password"])
    client.request("GET", "/api/v1/topics", token=new_ticket)

    client.admin("DELETE", f"/api-keys/{key_id}")
    client.request("GET", "/api/v1/topics", token=new_ticket, status=401, error="INVALID_TICKET")
    client.request("POST", "/api/v1/auth/token", {"username": username, "password": rotated["password"]},
                   status=401, error="INVALID_CREDENTIALS")
    print("PASS long-lived ticket exchange, password reset, SSE conclusion OpenAPI, parameter validation and revocation")

    other = Client(client.base_url)
    other.login("secondary")
    other.admin("GET", details, status=404, error="RESOURCE_NOT_FOUND")
    source_path = tenant + "/sources/" + registered_source
    other.admin("DELETE", source_path, status=404, error="RESOURCE_NOT_FOUND")
    require("source.delete" in client.admin("GET", source_path)["capabilities"], "custom connection can be deleted")
    tables_before_deletion = result_tables(client, tenant)
    require(client.admin("POST", source_path + "/disable")["status"] == "disabled", "custom source can be disabled")
    require(client.admin("POST", source_path + "/enable")["status"] == "active", "custom source can be re-enabled")
    require(client.admin("DELETE", source_path)["sourceId"] == registered_source, "deletion identifies the removed connection")
    client.admin("GET", source_path, status=404, error="RESOURCE_NOT_FOUND")
    client.admin("POST", source_path + "/test", {}, status=404, error="RESOURCE_NOT_FOUND")
    client.admin("DELETE", source_path, status=404, error="RESOURCE_NOT_FOUND")
    require(all(item["sourceId"] != registered_source for item in client.admin("GET", tenant + "/sources")["items"]),
            "deleted connection no longer appears in the list")
    require(result_tables(client, tenant) == tables_before_deletion, "deleting a connection leaves independent result tables intact")
    print("PASS delete custom source and ownership isolation")
    check_ownership(client, other, tenant, suffix)
    for resource in (topic, rule_path, details, daily):
        client.admin("DELETE", resource)
        client.admin("GET", resource, status=404, error="RESOURCE_NOT_FOUND")
    for src in (details_src, daily_src):
        client.admin("DELETE", sources + "/" + src)
    print(f"PASS ownership isolation, resource lifecycle and publishing boundaries (sample {suffix})")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base-url", default="http://127.0.0.1:8080")
    run(parser.parse_args().base_url)
