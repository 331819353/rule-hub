"""仅在 DataFusion 会话中注册的定点数和日历函数。

分数以约分后的文本传给 Arrow UDF，排序键使用连分数以免浮点近似破坏并列。
关联、分组、窗口、筛选和排序均由 DataFusion 的物理计划执行。
"""
import calendar
import datetime as dt
import json
import math
import re
from decimal import Decimal, localcontext
from fractions import Fraction

import pyarrow as pa
from datafusion import udf


def bounded(value):
    """限制单元格的精度与字节数，整数和分数统一使用最简形式。"""
    if value is None:
        return None
    if isinstance(value, Fraction) and value.numerator.bit_length() + value.denominator.bit_length() > 2048:
        raise ValueError("precision")
    text = str(value)
    if len(text.encode()) > 65536:
        raise ValueError("text")
    return text


def integer(value, low, high):
    """整数参数禁止隐式截断，小数位和日期偏移各有明确上限。"""
    n = Fraction(value)
    if n.denominator != 1 or not low <= n <= high:
        raise ValueError("integer")
    return int(n)


def ratio(num, den):
    """两个定点数构造有理数，除零由查询的错误列统一处理。"""
    if num is None or den is None or not Fraction(den):
        return None
    return bounded(Fraction(num) / Fraction(den))


def order_key(text):
    """按欧几里得商序列生成可按字节排序的键，奇数位反序，终止标记区分前缀和完整值。"""
    if text is None:
        return None
    x = Fraction(text)
    n, d = abs(x.numerator), x.denominator
    chunks = []
    reverse = False
    while d:
        q, n = divmod(n, d)
        digits = str(q)
        block = "%04d%s" % (len(digits), digits)
        chunks.append(block.translate(COMPLEMENT) if reverse else block)
        reverse = not reverse
        n, d = d, n
    key = "".join(chunks) + ("/" if reverse else ":")
    return "0" + key.translate(COMPLEMENT) if x < 0 else "1" + key


COMPLEMENT = str.maketrans("/0123456789:", ":9876543210/")


def rounded(x, places, truncate=False):
    """用整数余数判断半数，正负数均向远离零的方向舍入。"""
    factor = Fraction(10) ** places
    scaled = abs(x) * factor
    whole, rem = divmod(scaled.numerator, scaled.denominator)
    if not truncate and 2 * rem >= scaled.denominator:
        whole += 1
    return Fraction(-whole if x < 0 else whole) / factor


def display(text):
    """有限小数保留有效位数，循环小数仅在文本显示边界保留 24 位。"""
    x = Fraction(text)
    d = x.denominator
    places = 0
    for prime in (2, 5):
        count = 0
        while d % prime == 0 and count < 64:
            count += 1
            d //= prime
        places = max(places, count)
    if d != 1:
        places = 24
    if not places:
        return str(x.numerator)
    z = rounded(x, places)
    with localcontext() as ctx:
        ctx.prec = 720
        return format(Decimal(z.numerator) / Decimal(z.denominator), "f").rstrip("0").rstrip(".") if z.denominator != 1 else str(z.numerator)


def root(x):
    """开方只在最终 24 位小数处舍入，避免使用二进制浮点。"""
    with localcontext() as ctx:
        ctx.prec = 720
        y = (Decimal(x.numerator) / Decimal(x.denominator)).sqrt()
        return Fraction(y.quantize(Decimal("1e-24")))


def calendar_day(text):
    """按给定偏移取日历日期，只有年月时使用第一日。"""
    if len(text) == 7:
        text += "-01"
    return dt.date.fromisoformat(text[:10])


