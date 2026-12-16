"""共享验收入口。只连接已运行的本机应用，禁止部署数据库或自动创建数据源。"""
from contextlib import contextmanager
from uuid import uuid4

from smoke import Client, publish, require

CROSS = "rulehub_v3_cross"


def local_pilot():
    """验证测试登录、试点版本和数据集身份，避免在空环境或其他业务对象上运行写入验收。"""
    client = Client("http://127.0.0.1:18080")
    session = client.login()
    require(not session.get("haierIAMConfigured") and session["user"]["role"] == "admin", "local test profile")
    base = "/records/" + session["contentScope"]
    unit = client.admin("GET", base + "/scenes/" + CROSS + "/versions/1")["config"]
    require(unit["name"] == "本机验收 · 跨源住院日" and
            [(d["datasetId"], d["sourceId"]) for d in unit["datasets"]] ==
            [("mysql", "rulehub_v3_mysql"), ("starrocks", "rulehub_v3_starrocks")], "shared pilot identity")
    return client, base, unit


@contextmanager
def temporary_resource(client, collection, config):
    """在现有项目 Schema 内创建带唯一编号的验收对象，只清理本次由接口确认创建的对象。"""
    code = "rulehub_check_" + uuid4().hex[:16]
    result = client.admin("POST", collection, {"code": code, "config": config}, status=201)
    require(result["code"] == code and result["currentVersion"] is None, "new local draft")
    path = collection + "/" + code
    try:
        yield path, result
    finally:
        client.admin("DELETE", path)


def cross_rule(client, base):
    """只读已发布的本机规则，以其逻辑生成独立草稿，不复制凭据、润色或已确认的摘要。"""
    published = client.admin("GET", base + "/rule-configurations/" + CROSS + "/versions/1")["config"]
    logic = published["agentLogicRules"]
    require(published["analysisUnitCode"] == CROSS and published["analysisUnitVersion"] == 1 and
            len(logic) == 1 and logic[0]["ruleId"] == "H1" and logic[0]["name"] == "平均住院日", "pilot rules")
    return dict(analysisUnitCode=CROSS, analysisUnitVersion=1, ruleName="本机验收 · 跨源规则回归",
                agentLogicRules=logic, agentStyleRules=[])


@contextmanager
def temporary_cross_rule(client, base, config):
    """在已有来源上发布独立的测试单元，再创建其唯一规则。按规则、单元的顺序清理。"""
    pilot = client.admin("GET", base + "/scenes/" + CROSS + "/versions/1")["config"]
    scene = dict(name="本机验收 · 跨源规则专用单元", datasets=pilot["datasets"])
    with temporary_resource(client, base + "/scenes", scene) as (path, unit):
        version = publish(client, path, unit["draftRevision"])
        binding = dict(config, analysisUnitCode=unit["code"], analysisUnitVersion=version)
        with temporary_resource(client, base + "/rule-configurations", binding) as (rule_path, rule):
            yield rule_path, rule, binding
