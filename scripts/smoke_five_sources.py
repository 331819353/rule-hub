#!/usr/bin/env python3
"""Run a published, token-authenticated query against five isolated sources."""

import argparse
import re
import shutil
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path
from tempfile import TemporaryDirectory
from urllib.parse import urlencode
from uuid import uuid4

from five_source_fixtures import (
    API_TOKEN, DB_NAME, DB_PASSWORD, FIELDS, IMAGES, READER, ROW_COUNT,
    api_fixture, command, database_containers, platform_fixture, provision, sql_command,
)
from smoke import Client, issue, publish, require


SOURCES = (*IMAGES, "api")
SERVICE_CODE = "five_source_results"
PUBLIC_FIELDS = ("id", "label", "day_value", "event_at", "amount", "active")
READABLE_FIELDS = set(PUBLIC_FIELDS) - {"amount"}
LABEL_GROUPS = {"华东": "local", "padding": "filler", "East, Inc.": "east", "east": "east", "EAST": "east", "WEST": "west"}


@dataclass(frozen=True)
class Parameter:
    code: str
    kind: str
    shape: str
    column: str
    operator: str
    input_format: str = ""


PARAMETERS = (
    Parameter("literal", "string", "scalar", "label", "eq"),
    Parameter("label_group", "string", "scalar", "label", "eq"),
    Parameter("selected_label_groups", "string", "scalar", "label", "in"),
    Parameter("excluded_label_groups", "string", "list", "label", "notIn"),
    Parameter("labels", "string", "list", "label", "in"),
    Parameter("excluded_labels", "string", "list", "label", "notIn"),
    Parameter("id", "string", "scalar", "id", "eq"),
    Parameter("ids", "string", "list", "id", "in"),
    Parameter("amount_range", "decimal", "range", "amount", "between"),
    Parameter("amount_cutoff", "string", "scalar", "amount", "gte"),
    Parameter("date_range", "date", "range", "day_value", "between"),
    Parameter("days", "date", "list", "day_value", "in"),
    Parameter("display_day", "date", "scalar", "display_day", "eq"),
    Parameter("display_day_text", "string", "scalar", "display_day", "eq"),
    Parameter("display_day_range", "date", "range", "display_day", "between"),
    Parameter("instant", "timestamp", "scalar", "event_at", "eq"),
    Parameter("alternate_instant", "timestamp", "scalar", "alternate_event_at", "eq"),
    Parameter("instant_list", "timestamp", "list", "event_at", "in"),
    Parameter("instant_range", "timestamp", "range", "event_at", "between"),
    Parameter("event_day", "date", "scalar", "event_at", "eq"),
    Parameter("rfc_text", "string", "scalar", "event_at", "eq"),
    Parameter("day_text", "string", "list", "event_at", "in"),
    Parameter("from_day_text", "string", "scalar", "event_at", "gte"),
    Parameter("epoch_seconds_text", "string", "scalar", "event_at", "eq"),
    Parameter("epoch_millis_text", "string", "scalar", "event_at", "eq"),
    Parameter("epoch_range", "timestamp", "range", "event_at", "between", input_format="epochMilliseconds"),
    Parameter("missing_amount", "decimal", "scalar", "amount", "eq"),
    Parameter("amounts", "decimal", "list", "amount", "in"),
    Parameter("active", "boolean", "scalar", "active", "eq"),
    Parameter("active_numeric", "integer", "scalar", "active", "eq"),
    Parameter("active_flag", "boolean", "scalar", "active_flag", "eq"),
)


@dataclass
class RegisteredSource:
    kind: str
    table_id: str
    fields: dict
    unit: dict

    def grant(self, *, organizations=("visible",), denied_field=None, member=False):
        return {
            "organizationIds": list(organizations),
            "usableFieldIds": [field_id for name, field_id in self.fields.items() if name != denied_field],
            "readableFieldIds": [field_id for name, field_id in self.fields.items() if member or name in READABLE_FIELDS],
        }


