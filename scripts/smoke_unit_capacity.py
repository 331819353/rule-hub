#!/usr/bin/env python3
"""单元承载测试：一个分析单元配置 18 个数据集、三种适用范围的规则与设计思路，按数据量分档实际编排。

先运行 unit_capacity_fixtures.py --apply 装载数据，再依次执行（各步互不重复，可单独重跑）：

    setup                 登记项目 MySQL 数据源与 18 个数据集，建立小、中、大三档单元（数据集与规则相同，只有月份范围不同）
    polish                在小档单元生成规则润色，保存到三档单元
    preview <small|medium|large>   编排一档，记录进度、耗时与内存峰值
    expected <档位>       用独立 SQL 计算期望值，不经过平台
    compare <档位>        逐项比对加工结果与期望值

结果写入 --out 指定的目录。首次登记数据源时从本机连接配置读取密码，不输出密码。
"""

import argparse
import json
import subprocess
import threading
import time
from pathlib import Path
from urllib.request import Request

from smoke import ADMIN, Client, require, save
from unit_capacity_fixtures import DATABASE, MONTHS, PREFIX, SQL, TABLES

SOURCE = "rulehub_cap_mysql"
UNITS = {"small": ("rulehub_cap_small", "2026-11"), "medium": ("rulehub_cap_medium", "2026-07"), "large": ("rulehub_cap_large", "2025-01")}
LABELS = {"small": "单月", "medium": "近五个月", "large": "全部月份"}
SALES = ["dealer_order", "online_order", "store_order", "project_order"]
SERVICE = ["repair_ticket", "install_ticket", "complaint"]
# 排除规则适用于除此之外的全部数据集。
EXCLUDED = ["member", "budget"]

DESIGN = """# 设计思路

面向经营例会，先看销售是否达成预算，再看供应与服务有没有拖后腿，最后给出需要跟进的事项。

## 展示标题：销售达成

说明四个销售渠道合计的销售金额、各区域的预算达成率，并比较各渠道的贡献。用表格列出各区域的销售金额、收入预算与达成率。

## 展示标题：产品线结构

按产品线说明各业务环节（销售、退货、库存、采购、生产、物流、调拨、缺货、服务、备件）的数量，指出每个环节数量最多的产品线。

## 展示标题：服务质量

比较售后、安装、投诉三类工单的超时率，指出超时率最高的区域。

## 展示标题：会员与跟进事项

说明各区域新增会员数，再依据以上数据列出不超过三条需要跟进的事项。
"""


def rule(rule_id, name, instruction, datasets=(), excluded=()):
    """一条规则草稿。datasets 与 excluded 都为空时适用全部数据集。"""
    return dict(ruleId=rule_id, name=name, type="other", weight=50, enabled=True, instruction=instruction,
                datasetIds=list(datasets), excludedDatasetIds=list(excluded))


LOGIC = [
    rule("G1", "有效数据", "只统计「数据状态」为「有效」的记录，作废记录不参与任何计算。"),
    rule("M1", "渠道销售", "按区域汇总销售数量和销售金额，按销售金额从高到低排列。", SALES),
    rule("M2", "工单超时", "按区域统计工单数和超时工单数（「是否超时」为「是」的工单），超时率等于超时工单数除以工单数，按超时率从高到低排列。", SERVICE),
    rule("M3", "预算达成", "把经销订单、电商订单、门店零售、工程订单四个渠道的销售金额按区域合计，除以预算目标中同一区域的收入预算，得到预算达成率。"
         "收入预算的单位是万元，计算前先换算为元。按达成率从高到低排列。", SALES + ["budget"]),
    rule("X1", "产品线数量", "按产品线汇总各数据集的数量字段（销售数量、退货数量、活动场次、库存数量、入库数量、产量、发运数量、调拨数量、缺货数量、工单数、消耗数量），"
         "按数量从高到低排列。", excluded=EXCLUDED),
    rule("S1", "会员新增", "按区域汇总新增会员数，按新增会员数从高到低排列。", ["member"]),
]
STYLE = [
    rule("T1", "数字格式", "金额用万元并保留两位小数，比率用百分比并保留两位小数，数量用整数。"),
    rule("T2", "超时提醒", "超时率高于 17% 时标红。", SERVICE),
]


def client():
    """用本机测试登录取得租户地址，并返回客户端。"""
    c = Client("http://127.0.0.1:18080")
    return c, "/records/" + c.login()["contentScope"]


def mysql_connection():
    """读取本次需要的 MySQL 连接字段。返回值含密码，只交给登记接口，不打印。"""
    found = {}
    for line in (Path.home() / ".config/local-mock-db/connections.env").read_text().splitlines():
        key, _, value = line.partition("=")
        if key.startswith("MOCK_MYSQL_"):
            found[key[11:].lower()] = value.strip().strip("'\"")
    return found


