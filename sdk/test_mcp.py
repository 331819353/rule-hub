"""Regression tests for the Python SDK (ticket exchange + SSE conclusions) and read-only MCP adapter."""

import ast
import asyncio
import json
import sys
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

sys.path.insert(0, str(Path(__file__).resolve().parent))
from rulehub import RuleHub, RuleHubError, Topic


def sse(payload):
    """Encodes one public SSE event: a single data line naming itself in data.event."""
    return f"data: {json.dumps(payload, ensure_ascii=False)}\n\n"

try:
    from mcp import Client, StdioServerParameters
except ImportError:  # pragma: no cover - optional dependency on hosts without requirements-mcp.txt
    Client = None
    StdioServerParameters = None


class Fixture(BaseHTTPRequestHandler):
    username = "ak_fixture_user"
    password = "fixture-long-lived-secret-password"

    def _authorized(self):
        expected = f"Bearer {self.server.active_ticket}"
        return self.headers.get("Authorization") == expected

    def do_GET(self):
        if not self._authorized():
            self.reply_json({"requestId": "req_auth", "error": {"code": "TICKET_EXPIRED", "message": "Exchange a fresh ticket"}}, status=401)
            return
        if self.path == "/api/v1/topics":
            payload = {"items": [{"topicCode": "stock", "outputs": {"conclusions": 3, "data": 3}}]}
        elif self.path in ("/api/v1/topics/stock/openapi.json", "/api/v1/topics/stock/openapi.json?serviceVersion=3"):
            payload = {
                "openapi": "3.1.0",
                "paths": {
                    "/api/v1/auth/token": {"post": {}},
                    "/api/v1/topics/stock/conclusions": {
                        "post": {"responses": {"200": {"content": {"text/event-stream": {}}}}}
                    },
                },
            }
        elif self.path == "/api/v1/topics/stock/conclusions/parameters?serviceVersion=3":
            payload = {"serviceVersion": 3, "parameters": [{"name": "day", "type": "integer"}]}
        elif self.path.startswith("/api/v1/topics/stock/data/run_2?"):
            query = parse_qs(urlsplit(self.path).query)
            payload = self.data_page(int(query["page"][0]), int(query["pageSize"][0]))
        elif self.path == "/api/v1/topics/stock/jobs/job_1":
            payload = {"jobId": "job_1", "status": "succeeded", "executionId": "run_1"}
        elif self.path == "/api/v1/topics/stock/executions/run_1":
            payload = {
                "title": "库存风险结论",
                "sections": [{"heading": "摘要", "layout": "paragraphs", "items": ["库存正常"]}],
            }
        else:
            self.send_error(404)
            return
        self.reply_json(payload)

    def do_POST(self):
        raw = self.rfile.read(int(self.headers.get("Content-Length", "0")))
        request = json.loads(raw) if raw else {}
        if self.path == "/api/v1/auth/token":
            self.server.token_requests += 1
            if request.get("username") != self.username or request.get("password") != self.password:
                self.reply_json({"requestId": "req_login", "error": {"code": "INVALID_CREDENTIALS", "message": "Invalid username or password"}}, status=401)
                return
            self.server.ticket_seq += 1
            self.server.active_ticket = f"rht_ticket_{self.server.ticket_seq}"
            self.reply_json({
                "accessToken": self.server.active_ticket,
                "tokenType": "Bearer",
                "expiresIn": 3600,
                "expiresAt": "2026-12-07T22:30:00Z",
            })
            return

        if not self._authorized():
            self.reply_json({"requestId": "req_auth", "error": {"code": "TICKET_EXPIRED", "message": "Exchange a fresh ticket"}}, status=401)
            return
        if self.path == "/api/v1/topics/stock/data?serviceVersion=3":
            self.server.data_queries += 1
            self.reply_json(self.data_page(request.get("page", 1), request["pageSize"]))
            return
        if self.path != "/api/v1/topics/stock/conclusions?serviceVersion=3":
            self.send_error(403)
            return
        if self.headers.get("Prefer") == "respond-async":
            self.reply_json(
                {"jobId": "job_1", "status": "queued", "idempotencyKey": self.headers.get("Idempotency-Key")},
                status=202,
            )
            return
        params = request.get("params") or {}
        if params.get("deltas"):
            self.reply_sse([
                ": keep-alive\n\n",
                sse({"event": "message", "answer": "<h3>库存"}),
                sse({"event": "message", "answer": "结论</h3><section><h4>总览</h4><p>实时"}),
                sse({"event": "message", "answer": "增量</p></section>"}),
            ])
            return
        if params.get("large"):
            self.reply_sse([
                ": keep-alive\n\n",
                sse({"event": "message", "answer": "x" * 262144}),
            ])
            return
        day = params.get("day", 0)
        self.reply_sse([
            ": keep-alive\n\n",
            sse({"event": "message", "answer": f"<h3>库存结论 D{day}"}),
            sse({"event": "message", "answer": "</h3><section><h4>总览</h4><p>"}),
            sse({"event": "message", "answer": f"第 {day} 天库存整体可控</p></section>"}),
        ])

    def data_page(self, page, size):
        """One page of a five-row dataset, shaped like the platform's data endpoint."""
        rows = [{"no": str(n)} for n in range(5)][(page - 1) * size:page * size]
        return {"executionId": "run_2", "title": "库存", "datasets": [
            {"resultId": "stock.1", "name": "明细", "rows": rows, "total": 5, "page": page, "pageSize": size, "totalPages": -(-5 // size)}]}

    def reply_json(self, payload, status=200):
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("X-Request-ID", "req_fixture_1")
        self.end_headers()
        self.wfile.write(json.dumps(payload).encode("utf-8"))

    def reply_sse(self, chunks):
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream; charset=utf-8")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("X-Accel-Buffering", "no")
        self.send_header("X-Request-ID", "req_fixture_sse")
        self.end_headers()
        for chunk in chunks:
            self.wfile.write(chunk.encode("utf-8"))
            self.wfile.flush()

    def log_message(self, *_):
        pass


def start_fixture():
    api = ThreadingHTTPServer(("127.0.0.1", 0), Fixture)
    api.ticket_seq = 0
    api.token_requests = 0
    api.data_queries = 0
    api.active_ticket = ""
    worker = threading.Thread(target=api.serve_forever, daemon=True)
    worker.start()
    return api, worker


class SDKClientTest(unittest.TestCase):
    def test_ticket_exchange_auto_refresh_and_sse_conclusions(self):
        self.assertFalse(hasattr(Topic, "rules"))
        self.assertFalse(hasattr(Topic, "rule"))
        api, worker = start_fixture()
        try:
            url = f"http://127.0.0.1:{api.server_port}"
            client = RuleHub(url, username=Fixture.username, password=Fixture.password, max_response_bytes=256 * 1024)
            topic = client.topic("stock")
            self.assertEqual(api.token_requests, 1)
            self.assertEqual(topic.versions, {"conclusions": 3, "data": 3})

            # Subsequent calls reuse the cached ticket.
            contract = topic.openapi("conclusions")
            self.assertIn("/api/v1/auth/token", contract["paths"])
            self.assertIn("text/event-stream", contract["paths"]["/api/v1/topics/stock/conclusions"]["post"]["responses"]["200"]["content"])
            self.assertEqual(topic.parameters()["parameters"][0]["name"], "day")
            self.assertEqual(api.token_requests, 1)

            result = topic.query("conclusions", {"day": 1})
            self.assertEqual(result, {"answer": "<h3>库存结论 D1</h3><section><h4>总览</h4><p>第 1 天库存整体可控</p></section>"})
            self.assertEqual(api.token_requests, 1)

            # Simulate server-side ticket expiry: SDK automatically exchanges a fresh ticket on 401 and retries.
            api.active_ticket = "rht_rotated_elsewhere"
            convenience = topic.conclusions({"day": 2})
            self.assertTrue(convenience["answer"].startswith("<h3>库存结论 D2</h3>"))
            self.assertEqual(api.token_requests, 2)

            events = list(topic.stream_conclusions({"day": 3}))
            self.assertEqual({name for name, _ in events}, {"message"})
            self.assertEqual(events[0][1], {"event": "message", "answer": "<h3>库存结论 D3"})

            # stream_answer yields the HTML fragments as they arrive.
            fragments = list(topic.stream_answer({"deltas": True}))
            self.assertEqual(fragments, ["<h3>库存", "结论</h3><section><h4>总览</h4><p>实时", "增量</p></section>"])
            self.assertEqual(topic.conclusions({"deltas": True})["answer"], "".join(fragments))

            # Pre-exchanged access_token mode works without calling /api/v1/auth/token.
            direct = RuleHub(url, access_token=api.active_ticket)
            self.assertEqual(direct.topic("stock").versions, {"conclusions": 3, "data": 3})
            self.assertEqual(api.token_requests, 2)

            # Wrong password fails with 401 RuleHubError.
            bad = RuleHub(url, username=Fixture.username, password="wrong-password")
            with self.assertRaises(RuleHubError) as auth_ctx:
                bad.topics()
            self.assertEqual(auth_ctx.exception.status, 401)
            self.assertEqual(auth_ctx.exception.code, "INVALID_CREDENTIALS")

            job = topic.query("conclusions", {"day": 1}, respond_async=True, idempotency_key="idem_1")
            self.assertEqual(job["jobId"], "job_1")
            self.assertEqual(job["idempotencyKey"], "idem_1")
            self.assertEqual(topic.job("job_1")["executionId"], "run_1")
            execution = topic.execution("run_1")
            self.assertEqual(set(execution.keys()), {"title", "sections"})
            self.assertEqual(execution["title"], "库存风险结论")

            # Data pages after the first are read from the stored result, not processed again.
            self.assertEqual([row["no"] for row in topic.iter_rows({"day": 1}, "stock.1", page_size=2)], ["0", "1", "2", "3", "4"])
            self.assertEqual(api.data_queries, 1)
            self.assertEqual(topic.data({"day": 1}, page=3, page_size=2)["datasets"][0]["rows"], [{"no": "4"}])

            for invalid in ("rules", "chart"):
                with self.assertRaises(ValueError):
                    topic.openapi(invalid)
                with self.assertRaises(ValueError):
                    topic.parameters(invalid)
                with self.assertRaises(ValueError):
                    topic.query(invalid, {})

            with self.assertRaises(RuleHubError) as ctx:
                topic.query("conclusions", {"large": True})
            self.assertEqual(ctx.exception.code, "RESPONSE_TOO_LARGE")

        finally:
            api.shutdown()
            api.server_close()
            worker.join()

    def test_mcp_server_declares_read_only_tools(self):
        tree = ast.parse(Path(__file__).with_name("mcp_server.py").read_text(encoding="utf-8"))
        tool_names = {
            node.name
            for node in tree.body
            if isinstance(node, ast.FunctionDef)
            and any(isinstance(dec, ast.Name) and dec.id == "read_tool" for dec in node.decorator_list)
        }
        self.assertEqual(tool_names, {"discover_topics", "get_contract", "query_output", "get_data_page", "get_execution"})


@unittest.skipIf(Client is None, "mcp package is not installed; install sdk/requirements-mcp.txt to run stdio protocol tests")
class ProtocolTest(unittest.IsolatedAsyncioTestCase):
    async def test_read_only_tool_calls(self):
        api, worker = start_fixture()
        try:
            params = StdioServerParameters(
                command=sys.executable,
                args=[str(Path(__file__).with_name("mcp_server.py"))],
                env={
                    "RULEHUB_URL": f"http://127.0.0.1:{api.server_port}",
                    "RULEHUB_USERNAME": Fixture.username,
                    "RULEHUB_PASSWORD": Fixture.password,
                    "PYTHONDONTWRITEBYTECODE": "1",
                },
            )
            async with Client(params) as client:
                available = (await client.list_tools()).tools
                self.assertEqual(
                    {tool.name for tool in available},
                    {"discover_topics", "get_contract", "query_output", "get_data_page", "get_execution"},
                )
                self.assertTrue(all(tool.annotations.read_only_hint for tool in available))
                listing = await client.call_tool("discover_topics")
                self.assertEqual(listing.structured_content["items"][0]["outputs"], {"conclusions": 3, "data": 3})
                contract = await client.call_tool(
                    "get_contract",
                    {"topic_code": "stock", "output": "conclusions", "service_version": 3},
                )
                self.assertIn("/api/v1/topics/stock/conclusions", contract.structured_content["paths"])
                args = {"topic_code": "stock", "output": "conclusions", "service_version": 3, "params": {"day": 1}}
                response = await client.call_tool("query_output", args)
                self.assertEqual(response.structured_content, {"answer": "<h3>库存结论 D1</h3><section><h4>总览</h4><p>第 1 天库存整体可控</p></section>"})
                page = await client.call_tool("get_data_page", {"topic_code": "stock", "execution_id": "run_2", "result_id": "stock.1", "page": 2, "page_size": 3})
                self.assertEqual(page.structured_content["datasets"][0]["rows"], [{"no": "3"}, {"no": "4"}])
                replay = await client.call_tool("get_execution", {"topic_code": "stock", "execution_id": "run_1"})
                self.assertEqual(replay.structured_content["title"], "库存风险结论")
                oversized = await client.call_tool("query_output", {**args, "params": {"large": True}})
                self.assertTrue(oversized.is_error)
                self.assertIn("RESPONSE_TOO_LARGE", oversized.content[0].text)
                rejected = await client.call_tool(
                    "get_contract",
                    {"topic_code": "stock", "output": "rules", "service_version": 3},
                )
                self.assertTrue(rejected.is_error)
        finally:
            await asyncio.to_thread(api.shutdown)
            api.server_close()
            worker.join()


if __name__ == "__main__":
    unittest.main()