def connection_definition(kind, port):
    if kind == "api":
        connection = {
            "baseUrl": f"http://127.0.0.1:{port}/v1", "authType": "standard", "authPrefix": "Bearer",
            "token": API_TOKEN, "headers": {"X-Fixture": "five-sources"}, "recordsPath": "result.records",
            "options": {"testPath": "/events"},
        }
        return connection, {"api": {
            "path": "/events", "nextCursorPath": "page.next", "cursorParameter": "after", "sortKeyColumnNames": ["id"],
            "columns": [{"columnName": name, "type": field_type, "nullable": name not in ("id", "org_code")}
                        for name, field_type in FIELDS.items()],
        }}
    connection = {"host": "127.0.0.1", "port": port, "database": DB_NAME, "username": READER, "password": DB_PASSWORD}
    if kind == "oracle":
        return {**connection, "database": "FREEPDB1", "schema": "FIXTURE_OWNER", "username": READER.upper()}, {
            "schema": "FIXTURE_OWNER", "table": "EVENTS",
        }
    return connection, {"schema": "public" if kind == "postgresql" else DB_NAME, "table": "events"}


def verify_field_values(client, base, source):
    path = f"{base}/result-tables/{source.table_id}/values"
    values = []
    offset = 0
    for _ in range(4):
        query = urlencode({"fieldId": source.fields["label"], "limit": 2, "offset": offset})
        page = client.admin("GET", f"{path}?{query}")
        values.extend(page["values"])
        if "nextOffset" not in page:
            break
        require(page["nextOffset"] > offset, f"{source.kind} distinct-value cursor advances")
        offset = page["nextOffset"]
    else:
        raise RuntimeError(f"{source.kind} distinct-value listing never reports the last page")
    require(set(values) == LABEL_GROUPS.keys() and len(values) == len(LABEL_GROUPS),
            f"{source.kind} distinct values preserve exact case, Unicode and punctuation across pages: {values}")
    return values


def field_binding(fields, parameter, field_values):
    binding = {"datasetId": "events", "fieldId": fields[parameter.column], "operator": parameter.operator,
               "valueSource": "raw", "transform": "auto"}
    if parameter.code in ("label_group", "selected_label_groups", "excluded_label_groups"):
        binding.update(valueSource="valueMap", transform="identity",
                       valueMap=[{"from": LABEL_GROUPS[value], "to": value} for value in field_values
                                 if parameter.code == "excluded_label_groups" or value != "WEST"])
    return binding


def register_fixture_table(client, base, user, kind, port):
    registry = base + "/result-table-registrations"
    connection, target = connection_definition(kind, port)
    source = client.admin("POST", base + "/sources", {"name": f"{kind} fixture", "connectorType": kind, **connection}, status=201)
    source_id = source["sourceId"]
    require("source.registerResults" in source["capabilities"], f"{kind} can register results")
    health = client.admin("POST", f"{base}/sources/{source_id}/test", {})
    require(health["status"] == "passed", f"{kind} connection test passed: {health.get('message', '')}")
    physical = {name: name.upper() if kind == "oracle" else name for name in FIELDS}
    if kind != "api":
        catalog = registry + "/catalog?" + urlencode({"sourceId": source_id})
        require(target in client.admin("GET", catalog)["items"], f"{kind} catalog includes the fixture table")
        detail = client.admin("GET", catalog + "&" + urlencode(target))
        expected = {physical[name]: "timestamp" if kind == "oracle" and name == "day_value" else field_type
                    for name, field_type in FIELDS.items()}
        actual = {column["columnName"]: column["type"] for column in detail["columns"]}
        require(actual == expected and detail["sortKeyColumnNames"] == [physical["id"]],
                f"{kind} publishes correct field types and sort key: {actual}")
    entry = client.admin("POST", registry, {
        "sourceId": source_id, "name": f"{kind} events", "organizationColumn": physical["org_code"],
        "organizationIds": ["visible", "hidden"], **target,
        "fields": [{"columnName": column, "alias": name} for name, column in physical.items()],
    }, status=201)
    table_id = entry["tableId"]
    fields = {field["alias"]: field["fieldId"] for field in entry["fields"]}
    source = RegisteredSource(kind, table_id, fields, {})
    client.admin("PUT", f"{registry}/{table_id}/grants/member/{user}", source.grant(member=True))
    return source_id, source


