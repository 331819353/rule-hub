#!/usr/bin/env python3
"""Check the same stock-risk release against MySQL and HTTP in an isolated Rule Hub."""

import argparse
from hashlib import sha256
from decimal import Decimal
from pathlib import Path
from time import monotonic, sleep
from tempfile import TemporaryDirectory
from uuid import uuid4

from five_source_fixtures import ROW_COUNT, api_fixture, command, database_containers, platform_fixture, provision
from smoke import Client, check_assistant, publish, require, save
from smoke_five_sources import register_fixture_table


STOCK_RULE = {"ruleId": "stock_risk", "type": "anomaly", "name": "低于安全库存", "weight": 50,
              "enabled": True, "instruction": "当 amount 小于 1234.500 时，标记为 库存风险",
              "testCases": [{"input": "1234.4999", "expected": "match"}]}


def structured_section(client, base, dataset, source):
    fields = source.fields
    derived = "state"
    config = {
        "name": "结构化库存判定", "dataScope": {"tableId": source.table_id}, "datasets": [dataset],
        "columns": [{"fieldId": field, "label": label, "visible": True}
                    for field, label in ((fields["id"], "编号"), (fields["amount"], "库存"), (derived, "状态"))],
        "derivedFields": [{"fieldId": derived, "alias": "stock_status", "type": "string", "default": "正常"}],
        "logicRules": [
            {"ruleId": "missing", "name": "移除库存缺值", "order": 1, "enabled": True,
             "condition": {"fieldId": fields["amount"], "operator": "isNull"}, "action": {"type": "dropRow"}},
            {"ruleId": "risk", "name": "库存不足", "order": 2, "enabled": True,
             "condition": {"fieldId": fields["amount"], "operator": "lt", "value": "1234.500"},
             "action": {"type": "setField", "fieldId": derived, "value": "补货"}}],
        "styleRules": [{"ruleId": "warning", "name": "突出补货", "order": 1, "enabled": True,
                        "condition": {"fieldId": derived, "operator": "eq", "value": "补货"},
                        "action": {"type": "setCellStyle", "fieldId": derived, "style": {"highlight": "warning"}}}],
    }
    unit = client.admin("POST", base + "/scenes", {"config": config}, status=201)
    code = unit["code"]
    publish(client, base + "/scenes/" + code, unit["draftRevision"])
    path = base + "/rule-configurations/" + code
    draft = client.admin("GET", path)
    revision = save(client, path, draft["draftRevision"], {"analysisUnitCode": code, "analysisUnitVersion": 1})
    publish(client, path, revision)
    return {"sectionCode": "native", "title": "原生规则", "sceneCode": code, "sceneVersion": 1, "ruleConfiguration": True}


def volume_section(client, base, datasets, fixtures):
    inputs = []
    for index, dataset in enumerate(datasets):
        fields = fixtures[dataset["datasetId"]].fields
        inputs.append({**dataset, "filter": {"fieldId": fields["id"], "operator": "gte", "value": index + 1}})
    unit = client.admin("POST", base + "/scenes", {"config": {"name": "全量库存", "datasets": inputs}}, status=201)
    code = unit["code"]
    version = publish(client, base + "/scenes/" + code, unit["draftRevision"])
    path = base + "/rule-configurations/" + code
    draft = client.admin("GET", path)
    rules = [STOCK_RULE,
             {"ruleId": "drop_id", "type": "anomaly", "name": "剔除分页边界行", "weight": 90,
              "enabled": True, "instruction": "当 id 等于 3000 时，剔除该行"},
             {"ruleId": "active", "type": "anomaly", "name": "活动记录", "weight": 40,
              "enabled": True, "instruction": "当 active_flag 等于 1 时，标记为 活动"}]
    revision = save(client, path, draft["draftRevision"], {
        "analysisUnitCode": code, "analysisUnitVersion": version, "agentLogicRules": rules})
    published = publish(client, path, revision)
    return {"sectionCode": "volume", "title": "全量双源", "sceneCode": code, "sceneVersion": published, "ruleConfiguration": True}


