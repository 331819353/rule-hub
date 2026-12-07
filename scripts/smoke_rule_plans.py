#!/usr/bin/env python3
"""Verify deterministic rule-configuration publishing and conclusion-only topic APIs on MySQL and HTTP."""

import argparse
from hashlib import sha256
from pathlib import Path
from tempfile import TemporaryDirectory
from uuid import uuid4

from five_source_fixtures import api_fixture, command, database_containers, platform_fixture, provision
from smoke import Client, exchange_ticket, publish, require, save
from smoke_five_sources import register_fixture_table


STOCK_RULE = {
    "ruleId": "stock_risk",
    "type": "anomaly",
    "name": "低于安全库存",
    "weight": 50,
    "enabled": True,
    "instruction": "当 amount 小于 1234.500 时，标记为库存风险并统计风险记录数",
}


def inventory_sources(client, ports):
    session = client.login()
    scope, user = session["contentScope"], session["user"]["userId"]
    base = "/records/" + scope
    datasets = []
    fixtures = {}
    for kind in ("mysql", "api"):
        source_id, source = register_fixture_table(client, base, user, kind, ports[kind])
        fixtures[kind] = source
        datasets.append({
            "datasetId": kind,
            "name": kind,
            "sourceId": source_id,
            "tableId": source.table_id,
            "filter": {"fieldId": source.fields["id"], "operator": "gte", "value": 12000},
        })
    return scope, base, datasets, fixtures


def exercise(client, ports):
    scope, base, datasets, _ = inventory_sources(client, ports)
    unit = client.admin("POST", base + "/scenes", {"config": {"name": "安全库存复核", "datasets": datasets}}, status=201)
    code = unit["code"]
    version = publish(client, base + "/scenes/" + code, unit["draftRevision"])

    # Workspace troubleshooting assistant and precompiled execution-plan endpoints are removed.
    client.admin("POST", base + "/assistant/contexts", {
        "pageInstanceId": uuid4().hex, "page": {"kind": "scene", "resourceCode": code},
    }, status=404, error="RESOURCE_NOT_FOUND")
    rule_path = base + "/rule-configurations/" + code
    draft = client.admin("GET", rule_path)
    config = {"analysisUnitCode": code, "analysisUnitVersion": version, "agentLogicRules": [STOCK_RULE]}
    client.admin("POST", rule_path + "/execution-plan", {"config": config}, status=404, error="RESOURCE_NOT_FOUND")

    # Empty rules are rejected on publish.
    empty_rev = save(client, rule_path, draft["draftRevision"], {
        "analysisUnitCode": code, "analysisUnitVersion": version, "agentLogicRules": [],
    })
    client.admin("POST", rule_path + "/publish", {
        "draftRevision": empty_rev, "expectedCurrentVersion": None, "changeNote": "empty rules",
    }, key=uuid4().hex, status=422, error="INVALID_CONFIGURATION")

    # Unresolved optimization conflicts block publish.
    conflict_rev = save(client, rule_path, empty_rev, {
        **config,
        "ruleOptimization": {
            "summary": "存在未解决冲突",
            "conflicts": [{"message": "阈值口径冲突", "sourceRuleIds": ["stock_risk"]}],
        },
    })
    client.admin("POST", rule_path + "/publish", {
        "draftRevision": conflict_rev, "expectedCurrentVersion": None, "changeNote": "unresolved conflict",
    }, key=uuid4().hex, status=422, error="RULE_OPTIMIZATION_CONFLICTS")

    # Valid rule configuration publishes deterministically without Pi script compilation.
    revision = save(client, rule_path, conflict_rev, config)
    rule_version = publish(client, rule_path, revision)
    section = {
        "sectionCode": "stock",
        "title": "库存",
        "sceneCode": code,
        "sceneVersion": rule_version,
        "ruleConfiguration": True,
    }
    topic_config = {
        "name": "库存风险",
        "description": "MySQL 与 HTTP 双源库存结论",
        "sections": [section],
        "outputs": {"conclusions": True},
    }
    topic = client.admin("POST", base + "/topics", {"config": topic_config}, status=201)
    topic_code = topic["code"]
    topic_path = base + "/topics/" + topic_code
    publish(client, topic_path, topic["draftRevision"])

    # API key issuance accepts conclusions only.
    client.admin("POST", "/api-keys", {
        "name": "invalid-output",
        "topics": [{"scope": scope, "code": topic_code, "outputTypes": ["rules"]}],
    }, status=400, error="INVALID_REQUEST")
    issued = client.admin("POST", "/api-keys", {
        "name": "inventory-agent",
        "topics": [{"scope": scope, "code": topic_code, "outputTypes": ["conclusions"]}],
    }, status=201)
    key = exchange_ticket(client, issued["username"], issued["password"])
    path = "/api/v1/topics/" + topic_code

    discovered, _ = client.request("GET", "/api/v1/topics", token=key)
    matched = [item for item in discovered["items"] if item["topicCode"] == topic_code]
    require(len(matched) == 1 and matched[0]["outputs"] == {"conclusions": 1},
            "topic discovery exposes conclusions version 1 only")

    contract, _ = client.request("GET", path + "/openapi.json?serviceVersion=1", token=key)
    require("/api/v1/auth/token" in contract["paths"]
            and path + "/conclusions" in contract["paths"]
            and path + "/rules" not in contract["paths"]
            and path + "/data" not in contract["paths"],
            "OpenAPI advertises ticket exchange and conclusions endpoint only")
    require("text/event-stream" in contract["paths"][path + "/conclusions"]["post"]["responses"]["200"]["content"],
            "OpenAPI conclusions endpoint advertises SSE text/event-stream")
    client.request("GET", path + "/rules", token=key, status=404, error="RESOURCE_NOT_FOUND")
    client.request("POST", path + "/data", {"params": {}}, token=key, status=404, error="RESOURCE_NOT_FOUND")

    # Publish v2 and verify pinned v1 vs latest version resolution on parameter contract.
    current = client.admin("GET", topic_path)
    rev2 = save(client, topic_path, current["draftRevision"], {**topic_config, "description": "第二版"})
    publish(client, topic_path, rev2, previous=1)
    v1_params, _ = client.request("GET", path + "/conclusions/parameters?serviceVersion=1", token=key)
    latest_params, _ = client.request("GET", path + "/conclusions/parameters", token=key)
    require(v1_params["serviceVersion"] == 1 and latest_params["serviceVersion"] == 2,
            "pinned v1 and latest v2 resolve independently after publishing v2")

    client.admin("DELETE", f"/api-keys/{issued['keyId']}")
    client.request("GET", path + "/conclusions/parameters", token=key,
                   status=401, error="INVALID_TICKET")
    print("PASS deterministic rule-config publish, conflict gating, and conclusion-only topic contract on MySQL + HTTP", flush=True)