def register_source(client, base, user, kind, port, assets):
    source_id, source = register_fixture_table(client, base, user, kind, port)
    field_values = verify_field_values(client, base, source)

    config = {
        "name": f"{kind} events",
        "datasets": [{"datasetId": "events", "sourceId": source_id, "tableId": source.table_id}],
        "unifiedParameterBindings": [{
            "parameterId": assets[parameter.code],
            "bindings": [field_binding(source.fields, parameter, field_values)],
        } for parameter in PARAMETERS],
    }
    if kind == "postgresql":
        for parameter_code, column in (("literal", "day_value"), ("literal", "amount"), ("literal", "active"), ("display_day", "display_day")):
            invalid_bindings = [{"parameterId": assets[parameter_code], "bindings": [{
                "datasetId": "events", "fieldId": source.fields[column], "operator": "eq", "valueSource": "valueMap",
                "transform": "identity", "valueMap": [{"from": "sample", "to": "sample"}],
            }]}]
            client.admin("POST", base + "/scenes", {"config": {**config, "unifiedParameterBindings": invalid_bindings}},
                         status=422, error="INVALID_CONFIGURATION")
    unit = client.admin("POST", base + "/scenes", {"config": config}, status=201)
    path = base + "/scenes/" + unit["code"]
    preview = client.admin("POST", path + "/preview", {"draftRevision": unit["draftRevision"], "params": {"literal": "East, Inc."}})
    require([row["data"]["id"] for row in preview["rows"]] == [12000], f"{kind} preview filters after the first 10,000 records")
    version = publish(client, path, unit["draftRevision"])
    source.unit = {"sectionCode": kind, "title": kind, "sceneCode": unit["code"], "sceneVersion": version}
    print(f"PASS {kind} registration, field values, preview and release", flush=True)
    return source


def configure_theme(client, base, user, ports):
    assets = {}
    for p in PARAMETERS:
        asset = client.admin("POST", base + "/parameter-assets", {"code": p.code, "name": p.code, "type": p.kind, "shape": p.shape}, status=201)
        assets[p.code] = asset["parameterId"]
    sources = [register_source(client, base, user, kind, ports[kind], assets) for kind in SOURCES]
    topic = client.admin("POST", base + "/topics", {"config": {
        "name": "五种来源统一参数回归", "sections": [source.unit for source in sources],
        "unifiedSearchParameters": [{"parameterId": assets[p.code], **({"inputFormat": p.input_format} if p.input_format else {})}
                                    for p in PARAMETERS],
    }}, status=201)
    topic_version = publish(client, base + "/topics/" + topic["code"], topic["draftRevision"])
    service = client.admin("POST", base + "/data-services", {"code": SERVICE_CODE, "config": {
        "name": "五源明细回归服务", "topicCode": topic["code"], "topicVersion": topic_version, "useTopicParameters": True,
        "sections": [{"sectionCode": source.kind, "publicFieldIds": [source.fields[name] for name in PUBLIC_FIELDS]} for source in sources],
    }}, status=201)
    publish(client, base + "/data-services/" + SERVICE_CODE, service["draftRevision"])
    caller = base + "/callers/" + client.admin("POST", base + "/callers", {"name": "五源回归调用方"}, status=201)["callerId"]
    for source in sources:
        client.admin("PUT", caller + "/data-grants/" + source.table_id, source.grant())
    client.admin("PUT", caller + "/grants/dataService/" + SERVICE_CODE, {})
    token = issue(client, caller)["token"]
    path = f"/api/v1/data-services/{SERVICE_CODE}/topics/{topic['code']}"
    response, _ = client.request("GET", path + "/parameters", token=token)
    expected = {p.code: (p.kind, "list" if p.operator in ("in", "notIn") else p.shape,
                         p.input_format or {"date": "YYYYMMDD", "timestamp": "RFC3339"}.get(p.kind)) for p in PARAMETERS}
    actual = {p["name"]: (p["type"], p.get("shape", "scalar"), p.get("inputFormat")) for p in response["parameters"]}
    require(response["topicVersion"] == topic_version and actual == expected, "the published service exposes the shared input contract")
    return caller, token, path, sources


def verify_sections(sections, expected_sections, ids, label):
    require([section["sectionCode"] for section in sections] == list(expected_sections), f"{label} returns the requested sections in order")
    for section in sections:
        connector = section["sectionCode"]
        rows = section["rows"]
        returned = [row["data"]["id"] for row in rows]
        require(returned == ids, f"{label} on {connector} returned {returned}, expected {ids}")
        require({col["field"] for col in section["columns"]} == READABLE_FIELDS, f"{label} on {connector} projects only readable columns")
        require(all(set(row["data"]) == READABLE_FIELDS for row in rows), f"{label} on {connector} projects only readable row data")


