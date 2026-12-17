"""在 DeerFlow 上执行一次结构化技能调用，并把模型的最终回答解析为 JSON 对象。

每次调用使用新的线程标识，互不共享上下文；技能说明作为任务说明随消息下发，
不依赖文件读取工具。输出不合规时带着具体问题重试一次，仍不合规则抛出 InvalidOutput。
"""

from __future__ import annotations

import json
import logging
import re
import threading
import uuid
from collections.abc import Callable
from pathlib import Path
from typing import Any

log = logging.getLogger("rulehub_agent")


class InvalidOutput(Exception):
    """模型多次返回无法解析或未通过校验的结果。"""


class ModelFailure(Exception):
    """模型网关拒绝请求、超时或运行异常。reason 与 pi 的失败原因保持同一组取值。"""

    def __init__(self, reason: str = "") -> None:
        super().__init__(reason)
        self.reason = reason


def load_skill(skills_dir: Path, name: str) -> str:
    """读取 skills/<name>/SKILL.md 并去掉 YAML 头，返回正文。技能不存在时抛 FileNotFoundError。"""
    raw = (skills_dir / name / "SKILL.md").read_text(encoding="utf-8").lstrip("﻿").replace("\r\n", "\n")
    if raw.startswith("---\n"):
        end = raw.find("\n---\n", 4)
        if end >= 0:
            raw = raw[end + 5:]
    return raw.strip()


def extract_json(text: str) -> dict[str, Any]:
    """从模型回答中取出 JSON 对象：优先 ```json 代码块，否则取第一个 { 到最后一个 } 之间的内容。"""
    fenced = re.search(r"```(?:json)?\s*(\{.*?\})\s*```", text, re.S)
    candidate = fenced.group(1) if fenced else text[text.find("{"): text.rfind("}") + 1]
    if not candidate:
        raise ValueError("回答中没有 JSON 对象")
    value = json.loads(candidate)
    if not isinstance(value, dict):
        raise ValueError("回答必须是 JSON 对象")
    return value


class SkillRunner:
    """持有一个 DeerFlow 嵌入式客户端。DeerFlow 客户端的图按配置懒加载并缓存，跨请求复用。"""

    def __init__(self, config_path: Path) -> None:
        self._config_path = config_path
        self._client = None
        self._lock = threading.Lock()

    def _deerflow(self):
        """首次使用时创建 DeerFlowClient：关闭思考模式、子智能体与计划模式，不开放任何技能扫描。"""
        with self._lock:
            if self._client is None:
                from deerflow.client import DeerFlowClient

                self._client = DeerFlowClient(
                    config_path=str(self._config_path),
                    thinking_enabled=False,
                    subagent_enabled=False,
                    plan_mode=False,
                    available_skills=set(),
                )
            return self._client

    def run(self, skill_text: str, task: str, payload: dict[str, Any],
            validate: Callable[[dict[str, Any]], dict[str, Any]]) -> dict[str, Any]:
        """执行技能并返回校验后的结果。最多两次：第二次附上第一次的问题让模型修正。"""
        message = (
            "以下是本次任务的技能说明，请严格遵循。\n\n" + skill_text +
            "\n\n## 本次任务\n" + task +
            "\n\n## 输入数据（JSON）\n```json\n" + json.dumps(payload, ensure_ascii=False) + "\n```\n" +
            "\n只输出一个 JSON 对象，不要输出其他文字。"
        )
        problem = ""
        for attempt in (1, 2):
            text = self._chat(message if not problem else
                              message + "\n\n上一次的输出有问题：" + problem + "。请修正后重新输出完整的 JSON 对象。")
            try:
                return validate(extract_json(text))
            except (ValueError, TypeError, KeyError) as exc:
                problem = str(exc)[:300]
                log.warning("skill output rejected attempt=%d reason=%s", attempt, problem)
        raise InvalidOutput(problem)

    def _chat(self, message: str) -> str:
        """一次无状态对话。网关拒绝或运行失败统一转成 ModelFailure，具体错误只写日志。"""
        try:
            return self._deerflow().chat(message, thread_id="rulehub-" + uuid.uuid4().hex)
        except Exception as exc:  # DeerFlow 与模型网关的异常类型众多，统一收敛
            log.warning("deerflow run failed error=%s", type(exc).__name__)
            name = type(exc).__name__.lower()
            raise ModelFailure("provider_rejected" if "auth" in name or "permission" in name else "") from exc