def release_digest(binary):
    digest = sha256()
    with binary.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--release-binary", type=Path, metavar="PATH",
                        help="Verify the supplied production Go executable exposes conclusion-only read-only endpoints.")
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
            with platform_fixture(directory, binary, ports) as url:
                if not release:
                    exercise(Client(url), ports)
                    return
                client = Client(url)
                scope, base, datasets, _ = inventory_sources(client, ports)
                unit = client.admin("POST", base + "/scenes", {"config": {"name": "正式构建核验", "datasets": datasets}}, status=201)
                ver = publish(client, base + "/scenes/" + unit["code"], unit["draftRevision"])
                rp = base + "/rule-configurations/" + unit["code"]
                rd = client.admin("GET", rp)
                rv = publish(client, rp, save(client, rp, rd["draftRevision"], {
                    "analysisUnitCode": unit["code"], "analysisUnitVersion": ver, "agentLogicRules": [STOCK_RULE],
                }))
                topic = client.admin("POST", base + "/topics", {"config": {
                    "name": "正式构建结论验收",
                    "outputs": {"conclusions": True},
                    "sections": [{"sectionCode": "stock", "title": "库存", "sceneCode": unit["code"],
                                  "sceneVersion": rv, "ruleConfiguration": True}],
                }}, status=201)
                publish(client, base + "/topics/" + topic["code"], topic["draftRevision"])
                issued = client.admin("POST", "/api-keys", {"name": "synthetic-release-check", "topics": [
                    {"scope": scope, "code": topic["code"], "outputTypes": ["conclusions"]},
                ]}, status=201)
                path, creds = "/api/v1/topics/" + topic["code"], (issued["username"], issued["password"])
            with platform_fixture(directory, release, ports) as url:
                reader = Client(url)
                key = exchange_ticket(reader, creds[0], creds[1])
                reader.request("GET", path + "/rules", token=key, status=404, error="RESOURCE_NOT_FOUND")
                params, _ = reader.request("GET", path + "/conclusions/parameters?serviceVersion=1", token=key)
                require(params["serviceVersion"] == 1, "release executable serves pinned conclusion parameters")
            require(release_digest(release) == digest, "the checked release executable changed during verification")
            print(f"PASS production executable sha256={digest}; conclusion-only contract verified", flush=True)


if __name__ == "__main__":
    main()
