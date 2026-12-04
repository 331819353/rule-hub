"""Protocol regression for the read-only MCP adapter. Requires requirements-mcp.txt."""

import asyncio
import json
import sys
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from mcp import Client, StdioServerParameters


class Fixture(BaseHTTPRequestHandler):
    token = "synthetic-credential"

    def do_GET(self):
        if self.headers.get("X-API-Key") != self.token:
            self.send_error(401)
            return
        if self.path == "/api/v1/topics":
            payload = {"items": [{"topicCode": "stock", "outputs": {"conclusions": 3}}]}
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
        if request.get("params") == {"large": True}:
            self.reply({"large": "x" * 262144})
        else:
            self.reply({"params": request.get("params"), "serviceVersion": 3, "executionId": "run_1"})

    def reply(self, payload):
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps(payload).encode())

    def log_message(self, *_):
        pass


class ProtocolTest(unittest.IsolatedAsyncioTestCase):
    async def test_read_only_tool_calls(self):
        with ThreadingHTTPServer(("127.0.0.1", 0), Fixture) as api:
            worker = threading.Thread(target=api.serve_forever, daemon=True)
            worker.start()
            try:
                params = StdioServerParameters(command=sys.executable,
                    args=[str(Path(__file__).with_name("mcp_server.py"))],
                    env={"RULEHUB_URL": f"http://127.0.0.1:{api.server_port}", "RULEHUB_API_KEY": Fixture.token, "PYTHONDONTWRITEBYTECODE": "1"})
                async with Client(params) as client:
                    available = (await client.list_tools()).tools
                    self.assertEqual({tool.name for tool in available}, {"discover_topics", "get_contract", "list_rules",
                                                                         "read_rule", "query_output", "get_execution"})
                    self.assertTrue(all(tool.annotations.read_only_hint for tool in available))
                    listing = await client.call_tool("discover_topics")
                    self.assertEqual(listing.structured_content["items"][0]["outputs"], {"conclusions": 3})
                    args = {"topic_code": "stock", "output": "conclusions", "service_version": 3, "params": {"day": 1}}
                    response = await client.call_tool("query_output", args)
                    self.assertEqual(response.structured_content["params"], {"day": 1})
                    replay = await client.call_tool("get_execution", {"topic_code": "stock", "execution_id": "run_1"})
                    self.assertEqual(replay.structured_content["serviceVersion"], 3)
                    oversized = await client.call_tool("query_output", {**args, "params": {"large": True}})
                    self.assertTrue(oversized.is_error)
                    self.assertIn("RESPONSE_TOO_LARGE", oversized.content[0].text)
            finally:
                await asyncio.to_thread(api.shutdown)
                worker.join()


if __name__ == "__main__":
    unittest.main()
