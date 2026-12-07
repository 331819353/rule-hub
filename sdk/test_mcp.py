"""Regression tests for the Python SDK and read-only conclusions MCP adapter."""

import ast
import asyncio
import json
import sys
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from rulehub import RuleHub, RuleHubError, Topic

try:
    from mcp import Client, StdioServerParameters
except ImportError:  # pragma: no cover - optional dependency on hosts without requirements-mcp.txt
    Client = None
    StdioServerParameters = None


class Fixture(BaseHTTPRequestHandler):
    token = "synthetic-credential"

    def do_GET(self):
        if self.headers.get("X-API-Key") != self.token:
            self.send_error(401)
            return
        if self.path == "/api/v1/topics":
            payload = {"items": [{"topicCode": "stock", "outputs": {"conclusions": 3}}]}
        elif self.path in ("/api/v1/topics/stock/openapi.json", "/api/v1/topics/stock/openapi.json?serviceVersion=3"):
            payload = {"openapi": "3.1.0", "paths": {"/api/v1/topics/stock/conclusions": {"post": {}}}}
        elif self.path == "/api/v1/topics/stock/conclusions/parameters?serviceVersion=3":
            payload = {"serviceVersion": 3, "parameters": [{"name": "day", "type": "integer"}]}
        elif self.path == "/api/v1/topics/stock/jobs/job_1":
            payload = {"jobId": "job_1", "status": "succeeded", "executionId": "run_1"}
        elif self.path == "/api/v1/topics/stock/executions/run_1":
            payload = {"result": {"executionId": "run_1", "serviceVersion": 3}}
        else:
            self.send_error(404)
            return
        self.reply(payload)

    def do_POST(self):
        if self.headers.get("X-API-Key") != self.token or self.path != "/api/v1/topics/stock/conclusions?serviceVersion=3":
            self.send_error(403)
            return
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if self.headers.get("Prefer") == "respond-async":
            self.reply({"jobId": "job_1", "status": "queued", "idempotencyKey": self.headers.get("Idempotency-Key")}, status=202)
            return
        if request.get("params") == {"large": True}:
            self.reply({"large": "x" * 262144})
        else:
            self.reply({"params": request.get("params"), "serviceVersion": 3, "executionId": "run_1"})

    def reply(self, payload, status=200):
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps(payload).encode())

    def log_message(self, *_):
        pass


class SDKClientTest(unittest.TestCase):
    def test_conclusions_only_sdk_contract(self):
        self.assertFalse(hasattr(Topic, "rules"))
        self.assertFalse(hasattr(Topic, "rule"))
        with ThreadingHTTPServer(("127.0.0.1", 0), Fixture) as api:
            worker = threading.Thread(target=api.serve_forever, daemon=True)
            worker.start()
            try:
                client = RuleHub(f"http://127.0.0.1:{api.server_port}", Fixture.token, max_response_bytes=256 * 1024)
                topic = client.topic("stock")
                self.assertEqual(topic.versions, {"conclusions": 3})

                contract = topic.openapi("conclusions")
                self.assertIn("/api/v1/topics/stock/conclusions", contract["paths"])
                self.assertEqual(topic.parameters()["parameters"][0]["name"], "day")
                self.assertEqual(topic.parameters("conclusions")["serviceVersion"], 3)

                result = topic.query("conclusions", {"day": 1})
                self.assertEqual(result["executionId"], "run_1")
                self.assertEqual(topic.conclusions({"day": 2})["params"], {"day": 2})

                job = topic.query("conclusions", {"day": 1}, respond_async=True, idempotency_key="idem_1")
                self.assertEqual(job["jobId"], "job_1")
                self.assertEqual(job["idempotencyKey"], "idem_1")
                self.assertEqual(topic.job("job_1")["executionId"], "run_1")
                self.assertEqual(topic.execution("run_1")["serviceVersion"], 3)

                for invalid in ("rules", "data"):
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
                worker.join()

    def test_mcp_server_declares_conclusions_only_tools(self):
        tree = ast.parse(Path(__file__).with_name("mcp_server.py").read_text(encoding="utf-8"))
        tool_names = {
            node.name
            for node in tree.body
            if isinstance(node, ast.FunctionDef)
            and any(isinstance(dec, ast.Name) and dec.id == "read_tool" for dec in node.decorator_list)
        }
        self.assertEqual(tool_names, {"discover_topics", "get_contract", "query_output", "get_execution"})


@unittest.skipIf(Client is None, "mcp package is not installed; install sdk/requirements-mcp.txt to run stdio protocol tests")
class ProtocolTest(unittest.IsolatedAsyncioTestCase):
    async def test_read_only_tool_calls(self):
        with ThreadingHTTPServer(("127.0.0.1", 0), Fixture) as api:
            worker = threading.Thread(target=api.serve_forever, daemon=True)
            worker.start()
            try:
                params = StdioServerParameters(
                    command=sys.executable,
                    args=[str(Path(__file__).with_name("mcp_server.py"))],
                    env={
                        "RULEHUB_URL": f"http://127.0.0.1:{api.server_port}",
                        "RULEHUB_API_KEY": Fixture.token,
                        "PYTHONDONTWRITEBYTECODE": "1",
                    },
                )
                async with Client(params) as client:
                    available = (await client.list_tools()).tools
                    self.assertEqual(
                        {tool.name for tool in available},
                        {"discover_topics", "get_contract", "query_output", "get_execution"},
                    )
                    self.assertTrue(all(tool.annotations.read_only_hint for tool in available))
                    listing = await client.call_tool("discover_topics")
                    self.assertEqual(listing.structured_content["items"][0]["outputs"], {"conclusions": 3})
                    contract = await client.call_tool(
                        "get_contract",
                        {"topic_code": "stock", "output": "conclusions", "service_version": 3},
                    )
                    self.assertIn("/api/v1/topics/stock/conclusions", contract.structured_content["paths"])
                    args = {"topic_code": "stock", "output": "conclusions", "service_version": 3, "params": {"day": 1}}
                    response = await client.call_tool("query_output", args)
                    self.assertEqual(response.structured_content["params"], {"day": 1})
                    replay = await client.call_tool("get_execution", {"topic_code": "stock", "execution_id": "run_1"})
                    self.assertEqual(replay.structured_content["serviceVersion"], 3)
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
                worker.join()


if __name__ == "__main__":
    unittest.main()
