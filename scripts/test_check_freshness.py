"""Offline CLI regression for the authorized SSE freshness check with ticket exchange."""

import json
import os
from datetime import datetime, timedelta, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import unittest
from urllib.parse import urlsplit


SCRIPT = Path(__file__).with_name("check_freshness.py")
USERNAME = "ak_fixture_freshness"
PASSWORD = "fixture-private-password"
TICKET = "rht_fixture_ticket_token"
PRIVATE = "fixture-private-row"
WATERMARK_PATH = "/sections/0/rows/*/1"


class Fixture(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def answer(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"]))) if "Content-Length" in self.headers else {}
        route = urlsplit(self.path)
        if route.path == "/api/v1/auth/token":
            if body.get("username") != USERNAME or body.get("password") != PASSWORD:
                encoded = json.dumps({"error": {"code": PRIVATE, "message": PASSWORD}}).encode("utf-8")
                self.send_response(401)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(encoded)))
                self.end_headers()
                self.wfile.write(encoded)
                return
            encoded = json.dumps({
                "accessToken": TICKET, "tokenType": "Bearer", "expiresIn": 3600, "expiresAt": "2026-12-07T22:30:00Z",
            }).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(encoded)))
            self.end_headers()
            self.wfile.write(encoded)
            return

        self.server.calls.append((self.command, route.path, route.query, body))
        case = body.get("params", {}).get("case", "")
        if self.headers.get("Authorization") != f"Bearer {TICKET}" or case == "denied":
            encoded = json.dumps({"error": {"code": PRIVATE, "message": PASSWORD}}).encode("utf-8")
            self.send_response(403)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(encoded)))
            self.end_headers()
            self.wfile.write(encoded)
            return

        now = datetime.now(timezone.utc)
        iso = lambda delta: (now + timedelta(seconds=delta)).isoformat()
        stamps = [iso(-10), (now - timedelta(seconds=130)).astimezone(timezone(timedelta(hours=8))).isoformat()]
        if case == "missing":
            stamps[1] = None
        if case == "offset":
            stamps[1] = "2026-01-01T00:00:00+01:80"
        if case == "naive":
            stamps[1] = "2026-01-01T00:00:00"
        if case == "future":
            stamps[1] = iso(3600)
        if case == "empty":
            stamps = []

        if case == "stream_error":
            chunks = [
                ": keep-alive\n\n",
                f'event: error\ndata: {json.dumps({"code": "ANALYSIS_FAILED", "message": PRIVATE})}\n\n',
            ]
        elif case == "truncated":
            chunks = [
                f'event: conclusion\ndata: {json.dumps({"type": "title", "title": "fixture"})}\n\n',
            ]
        elif case == "oversize":
            chunks = [
                f'event: conclusion\ndata: {json.dumps({"type": "title", "title": "fixture"})}\n\n',
                f'event: conclusion\ndata: {json.dumps({"type": "section", "index": 0, "heading": "pad", "layout": "paragraphs", "items": [PRIVATE * 70000]})}\n\n',
                'event: done\ndata: {"done":true}\n\n',
            ]
        else:
            rows = [[f"item_{idx}", stamp] for idx, stamp in enumerate(stamps, start=1)]
            section = {"type": "section", "index": 0, "heading": "水位", "layout": "table", "columns": ["对象", "时间"], "rows": rows}
            chunks = [
                ": keep-alive\n\n",
                f'event: conclusion\ndata: {json.dumps({"type": "title", "title": "fixture"})}\n\n',
                f'event: conclusion\ndata: {json.dumps(section, ensure_ascii=False)}\n\n',
                'event: done\ndata: {"done":true}\n\n',
            ]

        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream; charset=utf-8")
        self.send_header("Cache-Control", "no-cache")
        self.end_headers()
        for chunk in chunks:
            self.wfile.write(chunk.encode("utf-8"))
            self.wfile.flush()

    do_GET = do_POST = answer


class FreshnessTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = ThreadingHTTPServer(("127.0.0.1", 0), Fixture)
        cls.server.calls = []
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()
        cls.thread.join()

    def run_check(self, expected_exit, **fields):
        config = {"topicCode": "fixture", "output": "conclusions", "serviceVersion": 7, "aggregation": "latest",
                  "watermarkPath": WATERMARK_PATH, "maxAgeSeconds": 60, **fields}
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "check.json"
            path.write_text(json.dumps(config), encoding="utf-8")
            env = {k: v for k, v in os.environ.items() if not k.startswith("RULEHUB_")}
            env.update(
                RULEHUB_URL=f"http://127.0.0.1:{self.server.server_port}",
                RULEHUB_USERNAME=USERNAME,
                RULEHUB_PASSWORD=PASSWORD,
                no_proxy="127.0.0.1",
                NO_PROXY="127.0.0.1",
            )
            proc = subprocess.run([sys.executable, str(SCRIPT), str(path)], env=env,
                                  capture_output=True, text=True, timeout=25)
        self.assertEqual(proc.stderr, "")
        self.assertNotIn(PRIVATE, proc.stdout)
        self.assertNotIn(PASSWORD, proc.stdout)
        self.assertNotIn(TICKET, proc.stdout)
        self.assertEqual(proc.returncode, expected_exit, proc.stdout)
        result = json.loads(proc.stdout)
        self.assertTrue(result.keys() <= {"status", "reason", "lagSeconds", "sampleCount", "aggregation",
                                          "serviceVersion", "httpStatus"})
        return result

    def test_fresh_latest_and_stale_oldest(self):
        result = self.run_check(0, sectionCode="main", datasetId="device")
        self.assertEqual(self.server.calls[-1], ("POST", "/api/v1/topics/fixture/conclusions", "serviceVersion=7",
                                                 {"sectionCode": "main", "datasetId": "device", "params": {}}))
        self.assertEqual((result["status"], result["sampleCount"]), ("fresh", 2))
        self.assertLessEqual(10, result["lagSeconds"])
        self.assertLessEqual(result["lagSeconds"], 60)
        result = self.run_check(1, aggregation="oldest")
        self.assertEqual(result["status"], "stale")
        self.assertGreaterEqual(result["lagSeconds"], 130)

    def test_invalid_or_missing_watermark(self):
        for case, reason in (("missing", "missing_watermark"), ("empty", "missing_watermark"),
                             ("naive", "invalid_watermark"), ("offset", "invalid_watermark"),
                             ("future", "future_watermark")):
            with self.subTest(case=case):
                self.assertEqual(self.run_check(2, params={"case": case}), {"status": "unknown", "reason": reason})

    def test_rejects_removed_outputs_before_request(self):
        calls = len(self.server.calls)
        for fields in ({"output": "data"}, {"output": "rules"}, {"output": "rules", "sceneCode": "unit"}):
            with self.subTest(fields=fields):
                self.assertEqual(self.run_check(4, **fields)["status"], "config_error")
        self.assertEqual(calls, len(self.server.calls))

    def test_query_failures(self):
        for case, reason in (("denied", "http_error"), ("oversize", "response_too_large"),
                             ("stream_error", "stream_error"), ("truncated", "stream_error")):
            with self.subTest(case=case):
                result = self.run_check(3, params={"case": case})
                self.assertEqual((result["status"], result["reason"]), ("query_error", reason))
                if case == "denied":
                    self.assertEqual(result["httpStatus"], 403)

    def test_invalid_config_before_request(self):
        calls = len(self.server.calls)
        for fields in ({"watermarkPath": "/queriedAt"}, {"maxAgeSeconds": -1}, {"serviceVersion": False}):
            with self.subTest(fields=fields):
                self.assertEqual(self.run_check(4, **fields)["status"], "config_error")
        self.assertEqual(calls, len(self.server.calls))


if __name__ == "__main__":
    unittest.main()
