#!/usr/bin/env python3
"""Run the parameter editor browser regression against an isolated database and Rule Hub instance."""

import argparse
import json
import os
import shutil
import socket
import subprocess
import sys
import threading
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
from http.cookiejar import CookieJar
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from tempfile import TemporaryDirectory
from urllib.error import HTTPError
from urllib.parse import parse_qs, urlencode, urlsplit
from urllib.request import HTTPCookieProcessor, HTTPRedirectHandler, Request, build_opener
from uuid import uuid4

from five_source_fixtures import DB_NAME, ROOT, command, database_containers, platform_fixture, provision
from smoke import Client, publish, require, save
from smoke_five_sources import register_fixture_table


def verify_iam(directory, binary, ports, postgres_name, legacy_client):
    """Exercise a real OAuth redirect and callback against a Haier protocol fixture."""
    pending = {}
    accounts = iter(["iam-admin-fixture", "iam-user-fixture", "iam-admin-fixture"])

    class HoldRedirects(HTTPRedirectHandler):
        def redirect_request(self, *_):
            return None

    class IAM(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def reply(self, payload, status=200):
            data = json.dumps(payload).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def do_GET(self):
            request = urlsplit(self.path)
            if request.path == "/oauth/authorize":
                args = parse_qs(request.query)
                require(args["client_id"] == ["test-client"] and args["scope"] == ["read"]
                        and args["response_type"] == ["code"], "expected Haier authorization protocol")
                code = uuid4().hex
                pending[code] = next(accounts)
                self.send_response(302)
                self.send_header("Location", args["redirect_uri"][0] + "?" + urlencode({
                    "code": code, "state": args["state"][0],
                }))
                self.end_headers()
                return
            if request.path == "/api/oauth/account/info":
                token = self.headers.get("Access-Token", "")
                account = token.removeprefix("verified:")
                if token.startswith("verified:") and account in {"iam-admin-fixture", "iam-user-fixture"}:
                    self.reply({"resultCode": 0, "data": {"userName": account, "nickName": "IAM Fixture"}})
                    return
            self.reply({"resultCode": 1}, 404)

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            if self.path != "/api/oauth/token/code" or self.headers.get("Application-Key") != "test-client" \
                    or body.get("client_id") != "test-client" or body.get("client_secret") != "test-secret":
                self.reply({"resultCode": 1}, 401)
                return
            account = pending.pop(body.get("code"), None)
            if not account:
                self.reply({"resultCode": 1}, 401)
                return
            self.reply({"resultCode": 0, "data": {"access_token": "verified:" + account, "expires_in": 300}})

    with socket.socket() as reserved:
        reserved.bind(("127.0.0.1", 0))
        platform_port = reserved.getsockname()[1]
    with ThreadingHTTPServer(("127.0.0.1", 0), IAM) as provider:
        worker = threading.Thread(target=provider.serve_forever, daemon=True)
        worker.start()
        try:
            with platform_fixture(directory, binary, ports, overrides={
                "RULEHUB_PORT": str(platform_port),
                "HAIER_IAM_HOST": f"http://127.0.0.1:{provider.server_port}",
                "HAIER_IAM_CLIENT_ID": "test-client",
                "HAIER_IAM_CLIENT_SECRET": "test-secret",
                "HAIER_IAM_ADMIN_ACCOUNT": "iam-admin-fixture",
            }) as url:
                start = url + "/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession"
                jar = CookieJar()
                initiation = build_opener(HTTPCookieProcessor(jar), HoldRedirects())
                authorizations = []
                for _ in range(2):
                    try:
                        with initiation.open(start, timeout=8):
                            raise RuntimeError("expected IAM redirect")
                    except HTTPError as redirect:
                        with redirect:
                            require(redirect.code == 303 and redirect.headers.get("Location"), "expected IAM redirect")
                            authorizations.append(redirect.headers["Location"])
                client = build_opener(HTTPCookieProcessor(jar))
                expected = (("admin", "iam-admin-fixture"), ("user", "iam-user-fixture"))
                for authorization, (role, account) in zip(authorizations, expected):
                    with client.open(authorization, timeout=8) as response:
                        session = json.load(response)["data"]
                    user = session["user"]
                    require(user["account"] == account and user["role"] == role and user["displayName"] == "IAM Fixture",
                            "IAM verifies the identity and resolves the correct role")
                    if role == "admin":
                        require(user["userId"] == "user_support_a", "configured IAM administrator preserves ownership")
                bad_state = "login." + "a" * 43
                try:
                    client.open(url + "/idp/callback?" + urlencode({"state": bad_state, "code": "unused"}), timeout=5)
                except HTTPError as error:
                    require(error.code == 400 and json.load(error)["error"]["code"] == "IAM_LOGIN_STATE_INVALID",
                            "callback rejects a state from another browser")
                else:
                    raise RuntimeError("invalid IAM state was accepted")
                legacy_client.base_url = url
                legacy_client.admin("GET", "/session", status=401, error="UNAUTHENTICATED")
                verify_effective_admins(url, client, session, postgres_name)
                verify_session_renewal(url, jar, session, postgres_name)
        finally:
            provider.shutdown()
            worker.join(timeout=5)
    print("PASS overlapping IAM authorization, verified roles, callback state and session renewal", flush=True)


def verify_call_metrics(admin, postgres_name):
    command(["docker", "exec", "-i", postgres_name, "psql", "-U", "postgres", "-d", DB_NAME, "-v", "ON_ERROR_STOP=1"],
            stdin="""
        INSERT INTO rulehub_api_keys (key_id, secret_digest, key_prefix, label, topic_scopes, created_by, bindings)
        SELECT id, id, id, id, '{"metric_fixture":"sample_space"}', 'user_support_a',
               '{"metric_fixture":{"callerId":"fixture_machine","services":{}}}'
        FROM (VALUES ('metric_old'), ('metric_new')) AS fixture(id);
        INSERT INTO rulehub_api_key_calls
            (request_id,key_id,topic_code,operation,method,status,duration_ms,called_at)
        VALUES ('metrics_1','metric_old','metric_fixture','conclusions','POST',200,10,now()),
               ('metrics_2','metric_new','metric_fixture','conclusions','POST',429,20,now()),
               ('metrics_3','metric_new','metric_fixture','conclusions','POST',504,2300,now()),
               ('metrics_4','metric_old','metric_fixture','conclusions','POST',200,5000,now()-interval '25 hours'),
               ('metrics_5','metric_old','','discovery','GET',200,3,now());
        """)
    rows = admin.admin("GET", "/api-keys/metrics")["items"]
    sample = next(item for item in rows if item["topicCode"] == "metric_fixture")
    require(sample == {"callerId": "fixture_machine", "keyId": "", "scope": "sample_space",
                       "topicCode": "metric_fixture", "calls": 3, "successPercent": 33.33,
                       "p95Ms": 2300, "timeouts": 1, "rateLimited": 1}, "24h metrics combine rotated keys by caller")
    key_rows = admin.admin("GET", "/api-keys/metric_old/metrics")["items"]
    require(len(key_rows) == 2 and all(item["calls"] == 1 and item["successPercent"] == 100 for item in key_rows)
            and any(item["callerId"] == "" and item["keyId"] == "metric_old" and item["p95Ms"] == 3 for item in key_rows),
            "key metrics limit the requested key and attribute discovery to the credential")
    admin.admin("GET", "/api-keys/no_such_key/metrics", status=404, error="RESOURCE_NOT_FOUND")
    print("PASS 24-hour per-caller and per-topic metrics, percentiles, timeouts and rate limits", flush=True)


def verify_audit_storage(admin, scope, postgres_name):
    sql = ["docker", "exec", "-i", postgres_name, "psql", "-U", "postgres", "-d", DB_NAME, "-At", "-v", "ON_ERROR_STOP=1",
           "-v", "scope=" + scope]
    # Mixed-format records can overlap during rolling deployment. One record also uses an explicit time zone.
    command(sql, stdin="""
        UPDATE rulehub_tenants SET state=jsonb_set(state, '{audit}', COALESCE(state->'audit','[]') ||
            '[{"requestId":"older_format","actor":"fixture","action":"audit.fixture","at":"2026-01-01T08:00:00.5+08:00"}]')
        WHERE tenant_id=:'scope';
        INSERT INTO rulehub_audit_events(scope_id,request_id,actor,action,object_code,occurred_at)
            VALUES (:'scope', 'newer_format','fixture','audit.fixture','','2026-01-01T00:00:00Z');
    """)
    for base in ("/catalog", "/records/" + scope):
        events = admin.admin("GET", base + "/audit-logs?action=audit.fixture")["items"]
        require([x["requestId"] for x in events] == ["older_format", "newer_format"],
                "mixed-generation audit records appear once in chronological order")
    saved = command(sql, stdin="""SELECT count(*) FROM rulehub_audit_events WHERE scope_id=:'scope' AND action='user.disable';""")
    require(int(saved.stdout.strip()) >= 1, "real account changes are recorded in the audit relation")
    print("PASS legacy and transactional audit records merged and sorted in scope and catalog", flush=True)


def verify_effective_admins(url, member_browser, member_session, postgres_name):
    administrator = Client(url)
    signed_in = administrator.login()
    first = signed_in["user"]["userId"]
    verify_version_publishers(administrator, signed_in)
    verify_call_metrics(administrator, postgres_name)
    member = Client(url)
    member.browser, member.csrf = member_browser, member_session["csrfToken"]
    second = member_session["user"]["userId"]
    require(first == "user_support_a" and second.startswith("iam_"), "exercise migrated and fresh IAM identities")
    administrator.admin("POST", f"/users/{first}/disable", status=409, error="LAST_ADMIN_REQUIRED")
    administrator.admin("POST", f"/users/{second}/role", {"role": "admin"})

    def demote_self(client, user):
        request = Request(url + f"/api/v1/admin/users/{user}/role", data=b'{"role":"user"}', method="POST",
                          headers={"Content-Type": "application/json", "Origin": url, "X-CSRF-Token": client.csrf})
        try:
            response = client.browser.open(request, timeout=8)
        except HTTPError as exc:
            response = exc
        with response:
            return response.status, json.load(response).get("error", {}).get("code")

    with ThreadPoolExecutor(max_workers=2) as executor:
        first_result = executor.submit(demote_self, administrator, first)
        second_result = executor.submit(demote_self, member, second)
        outcomes = [first_result.result(), second_result.result()]
    require(sorted(outcomes) == [(200, None), (409, "LAST_ADMIN_REQUIRED")], "concurrent demotions retain one admin")

    if outcomes[1][0] == 200:
        administrator.admin("POST", f"/users/{second}/role", {"role": "admin"})
        member.admin("POST", f"/users/{first}/role", {"role": "user"})

    # Reapply startup SQL against the disposable database and verify that demotion survives.
    command(["docker", "exec", "-i", postgres_name, "psql", "-U", "postgres", "-d", DB_NAME, "-v", "ON_ERROR_STOP=1"],
            stdin=(ROOT / "internal/platform/migration.sql").read_text())
    require(member.admin("GET", f"/users/{first}")["role"] == "user", "restart preserves migrated account's role")
    member.admin("POST", f"/users/{first}/role", {"role": "admin"})
    member.admin("POST", f"/users/{first}/disable")
    member.admin("POST", f"/users/{second}/role", {"role": "user"}, status=409, error="LAST_ADMIN_REQUIRED")
    member.admin("POST", f"/users/{second}/disable", status=409, error="LAST_ADMIN_REQUIRED")
    verify_audit_storage(member, member_session["contentScope"], postgres_name)
    print("PASS effective IAM administrator survives concurrent demotions, disabled admins and startup migration", flush=True)


def verify_version_publishers(client, session):
    code = "version_publisher_regression"
    path = f"/records/{session['contentScope']}/topics/{code}"
    topic = client.admin("GET", path)
    prior = topic["currentVersion"]
    revision = save(client, path, topic["draftRevision"], {**topic["config"], "description": "IAM 发布人回归"})
    current = publish(client, path, revision, prior)
    items = client.admin("GET", "/catalog/versions?code=" + code + "&objectType=topic")["items"]
    releases = {item["version"]: item for item in items}
    actor = session["user"]
    require(releases[current]["publishedBy"] == actor["userId"]
            and releases[current]["publishedByName"] == actor["displayName"]
            and releases[current]["publishedByAccount"] == actor["account"], "new release records the authenticated IAM publisher")
    require(releases[prior]["publishedBy"] == actor["userId"] and releases[prior]["publishedByAccount"] == "primary"
            and not releases[prior].get("publishedByName"), "bootstrap migration preserves the original release identity")
    print("PASS release history distinguishes the local publisher from the IAM publisher after account migration", flush=True)


def verify_session_renewal(url, jar, session, postgres_name):
    cookie = next(cookie for cookie in jar if cookie.name == "rulehub_local_session")
    digest = sha256(cookie.value.encode()).hexdigest()
    selector = f"WHERE digest='{digest}'"

    def sql(statement):
        return command(["docker", "exec", postgres_name, "psql", "-U", "postgres", "-d", DB_NAME,
                        "-v", "ON_ERROR_STOP=1", "-Atc", statement]).stdout.strip()

    def request_session():
        request = Request(url + "/api/v1/admin/session", headers={"Cookie": f"{cookie.name}={cookie.value}"})
        with build_opener().open(request, timeout=8) as response:
            return json.load(response)["data"]["csrfToken"], response.headers.get("Set-Cookie")

    sql(f"UPDATE rulehub_sessions SET expires_at=now()+interval '2 hours' {selector}")
    with ThreadPoolExecutor(max_workers=4) as executor:
        results = list(executor.map(lambda _: request_session(), range(4)))
    require(all(csrf == session["csrfToken"] for csrf, _ in results), "renewal preserves the session CSRF token")
    renewed_cookies = [value for _, value in results if value]
    require(len(renewed_cookies) == 1 and renewed_cookies[0].startswith(f"{cookie.name}={cookie.value};")
            and "Max-Age=43200" in renewed_cookies[0], "concurrent requests extend the same browser session once")
    require(sql(f"SELECT expires_at>now()+interval '11 hours' FROM rulehub_sessions {selector}") == "t",
            "renewal extends the database session expiry")
    require(request_session()[1] is None, "recently renewed sessions skip further writes")
    sql(f"UPDATE rulehub_sessions SET expires_at=now()-interval '1 second' {selector}")
    try:
        request_session()
    except HTTPError as error:
        with error:
            require(error.code == 401 and json.load(error)["error"]["code"] == "UNAUTHENTICATED",
                    "expired sessions cannot be renewed")
    else:
        raise RuntimeError("expired session was accepted")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--headed", action="store_true", help="show the Chromium window")
    parser.add_argument("--only", help="run a single spec file", default=None)
    args = parser.parse_args()
    for program in ("docker", "go", "npm"):
        require(shutil.which(program), f"{program} is required")
    command(["docker", "info"], timeout=15)

    print("Building the Rule Hub frontend", flush=True)
    command(["npm", "run", "build", "--prefix", "frontend"], timeout=180)
    with TemporaryDirectory(prefix="rulehub-parameter-editor-") as scratch:
        directory = Path(scratch)
        binary = directory / "rulehub"
        command(["go", "build", "-tags", "rulehub_testlogin", "-o", str(binary), "./cmd/rulehub"], timeout=300)
        with database_containers("rulehub-parameter-editor-" + uuid4().hex[:10], ("postgresql",)) as names:
            ports = provision(names)
            with platform_fixture(directory, binary, ports) as url:
                client = Client(url)
                session = client.login()
                tenant = session["contentScope"]
                _, table = register_fixture_table(client, "/records/" + tenant, session["user"]["userId"],
                                                  "postgresql", ports["postgresql"])
                env = {**os.environ, "RULEHUB_E2E_BASE_URL": url, "RULEHUB_E2E_DATA": json.dumps({
                    "tenantId": tenant, "tableId": table.table_id, "fields": table.fields,
                })}
                browser = ["npm", "exec", "--", "playwright", "test"]
                if args.only:
                    browser.append(args.only)
                if args.headed:
                    browser.append("--headed")
                subprocess.run(browser, cwd=ROOT / "frontend", env=env, check=True, timeout=180)
                unit = client.admin("POST", f"/records/{tenant}/scenes", {
                    "code": "version_publisher_unit",
                    "config": {"name": "发布人回归单元", "datasets": [{"datasetId": "events", "tableId": table.table_id}]},
                }, status=201)
                unit_ver = publish(client, f"/records/{tenant}/scenes/{unit['code']}", unit["draftRevision"])
                topic = client.admin("POST", f"/records/{tenant}/topics", {
                    "code": "version_publisher_regression",
                    "config": {
                        "name": "发布人回归主题",
                        "outputs": {"conclusions": True},
                        "sections": [{"sectionCode": "main", "title": "主单元", "sceneCode": unit["code"], "sceneVersion": unit_ver}],
                    },
                }, status=201)
                publish(client, f"/records/{tenant}/topics/{topic['code']}", topic["draftRevision"])
                synthetic_user = Client(url).login("secondary")["user"]["userId"]
                client.admin("POST", f"/users/{synthetic_user}/role", {"role": "admin"})
            verify_iam(directory, binary, ports, names["postgresql"], client)


if __name__ == "__main__":
    try:
        main()
    except (OSError, RuntimeError, subprocess.SubprocessError) as exc:
        print(f"FAIL {exc}", file=sys.stderr)
        sys.exit(1)
    except KeyboardInterrupt:
        sys.exit(130)
