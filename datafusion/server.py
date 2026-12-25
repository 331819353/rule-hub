"""DataFusion 执行服务：接收平台编译好的查询与 Arrow 输入，返回 Arrow 结果。

职责只有执行。授权、参数绑定、SQL 生成、限额与取消都由平台（Go）负责；用户脚本仍在 sandbox/ 的独立容器中运行，
不进入本进程。DataFusion 只作进程内计算，输入和中间结果随执行结束删除，不作为数据源或存储。

进程模型：母进程预先导入 DataFusion，每个连接 fork 一个子进程执行，互不共享会话。查询线程只在子进程中创建，
因此母进程可以安全 fork。子进程崩溃或内存不足只影响本次执行，平台收到明确错误并丢弃不完整结果。

连接先发 Q，服务有可用名额后返回空 A 帧才开始传输。H 为只运行固定查询的健康探针。
协议：每帧为 1 字节类型、4 字节大端长度与正文。
  平台发送 P 计划（JSON），随后每张表若干 D（Arrow IPC 文件内容）与一个 E；
  计划中的 stages 依次执行：检查报错、统计行数，或把中间结果写成临时表供后续查询使用。
  服务返回 C 各段结论，结果为若干 R（Arrow IPC 流）与一个 S 状态；失败时返回 X（JSON，kind 与 message）。
  版本 3 另有 extra：在正式查询之前依次执行的附加查询，每份结果的 R 之后以一个 N 隔开。
"""

from collections import deque
import json
import os
import re
import resource
import select
import selectors
import shutil
import signal
import socket
import struct
import sys
import tempfile
import threading
import time

os.environ.setdefault("ARROW_DEFAULT_MEMORY_POOL", "system")

import pyarrow as pa  # noqa: E402  须在内存池设置之后导入
import pyarrow.compute  # noqa: E402,F401  见下
import pyarrow.ipc as ipc  # noqa: E402
from datafusion import RuntimeEnvBuilder, SessionConfig, SessionContext  # noqa: E402

# pyarrow.compute 平时在首次 cast 时才加载，约 30 毫秒。不在母进程预先导入，每个子进程都要重新加载一次。
# 导入它不会创建线程，母进程仍是单线程，可以安全 fork；升级 pyarrow 后须重新核对 /proc/1/task。
# -I 隔离模式仅附加只读镜像中的固定模块目录。
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from functions import register  # noqa: E402

pa.set_cpu_count(1)
pa.set_io_thread_count(1)

SOCKET = os.environ.get("RULEHUB_DATAFUSION_SOCKET", "/run/rulehub-datafusion/engine.sock")
PARALLEL = int(os.environ.get("RULEHUB_DATAFUSION_PARALLEL", "2"))
# 单次执行的上限由平台给出，这里再设一道服务自身的上限，防止配置错误撑满容器。
MAX_MEMORY = int(os.environ.get("RULEHUB_DATAFUSION_MEMORY_MIB", "256")) << 20
MAX_TEMP = int(os.environ.get("RULEHUB_DATAFUSION_TEMP_MIB", "512")) << 20
MAX_SECONDS = 1800
QUEUE_LIMIT = 32
QUEUE_SECONDS = int(os.environ.get("RULEHUB_DATAFUSION_QUEUE_SECONDS", "15"))
if not 1 <= PARALLEL <= 16 or not 1 <= QUEUE_SECONDS <= 120:
    raise ValueError("Invalid DataFusion concurrency or queue timeout")
FRAME_LIMIT = 64 << 20
# 地址空间上限：内存池之外还有 Arrow 批次、解释器与动态库映射。超出时子进程分配失败，不影响其他执行。
ADDRESS_SLACK = 3 << 30


class Failure(Exception):
    """可归类的执行失败。message 只写固定文字，不含数据取值。"""

    def __init__(self, kind, message):
        super().__init__(message)
        self.kind, self.message = kind, message


