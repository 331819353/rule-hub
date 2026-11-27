#!/usr/bin/env python3
"""Run the ticket workflow against a running local development server."""

import argparse
import copy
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

    def request(self, method, path, payload=None, *, status=200, error=None, token=None, key=None):
        admin = path.startswith(ADMIN + "/")
        headers = {"Accept": "application/json"}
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
            response = (self.browser if admin else self.caller).open(request, timeout=10)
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
        code = result.get("error", {}).get("code")
        require(actual == status and code == error,
                f"{method} {path} expected {status} {error or ''}, got {actual} {code or ''}"
                f" (request {result.get('requestId', 'unknown')})")
        require(result.get("requestId"), f"{method} {path} includes a request ID")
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


def check_connection_settings(client, tenant, suffix):
    sources = tenant + "/sources"
    existing = client.admin("GET", sources + "/src_ticket_details")
    daily = client.admin("GET", sources + "/src_ticket_daily")
    keys = ("connectorType", "host", "port", "database", "username")
    settings = {key: existing[key] for key in keys}
    daily_settings = {key: daily[key] for key in keys}
    password = "ticket-details-local"
    daily_password = "ticket-daily-local"
    wrong_password = "invalid-local-fixture-password-" + suffix
    require(settings["connectorType"] == "postgresql" and settings["database"] == "rulehub_ticket_details",
            "pre-provisioned source has its local database connection settings")
    require_connection_secrets_hidden(existing, password)
    require_connection_secrets_hidden(daily, daily_password)
    check_source_test(client, sources + "/src_ticket_details/test", {}, "passed", password)
    check_source_test(client, sources + "/src_ticket_daily/test", {}, "passed", daily_password)

    check_source_test(client, sources + "/test", {**settings, "password": password}, "passed", password)
    check_source_test(client, sources + "/test", {**settings, "password": wrong_password}, "failed", wrong_password)
    remote = client.admin("POST", sources + "/test", {**settings, "host": "192.0.2.1", "password": password},
                          status=403, error="FORBIDDEN")
    require_reason(remote, "TARGET_NOT_APPROVED", "external database host is rejected before its connection test")
    require_connection_secrets_hidden(remote, password)

    tables_before = result_tables(client, tenant)
    name = f"工单数据库连接 {suffix}"
    created = client.admin("POST", sources, {"name": name, **settings, "password": password}, status=201)
    source_id = created["sourceId"]
    path = sources + "/" + source_id
    require(source_id != "src_ticket_details" and created["name"] == name, "saving creates a distinct connection")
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
    client.admin("PATCH", path, {"name": updated_name, **daily_settings, "host": "192.0.2.1", "password": daily_password})
    remote = client.admin("POST", path + "/test", {}, status=403, error="FORBIDDEN")
    require_reason(remote, "TARGET_NOT_APPROVED", "a saved external target is denied before dialing")
    require_connection_secrets_hidden(remote, daily_password)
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
        scope["businessTimeZone"] = "Asia/Shanghai"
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


def query(client, path, token, payload, **kwargs):
    return client.request("POST", path, payload, token=token, **kwargs)[0]


def check_assistant(client, tenant, code, revision, config):
    path = tenant + "/assistant/contexts"
    context = client.admin("POST", path, {
        "pageInstanceId": uuid4().hex, "page": {"kind": "scene", "mode": "edit", "resourceCode": code, "tab": "logic"},
        "draftRevision": revision,
    }, status=201)
    path += "/" + context["contextId"]
    form = {"config": config, "formRevision": 1}
    request = Request(client.base_url + ADMIN + path + "/runs",
                      data=json.dumps({"prompt": "把 P1 和 P2 都标为紧急，紧急程度列用红色", "form": form}).encode(),
                      headers={"Accept": "text/event-stream", "Content-Type": "application/json",
                               "Origin": client.base_url, "X-CSRF-Token": client.csrf}, method="POST")
    with client.browser.open(request, timeout=10) as response:
        require(response.headers.get_content_type() == "text/event-stream", "assistant streams events")
        events = [line.splitlines() for line in response.read().decode().strip().split("\n\n")]
    require([event[0] for event in events] == ["event: started", "event: text", "event: proposal", "event: done"],
            "assistant produces an ordered result")
    proposal = json.loads(events[2][1].removeprefix("data: "))
    proposal_path = path + "/proposals/" + proposal["proposalId"]
    trial = client.admin("POST", proposal_path + "/preview", {"form": form, "params": PARAMS})["preview"]
    require(ticket_ids(trial["rows"]) == ["T100", "T101", "T106"]
            and all(row["data"]["urgency"] == "high" and row["style"]["cells"]["urgency"]["highlight"] == "critical" for row in trial["rows"]),
            "assistant preview reuses the same rule engine and applies both changes")
    client.admin("POST", proposal_path + "/apply", {"form": {**form, "formRevision": 2}}, status=409,
                 error="ASSISTANT_PROPOSAL_STALE")
    proposed = client.admin("POST", proposal_path + "/apply", {"form": form})["config"]
    require(proposed["logicRules"][0]["condition"]["operator"] == "in", "assistant can fill a validated configuration")
    saved = client.admin("GET", tenant + "/scenes/" + code)
    require(saved["draftRevision"] == revision and saved["config"]["logicRules"][0]["condition"]["operator"] == "eq",
            "assistant apply does not persist a draft")
    print("PASS assistant context, streamed proposal, preview, apply and stale form rejection")


