"""自订算子的脚本执行器：在没有网络与密钥的容器内，通过 unix socket 接收并执行 Python 脚本。

隔离方式：
- 容器没有网络、根文件系统只读、去除全部多余权限（见 compose.yaml 的 scripts 服务）；
- 每次执行启动一个新的 Python 进程，切换到本次专用的系统用户，因此不能读写其他执行、不能连接本服务的 socket；
- CPU、内存、输出大小、进程数与墙钟时间均有上限，超时后结束该用户的全部进程。

协议：POST /run，请求与响应均为 JSON。脚本定义 run(rows, params)，返回行列表。
"""

from __future__ import annotations

import http.server
import importlib.metadata
import json
import os
import re
import resource
import shutil
import signal
import socketserver
import subprocess
import sys
import tempfile
import threading
import time

SOCKET = os.environ.get("RULEHUB_SCRIPT_SOCKET", "/run/rulehub-script/script.sock")
CLIENT_UID = int(os.environ.get("RULEHUB_SCRIPT_CLIENT_UID", "1000"))
CHILD = os.path.join(os.path.dirname(os.path.abspath(__file__)), "child.py")
REQUEST_LIMIT = 48 * 1024 * 1024
OUTPUT_LIMIT = 48 * 1024 * 1024
MEMORY_LIMIT = 512 * 1024 * 1024
MAX_SECONDS = 30
PARALLEL = 3
FIRST_UID, UID_COUNT = 20000, 10000

slots = threading.BoundedSemaphore(PARALLEL)
uid_lock = threading.Lock()
next_uid = 0


def declared_modules() -> list[dict]:
    """读取 requirements.txt 声明且已安装的模块，给出版本与导入名称。"""
    path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "requirements.txt")
    normal = lambda name: re.sub(r"[-_.]+", "-", name).lower()
    imports: dict[str, list[str]] = {}
    for module, owners in importlib.metadata.packages_distributions().items():
        for owner in owners:
            if not module.startswith("_"):
                imports.setdefault(normal(owner), []).append(module)
    found = []
    with open(path, encoding="utf-8") as lines:
        for line in lines:
            match = re.match(r"\s*([A-Za-z0-9][\w.-]*)", line)
            if match:
                try:
                    version = importlib.metadata.version(match[1])
                except importlib.metadata.PackageNotFoundError:
                    continue
                found.append({"name": match[1], "version": version, "imports": sorted(set(imports.get(normal(match[1]), [match[1]])))})
    return found


MODULES = declared_modules()


def take_uid() -> int:
    """轮流分配执行用户。并发数远小于用户数，同一用户不会同时服务两次执行。"""
    global next_uid
    with uid_lock:
        next_uid = (next_uid + 1) % UID_COUNT
        return FIRST_UID + next_uid


def restrict(uid: int, seconds: int):
    """返回子进程启动前执行的限制：先设资源上限，再放弃权限。顺序不能颠倒。"""
    def apply() -> None:
        os.setsid()
        for kind, limit in ((resource.RLIMIT_CPU, seconds), (resource.RLIMIT_AS, MEMORY_LIMIT), (resource.RLIMIT_FSIZE, OUTPUT_LIMIT),
                            (resource.RLIMIT_NOFILE, 32), (resource.RLIMIT_NPROC, 16), (resource.RLIMIT_CORE, 0)):
            resource.setrlimit(kind, (limit, limit))
        os.setgroups([])
        os.setresgid(uid, uid, uid)
        os.setresuid(uid, uid, uid)
        os.umask(0o077)
    return apply


def stop_all(uid: int, process: subprocess.Popen) -> None:
    """结束该用户的全部进程并回收。脚本派生的进程会由本服务（容器的 1 号进程）接管，不回收会一直占用进程名额。"""
    for _ in range(200):
        process.poll()
        found = False
        for name in os.listdir("/proc"):
            try:
                if not name.isdigit() or os.stat("/proc/" + name).st_uid != uid:
                    continue
                found = True
                os.kill(int(name), signal.SIGKILL)
                if int(name) != process.pid:
                    os.waitpid(int(name), os.WNOHANG)
            except (FileNotFoundError, ProcessLookupError, ChildProcessError):
                pass
        if not found:
            return
        time.sleep(0.01)


def failure(kind: str, message: str, **extra) -> dict:
    """执行失败的统一响应；属于脚本自身的问题，HTTP 状态仍为 200。"""
    return {"ok": False, "error": {"type": kind, "message": message, **extra}}