def month_filter(field, since):
    """月份范围。文本字段在页面上可选「属于清单」，该条件会下推到数据库；大小比较对文本字段既不可选也不下推。"""
    return dict(fieldId=field, operator="in", value=[m for m in MONTHS if m >= since])


def setup(out):
    """登记数据源与数据集，建立三档单元。已存在的对象沿用；单元草稿按当前配置覆盖保存。"""
    c, base = client()
    if not any(s["sourceId"] == SOURCE for s in c.admin("GET", base + "/sources?limit=100")["items"]):
        conn = mysql_connection()
        c.admin("POST", base + "/sources", dict(code=SOURCE, name="承载测试 · MySQL", connectorType="mysql", host=conn["host"], port=int(conn["port"]),
                                                database=DATABASE, username=conn["user"], password=conn["password"]), status=201, timeout=30)
    items = [dict(schema=DATABASE, table=PREFIX + code, name=spec[0]) for code, spec in TABLES.items()]
    started = time.monotonic()
    tables = c.admin("POST", f"{base}/sources/{SOURCE}/datasets/ensure", dict(items=items), timeout=60)["items"]
    print(f"登记 {len(tables)} 个数据集 {time.monotonic() - started:.1f}s")
    by_name = {t.get("table") or t.get("relation", {}).get("table") or t["name"]: t for t in tables}
    datasets = {}
    for (code, spec), t in zip(TABLES.items(), tables):
        t = by_name.get(PREFIX + code, by_name.get(spec[0], t))
        month = next(f["fieldId"] for f in t["fields"] if f.get("columnName") == "stat_month")
        datasets[code] = dict(name=spec[0], sourceId=SOURCE, tableId=t["tableId"], datasetId=code, month=month)
    require(len({d["tableId"] for d in datasets.values()}) == len(TABLES), "18 个数据集各自对应一张表")
    for size, (unit, since) in UNITS.items():
        cfg = dict(name=f"承载测试 · 18 个数据集（{LABELS[size]}）", analysisMarkdown=DESIGN, agentLogicRules=LOGIC, agentStyleRules=STYLE,
                   datasets=[{k: v for k, v in d.items() if k != "month"} | ({} if since == MONTHS[0] else dict(filter=month_filter(d["month"], since)))
                             for d in datasets.values()])
        existing = [s for s in c.admin("GET", base + "/scenes?code=" + unit)["items"] if s["code"] == unit]
        if existing:
            saved = c.admin("GET", f"{base}/scenes/{unit}")
            polished = saved["config"].get("ruleOptimization")
            save(c, f"{base}/scenes/{unit}", saved["draftRevision"], cfg | (dict(ruleOptimization=polished) if polished else {}))
        else:
            c.admin("POST", base + "/scenes", dict(code=unit, config=cfg), status=201, timeout=30)
        print("单元", unit, "数据集", len(cfg["datasets"]), "逻辑规则", len(LOGIC), "样式规则", len(STYLE))


class Memory:
    """每秒读取一次应用容器的内存与 CPU，记录峰值；超过 stop_mib 时回调一次，用来提前停止任务，避免拖垮本机。"""

    def __init__(self, stop_mib, on_limit):
        self.samples, self.stop_mib, self.on_limit, self.done = [], stop_mib, on_limit, threading.Event()
        self.thread = threading.Thread(target=self.loop, daemon=True)
        self.start = time.monotonic()
        self.thread.start()

    def loop(self):
        docker = str(Path.home() / ".orbstack/bin/docker")
        fired = False
        while not self.done.is_set():
            shown = subprocess.run([docker, "--context", "orbstack", "exec", "rule-hub-rulehub-1", "cat", "/sys/fs/cgroup/memory.current",
                                    "/sys/fs/cgroup/memory.stat"], capture_output=True, text=True).stdout.split()
            if len(shown) > 2:
                anon = int(shown[shown.index("anon") + 1]) / 1048576
                self.samples.append((round(time.monotonic() - self.start, 1), round(anon)))
                if anon > self.stop_mib and not fired:
                    fired = True
                    self.on_limit()
            self.done.wait(1)

    def finish(self):
        self.done.set()
        self.thread.join(5)
        return max((m for _, m in self.samples), default=0)