def check_workspace_admin(client, other, suffix):
    workspace_id = "tenant_smoke_members"
    tenant = "/tenants/" + workspace_id
    known = client.admin("GET", "/tenants")["items"]
    record = next((entry for entry in known if entry["tenantId"] == workspace_id), None)
    if record is None:
        client.admin("POST", "/tenants", {"code": workspace_id, "name": "成员流程验证", "administratorUserId": "user_support_a"}, status=201)
    elif record["status"] == "frozen":
        client.admin("POST", tenant + "/resume")
    invitation = {"invitee": {"issuer": "rulehub-local", "subject": "secondary"}, "role": "user",
                  "expiresAt": (datetime.now(timezone.utc) + timedelta(days=1)).isoformat()}
    invite = client.admin("POST", tenant + "/invitations", invitation, status=201)
    accept = "/invitations/" + invite["invitationId"] + "/accept"
    client.admin("POST", accept, status=403, error="FORBIDDEN")
    require(other.admin("POST", accept)["role"] == "user", "invited subject accepts with the requested role")
    require(other.admin("POST", accept)["tenantId"] == workspace_id, "accepting the same invitation is idempotent")
    scene_path, _ = create(client, tenant + "/scenes", "member_scene_" + suffix, {"name": "权限验证场景"})
    other.admin("GET", scene_path, status=404, error="RESOURCE_NOT_FOUND")
    member = tenant + "/members/user_support_b"
    grant = scene_path + "/grants/user_support_b"
    client.admin("PUT", grant, {"access": "read"})
    require(other.admin("GET", scene_path)["code"] == "member_scene_" + suffix, "object read grant takes effect")
    other.admin("DELETE", scene_path, status=403, error="FORBIDDEN")
    client.admin("PATCH", member, {"status": "disabled"})
    other.admin("GET", scene_path, status=404, error="RESOURCE_NOT_FOUND")
    client.admin("PATCH", member, {"status": "active"})
    other.admin("GET", scene_path)
    client.admin("DELETE", member)
    other.admin("GET", scene_path, status=404, error="RESOURCE_NOT_FOUND")
    require(client.admin("GET", scene_path + "/grants")["items"] == [], "removing a member clears their object grants")
    client.admin("PATCH", tenant + "/members/user_support_a", {"role": "user"}, status=409, error="LAST_ADMIN_REQUIRED")
    client.admin("DELETE", scene_path)
    client.admin("GET", scene_path, status=404, error="RESOURCE_NOT_FOUND")
    require(client.admin("POST", tenant + "/freeze")["status"] == "frozen", "platform admin can freeze a workspace")
    client.admin("GET", tenant + "/scenes", status=403, error="FORBIDDEN")
    require(client.admin("POST", tenant + "/resume")["status"] == "formal", "platform admin can restore a workspace")
    client.admin("GET", tenant + "/scenes")
    client.admin("POST", tenant + "/freeze")
    print("PASS platform tenant lifecycle, invitations, member permissions and scene deletion")


