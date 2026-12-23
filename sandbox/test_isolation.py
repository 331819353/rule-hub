"""脚本执行器的契约与隔离测试，需在运行中的执行器容器内以其管理用户执行：

scripts/rulehub-compose exec -T scripts python -I - < sandbox/test_isolation.py
"""

import json
import os
import socket
import threading
import time
import unittest

HEAD = "def run(rows, params):\n    "


def call(script, rows=None, params=None, decimals=None, seconds=3, template=False):
    """直接经 unix socket 执行一段脚本，返回执行器的响应。"""
    raw = json.dumps({"script": script, "rows": rows or [], "params": params or {}, "decimals": decimals or [], "template": template}).encode()
    with socket.socket(socket.AF_UNIX) as client:
        client.connect("/run/rulehub-script/script.sock")
        client.sendall(b"POST /run HTTP/1.0\r\nX-Seconds: %d\r\nContent-Length: %d\r\n\r\n" % (seconds, len(raw)) + raw)
        answer = b""
        while block := client.recv(65536):
            answer += block
    return json.loads(answer.split(b"\r\n\r\n", 1)[1])


def script_processes():
    """仍在运行或未回收的脚本进程数。"""
    count = 0
    for name in os.listdir("/proc"):
        try:
            count += name.isdigit() and os.stat("/proc/" + name).st_uid >= 20000
        except FileNotFoundError:
            pass
    return count


class Contract(unittest.TestCase):
    def test_exact_decimals_and_log(self):
        out = call(HEAD + "print('n', len(rows)); return [{**row, 'x': row['a'] * Decimal('1.1')} for row in rows]", [{"a": "1.20", "_row": 1}], decimals=["a"])
        self.assertEqual((out["ok"], out["rows"], out["columns"], out["log"]), (True, [{"a": {"$decimal": "1.20"}, "_row": 1, "x": {"$decimal": "1.320"}}], ["a", "_row", "x"], "n 1\n"))

    def test_script_errors_carry_line(self):
        for script, kind, line in (("def run(rows params): pass", "SyntaxError", 1), (HEAD + "return rows[3]", "IndexError", 2), ("x = 1", "NameError", None),
                                   (HEAD + "return 'x'", "TypeError", None), (HEAD + "return [{'a': object()}]", "TypeError", None), (HEAD + "import sys; sys.exit(0)", "SystemExit", 2)):
            error = call(script)["error"]
            self.assertEqual((error["type"], error["line"]), (kind, line), script)


    def test_probe_leaving_early(self):
        """像健康检查那样读到状态行就断开，执行器照常服务。"""
        for _ in range(50):
            with socket.socket(socket.AF_UNIX) as client:
                client.connect("/run/rulehub-script/script.sock")
                client.sendall(b"GET /healthz HTTP/1.0\r\n\r\n")
                self.assertIn(b" 200 ", client.recv(64))
        self.assertTrue(call(HEAD + "return rows", [{"a": 1}])["ok"])


class Template(unittest.TestCase):
    GOOD = 'def run(rows, params):\n    \"\"\"说明\"\"\"\n    from decimal import Decimal\n    def half(v):\n        return Decimal(v) / 2\n    return [{**r, "b": half(r["a"])} for r in rows]'

    def test_single_method(self):
        self.assertEqual(call(self.GOOD, [{"a": 3}], template=True)["rows"], [{"a": 3, "b": {"$decimal": "1.5"}}])
        for script, line in (("import math\n" + self.GOOD, 1), (self.GOOD + "\ndef other():\n    pass", 7), ("LIMIT = 3\n" + self.GOOD, 1), ("x = 1", 1),
                             ("def run(data):\n    '''a'''\n    return data", 1), ("def run(rows, params):\n    return rows", 1)):
            error = call(script, template=True)["error"]
            self.assertEqual((error["type"], error["line"]), ("SyntaxError", line), script)
        # 已发布的旧版本不受模板约束
        self.assertTrue(call("import math\n" + self.GOOD, [{"a": 3}])["ok"])

    def test_missing_module(self):
        self.assertIn("requirements.txt", call(HEAD + "import not_installed; return []")["error"]["message"])


class Isolation(unittest.TestCase):
    def test_denied(self):
        for body in ("import socket; socket.create_connection(('1.1.1.1', 53), 2)", "import socket; socket.create_connection(('rulehub', 8080), 2)",
                     "import socket; socket.socket(socket.AF_UNIX).connect('/run/rulehub-script/script.sock')", "import os; os.unlink('/run/rulehub-script/script.sock')",
                     "import os; os.setuid(0)", "import os; os.kill(1, 9)", "import os; os.listdir('/tmp')", "open('/proc/1/environ').read()", "open('/app/child.py', 'w')"):
            out = call(HEAD + body + "; return []")
            self.assertFalse(out["ok"], body)
            self.assertIn(out["error"]["type"], ("OSError", "gaierror", "PermissionError"), body)

    def test_environment_is_empty(self):
        row = call(HEAD + "import os; return [{'names': ','.join(sorted(os.environ))}]")["rows"][0]
        self.assertEqual(row["names"], "HOME,LANG,MKL_NUM_THREADS,OMP_NUM_THREADS,OPENBLAS_NUM_THREADS,TMPDIR")

    def test_limits(self):
        self.assertEqual(call(HEAD + "bytearray(900 * 1024 * 1024); return []")["error"]["type"], "MemoryError")
        for body in ("import time; time.sleep(60)", "\n    while True: pass"):
            started = time.monotonic()
            self.assertEqual(call(HEAD + body, seconds=2)["error"]["type"], "timeout")
            self.assertLess(time.monotonic() - started, 4)

    def test_children_are_stopped(self):
        call(HEAD + "import os, time\n    for _ in range(50):\n        if os.fork() == 0:\n            os.setsid(); time.sleep(60); os._exit(0)")
        self.assertEqual(script_processes(), 0)

    def test_parallel(self):
        results = []
        workers = [threading.Thread(target=lambda: results.append(call(HEAD + "return rows", [{"a": i} for i in range(5000)])["ok"])) for _ in range(6)]
        for worker in workers:
            worker.start()
        for worker in workers:
            worker.join()
        self.assertEqual(results, [True] * 6)


unittest.main(argv=["test_isolation"])