def stream(c, path, payload, record, timeout=3500):
    """以 NDJSON 接收任务进度并逐行写盘，返回最后一帧。与页面使用同一种方式，任务在服务端后台执行。"""
    request = Request(c.base_url + ADMIN + path, data=json.dumps(payload).encode(), method="POST",
                      headers={"Accept": "application/x-ndjson", "Content-Type": "application/json", "Origin": c.base_url, "X-CSRF-Token": c.csrf})
    started, last, shown = time.monotonic(), None, ""
    with c.browser.open(request, timeout=timeout) as response, open(record, "w") as log:
        for line in response:
            if not line.strip():
                continue
            last = json.loads(line)
            at = round(time.monotonic() - started, 1)
            log.write(json.dumps({"at": at, **last}, ensure_ascii=False) + "\n")
            log.flush()
            data = last.get("data") or {}
            message = data.get("message") if last.get("type") == "data" else ""
            if message and message != shown:
                shown = message
                print(f"{at:7.1f}s {message[:150]}", flush=True)
    return last, time.monotonic() - started


def polish(out, sizes):
    """在小档单元润色，结果保存到 sizes 指定的单元：规则与字段相同，润色结论通用。"""
    c, base = client()
    unit = c.admin("GET", f"{base}/scenes/{UNITS['small'][0]}")
    last, took = stream(c, f"{base}/scenes/{UNITS['small'][0]}/rule-optimization",
                        dict(draftRevision=unit["draftRevision"], drafts=dict(logic=LOGIC, style=STYLE), refresh=True), out / "polish.ndjson")
    (out / "polish.json").write_text(json.dumps(last, ensure_ascii=False, indent=1))
    require(last.get("type") in ("complete", None) or "data" in last, "润色完成")
    result = last.get("data") or {}
    print(f"润色 {took:.1f}s fallback={result.get('fallback')} 逻辑卡片 {len(result.get('logicCards') or [])} 样式卡片 {len(result.get('styleCards') or [])} 冲突 {len(result.get('conflicts') or [])}")
    if not result.get("logicCards") or result.get("fallback"):
        raise SystemExit("FAIL 润色没有得到可用规则：" + json.dumps(last, ensure_ascii=False)[:800])
    for code, _ in (UNITS[size] for size in sizes):
        current = c.admin("GET", f"{base}/scenes/{code}")
        save(c, f"{base}/scenes/{code}", current["draftRevision"], current["config"] | dict(ruleOptimization=result))


def preview(size, out, stop_mib):
    """编排一档单元并记录耗时与内存峰值。内存超过上限时主动停止任务并记为未通过。"""
    c, base = client()
    path = f"{base}/scenes/{UNITS[size][0]}"
    unit = c.admin("GET", path)
    stopper = Client("http://127.0.0.1:18080")
    stopper.login()
    memory = Memory(stop_mib, lambda: stopper.admin("DELETE", path + "/rule-conclusion-preview/run", timeout=20))
    try:
        last, took = stream(c, path + "/rule-conclusion-preview", dict(draftRevision=unit["draftRevision"], drafts=dict(logic=LOGIC, style=STYLE),
                            optimization=unit["config"].get("ruleOptimization"), refresh=True), out / f"preview-{size}.ndjson")
    finally:
        peak = memory.finish()
    (out / f"preview-{size}.json").write_text(json.dumps(last, ensure_ascii=False, indent=1))
    data = last.get("data") or {}
    summary = dict(size=size, seconds=round(took, 1), peakMiB=peak, idleMiB=memory.samples[0][1] if memory.samples else None,
                   type=last.get("type"), error=last.get("error"), conclusionError=data.get("conclusionError"),
                   datasets=[(d["name"], d["status"], d.get("rows")) for d in data.get("datasets") or []],
                   unverified=(data.get("unitConclusion") or {}).get("unverified"), memory=memory.samples)
    (out / f"summary-{size}.json").write_text(json.dumps(summary, ensure_ascii=False, indent=1))
    print(json.dumps({k: v for k, v in summary.items() if k != "memory"}, ensure_ascii=False))