class Wire:
    """一条连接上的分帧读写。"""

    def __init__(self, conn):
        self.conn = conn
        self.input = conn.makefile("rb", buffering=1 << 20)

    def read(self):
        """读取一帧，连接提前关闭时抛出 EOFError。"""
        head = self.input.read(5)
        if len(head) < 5:
            raise EOFError
        size = struct.unpack(">I", head[1:])[0]
        if size > FRAME_LIMIT:
            raise Failure("protocol", "帧长度异常")
        data = self.input.read(size)
        if len(data) < size:
            raise EOFError
        return head[:1], data

    def send(self, kind, data=b""):
        """发送一帧。"""
        self.conn.sendall(kind + struct.pack(">I", len(data)))
        if len(data):
            self.conn.sendall(data)


class ResultSink:
    """供 Arrow 写入器使用的只写文件，把结果流切成帧。"""

    closed = False

    def __init__(self, wire):
        self.wire = wire

    def write(self, data):
        view = memoryview(data).cast("B")
        for start in range(0, len(view), 1 << 20):
            self.wire.send(b"R", view[start:start + (1 << 20)])
        return len(view)

    def flush(self):
        """帧已直接写入连接，无需另行刷新。"""

    def writable(self):
        return True

    def readable(self):
        return False

    def seekable(self):
        return False

    def close(self):
        self.closed = True


def classify(error):
    """把引擎异常归类。引擎原文可能含数据取值，只在本进程内用于判断，不返回也不记录。"""
    text = str(error)
    if isinstance(error, MemoryError) or "Resources exhausted" in text or "Not enough memory" in text:
        return "temp" if "disk" in text.lower() or "temporary" in text.lower() else "resource"
    if "No space left" in text or "used disk space" in text:
        return "temp"
    return "engine"


def receive_tables(wire, names, folder, limit):
    """把输入写入临时目录，边收边计费。返回总字节数。"""
    total = 0
    for name in names:
        with open(os.path.join(folder, name + ".arrow"), "wb") as target:
            while True:
                kind, data = wire.read()
                if kind == b"E":
                    break
                if kind != b"D":
                    raise Failure("protocol", "输入帧次序错误")
                total += len(data)
                if total > limit:
                    raise Failure("temp", "输入超过临时空间上限")
                try:
                    target.write(data)
                except OSError:
                    raise Failure("temp", "临时空间不足") from None
    return total