def execute(payload: bytes, seconds: int) -> dict:
    """在新进程中执行一次脚本。输入经标准输入传入，结果写到单独的文件描述符，脚本的输出不会混入结果。"""
    uid = take_uid()
    folder = tempfile.mkdtemp(prefix="run-", dir="/tmp")
    os.chown(folder, uid, uid)
    started = time.monotonic()
    try:
        with tempfile.TemporaryFile(dir="/tmp") as result, tempfile.TemporaryFile(dir="/tmp") as source:
            source.write(payload)
            source.seek(0)
            process = subprocess.Popen([sys.executable, "-I", "-B", CHILD, str(result.fileno())], stdin=source,
                                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, pass_fds=(result.fileno(),), cwd=folder,
                                       env={"LANG": "C.UTF-8", "HOME": folder, "TMPDIR": folder,
                                            # 数值库默认按核数开线程，会超出进程数上限
                                            "OPENBLAS_NUM_THREADS": "1", "OMP_NUM_THREADS": "1", "MKL_NUM_THREADS": "1"}, preexec_fn=restrict(uid, seconds))
            try:
                code = process.wait(timeout=seconds)
            except subprocess.TimeoutExpired:
                return failure("timeout", f"脚本运行超过 {seconds} 秒，已停止。")
            finally:
                stop_all(uid, process)
            if code == -signal.SIGXCPU or code == -signal.SIGKILL and time.monotonic() - started >= seconds - 1:
                return failure("timeout", f"脚本运行超过 {seconds} 秒，已停止。")
            size = result.seek(0, os.SEEK_END)
            if size >= OUTPUT_LIMIT:
                return failure("output", "返回的数据过大，请减少行数或字段。")
            result.seek(0)
            try:
                answer = json.loads(result.read())
            except ValueError:
                return failure("crash", "脚本异常退出，可能超出内存上限（512 MB）。")
            answer["millis"] = int((time.monotonic() - started) * 1000)
            return answer
    finally:
        shutil.rmtree(folder, ignore_errors=True)


class Handler(http.server.BaseHTTPRequestHandler):
    """只提供健康检查、可用模块与执行三个入口。调用方由 socket 文件权限限定，不再另设令牌。"""

    def address_string(self) -> str:
        return "unix"

    def log_message(self, *args) -> None:
        """不记录请求内容：脚本与数据都可能含业务信息。"""

    def answer(self, status: int, value: dict) -> None:
        """写回 JSON 响应。调用方提前断开（健康检查读到状态行就关闭、平台取消请求）是正常情况，不记错误堆栈。"""
        raw = json.dumps(value, ensure_ascii=False).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        try:
            self.end_headers()
            self.wfile.write(raw)
        except (BrokenPipeError, ConnectionResetError):
            self.close_connection = True

    def do_GET(self) -> None:
        if self.path == "/modules":
            return self.answer(200, {"python": ".".join(map(str, sys.version_info[:2])), "modules": MODULES})
        self.answer(200 if self.path == "/healthz" else 404, {"status": "ok"})

    def do_POST(self) -> None:
        length = int(self.headers.get("Content-Length") or 0)
        if self.path != "/run" or length <= 0:
            return self.answer(404, {"status": "not_found"})
        if length > REQUEST_LIMIT:
            return self.answer(413, failure("input", "输入数据过大，请先筛选或汇总后再使用脚本算子。"))
        payload = self.rfile.read(length)
        seconds = min(MAX_SECONDS, max(1, int(self.headers.get("X-Seconds") or MAX_SECONDS)))
        if not slots.acquire(timeout=seconds):
            return self.answer(503, failure("busy", "脚本执行繁忙，请稍后重试。"))
        try:
            value = execute(payload, seconds)
        finally:
            slots.release()
        self.answer(200, value)


class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


def finish() -> None:
    """收到停止信号后等正在执行的脚本结束再退出；占满全部名额即表示没有脚本在运行。"""
    deadline = time.monotonic() + MAX_SECONDS + 5
    for _ in range(PARALLEL):
        slots.acquire(timeout=max(0, deadline - time.monotonic()))
    time.sleep(0.2)  # 留出写回响应的时间
    os._exit(0)


def main() -> None:
    """创建只允许平台用户连接的 socket。目录对执行用户不可写，脚本无法替换或删除它。"""
    if os.path.exists(SOCKET):
        os.unlink(SOCKET)
    os.umask(0o177)
    server = Server(SOCKET, Handler)
    os.umask(0o022)
    os.chown(SOCKET, CLIENT_UID, CLIENT_UID)
    signal.signal(signal.SIGTERM, lambda *_: threading.Thread(target=finish).start())
    server.serve_forever()


if __name__ == "__main__":
    main()