def calendar_op(op, args):
    """日历运算统一以周一为一周之始，月末落到目标月最后一个有效日。"""
    day = calendar_day(args[-1])
    if op == "datediff":
        return (calendar_day(args[0]) - day).days
    if op in ("year", "month", "day", "quarter", "weekday"):
        return {"year": day.year, "month": day.month, "day": day.day,
                "quarter": (day.month + 2) // 3, "weekday": day.isoweekday()}[op]
    if op == "cast_date":
        return day.isoformat()
    unit = args[0].lower()
    trunc = op == "date_trunc"
    by = 0 if trunc else integer(args[1], -100000, 100000)
    if unit in ("week", "day"):
        delta = by if unit == "day" else (-day.weekday() if trunc else 7 * by)
        return (day + dt.timedelta(days=delta)).isoformat()
    step = {"month": 1, "quarter": 3, "year": 12}[unit]
    index = day.year * 12 + day.month - 1
    year, month = divmod(index - index % step if trunc else index + by * step, 12)
    month += 1
    return dt.date(year, month, 1 if trunc else min(day.day, calendar.monthrange(year, month)[1])).isoformat()


def previous_period(text, yearly):
    """原样保留年月、周、季度、日期的分隔符和补零宽度，非法期间不参加关联。"""
    try:
        if not re.match(r"^[0-9]{4}", text):
            return None
        year = int(text[:4])
        body = text[4:]
        if not body:
            return f"{year-1:04d}"
        day = re.fullmatch(r"([-/])([0-9]{1,2})([-/])([0-9]{1,2})", body)
        if day:
            sep, m, sep2, d = day.groups()
            date = dt.date(year, int(m), int(d))
            if yearly:
                last = calendar.monthrange(year - 1, date.month)[1]
                date = date.replace(year=year-1, day=min(date.day, last))
            else:
                date -= dt.timedelta(days=1)
            return f"{date.year:04d}{sep}{date.month:0{len(m)}d}{sep2}{date.day:0{len(d)}d}"
        part = re.fullmatch(r"(-?[Ww])([0-9]{1,2})|(-?[Qq])([1-4])", body)
        if part:
            week, w, quarter, q = part.groups()
            prefix, raw = (week, w) if week else (quarter, q)
            number = int(raw)
            if week:
                dt.date.fromisocalendar(year, number, 1)
            if yearly or number == 1:
                year -= 1
                last = dt.date(year, 12, 28).isocalendar().week if week else 4
                number = min(last, number) if yearly else last
            else:
                number -= 1
            return f"{year:04d}{prefix}{number:0{len(raw)}d}"
        month = re.fullmatch(r"([-/.]?)([0-9]{1,2})|年([0-9]{1,2})月", body)
        if not month:
            return None
        sep, m, chinese = month.groups()
        raw = chinese or m
        number = int(raw)
        if (sep == "" and len(raw) != 2) or not 1 <= number <= 12:
            return None
        if yearly or number == 1:
            year -= 1
        if not yearly:
            number = (number - 2) % 12 + 1
        prefix, suffix = ("年", "月") if chinese else (sep, "")
        return f"{year:04d}{prefix}{number:0{len(raw)}d}{suffix}"
    except (ValueError, OverflowError):
        return None


def scalar(op, args):
    """封闭的标量函数集合，操作名来自平台编译器，绝不执行输入文本。"""
    if not args or None in args:
        return None
    a = args[0]
    if op in ("date_trunc", "date_add", "year", "month", "day", "quarter", "weekday", "datediff", "cast_date"):
        return calendar_op(op, args)
    if op in ("process_y", "process_m"):
        return previous_period(a, op == "process_y")
    if op == "cast_timestamp":
        if len(a) <= 10:
            return calendar_day(a).isoformat() + "T00:00:00Z"
        dt.datetime.fromisoformat(a)
        return a
    if op == "instant":
        instant = dt.datetime.fromisoformat(scalar("cast_timestamp", [a]))
        if instant.tzinfo is None:
            raise ValueError("timestamp")
        nanos = re.search(r"[.,](\d+)", a)
        fraction = nanos.group(1)[:9].ljust(9, "0") if nanos else "000000000"
        return instant.astimezone(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S") + fraction
    if op == "json_value":
        obj = json.loads(a, parse_int=str, parse_float=str)
        for key in args[1].removeprefix("$.").split("."):
            if isinstance(obj, dict):
                obj = obj.get(key)
            elif isinstance(obj, list) and key.isdigit() and int(key) < len(obj):
                obj = obj[int(key)]
            else:
                return None
        return None if isinstance(obj, (list, dict)) else str(obj).lower() if isinstance(obj, bool) else obj
    if op in ("upper", "lower"):
        # 使用单字符大小写映射，避免上下文对希腊字母的影响。
        transform = str.upper if op == "upper" else str.lower
        return "".join(out if len(out := transform(ch)) == 1 else "i" if ch == "İ" else ch for ch in a)
    if op in ("trim", "ltrim", "rtrim"):
        return {"trim": str.strip, "ltrim": str.lstrip, "rtrim": str.rstrip}[op](a)
    if op == "bounded":
        return a
    if op == "display":
        return display(a)
    if op == "split_part":
        idx = integer(args[2], 1, 65536)
        parts = a.split(args[1])
        return parts[idx - 1] if idx <= len(parts) else ""
    if op == "replace":
        old, new = args[1:]
        if not old:
            return a
        if len(a.encode()) + a.count(old) * (len(new.encode()) - len(old.encode())) > 65536:
            raise ValueError("text")
        return a.replace(old, new)
    if op in ("left", "right", "substr", "substring"):
        n = integer(args[1], 0 if op in ("left", "right") else 1, 65536)
        if op == "left":
            return a[:n]
        if op == "right":
            return a[-n:] if n else ""
        return a[n - 1:][:integer(args[2], 0, 65536) if len(args) == 3 else None]
    if op == "pattern":
        if len(a.encode()) > 512:
            raise ValueError("pattern")
        pieces, escape = ["(?s)^"], False
        for ch in a:
            if ch == "\\" and not escape:
                escape = True
                continue
            pieces.append(".*" if ch == "%" and not escape else "." if ch == "_" and not escape else re.escape(ch) if ch in ".^$*+?{}[]\\|()" else ch)
            escape = False
        if escape:
            raise ValueError("pattern")
        return "".join(pieces) + "$"
    if op in ("cast_decimal", "cast_numeric", "cast_integer", "cast_int") and not re.fullmatch(r"[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)", a.strip()):
        raise ValueError("decimal")
    x = Fraction(a)
    if op in ("cast_integer", "cast_int"):
        return int(x)
    if op in ("cast_decimal", "cast_numeric"):
        return x
    if op == "neg":
        return -x
    if op == "abs":
        return abs(x)
    if op in ("round", "trunc"):
        return rounded(x, integer(args[1], -24, 24) if len(args) > 1 else 0, op == "trunc")
    if op == "process_product":
        value = Fraction(1)
        for item in args:
            value *= Fraction(item)
            bounded(value)
        return display(str(rounded(value, 6)))
    if op == "process_round":
        places = Fraction(args[1])
        if places.denominator != 1:
            return None
        return display(str(rounded(x, min(10, max(0, int(places))))))
    if op == "display_round":
        return rounded(x, integer(args[1], 0, 8))
    if op == "sqrt":
        return root(x)
    if op == "sign":
        return (x > 0) - (x < 0)
    if op in ("ceil", "ceiling", "floor"):
        return math.floor(x) if op == "floor" else math.ceil(x)
    if op == "power":
        return x ** integer(args[1], -32, 32)
    if op in ("least", "greatest"):
        return (min if op == "least" else max)(map(Fraction, args))
    y = Fraction(args[1])
    if op in ("mod", "%"):
        return x - int(x / y) * y if y else None
    if op == "+":
        return x + y
    if op == "-":
        return x - y
    if op == "*":
        return x * y
    if op == "/":
        return x / y if y else None
    raise ValueError("operator")


def statistic(op, args):
    """DataFusion 已按分组或窗口收集有效值，在精确有理数上完成统计函数的最后一步。"""
    if op.startswith(("string_agg:", "distinct_agg:")):
        strings = [v for v in (args or []) if v is not None]
        if op.startswith("distinct_agg:"):
            strings = list(dict.fromkeys(strings))
        sep = op.partition(":")[2]
        if sum(len(v) for v in strings) + (len(strings) - 1) * len(sep) > 65536:
            raise ValueError("text")
        return sep.join(strings) if strings else None
    values = [Fraction(v) for v in (args or []) if v is not None]
    n = len(values)
    if not n:
        return None
    if op.startswith(("median", "percentile")):
        values.sort()
        kind, fraction = op.split(":")
        if kind == "percentile_disc":
            return values[max(0, math.ceil(Fraction(fraction) * n) - 1)]
        point = Fraction(fraction) * (n - 1)
        lo = int(point)
        return values[lo] + (point - lo) * (values[math.ceil(point)] - values[lo])
    if op in ("min", "max"):
        return (min if op == "min" else max)(values)
    total = sum(values)
    if op in ("avg", "sum"):
        return total / n if op == "avg" else total
    divisor = n if op.endswith("_pop") else n - 1
    if not divisor:
        return None
    variance = (sum(x * x for x in values) - total * total / n) / divisor
    return root(variance) if op.startswith("stddev") else variance


def register(ctx):
    """以不可变 Arrow 函数登记到本次隔离会话中，参数只允许字符串及字符串数组。"""
    def install(name, fn, inputs):
        """把标量函数提升成批处理 UDF，结果大小受单元格预算约束。"""
        def batch(*columns):
            """输入仅在本批有效，不跨批缓存数据。"""
            return pa.array([bounded(fn(*args)) for args in zip(*(c.to_pylist() for c in columns))], type=pa.string())
        ctx.register_udf(udf(batch, inputs, pa.string(), "immutable", name))
    string = pa.string()
    install("rh_ratio", ratio, [string, string])
    install("rh_key", order_key, [string])
    install("rh_scalar", scalar, [string, pa.list_(string)])
    install("rh_stat", statistic, [string, pa.list_(string)])
