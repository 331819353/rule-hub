#!/usr/bin/env python3
"""用现有本机模型与共享服务核对规则润色、当日缓存、保存和重新打开。"""
from shared_pilots import cross_rule, local_pilot, temporary_resource
from smoke import ADMIN, require, save


def main():
    """独立草稿第一次调用模型，第二次须命中缓存。保存后重新读取，确认使用持久化的润色结果。"""
    client, base, _ = local_pilot()
    cfg = cross_rule(client, base)
    with temporary_resource(client, base + "/rule-configurations", cfg) as (path, draft):
        args = dict(draftRevision=draft["draftRevision"],
                    drafts=dict(logic=cfg["agentLogicRules"], style=cfg["agentStyleRules"]))
        url = ADMIN + path + "/rule-optimization"
        first, headers = client.request("POST", url, args, timeout=240)
        result = first["data"]
        require(headers.get("X-RuleHub-Cache") == "MISS" and result.get("logicCards") and not result.get("fallback"),
                "new draft must call the polisher")
        second, headers = client.request("POST", url, args, timeout=240)
        require(headers.get("X-RuleHub-Cache") == "HIT" and second["data"] == result, "same-day polish replay")
        rev = save(client, path, args["draftRevision"], dict(cfg, ruleOptimization=result))
        saved = client.admin("GET", path)
        require(saved["config"].get("ruleOptimization") == result, "saved polish")
        args["draftRevision"] = rev
        restored, headers = client.request("POST", url, args, timeout=240)
        require(restored["data"] == result and not headers.get("X-RuleHub-Cache"), "persisted polish reuse")
        preview = ADMIN + path + "/rule-conclusion-preview"
        args["optimization"] = result
        fresh, _ = client.request("POST", preview, dict(args, refresh=True), timeout=300)
        conclusion = fresh["data"].get("unitConclusion")
        require(conclusion and conclusion["sections"] and not fresh["data"].get("fallback"), "unit preview")
        replay, headers = client.request("POST", preview, args, timeout=300)
        require(headers.get("X-RuleHub-Cache") == "HIT" and replay["data"]["unitConclusion"] == conclusion,
                "authorized unit preview replay")
    print("PASS polish MISS/HIT, PostgreSQL save/reopen, Pi preview refresh and cache replay")


if __name__ == "__main__":
    main()
