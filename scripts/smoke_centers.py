#!/usr/bin/env python3
"""在既有 Rule Hub 共享试点验证目录、加工、算子版本和规则。逐个清理此次创建的验收对象。"""
from contextlib import ExitStack
from uuid import uuid4
import argparse
import re
import time

from shared_pilots import local_pilot, temporary_resource
from smoke import publish, require, save
from smoke_compiled import NOTE, check_delivery


def check_rule(client, base, unit, stack, before_replay, limit_parameter):
    """把过滤后的真实数据用于分析单元，检查润色四类结果、保存、编制及独立试算。"""
    unit_path, draft = stack.enter_context(temporary_resource(client, base + "/scenes", unit))
    version = publish(client, unit_path, draft["draftRevision"])
    preview = client.admin("POST", unit_path + "/preview", dict(version=version, params={}, datasetId="sales"))
    require(len(preview["rows"]) == 4, "published unit inherits filters")
    print("PASS published unit reads four filtered rows")
    logic = dict(ruleId="L1", name="销售金额", enabled=True, weight=50, type="other", datasetIds=[], excludedDatasetIds=[],
                 instruction="按 objectKey 分组，对每组的 actualAmt 求和。只计算这一个指标，不额外筛选、排序。合计原值小于 185 时提示“偏低”，其余不提示。")
    style = dict(ruleId="S1", name="展示金额", enabled=True, weight=50, type="other", datasetIds=[], excludedDatasetIds=[],
                 instruction="销售金额单位元，保留两位小数。低于 185 的提示使用 warning。")
    cfg = dict(ruleName="本机验收 · 四项成果", analysisUnitCode=draft["code"], analysisUnitVersion=version,
               agentLogicRules=[logic], agentStyleRules=[style])
    path, rule = stack.enter_context(temporary_resource(client, base + "/rule-configurations", cfg))
    args = dict(draftRevision=rule["draftRevision"], drafts=dict(logic=[logic], style=[style]))
    result = client.admin("POST", path + "/rule-optimization", args, timeout=300)
    require(result.get("logicCards") and result.get("styleCards") and result.get("operatorChains"),
            "polish products " + result.get("chainNote", ""))
    metric = result["operatorChains"][0]
    require(set(metric["rules"]) == {"L1", "S1"} and ".threshold(" in metric["chain"], "judgment and lineage")
    rev = save(client, path, args["draftRevision"], dict(cfg, ruleOptimization=result))
    restored = client.admin("GET", path)["config"]["ruleOptimization"]
    require(restored == result, "saved products")
    data = dict(draftRevision=rev)
    review = client.admin("POST", path + "/validate", data)["ruleReview"]
    data["ruleReviewDigest"] = review["digest"]
    plan = client.admin("POST", path + "/rule-compile", data, timeout=140)
    require(plan["operators"]["metrics"][0]["expression"] == metric["chain"], "uses saved chain")
    checked = client.admin("POST", path + "/rule-verify", dict(data, candidateDigest=plan["candidateDigest"]), timeout=45)
    require(sorted(r["rate"] for r in checked["rows"]) == ["180.00元", "190.00元"], "independent result")
    # 同一候选插入关系运算，复核后发布新指纹，继续验证同步、异步与回放。
    updated = metric["chain"].replace('.group(', '.where("actualAmt IS NOT NULL").group(', 1)
    require(updated != metric["chain"], "editable grouped metric")
    updated += '.rank("desc").limit(param("' + limit_parameter + '"))'
    adjusted = client.admin("POST", path + "/rule-adjust", dict(data, candidateDigest=plan["candidateDigest"],
                            edit=dict(metric=0, chain=updated)))
    require(adjusted["parameters"][limit_parameter]["required"], "trial marks parameter required")
    checked = client.admin("POST", path + "/rule-verify", dict(data, candidateDigest=adjusted["candidateDigest"],
                            params={limit_parameter: 2}), timeout=45)
    require(any(b["name"] == limit_parameter and b["method"] == "limit" and not b["defaulted"]
                for b in checked["bindings"]), "bound trial input")
    require(sorted(r["rate"] for r in checked["rows"]) == ["180.00元", "190.00元"], "published relational metric")
    payload = dict(data, expectedCurrentVersion=None, expectedAnalysisUnitVersion=version, changeNote=NOTE,
                   verifiedDigest=checked["verifiedDigest"])
    published = client.admin("POST", path + "/publish", payload, key=uuid4().hex)
    require(published["version"] == 1, "publish rule with operator chain")
    section = dict(sectionCode="sales", title="销售金额", sceneCode=draft["code"], sceneVersion=version)
    config = dict(name="本机验收 · 过滤数据服务", sections=[section], executionMode="direct", outputs={"conclusions": True})
    topic, obj = stack.enter_context(temporary_resource(client, base+"/topics", config))
    args = dict(draftRevision=obj["draftRevision"])
    topic_review = client.admin("POST", topic+"/validate", args)["topicReview"]
    client.admin("POST", topic+"/publish", dict(args, expectedCurrentVersion=None, changeNote=NOTE,
                 topicReviewDigest=topic_review["digest"]), key=uuid4().hex)
    require(client.admin("GET", path+"/versions/1")["chainParameters"], "editor input declarations")
    report = client.admin("POST", topic+"/effect-preview", dict(params={limit_parameter: 2}, version=1))["topicConclusion"]
    require(len(report["sections"][-1]["rows"]) == 2, "published topic row count")
    check_delivery(client, base.rsplit("/", 1)[1], obj["code"], section_code="sales", expected="190.00元",
                   before_replay=before_replay, limit_parameter=limit_parameter)
    rev = client.admin("GET", path)["draftRevision"]
    logic["instruction"] += " 调整判断阈值为 189。"
    save(client, path, rev, dict(cfg, ruleOptimization=result))
    require(not client.admin("GET", path)["config"].get("ruleOptimization"), "changed draft invalidates products")
    print("PASS calculation, judgment, display, saved chain, independent verification and invalidation")