def open_session(folder, names, total, memory, temp):
    """建立一次性的会话。

    输入较小时用单分区，关联走哈希；输入较大时用两个分区，使优化器选用可溢写的排序归并关联
    （DataFusion 的哈希关联不能溢写，单分区时又总是选它）。汇总与排序两种情况下都能溢写。
    """
    large = total > memory // 4
    config = (SessionConfig().with_target_partitions(2 if large else 1)
              .set("datafusion.optimizer.prefer_hash_join", "false" if large else "true")
              .set("datafusion.execution.sort_spill_reservation_bytes", str(min(10 << 20, memory // 16))))
    runtime = RuntimeEnvBuilder().with_fair_spill_pool(memory).with_temp_file_path(folder)
    ctx = SessionContext(config, runtime)
    register(ctx)
    ctx.sql("SET datafusion.runtime.max_temp_directory_size = '%dK'" % max(1, (temp - total) >> 10))
    for name in names:
        ctx.register_arrow(name, os.path.join(folder, name + ".arrow"))
    return ctx


def scalar(ctx, text):
    """执行只返回一个值的检查查询。"""
    for batch in ctx.sql(text).collect():
        if batch.num_rows:
            return batch.column(0)[0].as_py()
    return None


def counts(ctx, text):
    """执行只返回一行整数的查询，一次取回多个计数。"""
    for batch in ctx.sql(text).collect():
        if batch.num_rows:
            return [column[0].as_py() for column in batch.columns]
    return []


def plain(schema):
    """临时表的结构：视图类型换成普通类型，并允许空值。

    视图类型的批次可能共用上游的整块缓冲区，直接写文件会重复写出没有用到的内容。
    """
    names = {pa.string_view(): pa.string(), pa.binary_view(): pa.binary()}
    return pa.schema([pa.field(f.name, names.get(f.type, f.type)) for f in schema])


class Space:
    """单次执行的临时空间：输入与临时表按实际大小计费，余量留给引擎溢写。"""

    def __init__(self, ctx, folder, names, total, memory, temp):
        self.ctx, self.folder, self.memory, self.temp = ctx, folder, memory, temp
        self.files = {name: os.path.getsize(self.path(name)) for name in names}
        self.used = total

    def path(self, name):
        return os.path.join(self.folder, name + ".arrow")

    def adjust(self):
        """按当前占用重设溢写上限；数据变大时改用可溢写的关联方式。"""
        self.used = sum(self.files.values())
        if self.used > self.temp:
            raise Failure("temp", "中间结果超过临时空间上限")
        self.ctx.sql("SET datafusion.runtime.max_temp_directory_size = '%dK'" % max(1, (self.temp - self.used) >> 10))
        if self.used > self.memory // 4:
            self.ctx.sql("SET datafusion.execution.target_partitions = 2")
            self.ctx.sql("SET datafusion.optimizer.prefer_hash_join = false")

    def store(self, stage):
        """把一段的各条查询依次写入同一张临时表，逐批写出。返回行数；超过上限时立即停止。"""
        name, limit, rows = stage["name"], stage.get("limit") or 0, 0
        if not re.fullmatch("x[0-9]+", name) or name in self.files:
            raise Failure("protocol", "表名无效")
        room = self.temp - self.used
        writer = None
        try:
            with open(self.path(name), "wb") as target:
                for text in stage["sql"]:
                    frame = self.ctx.sql(text)
                    if writer is None:
                        schema = plain(frame.schema())
                        writer = ipc.new_file(target, schema)
                    for item in frame.execute_stream():
                        batch = item.to_pyarrow()
                        rows += batch.num_rows
                        if limit and rows > limit:
                            return rows
                        writer.write_batch(batch.cast(schema))
                        if target.tell() > room:
                            raise Failure("temp", "中间结果超过临时空间上限")
                if not rows:
                    writer.write_batch(pa.RecordBatch.from_pylist([], schema=schema))
                writer.close()
        except OSError:
            raise Failure("temp", "临时空间不足") from None
        self.files[name] = os.path.getsize(self.path(name))
        self.ctx.register_arrow(name, self.path(name))
        self.adjust()
        return rows

    def release(self, texts):
        """删除后续查询不再提到的表。文本中的相似内容只会推迟删除。"""
        needed = set(re.findall(r"\b[tx][0-9]+\b", "\n".join(texts)))
        for name in [name for name in self.files if name not in needed]:
            self.ctx.deregister_table(name)
            os.unlink(self.path(name))
            del self.files[name]
        self.adjust()


def deliver(wire, frame, stream):
    """逐批返回一份结果。结构以首个批次为准；没有批次时用查询结构写出空结果。文本可能是 string_view，两端都能读取。"""
    writer = None
    sink = ResultSink(wire)
    for item in stream:
        batch = item.to_pyarrow()
        if writer is None:
            writer = ipc.new_stream(sink, batch.schema)
        writer.write_batch(batch)
    if writer is None:
        writer = ipc.new_stream(sink, frame.schema())
    writer.close()


def execute(wire, folder):
    """执行一次请求。各段按步骤次序进行，首个失败即返回，不再执行正式查询。"""
    kind, head = wire.read()
    if kind != b"P":
        raise Failure("protocol", "缺少计划")
    plan = json.loads(head)
    if plan.get("version") not in (2, 3):
        raise Failure("protocol", "计划版本不受支持")
    names = plan["tables"]
    if names != ["t%d" % i for i in range(len(names))]:
        raise Failure("protocol", "表名无效")
    memory, temp = min(plan["memory"], MAX_MEMORY), min(plan["temp"], MAX_TEMP)
    limit_time(min(plan["seconds"], MAX_SECONDS))
    total = receive_tables(wire, names, folder, temp)
    watch(wire.conn)
    ctx = open_session(folder, names, total, memory, temp)
    space = Space(ctx, folder, names, total, memory, temp)
    # rows 与 stages 一一对应，检查报错的段没有行数。步骤序号为正表示检查查到的编号，为负表示中间结果超过行数预算。
    stages, rows = plan["stages"] or [], []
    final = (plan.get("extra") or []) + [plan["sql"]]
    work = 0
    for at, stage in enumerate(stages):
        if stage["kind"] == "table":
            value = space.store(stage)
        else:
            value = (counts if stage["kind"] == "values" else scalar)(ctx, stage["sql"][0])
        step = 0
        if stage["kind"] == "work":
            work += value
            if work > plan["work"]:
                return wire.send(b"C", json.dumps({"work": work, "step": stage["step"], "rows": rows}).encode())
        if stage["kind"] == "error" and value is not None:
            step = value
        if stage["kind"] == "table" and stage.get("limit") and value > stage["limit"]:
            step = -stage["step"]
        if step:
            return wire.send(b"C", json.dumps({"step": step, "rows": rows, "work": work}).encode())
        rows.append(None if stage["kind"] == "error" else value)
        if stage["kind"] == "table":
            space.release([text for later in stages[at + 1:] for text in later["sql"]] + final)
    for at, text in enumerate(final):
        frame = ctx.sql(text)
        stream = frame.execute_stream()
        wire.send(b"C", json.dumps({"step": 0, "rows": rows, "work": work}).encode()) if at == 0 else wire.send(b"N")
        deliver(wire, frame, stream)
    wire.send(b"S", json.dumps({"rss": resource.getrusage(resource.RUSAGE_SELF).ru_maxrss * 1024, "input": total}).encode())


def limit_time(seconds):
    """到时直接结束子进程。平台侧另有同样的时限，这里防止连接断开后仍在计算。"""
    signal.signal(signal.SIGALRM, signal.SIG_DFL)
    signal.setitimer(signal.ITIMER_REAL, max(0.1, seconds) + 1)


def watch(conn):
    """平台取消时会关闭连接。查询在引擎线程中执行，由此线程发现断开并结束进程。"""
    def run():
        poller = select.poll()
        poller.register(conn, select.POLLRDHUP | select.POLLHUP | select.POLLERR)
        poller.poll()
        os._exit(3)
    threading.Thread(target=run, daemon=True).start()


def child(conn, folder, request):
    """子进程入口，永不返回。"""
    code = 0
    wire = Wire(conn)
    try:
        used = int(open("/proc/self/statm").read().split()[0]) * resource.getpagesize()
        limit = used + MAX_MEMORY + ADDRESS_SLACK
        resource.setrlimit(resource.RLIMIT_AS, (limit, limit))
        resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
        # 即使客户端只发握手、不发完整计划，也不会永久占用名额。
        limit_time(5)
        if request == b"H":
            if scalar(open_session(folder, [], 0, MAX_MEMORY, MAX_TEMP), "SELECT SUM(v) FROM (VALUES (1),(2)) t(v)") == 3:
                wire.send(b"H")
        else:
            if request == b"Q":
                wire.send(b"A")
            execute(wire, folder)
    except (EOFError, BrokenPipeError, ConnectionResetError):
        code = 3
    except BaseException as error:  # Rust 端的 panic 继承 BaseException，也须归类后返回
        code = 1
        kind, message = (error.kind, error.message) if isinstance(error, Failure) else (classify(error), type(error).__name__)
        try:
            wire.send(b"X", json.dumps({"kind": kind, "message": message}, ensure_ascii=False).encode())
        except OSError:
            pass
        print("datafusion execution failed kind=%s type=%s" % (kind, type(error).__name__), file=sys.stderr, flush=True)
    finally:
        try:
            conn.shutdown(socket.SHUT_WR)
        except OSError:
            pass
        os._exit(code)


def refuse(conn):
    """仅在队列满或排队超时时返回繁忙。此时客户端尚未上传数据。"""
    try:
        conn.settimeout(0.1)
        Wire(conn).send(b"X", b'{"kind":"busy"}')
    except OSError:
        pass
    conn.close()


def reap(live):
    """回收结束或被超时中止的子进程，释放配额并删除对应临时目录。"""
    while live:
        pid, status = os.waitpid(-1, os.WNOHANG)
        if not pid:
            return
        folder, _ = live.pop(pid)
        shutil.rmtree(folder, ignore_errors=True)
        if os.WIFSIGNALED(status):
            print("datafusion worker signal=%s" % os.WTERMSIG(status), file=sys.stderr, flush=True)


def launch(selector, waiting, live, conn, request):
    """子进程关闭继承的监听和排队连接，确保取消或崩溃能及时被另一端感知。"""
    folder = None
    try:
        folder = tempfile.mkdtemp(prefix="rulehub-df-")
        pid = os.fork()
    except OSError:
        if folder:
            shutil.rmtree(folder, ignore_errors=True)
        refuse(conn)
        return
    if pid == 0:
        signal.signal(signal.SIGTERM, signal.SIG_DFL)
        for key in list(selector.get_map().values()):
            key.fileobj.close()
        selector.close()
        for other, _, _ in waiting:
            other.close()
        conn.setblocking(True)
        child(conn, folder, request)
    live[pid] = folder, request
    conn.close()


def main():
    """单线程接收和排队。探针有一个独立名额，不会占用业务并发或被大查询阻塞。"""
    if os.path.exists(SOCKET):
        os.unlink(SOCKET)
    server = socket.socket(socket.AF_UNIX)
    os.umask(0o177)
    server.bind(SOCKET)
    os.umask(0o077)
    server.listen(64)
    server.setblocking(False)
    selector = selectors.DefaultSelector()
    selector.register(server, selectors.EVENT_READ)
    live, waiting, stopping = {}, deque(), []
    signal.signal(signal.SIGTERM, lambda *_: stopping.append(time.monotonic()))
    while True:
        reap(live)
        now = time.monotonic()
        if stopping and (not live or now - stopping[0] > 30):
            for pid in live:
                os.kill(pid, signal.SIGKILL)
            return
        probing = any(mode == b"H" for _, mode in live.values())
        while waiting:
            conn, request, until = waiting[0]
            if stopping or until <= now:
                waiting.popleft()
                refuse(conn)
                continue
            if (probing if request == b"H" else len(live) - int(probing) >= PARALLEL):
                break
            waiting.popleft()
            try:
                if conn.recv(1, socket.MSG_PEEK) == b"":
                    conn.close()
                    continue
            except BlockingIOError:
                pass
            except OSError:
                conn.close()
                continue
            launch(selector, waiting, live, conn, request)
            probing |= request == b"H"
        # 等待名额时迅速回收，空闲时减少轮询。半开连接也有独立的握手时限。
        for key in list(selector.get_map().values()):
            if key.data and key.data <= now:
                selector.unregister(key.fileobj)
                key.fileobj.close()
        for key, _ in selector.select(0.003 if waiting else 0.1):
            conn = key.fileobj
            if conn is server:
                try:
                    new, _ = server.accept()
                except (BlockingIOError, InterruptedError):
                    continue
                new.setblocking(False)
                if len(selector.get_map()) > 64:
                    new.close()
                else:
                    selector.register(new, selectors.EVENT_READ, time.monotonic() + 2)
                continue
            selector.unregister(conn)
            try:
                request = conn.recv(1, socket.MSG_PEEK)
                if request in (b"Q", b"H"):
                    conn.recv(1)
            except OSError:
                conn.close()
                continue
            if request == b"H" and not stopping and len(waiting) < QUEUE_LIMIT + 8:
                waiting.appendleft((conn, request, time.monotonic() + 2))
            elif request in (b"Q", b"P") and not stopping and len(waiting) < QUEUE_LIMIT:
                waiting.append((conn, request, time.monotonic() + QUEUE_SECONDS))
            elif request:
                refuse(conn)
            else:
                conn.close()


if __name__ == "__main__":
    main()