def check_registered_result(client, tenant, suffix, user_id):
    sources = tenant + "/sources"
    existing = client.admin("GET", sources + "/src_ticket_details")
    settings = {key: existing[key] for key in ("connectorType", "host", "port", "database", "username")}
    password = "ticket-details-local"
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
    client.admin("GET", ticket_values, status=404, error="RESOURCE_NOT_FOUND")
    require(reg_id not in result_tables(client, tenant), "registered results are not offered before a data grant")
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
    client.admin("PATCH", source, {"database": "rulehub_ticket_daily", "password": password},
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
    tenant = "/tenants/" + session["tenantId"]
    require(client.admin("GET", tenant)["status"] == "formal", "primary fixture tenant is formal")
    suffix = uuid4().hex[:10]
    check_registered_result(client, tenant, suffix, session["user"]["userId"])
    registered_source, connection = check_connection_settings(client, tenant, suffix)
    tables = result_tables(client, tenant)
    details_fields = {field["columnName"]: field["fieldId"] for field in tables["tbl_ticket_list"]["fields"]}
    daily_fields = {field["columnName"]: field["fieldId"] for field in tables["tbl_ticket_daily"]["fields"]}
    print("PASS database connections, credential replacement, pre-dial rejection and independent result tables")

    details_code, daily_code, topic_code, rule_code, data_code = [
        f"{code}_{suffix}" for code in ("ticket_list", "ticket_daily", "ticket_ops", "ticket_rules", "ticket_data")
    ]
    details_config = scene("tbl_ticket_list", details_fields)
    daily_config = scene("tbl_ticket_daily", daily_fields, daily=True)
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
    check_assistant(client, tenant, details_code, details_rev, details_config)
    details_v = publish(client, details, details_rev, retry=True)
    daily_v = publish(client, daily, daily_rev)

    topic_config = {"name": "工单运营", "description": "工单明细与每日工单量", "sections": [
        {"sectionCode": "details", "title": "工单明细", "sceneCode": details_code, "sceneVersion": details_v},
        {"sectionCode": "daily", "title": "每日工单量", "sceneCode": daily_code, "sceneVersion": daily_v},
    ]}
    topic, topic_rev = create(client, tenant + "/topics", topic_code, topic_config)
    topic_preview = client.admin("POST", topic + "/preview", {"draftRevision": topic_rev, "params": PARAMS})
    require([item["sectionCode"] for item in topic_preview["sections"]] == ["details", "daily"],
            "topic preview returns both registered sources in section order")
    require(daily_values(topic_preview["sections"][1]["rows"]) == [("2026-11-01", 1), ("2026-11-03", 2)],
            "daily preview matches the fixture")
    topic_v = publish(client, topic, topic_rev)
    print("PASS saved draft, preview rules, both scene releases and ordered topic release")

    rule_config = {"name": "工单规则服务", "description": "公开工单规则", "scenes": [{
        "sceneCode": details_code, "sceneVersion": details_v, "publicRuleIds": ["logic_urgency", "style_urgency"],
    }], "parameters": PARAMETERS, "parameterConstraints": CONSTRAINTS}
    rules, rules_rev = create(client, tenant + "/rule-services", rule_code, rule_config)
    rules_v = publish(client, rules, rules_rev)

    data_config = {"name": "工单数据服务", "description": "公开工单主题", "topicCode": topic_code,
                   "topicVersion": topic_v, "parameters": PARAMETERS, "parameterConstraints": CONSTRAINTS,
                   "sections": [{"sectionCode": section, "publicFieldIds": [col["fieldId"] for col in config["columns"]]}
                                for section, config in (("details", details_config), ("daily", daily_config))]}
    service, service_rev = create(client, tenant + "/data-services", data_code, data_config)
    service_v = publish(client, service, service_rev)
    blocked_scene = client.admin("DELETE", details, status=409, error="DEPENDENCY_CONFLICT")
    require(blocked_scene["error"]["details"]["dependents"], "scene deletion reports referencing resources")
    client.admin("DELETE", topic, status=409, error="DEPENDENCY_CONFLICT")
    caller = tenant + "/callers/" + client.admin("POST", tenant + "/callers", {"name": f"工单冒烟 {suffix}"}, status=201)["callerId"]
    for table, fields in (("tbl_ticket_list", details_fields), ("tbl_ticket_daily", daily_fields)):
        grant = {"organizationIds": ["org_a"], "usableFieldIds": list(fields.values()), "readableFieldIds": list(fields.values())}
        client.admin("PUT", caller + "/data-grants/" + table, grant)
    detail_grant = caller + "/data-grants/tbl_ticket_list"
    invalid_grant = client.admin("PUT", detail_grant, {"organizationIds": ["org_a"],
                                 "usableFieldIds": list(daily_fields.values()),
                                 "readableFieldIds": list(details_fields.values())}, status=403, error="FORBIDDEN")
    require_reason(invalid_grant, "DATA_GRANT_OUT_OF_SCOPE", "fields from another result table cannot be granted on details")
    invalid_grant = client.admin("PUT", detail_grant, {"organizationIds": ["org_b"],
                                 "usableFieldIds": list(details_fields.values()),
                                 "readableFieldIds": list(details_fields.values())}, status=403, error="FORBIDDEN")
    require_reason(invalid_grant, "DATA_GRANT_OUT_OF_SCOPE", "the result table grant only permits the tenant's organization")
    client.admin("PUT", caller + "/grants/ruleService/" + rule_code, {})
    client.admin("PUT", caller + "/grants/dataService/" + data_code, {})
    old = issue(client, caller)
    listed = client.admin("GET", caller + "/tokens")["items"]
    require(any(item["tokenId"] == old["tokenId"] for item in listed) and all("token" not in item for item in listed),
            "token listing exposes metadata only")

    rule_path = f"/api/v1/rule-services/{rule_code}/scenes"
    search, _ = client.request("GET", rule_path + "?" + urlencode({"tag": "工单"}), token=old["token"])
    require(search["serviceVersion"] == rules_v and [item["sceneCode"] for item in search["items"]] == [details_code],
            "rule service finds the published scene")
    rule_result = query(client, f"{rule_path}/{details_code}/rules", old["token"], {"params": PARAMS})
    require(rule_result["appliedParams"] == PARAMS and rule_result["logicRules"][0]["condition"]["field"] == "priority"
            and rule_result["styleRules"][0]["action"]["field"] == "urgency", "public rules use field aliases")

    data_path = f"/api/v1/data-services/{data_code}/topics/{topic_code}/query"
    first_payload = {"params": PARAMS, "page": {"limit": 2}}
    query(client, data_path, None, first_payload, status=401, error="UNAUTHENTICATED")
    client.admin("POST", service + "/disable")
    query(client, data_path, old["token"], first_payload, status=404, error="RESOURCE_NOT_FOUND")
    client.admin("POST", service + "/enable")
    first = query(client, data_path, old["token"], first_payload)
    require(first["serviceVersion"] == service_v and first["topicVersion"] == topic_v
            and [item["sectionCode"] for item in first["sections"]] == ["details", "daily"],
            "external query uses published topic and section order")
    details_page, daily_page = first["sections"]
    require(ticket_ids(details_page["rows"]) == ["T100", "T101"] and details_page["nextCursor"], "details page one")
    require(daily_values(daily_page["rows"]) == [("2026-11-01", 1), ("2026-11-03", 2)] and daily_page["nextCursor"] is None,
            "daily page completes at the expected values")
    require(details_page["rows"][0]["style"] == {"cells": {"urgency": {"highlight": "warning"}}},
            "external result applies the published style")
    continuation = {"params": PARAMS, "page": {"sectionCode": "details", "cursor": details_page["nextCursor"]}}
    west = query(client, data_path, old["token"], {"params": {**PARAMS, "region": "west"}})
    require(ticket_ids(west["sections"][0]["rows"]) == ["T102"]
            and daily_values(west["sections"][1]["rows"]) == [("2026-11-03", 1)], "region maps to both sources")
    query(client, data_path, old["token"], {"params": {**PARAMS, "endDateExclusive": "2026-11-01"}},
          status=400, error="INVALID_PARAMETERS")
    query(client, data_path, old["token"], {**continuation, "params": {**PARAMS, "region": "west"}},
          status=409, error="CURSOR_MISMATCH")
    logs = client.admin("GET", tenant + "/call-logs?" + urlencode({"requestId": first["requestId"]}))["items"]
    require(len(logs) == 1 and logs[0]["serviceVersion"] == service_v and logs[0]["rowCount"] == 4
            and not any(key in logs[0] for key in ("params", "token", "rows")),
            "external request logs capture version and row count without query material")
    print(f"PASS rules, filtered data, pagination, validation and call logs (request {first['requestId']})")

    replacement = issue(client, caller)
    details_v2_config = copy.deepcopy(details_config)
    details_v2_config["logicRules"][0]["condition"].update({"operator": "in", "value": ["P1", "P2"]})
    details_v2_config["styleRules"][0]["action"]["style"]["highlight"] = "critical"
    details_rev = save(client, details, details_rev, details_v2_config)
    topic_config["sections"][0]["sceneVersion"] = publish(client, details, details_rev, details_v)
    topic_rev = save(client, topic, topic_rev, topic_config)
    data_config["topicVersion"] = publish(client, topic, topic_rev, topic_v)
    service_rev = save(client, service, service_rev, data_config)
    service_v2 = publish(client, service, service_rev, service_v)
    new_first = query(client, data_path, replacement["token"], first_payload)
    require(new_first["serviceVersion"] == service_v2 and new_first["sections"][0]["rows"][1]["style"] ==
            {"cells": {"urgency": {"highlight": "critical"}}}, "new request uses new dependent versions")
    second = query(client, data_path, replacement["token"], continuation)
    last = second["sections"][0]
    require(second["serviceVersion"] == service_v and second["topicVersion"] == topic_v
            and last["sceneVersion"] == details_v and last["nextCursor"] is None
            and ticket_ids(last["rows"]) == ["T106"] and last["rows"][0]["data"]["urgency"] == "normal",
            "replacement token resumes the original version and cursor")
    expected_rows = [{"data": row["data"], "style": row["style"]} for row in preview["rows"]]
    require(details_page["rows"] + last["rows"] == expected_rows, "public pages match the preview data and styles")

    token_path = caller + "/tokens/" + old["tokenId"]
    revoked = client.admin("DELETE", token_path)
    require(client.admin("DELETE", token_path) == revoked, "revocation is idempotent")
    query(client, data_path, old["token"], continuation, status=401, error="UNAUTHENTICATED")
    client.admin("DELETE", detail_grant)
    query(client, data_path, replacement["token"], continuation, status=403, error="FORBIDDEN")
    client.admin("DELETE", caller + "/tokens/" + replacement["tokenId"])
    print(f"PASS fixed version on continuation, token rotation and immediate revocation (request {second['requestId']})")

    other = Client(base_url)
    other_session = other.login("secondary")
    other.admin("GET", details, status=404, error="RESOURCE_NOT_FOUND")
    primary_temp = "/tenants/" + next(item["tenantId"] for item in session["tenants"] if item["status"] == "temporary")
    temporary_sources = primary_temp + "/sources"
    existing_temporary = client.admin("GET", temporary_sources + "/src_ticket_details")
    require(existing_temporary["sourceId"] == "src_ticket_details"
            and client.admin("POST", temporary_sources + "/src_ticket_details/test", {})["status"] == "passed",
            "a temporary tenant can read and test its built-in source")
    for method, path, payload in (
        ("POST", temporary_sources, {"name": "临时登记", **connection}),
        ("PATCH", temporary_sources + "/src_ticket_details", {"name": "临时重命名", **connection}),
    ):
        denied = client.admin(method, path, payload, status=403, error="FORBIDDEN")
        require_reason(denied, "FORMAL_TENANT_REQUIRED", "temporary tenants cannot register or edit sources")
    client.admin("GET", temporary_sources + "/" + registered_source, status=404, error="RESOURCE_NOT_FOUND")
    source_path = tenant + "/sources/" + registered_source
    other.admin("DELETE", source_path, status=404, error="RESOURCE_NOT_FOUND")
    denied = client.admin("DELETE", temporary_sources + "/src_ticket_details", status=403, error="FORBIDDEN")
    require_reason(denied, "FORMAL_TENANT_REQUIRED", "temporary tenant cannot delete its sample source")
    preset = tenant + "/sources/src_ticket_details"
    require("source.delete" not in client.admin("GET", preset)["capabilities"], "built-in source has no deletion capability")
    denied = client.admin("DELETE", preset, status=403, error="FORBIDDEN")
    require_reason(denied, "PLATFORM_MANAGED_SOURCE", "built-in source is protected against deletion")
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
    print("PASS delete custom source, tenant isolation and built-in source protection")
    temporary_config = scene("tbl_ticket_list", details_fields)
    check_temporary_sample(client, primary_temp, "LA-", temporary_config, daily_config)
    other_tenant = "/tenants/" + other_session["tenantId"]
    require(other.admin("GET", other_tenant)["status"] == "temporary", "secondary account has an isolated temporary tenant")
    check_temporary_sample(other, other_tenant, "LB-", temporary_config, daily_config)
    other_details, other_rev = create(other, other_tenant + "/scenes", details_code, temporary_config)
    publish(other, other_details, other_rev)
    other_rule_config = copy.deepcopy(rule_config)
    other_rules, revision = create(other, other_tenant + "/rule-services", rule_code, other_rule_config)
    failure = other.admin("POST", other_rules + "/publish", {"draftRevision": revision, "expectedCurrentVersion": None},
                          key=uuid4().hex, status=403, error="FORBIDDEN")
    require_reason(failure, "FORMAL_TENANT_REQUIRED", "temporary tenant cannot publish publicly")
    check_workspace_admin(client, other, suffix)
    for resource in (service, rules, topic, details, daily):
        client.admin("DELETE", resource)
        client.admin("GET", resource, status=404, error="RESOURCE_NOT_FOUND")
    active_at_delete = issue(client, caller)
    client.admin("DELETE", caller)
    client.admin("GET", caller, status=404, error="RESOURCE_NOT_FOUND")
    query(client, data_path, active_at_delete["token"], first_payload, status=401, error="UNAUTHENTICATED")
    print(f"PASS tenant isolation, resource lifecycle and publishing boundaries (sample {suffix})")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base-url", default="http://127.0.0.1:8080")
    run(parser.parse_args().base_url)