def check_relations(action, catalog, source):
    """逐项验收线上清单中的明细算子和两个新增结果算子。所有实际输入均来自共享试点。"""
    methods = {op["method"] for op in catalog if op["stage"] == "relation" or op["method"] in ("denseRank", "offset")}
    require(len(methods) == 38, "relation method coverage changed")
    tested = set()

    def trial(steps, count, expected=None):
        """从规范化调用链统计覆盖度，同时断言真实运行结果，不能用解析成功代替执行。"""
        spec = dict(chain=source+steps, precision=2)
        out = action("test", spec)
        require(not out["run"].get("error") and out["run"]["count"] == count,
                steps+" "+out["run"].get("error", "unexpected count"))
        rows = out["table"]["rows"] if out.get("table") else out["rows"]
        require(len(rows) == count and out["trace"], "missing output or trace "+steps)
        if expected is not None:
            require(str(rows[0][0]) == expected, "first column "+steps)
        tested.update(re.findall(r"\.([a-zA-Z]+)\(", out["chain"]))
        return rows

    trial('.filter("objectKey","A")', 2)
    trial('.where("actualAmt IS NOT NULL").isNotNull("objectKey").in("objectKey","A","B")'
          '.notIn("objectKey","C").like("objectKey","_").notLike("objectKey","Z%")'
          '.between("actualAmt","0","1000").notBetween("actualAmt","-10","-1")'
          '.derive("blank","nullif(objectKey,objectKey)").isNull("blank").drop("blank")'
          '.rename("actualAmt","net").select("net").aggregate("sum(net) AS total")', 1, "370")
    trial('.select("objectKey").distinctRows().orderBy("objectKey DESC").offset(1).limitRows(1)', 1, "A")
    trial('.offset(0).limitRows(0).aggregate("count(*) AS n")', 1, "0")
    trial('.with("all").join("all","objectKey","objectKey","inner")', 8)
    trial('.joinOn('+source+',"objectKey = r_objectKey","left")', 8)
    trial('.crossJoin('+source+')', 16)
    right = source+'.filter("objectKey","A")'
    trial('.semiJoin('+right+',"objectKey","objectKey").select("objectKey")', 2, "A")
    trial('.antiJoin('+right+',"objectKey","objectKey").select("objectKey")', 2, "B")
    # 左侧 A、B 各两行，右侧 A 一行。核对去重与按重复次数抵消的区别。
    for op, count in (("unionRows", 2), ("unionAllRows", 5), ("intersect", 1), ("intersectAll", 1),
                      ("except", 1), ("exceptAll", 3)):
        trial('.select("objectKey").'+op+'('+right+'.select("objectKey").distinctRows())', count)
    for name in ("rollup", "cube", "groupingSets"):
        keys = "objectKey;" if name == "groupingSets" else "objectKey"
        trial('.'+name+'("'+keys+'","sum(actualAmt) AS total").orderBy("grouping_id DESC").select("total")', 3, "370")
    trial('.pivot("","objectKey","sum(actualAmt)","A","B").unpivot("A,B","k","total")'
          '.orderBy("total desc").select("total")', 2, "190")
    trial('.group("objectKey").aggregate("sum(actualAmt) AS total").having("total > 0")'
          '.window("pos","dense_rank()","","total DESC").qualify("pos = 1").select("total")', 1, "190")
    rows = trial('.group("objectKey").sum("actualAmt").denseRank("desc").offset(1)', 1)
    require(rows[0]["value"] == "180.00" and rows[0]["rank"] == 2, "metric offset keeps rank")
    require(not methods - tested, "missing methods "+str(sorted(methods-tested)))
    print("PASS all", len(methods), "new methods from the deployed operator catalog")