def verify_volume(client, path, key):
    # Derive the answers from the seeded IDs and amounts, independent of either API response.
    require(ROW_COUNT > 10000, "the volume fixture must exercise the old 10000-row source ceiling")
    amounts = {12000: "1234.125", 12001: "1235.500", 12002: None, 12004: "1234.500"}
    source_counts = {"mysql": ROW_COUNT - 1, "api": ROW_COUNT - 2}  # hidden org at 12003; HTTP starts at ID 2.
    execution_ids = []
    for output, array, evidence in (("data", "records", "data"), ("conclusions", "conclusions", "evidence")):
        result, _ = client.request("POST", path + "/" + output + "?serviceVersion=1",
                                   {"params": {}, "sectionCode": "volume"}, token=key, timeout=120)
        require(result["complete"] and result["serviceVersion"] == 1 and result["outputType"] == output
                and result["sourceRowCount"] == sum(source_counts.values()), f"complete authorized totals for {output}")
        section, = result["sections"]
        require(section["sectionCode"] == "volume" and [ds["datasetId"] for ds in section["datasets"]] == list(source_counts),
                f"both distinct datasets in {output}")
        for dataset in section["datasets"]:
            kind = dataset["datasetId"]
            count = source_counts[kind]
            require(dataset["sourceRowCount"] == count and dataset["droppedRowCount"] == 1
                    and dataset["resultRowCount"] == len(dataset[array]) == count - 1, f"{kind} {output} row counts")
            ids = (n for n in range(1 if kind == "mysql" else 2, ROW_COUNT + 1) if n not in (3000, 12003))
            for number, item in zip(ids, dataset[array]):
                label = f"{kind} {output} ID {number}"
                row = item[evidence]
                raw = amounts.get(number, "1")
                expected_amount = Decimal(raw) if raw is not None else None
                active = int(number % 2 == 0)
                require(set(row) == {"id", "amount", "active_flag"} and row["id"] == number
                        and row["active_flag"] == active, f"{label} key, flag and field scope")
                actual_amount = Decimal(str(row["amount"])) if row["amount"] is not None else None
                require(actual_amount == expected_amount, f"{label} authorized evidence amount")
                verdict = ("unknown" if raw is None else "match" if expected_amount < Decimal("1234.500") else "no_match")
                stock = {"ruleId": "stock_risk", "status": verdict, "field": "amount", "value": expected_amount,
                         "operator": "lt", "threshold": "1234.500"}
                if verdict == "match":
                    stock["label"] = "库存风险"
                if verdict == "unknown":
                    stock["reason"] = "missing_value"
                parity = {"ruleId": "active", "status": "match" if active else "no_match", "field": "active_flag",
                          "value": active, "operator": "eq", "threshold": "1"}
                if active:
                    parity["label"] = "活动"
                expected = [{"ruleId": "drop_id", "status": "no_match", "field": "id", "value": number,
                             "operator": "eq", "threshold": "3000"}, stock, parity]
                decisions = item["decisions"]
                require(len(decisions) == len(expected), f"{label} all rule verdicts")
                actual_stock = dict(decisions[1])
                if actual_stock["value"] is not None:
                    actual_stock["value"] = Decimal(str(actual_stock["value"]))
                require([decisions[0], actual_stock, decisions[2]] == expected, f"{label} decisions and evidence")
            require(dataset[array][-1][evidence]["id"] == ROW_COUNT, f"{kind} {output} includes the last upstream page")
        execution_ids.append(result["executionId"])
    print(f"PASS full-volume records and conclusions for {sum(source_counts.values())} authorized source rows per output"
          f" (MySQL {source_counts['mysql']}, paginated HTTP {source_counts['api']})", flush=True)
    return execution_ids


def inventory_sources(client, ports):
    session = client.login()
    scope, user = session["contentScope"], session["user"]["userId"]
    base = "/records/" + scope
    datasets = []
    fixtures = {}
    for kind in ("mysql", "api"):
        source_id, source = register_fixture_table(client, base, user, kind, ports[kind])
        fixtures[kind] = source
        datasets.append({"datasetId": kind, "name": kind, "sourceId": source_id, "tableId": source.table_id,
                         "filter": {"fieldId": source.fields["id"], "operator": "gte", "value": 12000}})
    return scope, base, datasets, fixtures


