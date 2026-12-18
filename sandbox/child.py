"""执行一次脚本：读取标准输入中的任务，调用脚本的 run(rows, params)，把结果写入给定的文件描述符。"""

import datetime
import decimal
import io
import json
import os
import sys
import traceback

LOG_LIMIT = 20000
ROW_LIMIT = 50000


class Log(io.StringIO):
    """收集 print 输出，超过上限的部分丢弃，避免大量打印占满内存。"""

    def write(self, text):
        room = LOG_LIMIT - self.tell()
        if room > 0:
            super().write(text[:room])
        return len(text)


def plain(value):
    """把脚本返回的值转为 JSON。小数转为文本保持精确，日期转为 ISO 文本；不支持的类型报错而不是悄悄转成文本。"""
    if value is None or isinstance(value, (str, bool, int)):
        return value
    if isinstance(value, (decimal.Decimal, float)):
        number = decimal.Decimal(repr(value)) if isinstance(value, float) else value
        if not number.is_finite():
            return None
        return {"$decimal": format(number, "f")}
    if isinstance(value, (datetime.datetime, datetime.date)):
        return value.isoformat()
    raise TypeError("字段值只能是文本、数字、布尔、日期或空值，收到 " + type(value).__name__)


def checked(result):
    """核对返回值：必须是字典组成的列表，行数不超过上限。"""
    if not isinstance(result, list):
        raise TypeError("run 必须返回行列表（list），收到 " + type(result).__name__)
    if len(result) > ROW_LIMIT:
        raise ValueError("返回的行数超过 %d" % ROW_LIMIT)
    rows = []
    for index, row in enumerate(result):
        if not isinstance(row, dict):
            raise TypeError("第 %d 行不是字典（dict）" % (index + 1))
        try:
            rows.append({str(key): plain(value) for key, value in row.items()})
        except TypeError as error:
            raise TypeError("第 %d 行：%s" % (index + 1, error)) from None
    return rows


def restore(row, decimals):
    """小数字段以文本传入，转为 Decimal，脚本可直接做精确运算。"""
    for key in decimals:
        value = row.get(key)
        if isinstance(value, (str, int)) and not isinstance(value, bool):
            try:
                row[key] = decimal.Decimal(value)
            except decimal.InvalidOperation:
                pass
    return row


def main():
    descriptor = int(sys.argv[1])
    task = json.loads(sys.stdin.buffer.read(), parse_float=decimal.Decimal)
    log = Log()
    answer = {"ok": True}
    try:
        sys.stdout = sys.stderr = log
        sys.setrecursionlimit(2000)
        scope = {"__name__": "operator", "Decimal": decimal.Decimal}
        exec(compile(task["script"], "<脚本>", "exec"), scope)
        run = scope.get("run")
        if not callable(run):
            raise NameError("脚本需要定义 run(rows, params) 函数")
        decimals = task.get("decimals") or []
        rows = answer["rows"] = checked(run([restore(row, decimals) for row in task["rows"]], task.get("params") or {}))
        answer["columns"] = list(dict.fromkeys(key for row in rows for key in row))
    except BaseException as error:  # 脚本可能调用 sys.exit 或抛出任意异常，都作为脚本错误返回
        frames = [frame for frame in traceback.extract_tb(error.__traceback__) if frame.filename == "<脚本>"]
        line = getattr(error, "lineno", None) if isinstance(error, SyntaxError) else frames[-1].lineno if frames else None
        message = error.msg if isinstance(error, SyntaxError) else str(error)
        if isinstance(error, MemoryError):
            message = "超出内存上限（512 MB）"
        answer = {"ok": False, "error": {"type": type(error).__name__, "message": (message or "没有说明")[:2000], "line": line}}
    answer["log"] = log.getvalue()
    with os.fdopen(descriptor, "wb") as target:
        target.write(json.dumps(answer, ensure_ascii=False).encode())


main()
