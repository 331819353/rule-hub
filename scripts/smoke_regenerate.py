#!/usr/bin/env python3
"""实测已发布对象的「重新生成」：普通调用沿用成品，主动刷新一律重写，后台核对仍沿用成品。

签发只授权指定对象的临时 API 凭据，结束时撤销。会调用配置的模型。凭据不输出也不写盘。
成品的生成与核对时间直接查询应用库，据此判断是否重写，不以文字是否不同为准。
用法：python3 -B scripts/smoke_regenerate.py --code <编号> [--unit] [--background]
"""
import argparse
import re
import subprocess
import time
from pathlib import Path
from uuid import uuid4

from smoke import Client, exchange_ticket, require
from smoke_release_api import SCOPE, URL, call, stream

SQL = Path.home() / ".config/local-mock-db/sql"


def query(sql):
    """在本机应用库执行一条语句，返回去掉表头的各行。"""
    text = "\\pset format unaligned\n\\pset tuples_only on\nSET search_path=rulehub;\n" + sql + ";\n"
    out = subprocess.run([str(SQL), "postgres", "p_rulehub__local"], input=text, capture_output=True, text=True, timeout=30, check=True).stdout
    return [line for line in out.splitlines() if "|" in line]


def product(code, key_id):
    """返回本次凭据使用的成品：(主键, 生成时间, 核对时间)。"""
    rows = query(f"SELECT service_code,release_version,product_key,generated_at,verified_at FROM rulehub_release_products "
                 f"WHERE tenant_id='{SCOPE}' AND topic_code='{code}' AND key_id='{key_id}' ORDER BY last_used_at DESC LIMIT 1")
    require(rows, "没有找到本次调用的成品")
    fields = rows[0].split("|")
    return tuple(fields[:3]), fields[3], fields[4]


def main():
    """依次执行普通调用、再次普通调用、主动刷新与后台核对，逐项核对成品时间。"""
    parser = argparse.ArgumentParser()
    parser.add_argument("--code", required=True)
    parser.add_argument("--unit", action="store_true", help="编号指向单独发布的分析单元，省略时为主题")
    parser.add_argument("--background", action="store_true", help="把本次成品的核对时间提前两小时，等待后台核对")
    args = parser.parse_args()
    kind = "unit" if args.unit else "topic"
    require(re.fullmatch(r"[A-Za-z0-9_:.\-]+", args.code), "编号格式不正确")
    admin = Client(URL)
    admin.login("primary")
    issued = admin.admin("POST", "/api-keys", {"name": "重新生成实测 " + uuid4().hex[:8],
                         "topics": [{"kind": kind, "scope": SCOPE, "code": args.code, "outputTypes": ["conclusions"]}]}, status=201)
    path = f"/api/v1/{kind}s/{args.code}/conclusions"
    subject = args.code if kind == "topic" else "unit:" + args.code
    failures = []
    try:
        ticket = exchange_ticket(admin, issued["username"], issued["password"])

        def generate(label, payload):
            """执行一次结论调用，输出耗时、字数与成品时间。"""
            answer, _, _, seconds = stream(admin, path, ticket, payload)
            text = re.sub(r"<[^>]+>", "", answer)
            ref, generated, verified = product(subject, issued["keyId"])
            print(f"{label}：{seconds:.1f} 秒，{len(text)} 字，生成于 {generated}", flush=True)
            return answer, ref, generated, verified

        # refresh 省略时默认为 true（每次重新撰写），沿用成品须显式传 false。
        generate("首次调用", {"params": {}, "refresh": False})
        base = generate("沿用成品的调用", {"params": {}, "refresh": False})
        fresh = generate("默认调用（重新生成）", {"params": {}})
        print("文字与上次" + ("相同" if fresh[0] == base[0] else "不同"), flush=True)
        if fresh[2] == base[2]:
            failures.append("默认调用沿用了旧结论")
        after = generate("之后沿用成品的调用", {"params": {}, "refresh": False})
        if after[2] != fresh[2] or after[0] != fresh[0]:
            failures.append("沿用成品的调用没有得到重新生成后的结论")
        if args.background and not failures:
            service, version, key = fresh[1]
            query(f"UPDATE rulehub_release_products SET verified_at=now()-interval '2 hours',refresh_at=NULL "
                  f"WHERE tenant_id='{SCOPE}' AND service_code='{service}' AND release_version={int(version)} AND product_key='{key}'")
            stale = product(subject, issued["keyId"])[2]
            deadline = time.monotonic() + 420
            while time.monotonic() < deadline and product(subject, issued["keyId"])[2] == stale:
                time.sleep(3)
            _, generated, verified = product(subject, issued["keyId"])
            print(f"后台核对：核对于 {verified}，生成于 {generated}", flush=True)
            if verified == stale:
                failures.append("后台核对没有执行")
            elif generated != fresh[2]:
                failures.append("后台核对重写了没有变化的结论")
    finally:
        admin.admin("DELETE", "/api-keys/" + issued["keyId"])
    require(not failures, "；".join(failures))
    print("PASS 重新生成", flush=True)


if __name__ == "__main__":
    main()