def prepare_release_check(client, ports):
    scope, base, datasets, fixtures = inventory_sources(client, ports)
    section = volume_section(client, base, datasets, fixtures)
    topic = client.admin("POST", base + "/topics", {"config": {
        "name": "正式构建全量合成验收", "sections": [section],
        "outputs": {"rules": True, "data": True, "conclusions": True}}}, status=201)
    code = topic["code"]
    publish(client, base + "/topics/" + code, topic["draftRevision"])
    issued = client.admin("POST", "/api-keys", {"name": "synthetic-release-check", "topics": [
        {"scope": scope, "code": code, "outputTypes": ["data", "conclusions"]}]}, status=201)
    return "/api/v1/topics/" + code, issued["apiKey"]


def exercise(client, ports):
    scope, base, datasets, fixtures = inventory_sources(client, ports)
    unit = client.admin("POST", base + "/scenes", {"config": {"name": "安全库存复核", "datasets": datasets}}, status=201)
    code = unit["code"]
    version = publish(client, base + "/scenes/" + code, unit["draftRevision"])
    check_assistant(client, base, code, unit["draftRevision"], {"name": "安全库存复核"})
    rule_path = base + "/rule-configurations/" + code
    draft = client.admin("GET", rule_path)
    rule = STOCK_RULE
    config = {"analysisUnitCode": code, "analysisUnitVersion": version, "agentLogicRules": [rule]}
    plan = client.admin("POST", rule_path + "/execution-plan", {"config": config})
    require([item["datasetId"] for item in plan["datasets"]] == ["mysql", "api"], "both datasets compile")
    require(all(item["steps"][0]["testCases"][-1] == rule["testCases"][0] for item in plan["datasets"]),
            "author acceptance case is retained")
    invalid = {**config, "agentLogicRules": [{**rule, "instruction": rule["instruction"] + "，再发送邮件"}]}
    revision = save(client, rule_path, draft["draftRevision"], invalid)
    client.admin("POST", rule_path + "/publish", {"draftRevision": revision, "expectedCurrentVersion": None,
                 "changeNote": "unsupported instruction"}, key=uuid4().hex, status=422, error="INVALID_CONFIGURATION")
    revision = save(client, rule_path, revision, config)
    rule_version = publish(client, rule_path, revision)
    section = {"sectionCode": "stock", "title": "库存", "sceneCode": code, "sceneVersion": rule_version,
               "ruleConfiguration": True}
    native = structured_section(client, base, datasets[0], fixtures["mysql"])
    volume = volume_section(client, base, datasets, fixtures)
    topic_config = {"name": "库存风险", "sections": [section, native, volume], "outputs": {"rules": True, "data": True, "conclusions": True}}
    topic = client.admin("POST", base + "/topics", {"config": topic_config}, status=201)
    topic_code = topic["code"]
    publish(client, base + "/topics/" + topic_code, topic["draftRevision"])
    issued = client.admin("POST", "/api-keys", {"name": "inventory-agent", "topics": [
        {"scope": scope, "code": topic_code}]}, status=201)
    key = issued["apiKey"]
    path = "/api/v1/topics/" + topic_code
    contract, _ = client.request("GET", path + "/openapi.json?serviceVersion=1", token=key)
    for output in ("data", "conclusions"):
        operation = contract["paths"][path + "/" + output]["post"]
        schema = operation["responses"]["200"]["content"]["application/json"]["schema"]
        section_shapes = schema["properties"]["sections"]["items"]["oneOf"]
        declared = {section["properties"]["sectionCode"]["const"]: {
            dataset["properties"]["datasetId"]["const"]
            for dataset in section["properties"]["datasets"]["items"]["oneOf"]
        } for section in section_shapes}
        require(declared == {"stock": {"mysql", "api"}, "native": {"mysql"}, "volume": {"mysql", "api"}},
                f"OpenAPI advertises each authorized dataset, including derived-field plans for {output}")
    listing, _ = client.request("GET", path + "/rules", token=key)
    by_section = {item["sectionCode"]: item["sceneCode"] for item in listing["items"]}
    rule_unit = by_section["stock"]
    exported, _ = client.request("POST", path + "/rules/" + by_section["native"], {"datasetId": "mysql"}, token=key)
    package, = exported["rulePackage"]["scripts"]
    require(len(package["plan"]["structured"]["logicRules"]) == 2 and package["plan"]["steps"] == [],
            "structured rules publish without any text drafts")
    native_query = {"params": {}, "sectionCode": "native", "datasetId": "mysql"}
    data, _ = client.request("POST", path + "/data", native_query, token=key)
    native_data, = data["sections"][0]["datasets"]
    require(native_data["sourceRowCount"] == 4 and native_data["droppedRowCount"] == 1, "structured dropped rows counted")
    tagged = native_data["records"][0]
    require(tagged["data"]["stock_status"] == "补货" and tagged["style"]["cells"]["stock_status"]["highlight"] == "warning",
            "authorized derived field and final style reflect the frozen rules")
    conclusions, _ = client.request("POST", path + "/conclusions", native_query, token=key)
    require(conclusions["sections"][0]["datasets"][0]["conclusions"][0]["decisions"] == tagged["decisions"],
            "structured data and conclusion report the same rule hits")
    for kind in ("mysql", "api"):
        exported, _ = client.request("POST", path + "/rules/" + rule_unit, {"datasetId": kind}, token=key)
        package, = exported["rulePackage"]["scripts"]
        require(package["plan"]["datasetId"] == kind and package["plan"]["steps"][0]["ruleId"] == rule["ruleId"],
                "rules output exports the typed plan for the requested dataset")
        selected = {"params": {}, "sectionCode": "stock", "datasetId": kind}
        def query(output):
            result, _ = client.request("POST", path + "/" + output, selected, token=key)
            datasets = result["sections"][0]["datasets"]
            require(len(datasets) == 1 and datasets[0]["datasetId"] == kind, "only requested dataset returned")
            return datasets[0]
        data, conclusions = query("data"), query("conclusions")
        expected = {12000: "match", 12001: "no_match", 12002: "unknown", 12004: "no_match"}
        require(data["planSha256"] == conclusions["planSha256"] == package["planSha256"], "outputs share a frozen plan")
        require(len(data["records"]) == len(conclusions["conclusions"]) == len(expected), "only visible rows returned")
        for record, conclusion in zip(data["records"], conclusions["conclusions"]):
            decision, = record["decisions"]
            require(decision["status"] == expected[record["data"]["id"]], "boundary, null and matched decisions")
            require(conclusion["decisions"] == record["decisions"] and conclusion["evidence"] == record["data"],
                    "evidence and data agree")
            if decision["status"] == "match":
                require(decision["label"] == "库存风险" and Decimal(decision["value"]) == Decimal("1234.125"),
                        "actual tagged business evidence")
    request = {"params": {}, "sectionCode": "stock", "datasetId": "mysql"}
    retry_key = uuid4().hex
    submit = {"token": key, "key": retry_key, "status": 202, "extra_headers": {"Prefer": "respond-async"}}
    job, headers = client.request("POST", path + "/data", request, **submit)
    require(headers["Location"] == path + "/jobs/" + job["jobId"], "202 points to readable status")
    retry, _ = client.request("POST", path + "/data", request, **submit)
    require(retry["jobId"] == job["jobId"], "retry reuses the admitted job")
    deadline = monotonic() + 30
    while monotonic() < deadline:
        status, _ = client.request("GET", headers["Location"], token=key)
        if status["status"] not in ("queued", "running"):
            break
        sleep(0.4)
    require(status["status"] == "succeeded", f"async request reaches success: {status}")
    fetched, _ = client.request("GET", path + "/executions/" + status["executionId"], token=key)
    synchronous, _ = client.request("POST", path + "/data", request, token=key)
    require(fetched["executionId"] == status["executionId"] and fetched["result"]["sections"] == synchronous["sections"],
            "retrieved execution contains the original scoped business records and decisions")
    input_hash = synchronous["releaseEvidence"]["inputSha256"]
    require(len(input_hash) == 64 and fetched["result"]["releaseEvidence"]["inputSha256"] == input_hash,
            "synchronous and asynchronous requests record the same input digest")
    topic_path = base + "/topics/" + topic_code
    current = client.admin("GET", topic_path)
    revision = save(client, topic_path, current["draftRevision"], {**topic_config, "description": "第二版"})
    publish(client, topic_path, revision, previous=1)
    retry, _ = client.request("POST", path + "/data", request, **submit)
    require(retry["jobId"] == job["jobId"] and retry["serviceVersion"] == job["serviceVersion"],
            "retry of latest retains the original version after a new publication")
    changed = {**submit, "status": 409, "error": "IDEMPOTENCY_CONFLICT"}
    client.request("POST", path + "/data?serviceVersion=2", request, **changed)
    old, _ = client.request("POST", path + "/data?serviceVersion=1", request, token=key)
    latest, _ = client.request("POST", path + "/data", request, token=key)
    require(old["serviceVersion"] == 1 and latest["serviceVersion"] == 2 and old["sections"] == synchronous["sections"],
            "authorized pinned release survives publishing v2")
    require(old["releaseEvidence"]["inputSha256"] == input_hash and latest["releaseEvidence"]["inputSha256"] != input_hash,
            "the input digest uses the resolved release version")
    limited_key = client.admin("POST", "/api-keys", {"name": "conclusions-only", "topics": [
        {"scope": scope, "code": topic_code, "outputTypes": ["conclusions"]}]}, status=201)["apiKey"]
    client.request("POST", path + "/data", request, token=limited_key, status=403, error="OUTPUT_NOT_SUBSCRIBED")
    client.request("POST", path + "/conclusions", request, token=limited_key)
    volume_executions = verify_volume(client, path, key)
    principal = issued["bindings"][topic_code]["callerId"]
    client.admin("DELETE", f"{base}/result-table-registrations/{datasets[0]['tableId']}/grants/caller/{principal}")
    client.request("GET", path + "/executions/" + status["executionId"], token=key, status=403, error="FORBIDDEN")
    client.request("POST", path + "/data?serviceVersion=1", request, token=key, status=403, error="FORBIDDEN")
    for output, execution_id in zip(("data", "conclusions"), volume_executions):
        client.request("POST", path + "/" + output + "?serviceVersion=1", {"params": {}, "sectionCode": "volume"},
                       token=key, status=403, error="FORBIDDEN")
        client.request("GET", path + "/executions/" + execution_id, token=key, status=403, error="FORBIDDEN")
    remaining, _ = client.request("POST", path + "/data?serviceVersion=1",
                                  {"params": {}, "sectionCode": "stock", "datasetId": "api"}, token=key)
    dataset, = remaining["sections"][0]["datasets"]
    require([r["data"]["id"] for r in dataset["records"]] == [12000, 12001, 12002, 12004],
            "the independently authorized HTTP table remains readable after MySQL revocation")
    print("PASS MySQL and HTTP publish and serve identical inventory decisions with scoped evidence and recoverable asynchronous results", flush=True)


