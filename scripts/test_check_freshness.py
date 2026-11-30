"""Offline CLI regression for the authorized freshness check. Only contacts a temporary loopback fixture."""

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
KEY = "fixture-private-key"
PRIVATE = "fixture-private-row"
DATA_PATH = "/sections/*/datasets/*/records/*/data/updatedAt"


class Fixture(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def answer(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"]))) if "Content-Length" in self.headers else {}
        route = urlsplit(self.path)
        self.server.calls.append((self.command, route.path, route.query, body))
        case = body.get("params", {}).get("case", "")
        now = datetime.now(timezone.utc)
        iso = lambda delta: (now + timedelta(seconds=delta)).isoformat()
        stamps = [iso(-10), (now - timedelta(seconds=130)).astimezone(timezone(timedelta(hours=8))).isoformat()]
        status = 200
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
        rows = [{"private": PRIVATE, **({"updatedAt": stamp} if stamp else {})} for stamp in stamps]
        dataset = {"records": [{"data": row} for row in rows],
                   "conclusions": [{"evidence": row} for row in rows]}
        section = {"datasets": [dataset], "nextCursor": PRIVATE if case == "page" else None}
        result = {"serviceVersion": 7, "queriedAt": now.isoformat(), "sections": [section], "complete": case != "partial"}
        if case == "version":
            result["serviceVersion"] = 8
        if case == "oversize":
            result["unused"] = PRIVATE * 70000
        if self.headers.get("X-API-Key") != KEY or case == "denied":
            status, result = 403, {"error": {"code": PRIVATE, "message": KEY}}
        encoded = json.dumps(result).encode()
        self.send_response(status)
        self.send_header("Content-Length", str(len(encoded)))
        self.end_headers()
        self.wfile.write(encoded)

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
        config = {"topicCode": "fixture", "output": "data", "serviceVersion": 7, "aggregation": "latest",
                  "watermarkPath": DATA_PATH, "maxAgeSeconds": 60, **fields}
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "check.json"
            path.write_text(json.dumps(config), encoding="utf-8")
            env = dict(os.environ, RULEHUB_URL=f"http://127.0.0.1:{self.server.server_port}",
                       RULEHUB_API_KEY=KEY, no_proxy="127.0.0.1", NO_PROXY="127.0.0.1")
            proc = subprocess.run([sys.executable, str(SCRIPT), str(path)], env=env,
                                  capture_output=True, text=True, timeout=25)
        self.assertEqual(proc.stderr, "")
        self.assertNotIn(PRIVATE, proc.stdout)
        self.assertNotIn(KEY, proc.stdout)
        self.assertEqual(proc.returncode, expected_exit, proc.stdout)
        result = json.loads(proc.stdout)
        self.assertTrue(result.keys() <= {"status", "reason", "lagSeconds", "sampleCount", "aggregation",
                                          "serviceVersion", "httpStatus"})
        return result

    def test_fresh_latest_and_stale_oldest(self):
        result = self.run_check(0, sectionCode="main", datasetId="device")
        self.assertEqual(self.server.calls[-1], ("POST", "/api/v1/topics/fixture/data", "serviceVersion=7",
                                               {"sectionCode": "main", "datasetId": "device", "params": {}}))
        self.assertEqual((result["status"], result["sampleCount"]), ("fresh", 2))
        self.assertLessEqual(10, result["lagSeconds"])
        self.assertLessEqual(result["lagSeconds"], 60)
        result = self.run_check(1, aggregation="oldest")
        self.assertEqual(result["status"], "stale")
        self.assertGreaterEqual(result["lagSeconds"], 130)

    def test_invalid_or_incomplete(self):
        for case, reason in (("missing", "missing_watermark"), ("empty", "missing_watermark"),
                             ("naive", "invalid_watermark"), ("offset", "invalid_watermark"),
                             ("future", "future_watermark"), ("partial", "incomplete_result"), ("page", "incomplete_result")):
            with self.subTest(case=case):
                self.assertEqual(self.run_check(2, params={"case": case}), {"status": "unknown", "reason": reason})

    def test_pinned_conclusions_and_rules(self):
        result = self.run_check(0, output="conclusions", watermarkPath="/sections/*/datasets/*/conclusions/*/evidence/updatedAt")
        self.assertEqual(result["status"], "fresh")
        self.assertEqual(self.server.calls[-1][:3], ("POST", "/api/v1/topics/fixture/conclusions", "serviceVersion=7"))
        self.run_check(2, output="rules", watermarkPath="/items/*/updatedAt")
        self.assertEqual(self.server.calls[-1][:3], ("GET", "/api/v1/topics/fixture/rules", "serviceVersion=7"))
        self.run_check(2, output="rules", sceneCode="unit", datasetId="device", watermarkPath="/publishedAt")
        self.assertEqual(self.server.calls[-1], ("POST", "/api/v1/topics/fixture/rules/unit", "serviceVersion=7",
                                               {"params": {}, "datasetId": "device"}))

    def test_query_failures(self):
        for case, reason in (("denied", "http_error"), ("oversize", "response_too_large"), ("version", "unexpected_response")):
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
