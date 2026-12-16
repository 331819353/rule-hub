#!/usr/bin/env python3
"""在共享库的 Rule Hub Schema 内验证参数的保存、绑定、筛选和依赖保护。"""
from urllib.parse import urlencode
from uuid import uuid4

from shared_pilots import local_pilot, temporary_resource
from smoke import require, save


def main():
    """仅使用本次验收参数和单元。两个数据集读取既有表，分别检查有无参数绑定时的记录数。"""
    client, base, pilot = local_pilot()
    datasets = pilot["datasets"]
    table = next(t for t in client.admin("GET", base + "/result-tables")["items"] if t["tableId"] == datasets[0]["tableId"])
    field = next(f for f in table["fields"] if f["columnName"] == "scenario")
    assets = base + "/parameter-assets"
    code = "rulehub_param_" + uuid4().hex[:12]
    asset = client.admin("POST", assets, dict(code=code, name="本机验收参数", type="string"), status=201)
    item = assets + "/" + asset["parameterId"]
    try:
        client.admin("PUT", item, dict(name="本机验收 · 场景", description="仅绑定床日总数"))
        cfg = dict(name=code, datasets=datasets)
        with temporary_resource(client, base + "/scenes", cfg) as (path, unit):
            binding = dict(datasetId="mysql", fieldId=field["fieldId"], operator="eq", transform="identity")
            cfg["unifiedParameterBindings"] = [dict(parameterId=asset["parameterId"], bindings=[binding])]
            revision = save(client, path, unit["draftRevision"], cfg)
            saved = client.admin("GET", path)
            require(saved["config"]["unifiedParameterBindings"] == cfg["unifiedParameterBindings"], "saved bindings")
            matches = client.admin("GET", base + "/scenes?" + urlencode(dict(q=code)))["items"]
            require(any(x["code"] == unit["code"] for x in matches), "keyword search")
            client.admin("DELETE", item, status=409, error="DEPENDENCY_CONFLICT")
            for kind, expected in (("mysql", 2), ("starrocks", 12)):
                sample = client.admin("POST", path + "/preview", dict(params={code: "hospital"}, datasetId=kind,
                                                                      draftRevision=revision, limit=20))
                require(len(sample["rows"]) == expected, "dataset filter " + kind)
            client.admin("POST", path + "/preview", dict(params={}, draftRevision=revision - 1),
                         status=409, error="DRAFT_CONFLICT")
    finally:
        client.admin("DELETE", item)
    print("PASS parameter edit, search, per-dataset filter, stale revision and dependency protection")


if __name__ == "__main__":
    main()