def run(with_rules=False, with_agent=False, with_relations=False):
    """只读取已登记的 MySQL 关系，使用业务字段名解析其当前字段标识。"""
    client, base, pilot = local_pilot()
    datasets, studio = base + "/datasets", base + "/studio"
    raw = pilot["datasets"][0]
    tables = client.admin("GET", base + "/result-tables")["items"]
    physical = next(t for t in tables if t["tableId"] == raw["tableId"])
    by_alias = {f["alias"]: f["fieldId"] for f in physical["fields"]}
    fields = [dict(id=by_alias[a], name=a) for a in ("scenario", "objectKey", "actualAmt")]
    prefix = "hub_" + uuid4().hex[:10]
    with ExitStack() as stack:
        def create(spec, **kwargs):
            """创建后立即登记逆序清理，独立追踪每个新修订。"""
            a = client.admin("POST", datasets, dict(spec=spec, **kwargs), status=201)
            key = a["table"]["tableId"]
            require(key != raw["tableId"] and a["code"].startswith(prefix), "independent dataset")
            stack.callback(client.admin, "DELETE", datasets + "/" + key)
            return key

        def sample(key, **params):
            """按指定修订读取样本，参数只作用于本次试算。"""
            return client.admin("POST", datasets + "/preview", dict(id=key, params=params), timeout=45)

        def action(name, spec, **kwargs):
            """统一使用工作区真实的编排、核验和发布入口。"""
            return client.admin("POST", studio + "/" + name, dict(spec=spec, **kwargs), timeout=130)

        def check(spec):
            """试算不得截断或忽略断言失败。"""
            out = action("test", spec)
            require(not out["run"].get("error"), "test " + out["run"].get("error", ""))
            require(out["rows"] and out["trace"], "trace and rows")
            return out["run"]["id"]

        original = dict(code=prefix, name="验收明细", parent=raw["tableId"], kind="base", fields=fields)
        main = create(original)
        filtered = dict(code=prefix + "_filter", name="验收工厂", parent=main, kind="filtered", fields=fields[1:],
                        filter=dict(fieldId=by_alias["scenario"], operator="eq", value="factory"))
        preview = client.admin("POST", datasets + "/preview", dict(spec=filtered))
        require(preview["count"] == 4 and len(preview["columns"]) == 2, "filtered projection")
        branch = create(filtered)
        require(sample(branch)["count"] == 4, "identical saved preview")
        child = create(dict(filtered, parent=branch, code=prefix+"_child", name="验收单组", fields=fields[2:],
                            filter=dict(fieldId=by_alias["objectKey"], operator="eq", value="A",
                                        parameter="target", valueSource="local")))
        require(sample(child)["count"] == 2 and sample(child, target="B")["count"] == 2 and
                sample(child, target="missing")["count"] == 0, "nested filters and parameters")
        client.admin("DELETE", datasets + "/" + main, status=409, error="DEPENDENCY_CONFLICT")
        client.admin("POST", datasets+"/preview", dict(id=child, params={"misspelled": "B"}),
                     status=400, error="INVALID_REQUEST")
        param_path = base+"/parameter-assets"
        parameter = client.admin("POST", param_path, dict(name="本机验收分组", code=prefix+"_param",
                                 type="string", default="A"), status=201)
        param_id = parameter["parameterId"]
        stack.callback(client.admin, "DELETE", param_path+"/"+param_id)
        shared = create(dict(filtered, parent=branch, code=prefix+"_shared", name="验收统一参数",
                             filter=dict(fieldId=by_alias["objectKey"], operator="eq",
                                         parameter=param_id, valueSource="shared")))
        require(sample(shared)["count"] == 2 and sample(shared, **{parameter["code"]: "missing"})["count"] == 0,
                "shared default and explicit override")
        client.admin("DELETE", param_path+"/"+param_id, status=409, error="DEPENDENCY_CONFLICT")
        newer = create(dict(original, name="验收明细修订"), previous=main)
        current = [t["tableId"] for t in client.admin("GET", base+"/result-tables")["items"]
                   if t.get("assetCode") == prefix and t.get("current")]
        require(current == [newer] and sample(branch)["count"] == 4, "revision pinned")
        print("PASS physical table, projection, filtered preview, parameters, deletion guard and revisions")
        chain = 'datasource("' + filtered["code"] + '").group("objectKey").sum("actualAmt").sort("desc")'
        flow = dict(code=prefix+"_flow", name="验收汇总", unit="元", precision=2, chain=chain, expected="190.00")
        action("check", flow)
        fail = action("test", dict(flow, expected="190.01"))
        require(fail["run"].get("error"), "negative assertion")
        step = action("test", flow, mode="step")
        client.admin("POST", studio+"/publish", dict(spec=flow, proof=step["run"]["id"]),
                     status=422, error="PLAN_VERIFICATION_FAILED")
        proof = check(flow)
        client.admin("POST", studio+"/publish", dict(spec=dict(flow, name="篡改"), proof=proof),
                     status=422, error="PLAN_VERIFICATION_FAILED")
        saved = action("save", flow)
        cleanup = dict(revision=saved["revision"])
        stack.callback(lambda: action("remove", flow, **cleanup))
        published = action("publish", flow, proof=proof, revision=saved["revision"])
        cleanup["revision"] = published["revision"]
        output = published["output"]
        stack.callback(client.admin, "DELETE", datasets + "/" + output)
        require(sample(output)["count"] == 2, "processed dataset")
        check(dict(flow, chain='datasource("'+flow["code"]+'").sum("value")', expected="370.00"))
        check(dict(flow, chain='datasource("'+filtered["code"]+'").sum("actualAmt").ratio(datasource("'+
                               flow["code"]+'").sum("value"))', expected="1.00"))
        print("PASS aggregation, trace, failed assertion, invalid proof, publish, secondary consumption and ratio")
        # 多列链的试算、发布、读取和关联都走与页面相同的接口，禁止取缓存样本充当真实输出。
        details = 'datasource("' + filtered["code"] + '")'
        if with_relations:
            check_relations(action, client.admin("GET", studio)["operators"], details)
            # 既有四行明细重复关联并投影，八个输入产生 65,536 行。验证取消、进度、样本、发布和下游全量核算。
            wide_chain = (details + '.select("actualAmt").with("base")'
                          + '.crossJoin("base","x_").select("actualAmt")' * 7
                          + '.orderBy("actualAmt desc").window("sequence","row_number()","","actualAmt desc")')
            large = dict(name="全量分页验收", code=prefix+"_large", chain=wide_chain, precision=2)
            def background(cancel=False):
                """异步核验始终等待终态，无法通过的结果不用于发布。"""
                job = client.admin("POST", studio + "/start", dict(spec=large), status=202)["job"]
                if cancel:
                    client.admin("POST", studio + "/cancel", dict(job=job))
                for _ in range(240):
                    state = client.admin("POST", studio + "/status", dict(job=job))
                    if state["status"] not in ("running", "cancelling"):
                        return state
                    time.sleep(0.25)
                raise SystemExit("FAIL background trial still running")
            stopped = background(cancel=True)
            require(stopped["status"] == "cancelled" and "result" not in stopped, "cancellation without proof")
            complete = background()
            require(complete["status"] == "succeeded", "large trial " + complete.get("message", ""))
            large_trial = complete["result"]
            require(large_trial["run"]["count"] == 65536 and len(large_trial["table"]["rows"]) == 100
                    and large_trial["run"]["stats"]["peakTempBytes"] > 0, "bounded trial versus total")
            pub = action("publish", large, proof=large_trial["run"]["id"])
            stack.callback(action, "remove", large, revision=pub["revision"])
            stack.callback(client.admin, "DELETE", datasets + "/" + pub["output"])
            visible = sample(pub["output"])
            require(visible["count"] == 65536 and len(visible["rows"]) == 60 and visible["duplicates"] == 0,
                    "full published count and unique row numbers")
            check(dict(flow, chain='datasource("' + large["code"] + '").sum("sequence")',
                       expected=str(65536 * 65537 // 2) + ".00"))
            print("PASS cancellation and 65,536 rows, previews 100/60, complete downstream sum 2,147,516,416")
        grouped = (details + '.where("actualAmt IS NOT NULL").group("objectKey")'
                   '.aggregate("sum(actualAmt) AS total","avg(actualAmt) AS mean","count(*) AS records")'
                   '.having("records > 1").window("position","dense_rank()","","total desc").orderBy("position asc")')
        multi = dict(name="验收多列", code=prefix+"_table", chain=grouped, precision=2)
        trial = action("test", multi)
        require(not trial["run"].get("error"), "multi-column " + trial["run"].get("error", ""))
        grid = trial["table"]
        require([c["name"] for c in grid["columns"]] == ["objectKey", "total", "mean", "records", "position"]
                and [[str(x) for x in row] for row in grid["rows"]] ==
                [["B", "190", "95", "2", "1"], ["A", "180", "90", "2", "2"]], "multi-column result")
        # 后台试算使用相同授权，成功后才允许发布。完成后重复查询及取消不应撤销成功凭证。
        job = client.admin("POST", studio + "/start", dict(spec=multi), status=202)["job"]
        for _ in range(60):
            state = client.admin("POST", studio + "/status", dict(job=job))
            if state["status"] != "running":
                break
            time.sleep(0.25)
        require(state["status"] == "succeeded" and state["result"]["table"] == trial["table"], "background result")
        require(client.admin("POST", studio + "/cancel", dict(job=job))["status"] == "succeeded", "committed trial")
        published_multi = action("publish", multi, proof=state["result"]["run"]["id"])
        stack.callback(action, "remove", multi, revision=published_multi["revision"])
        stack.callback(client.admin, "DELETE", datasets + "/" + published_multi["output"])
        require(sample(published_multi["output"])["count"] == 2, "multi-column preview")
        source = 'datasource("' + multi["code"] + '")'
        check(dict(flow, chain=source+'.sum("total")', expected="370.00"))
        joined = (details+'.join('+source+'.select("objectKey","total"),"objectKey","objectKey","inner")'
                  '.derive("share","actualAmt / r_total").sum("share")')
        check(dict(flow, chain=joined, expected="2.00"))
        print("PASS multi-column publication, aggregate, having, window, read-back, join and exact arithmetic")
        suffix = '.compute("value * 2").rank("desc").limit(1)'
        op = dict(flow, name="验收翻倍榜首", code=prefix+"_op", expected="380.00", suffix=suffix)
        if with_agent:
            designed = action("design", op, designOperator=True, instruction="将 value 乘以 2，按降序排名，只保留首项。")
            op["suffix"] = designed["chain"]
        registered = action("publish", op, proof=check(op))
        ref = dict(code=op["code"], version=1)
        stack.callback(action, "remove", op, revision=registered["revision"])
        stack.callback(client.admin, "POST", studio+"/retire", dict(ref=ref))
        reuse = dict(flow, chain=chain+registered["output"], expected="380.00")
        check(reuse)
        idx = client.admin("GET", studio)
        require(any(o["application"] == registered["output"] for o in idx["operators"]), "visible registered operator")
        print("PASS registered version, composition and reuse")
        limit_code = prefix + "_limit"
        number = client.admin("POST", param_path, dict(name="本机验收前几名", code=limit_code, type="integer", default=2), status=201)
        stack.callback(client.admin, "DELETE", param_path+"/"+number["parameterId"])
        require(any(o["method"] == "input" for o in idx["operators"]), "input operator in catalog")
        require(limit_code in client.admin("GET", studio)["parameters"], "parameter dictionary")
        scoped = dict(flow, code=prefix+"_scoped", name="验收按参数取前几项",
                      chain=chain+'.limit(param("'+limit_code+'"))')
        values = {limit_code: 1}
        sync = action("test", scoped, params=values)
        require(sync["run"]["count"] == 1 and sync["bindings"][0]["name"] == limit_code, "parameterized trial")
        client.admin("POST", studio+"/publish", dict(spec=scoped, proof=sync["run"]["id"], params={limit_code: 2}),
                     status=422, error="PLAN_VERIFICATION_FAILED")
        job = client.admin("POST", studio + "/start", dict(spec=scoped, params=values), status=202)["job"]
        for _ in range(100):
            state = client.admin("POST", studio + "/status", {"job": job})
            if state["status"] != "running":
                break
            time.sleep(0.2)
        require(state["status"] == "succeeded" and state["result"]["rows"] == sync["rows"], "parameterized job")
        sealed = action("publish", scoped, proof=state["result"]["run"]["id"], params=values)
        stack.callback(action, "remove", scoped, revision=sealed["revision"])
        stack.callback(client.admin, "DELETE", datasets+"/"+sealed["output"])
        # 封存的默认值不能随参数库漂移，显式传入仍优先。
        limit_path = param_path + "/" + number["parameterId"]
        client.admin("PUT", limit_path, dict(name=number["name"], default=1))
        require(sample(sealed["output"])["count"] == 2 and sample(sealed["output"], **values)["count"] == 1,
                "default and explicit value in published lineage")
        downstream = dict(chain='datasource("'+scoped["code"]+'").sum("value")', precision=2)
        require(action("test", downstream, params=values)["rows"][0]["value"] == "190.00"
                and action("test", downstream)["rows"][0]["value"] == "370.00", "nested flow parameters")
        client.admin("PUT", limit_path, dict(name=number["name"], default=None))
        custom = dict(flow, code=prefix+"_take", name="验收动态项数", suffix='.sort("desc").limit(param("take"))')
        test = action("test", custom, params={"take": 1})
        registered = action("publish", custom, params={"take": 1}, proof=test["run"]["id"])
        stack.callback(action, "remove", custom, revision=registered["revision"])
        stack.callback(client.admin, "POST", studio+"/retire", dict(ref=dict(code=custom["code"], version=1)))
        use = registered["output"].replace('param("take")', 'param("'+limit_code+'")')
        require(action("test", dict(flow, chain=chain+use), params=values)["run"]["count"] == 1, "named argument")
        print("PASS parameter dictionary, proof isolation, async execution, nested flows, custom arguments")
        if with_rules:
            check_rule(client, base, dict(name="本机验收 · 过滤数据集", datasets=[
                dict(datasetId="sales", sourceId=raw["sourceId"], tableId=branch, name="工厂销售")]), stack,
                lambda: create(dict(original, code=prefix+"_extra", name="验收无关数据集")), limit_code)
    require(not any(e["asset"]["code"].startswith(prefix) for e in client.admin("GET", datasets)["items"]), "cleanup")
    print("PASS independent resources removed")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--rules", action="store_true")
    parser.add_argument("--agent", action="store_true")
    parser.add_argument("--relations", action="store_true", help="逐项核对关系和新增结果算子")
    args = parser.parse_args()
    run(args.rules, args.agent, args.relations)