def verify_source_projection(client, token, path, postgres_container):
    sql = sql_command("postgresql", postgres_container)
    command(sql, stdin=f"ALTER ROLE {READER} SET log_statement = 'all';")
    page = {"sectionCode": "postgresql", "limit": 3}

    def check(params, expected_ids, expected_columns):
        result, _ = client.request("POST", path + "/query", {"params": params, "page": page}, token=token)
        verify_sections(result["sections"], ["postgresql"], expected_ids, "physical field selection")
        logs = command(["docker", "logs", "--tail", "150", postgres_container])
        statements = re.findall(r'SELECT ([^\n]+?) FROM "public"\."events" WHERE', logs.stderr + logs.stdout)
        require(statements, "PostgreSQL logged the connector's SELECT")
        selected = set(re.findall(r'"([a-z_]+)"', statements[-1]))
        require(selected == expected_columns, f"PostgreSQL directly selected {selected}, expected {expected_columns}")

    try:
        expected = READABLE_FIELDS | {"org_code"}
        check({"literal": "East, Inc."}, [12000], expected)
        check({"literal": "East, Inc.", "amount_range": {"min": "1234.125"}}, [12000], expected | {"amount"})
        # A column absent from the SELECT still participates in schema checks.
        command(sql, stdin="ALTER TABLE events RENAME COLUMN lookup_code TO lookup_code_moved;")
        try:
            client.request("POST", path + "/query", {"params": {"literal": "East, Inc."}, "page": page}, token=token,
                           status=409, error="CONFIGURATION_UNAVAILABLE")
        finally:
            command(sql, stdin="ALTER TABLE events RENAME COLUMN lookup_code_moved TO lookup_code;")
    finally:
        command(sql, stdin=f"ALTER ROLE {READER} RESET log_statement;")
    print("PASS actual PostgreSQL SELECT uses only required fields and detects unused-column schema drift", flush=True)