def expected(size, out):
    """直接在 MySQL 计算期望值，供逐项比对。"""
    where = f"data_status='有效' AND stat_month >= '{UNITS[size][1]}'"
    parts = []
    for code in SALES:
        parts.append(f"SELECT 'M1','{TABLES[code][0]}',region,SUM(sales_qty),SUM(sales_amt),NULL FROM {PREFIX + code} WHERE {where} GROUP BY region")
    for code in SERVICE:
        parts.append(f"SELECT 'M2','{TABLES[code][0]}',region,SUM(ticket_cnt),SUM(IF(is_overtime='是',ticket_cnt,0)),"
                     f"SUM(IF(is_overtime='是',ticket_cnt,0))/SUM(ticket_cnt)*100 FROM {PREFIX + code} WHERE {where} GROUP BY region")
    union = " UNION ALL ".join(f"SELECT region,sales_amt FROM {PREFIX + code} WHERE {where}" for code in SALES)
    amounts = " UNION ALL ".join(f"SELECT '{TABLES[code][0]}' c,SUM(sales_amt) a FROM {PREFIX + code} WHERE {where}" for code in SALES)
    parts.append(f"SELECT 'M5',c,c,a/SUM(a) OVER ()*100,NULL,NULL FROM ({amounts}) t")
    parts.append(f"SELECT 'M3','预算达成',s.region,s.a,b.w*10000,s.a/(b.w*10000)*100 FROM (SELECT region,SUM(sales_amt) a FROM ({union}) u GROUP BY region) s "
                 f"JOIN (SELECT region,SUM(budget_wan) w FROM {PREFIX}budget WHERE {where} GROUP BY region) b ON b.region=s.region")
    for code, spec in TABLES.items():
        if code not in EXCLUDED:
            parts.append(f"SELECT 'X1','{spec[0]}',product_line,SUM({spec[3][0]}),NULL,NULL FROM {PREFIX + code} WHERE {where} GROUP BY product_line")
    parts.append(f"SELECT 'S1','会员新增',region,SUM(member_cnt),NULL,NULL FROM {PREFIX}member WHERE {where} GROUP BY region")
    shown = subprocess.run([SQL, "mysql", DATABASE], input="SET NAMES utf8mb4;\n" + "\nUNION ALL\n".join(parts) + ";\n", text=True, check=True, capture_output=True, timeout=60).stdout
    rows = [line.split("\t") for line in shown.splitlines()[1:]]
    (out / f"expected-{size}.json").write_text(json.dumps(rows, ensure_ascii=False))
    print(size, "期望值", len(rows), "行")


def compare(size, out):
    """逐项比对加工结果与独立 SQL。M3 须是四渠道合计的达成率；M1 的各渠道数值可以在各自的结果中，也可以在合并后的同一行；正文中的达成率另外检查是否写出。"""
    report = (json.loads((out / f"preview-{size}.json").read_text()).get("data") or {}).get("unitConclusion")
    require(report, "已有结论")
    text = json.dumps(report["sections"], ensure_ascii=False).replace(",", "")
    tables = [p for p in report["processedDatasets"] if p.get("role") != "intermediate" and not p.get("supersededBy")]
    total, bad = {}, []

    def number(value):
        try:
            return float(value)
        except (TypeError, ValueError):
            return None

    def close(value, want):
        """允许结果以元或万元、小数或百分数保存，并按两位小数取整。"""
        got = number(value)
        return got is not None and any(abs(got - w) <= max(0.00501, abs(w) * 1e-9) for w in (want, want / 10000, want / 100))

    def shares(tables, channel, want):
        """渠道占比可以每行一个渠道，也可以合并为一行、列名带渠道名。凡是写出该渠道占比的结果都须正确，不能只有一份正确。"""
        seen = []
        for p in tables:
            for r in p["rows"]:
                # 合并留下的辅助列（如「电商_渠道名称」）每行都写着起始渠道，不能据此认定本行属于哪个渠道。
                own = any(v == channel and "_" not in k for k, v in r.items())
                seen += [number(v) for k, v in r.items() if "占比" in k and "排名" not in k and (own or channel[:2] in k)]
        return bool(seen) and all(v is not None and min(abs(v - want), abs(v * 100 - want)) <= 0.006 for v in seen)

    for code, source, key, *values in json.loads((out / f"expected-{size}.json").read_text()):
        wants = [float(v) for v in values if v != "NULL"]
        rows = [r for p in tables if code in ("M1", "M3") or p.get("sourceName") == source for r in p["rows"] if key in r.values()]
        ok = any(all(any(close(v, w) for v in r.values()) for w in wants) for r in rows)
        if code == "M5":
            ok = shares(tables, source, wants[0])
        done = total.setdefault(code, [0, 0])
        done[0] += ok
        done[1] += 1
        if not ok:
            shown = f"{wants[-1]:.2f}%"
            bad.append(f"{code} {source} {key} 期望 {wants}" + (f"；正文{'有' if shown in text else '没有'}写出 {shown}" if code == "M3" else ""))
    print(size, {k: f"{a}/{b}" for k, (a, b) in total.items()})
    print("\n".join(bad))


def main():
    """解析子命令。"""
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("step", choices=["setup", "polish", "preview", "expected", "compare"])
    parser.add_argument("size", nargs="?", choices=list(UNITS), help="档位；polish 不填时保存到全部三档，其他步骤默认 small")
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--stop-mib", type=int, default=3000, help="应用内存超过此值时停止任务")
    args = parser.parse_args()
    args.out.mkdir(parents=True, exist_ok=True)
    sizes = [args.size] if args.size else list(UNITS)
    args.size = args.size or "small"
    if args.step == "setup":
        setup(args.out)
    elif args.step == "polish":
        polish(args.out, sizes)
    elif args.step == "preview":
        preview(args.size, args.out, args.stop_mib)
    elif args.step == "compare":
        compare(args.size, args.out)
    else:
        expected(args.size, args.out)


if __name__ == "__main__":
    main()
