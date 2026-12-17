"""不连接模型，验证 /internal/v1/agent/run 的契约、鉴权与 dataset-draft 校验。

运行：python -m agent.tests.test_contract（在智能体镜像内，PYTHONPATH=/app）。
"""

from pathlib import Path

from fastapi.testclient import TestClient

from rulehub_agent.dataset_draft import make_validator
from rulehub_agent.runner import InvalidOutput, extract_json
from rulehub_agent.server import create_app
from rulehub_agent.settings import Settings

PAYLOAD = {"source": "本机", "connectorType": "starrocks", "object": {"name": "出院人次", "relation": "mock_data.t", "comment": ""},
           "fields": [{"id": "a", "column": "a", "alias": "a", "type": "integer", "comment": ""},
                      {"id": "b", "column": "b", "alias": "b", "type": "string", "comment": ""}]}


class FakeRunner:
    """替身执行器：按 mode 返回合规结果、无效输出或模型失败。"""

    def __init__(self, mode: str) -> None:
        self.mode = mode

    def run(self, skill_text, task, payload, validate):
        """模拟一次技能调用，并经过真实校验器。"""
        assert "直取数据集补齐技能" in skill_text
        if self.mode == "invalid":
            raise InvalidOutput("bad")
        return validate({"name": "出院人次", "category": "医疗运营", "tags": "指标", "description": "说明",
                         "fields": [{"id": "a", "name": "人次", "unit": "人次", "description": "x"},
                                    {"id": "zzz", "name": "未知"}, {"id": "b", "name": "人次"}]})


def settings(ready=True) -> Settings:
    """测试用配置，技能目录指向仓库 skills/。"""
    root = Path(__file__).resolve().parents[2]
    skills = root / "skills" if (root / "skills").exists() else Path("/app/rulehub-skills")
    return Settings("127.0.0.1", 0, "t0ken", skills, Path("/nonexistent"), ready)


def main() -> None:
    """依次检查鉴权、未迁移技能、模型未配置、正常结果与无效输出。"""
    auth = {"Authorization": "Bearer t0ken"}
    body = {"skill": "dataset-draft", "input": PAYLOAD}
    client = TestClient(create_app(settings(), FakeRunner("ok")))
    assert client.get("/healthz").json() == {"status": "ok"}
    assert client.post("/internal/v1/agent/run", json=body).status_code == 401
    assert client.post("/internal/v1/agent/run", json={"skill": "unknown-skill", "input": {}}, headers=auth).json()["reason"] == "skill_not_migrated"
    ok = client.post("/internal/v1/agent/run", json=body, headers=auth)
    assert ok.status_code == 200, ok.text
    fields = ok.json()["fields"]
    assert [f["id"] for f in fields] == ["a", "b"] and fields[1]["name"] == "", fields  # 未知 id 丢弃，重名清空
    assert TestClient(create_app(settings(False), FakeRunner("ok"))).post(
        "/internal/v1/agent/run", json=body, headers=auth).status_code == 503
    bad = TestClient(create_app(settings(), FakeRunner("invalid"))).post("/internal/v1/agent/run", json=body, headers=auth)
    assert bad.status_code == 502 and bad.json()["error"] == "model_output_invalid"
    assert extract_json('说明\n```json\n{"a":1}\n```') == {"a": 1}
    try:
        make_validator(PAYLOAD)({"fields": [{"id": "nope"}]})
        raise AssertionError("未知字段应被拒绝")
    except ValueError:
        pass
    print("contract ok")


if __name__ == "__main__":
    main()