def regression(client, sources, caller, token, path, postgres_container):
    def query(params, page=None, **options):
        request = {"params": params}
        if page is not None:
            request["page"] = page
        result, _ = client.request("POST", path + "/query", request, token=token, **options)
        return result.get("sections", [])

    # A single source has more than 10,000 authorized rows. Walk the full
    # keyset with no business filter and verify the organization boundary.
    page = {"sectionCode": "postgresql", "datasetId": "events", "limit": 200}
    ids = []
    for _ in range(65):
        section, = query({}, page)
        ids.extend(row["data"]["id"] for row in section["rows"])
        if not section["nextCursor"]:
            break
        page["cursor"] = section["nextCursor"]
    require(ids == [n for n in range(1, ROW_COUNT + 1) if n != 12003],
            "PostgreSQL keyset reads every authorized row once across the candidate limit")
    print("PASS keyset pagination beyond 10,000 authorized rows", flush=True)

    cases = (
        ("scalar with a literal comma", {"literal": "East, Inc."}, [12000]),
        ("case-sensitive scalar", {"literal": "EAST"}, [12004]),
        ("Unicode scalar", {"literal": "华东"}, [1]),
        ("scalar of numeric text bound as an integer", {"id": "12000"}, [12000]),
        ("one caller text value mapped to three stored text values", {"label_group": "east"}, [12000, 12002, 12004]),
        ("unmapped text value in a mapped field uses its original value", {"label_group": "WEST"}, [12001]),
        ("unknown value on a partially mapped field returns no matches", {"label_group": "unknown"}, []),
        ("multi-select combines mapped and original text values", {"selected_label_groups": "east,WEST"}, [12000, 12001, 12002, 12004]),
        ("text value mapping on an exclusion list", {"excluded_label_groups": "filler,east,local"}, [12001]),
        ("JSON array with repeated items", {"labels": ["East, Inc.", "WEST", "WEST"]}, [12000, 12001]),
        ("comma list with quoted comma", {"labels": '"East, Inc.", WEST'}, [12000, 12001]),
        ("list exclusion", {"excluded_labels": "padding,华东,WEST,East"}, [12000, 12002, 12004]),
        ("list of numeric text bound as integers", {"ids": "12000,12002"}, [12000, 12002]),
        ("numeric range with excluded endpoint", {"amount_range": {"min": "1234.125", "max": 1234.5, "exclusiveMax": True}}, [12000]),
        ("automatic decimal lower bound from text", {"amount_cutoff": "1234.5"}, [12001, 12004]),
        ("date range over DATE and time-of-day fields", {"date_range": {"min": "20261129", "max": "20261130", "exclusiveMax": True}},
         [12000, 12001, 12004]),
        ("YYYYMMDD date converted to each source text format", {"display_day": "20261129"}, [12000, 12001, 12004]),
        ("plain YYYYMMDD text converted to each source text format", {"display_day_text": "20261130"}, [12002]),
        ("range on text dates crossing a month boundary", {"display_day_range": {"min": "20261130", "max": "20261201"}}, [11999, 12002]),
        ("date list", {"days": ["20261130"]}, [12002]),
        ("Shanghai day starts at local midnight", {"event_day": "20261129"}, [12000, 12001, 12004]),
        ("timestamp one second before midnight", {"instant": "2026-11-28 23:59:59"}, [11999]),
        ("timestamp at midnight without an offset", {"instant": "2026-11-29T00:00:00"}, [12000, 12004]),
        ("RFC 3339 midnight with positive offset", {"instant": "2026-11-29T00:00:00+08:00"}, [12000, 12004]),
        ("UTC on the previous calendar date matches Shanghai midnight", {"instant": "2026-11-28T16:00:00Z"}, [12000, 12004]),
        ("timestamp one second after midnight with negative offset", {"instant": "2026-11-28T11:00:01-05:00"}, [12001]),
        ("alternate storage matches local midnight", {"alternate_instant": "2026-11-29 00:00:00"}, [12000, 12004]),
        ("alternate storage matches local midnight with an offset", {"alternate_instant": "2026-11-28T11:00:00-05:00"}, [12000, 12004]),
        ("timestamp list deduplicates equivalent instants", {"instant_list": ["2026-11-28T16:00:00Z", "2026-11-29 00:00:00",
                                                                               "2026-11-28T11:00:01-05:00"]}, [12000, 12001, 12004]),
        ("timestamp range crossing midnight with exclusive upper bound", {"instant_range": {"min": "2026-11-28 23:59:59",
                                                                                            "max": "2026-11-28T11:00:01-05:00",
                                                                                            "exclusiveMax": True}}, [11999, 12000, 12004]),
        ("raw RFC 3339 text bound as a timestamp", {"rfc_text": "2026-11-28T16:00:00Z"}, [12000, 12004]),
        ("raw text without offset bound as a timestamp", {"rfc_text": "2026/11/29 00:00:01"}, [12001]),
        ("raw date text list matching whole days", {"day_text": "20261129,2026/11/30"}, [12000, 12001, 12002, 12004]),
        ("raw YYYYMMDD text as timestamp lower bound", {"from_day_text": "20261130"}, [12002]),
        ("raw Unix seconds text bound as a timestamp", {"epoch_seconds_text": "1795968000"}, [12002]),
        ("raw Unix milliseconds text bound as a timestamp", {"epoch_millis_text": "1795968000000"}, [12002]),
        ("Unix millisecond open-ended range", {"epoch_range": {"min": "1795968000000"}}, [12002]),
        ("explicit null", {"missing_amount": None}, [12002]),
        ("null inside JSON list", {"amounts": ["1234.125", None]}, [12000, 12002]),
        ("combined null and Boolean", {"missing_amount": None, "active": "1"}, [12002]),
        ("Boolean excluding otherwise matching rows", {"labels": ["East, Inc.", "WEST", "EAST"], "active": False}, [12001]),
        ("JSON true bound to a native Boolean", {"labels": "WEST,EAST", "active": True}, [12004]),
        ("JSON number 1 bound to a native Boolean", {"labels": "WEST,EAST", "active": 1}, [12004]),
        ("JSON number 0 bound to a native Boolean", {"labels": "WEST,EAST", "active": 0}, [12001]),
        ("integer parameter bound to a native Boolean", {"labels": "WEST,EAST", "active_numeric": 1}, [12004]),
        ("Boolean bound to numeric 1 flag", {"labels": "WEST,EAST", "active_flag": True}, [12004]),
        ("Boolean bound to numeric 0 flag", {"labels": "WEST,EAST", "active_flag": "0"}, [12001]),
        ("valid input with no matches", {"literal": "does not exist"}, []),
    )
    for label, params, expected in cases:
        verify_sections(query(params), SOURCES, expected, label)
        print(f"PASS {label} across all five sources", flush=True)

    client.request("POST", path + "/query", {"params": {"literal": "EAST"}}, status=401, error="UNAUTHENTICATED")
    for params in ({"labels": []}, {"ids": ["not-an-integer"]}, {"amount_range": {"min": 10, "max": 1}},
                   {"active": 2}, {"active_numeric": 2},
                   {"instant": "2026-11-29T25:00:00"}, {"rfc_text": "2026-11-29T25:00:00"}, {"from_day_text": "20260230"}):
        query(params, status=400, error="INVALID_PARAMETERS")
    print("PASS authentication and invalid input errors", flush=True)

    midnight_first = query({"instant": "2026-11-29T00:00:00"}, {"limit": 1})
    verify_sections(midnight_first, SOURCES, [12000], "first midnight page")
    for section, connector in zip(midnight_first, SOURCES):
        cursor = section["nextCursor"]
        require(cursor, f"{connector} has a midnight timestamp cursor")
        midnight_next = query({"instant": "2026-11-28T16:00:00Z"}, {"sectionCode": connector, "cursor": cursor})
        verify_sections(midnight_next, [connector], [12004], "midnight continuation with equivalent UTC input")
        require(midnight_next[0]["nextCursor"] is None, f"{connector} reaches the last midnight page")
    print("PASS timestamp cursor accepts equivalent offset form across all five sources", flush=True)

    first = query({"labels": '"East, Inc.",WEST'}, {"limit": 1})
    verify_sections(first, SOURCES, [12000], "first page")
    for index, source in enumerate(sources):
        connector = source.kind
        cursor = first[index]["nextCursor"]
        require(cursor, f"{connector} has a continuation cursor")
        page = {"sectionCode": connector, "cursor": cursor}
        second = query({"labels": ["WEST", "East, Inc."]}, page)
        verify_sections(second, [connector], [12001], "reordered equivalent list continuation")
        require(second[0]["nextCursor"] is None, f"{connector} reaches the last page")
        query({"labels": ["WEST"]}, page, status=409, error="CURSOR_MISMATCH")
        query({"labels": ["WEST", "East, Inc."]}, {**page, "sectionCode": SOURCES[(index + 1) % len(SOURCES)]},
              status=409, error="CURSOR_MISMATCH")

        grant_path = caller + "/data-grants/" + source.table_id
        section = {"sectionCode": connector}
        try:
            client.admin("PUT", grant_path, source.grant(organizations=("visible", "hidden")))
            verify_sections(query({"literal": "East, Inc."}, section), [connector], [12000, 12003], "expanded organization grant")
            client.admin("PUT", grant_path, source.grant(denied_field="amount"))
            query({"amount_range": {"min": "1234.125"}}, section, status=403, error="FORBIDDEN")
        finally:
            client.admin("PUT", grant_path, source.grant())
        verify_sections(query({"literal": "East, Inc."}, section), [connector], [12000], "restored organization grant")
        print(f"PASS {connector} authorization changes and cursor binding", flush=True)

    verify_source_projection(client, token, path, postgres_container)
    client.admin("DELETE", caller + "/grants/dataService/" + SERVICE_CODE)
    query({"literal": "East, Inc."}, status=403, error="FORBIDDEN")
    for section in first:
        page = {"sectionCode": section["sectionCode"], "cursor": section["nextCursor"]}
        query({"labels": ["WEST", "East, Inc."]}, page, status=403, error="FORBIDDEN")
    print("PASS service grant revocation blocks new requests and all five continuation cursors", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.parse_args()
    for program in ("docker", "go"):
        require(shutil.which(program), f"{program} is required")
    # The fixture daemon must publish ports onto this machine.
    command(["docker", "info"], timeout=15)
    prefix = "rulehub-five-" + uuid4().hex[:10]
    with TemporaryDirectory(prefix="rulehub-five-") as scratch:
        directory = Path(scratch)
        binary = directory / "rulehub"
        print("Building the local Rule Hub server", flush=True)
        command(["go", "build", "-tags", "rulehub_testlogin", "-o", str(binary), "./cmd/rulehub"], timeout=300)
        with database_containers(prefix) as names, api_fixture() as api_port:
            ports = {**provision(names), "api": api_port}
            with platform_fixture(directory, binary, ports, api_port) as url:
                client = Client(url)
                session = client.login()
                base = "/records/" + session["contentScope"]
                caller, token, path, sources = configure_theme(client, base, session["user"]["userId"], ports)
                regression(client, sources, caller, token, path, names["postgresql"])
    print(f"PASS one published topic, one caller and {ROW_COUNT:,} fixture records per source", flush=True)


if __name__ == "__main__":
    try:
        main()
    except (OSError, RuntimeError, subprocess.TimeoutExpired) as exc:
        print(f"FAIL {exc}", file=sys.stderr)
        sys.exit(1)
    except KeyboardInterrupt:
        sys.exit(130)