def release_digest(binary):
    digest = sha256()
    with binary.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--release-binary", type=Path, metavar="PATH",
                        help="Use the supplied production Go executable for the full-volume read-only queries.")
    release = parser.parse_args().release_binary
    if release:
        release = release.resolve(strict=True)
        metadata = command(["go", "version", "-m", str(release)]).stdout.splitlines()
        require("\tpath\trulehub/cmd/rulehub" in metadata and not any(
            "-tags" in line and "rulehub_testlogin" in line for line in metadata), "expected a production Rule Hub executable")
        digest = release_digest(release)
    prefix = "rulehub-plans-" + uuid4().hex[:8]
    with TemporaryDirectory(prefix=prefix) as temp:
        directory = Path(temp)
        binary = directory / "rulehub"
        command(["go", "build", "-tags", "rulehub_testlogin", "-o", str(binary), "./cmd/rulehub"], timeout=300)
        with database_containers(prefix, ("postgresql", "mysql")) as names, api_fixture() as api_port:
            ports = {**provision(names), "api": api_port}
            with platform_fixture(directory, binary, ports, api_port) as url:
                if not release:
                    exercise(Client(url), ports)
                    return
                path, key = prepare_release_check(Client(url), ports)
            # Stop the bootstrap process before starting the supplied binary with the same isolated DB and connection key.
            with platform_fixture(directory, release, ports, api_port) as url:
                reader = Client(url)
                reader.request("GET", path + "/rules?serviceVersion=1", token=key, status=403, error="OUTPUT_NOT_SUBSCRIBED")
                verify_volume(reader, path, key)
            require(release_digest(release) == digest, "the checked release executable changed during verification")
            print(f"PASS production executable sha256={digest}; scoped API key only, isolated synthetic sources", flush=True)


if __name__ == "__main__":
    main()
