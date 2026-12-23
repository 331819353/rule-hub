"""Rule Hub 使用的对话模型：随请求写明是否思考，并让思考增量可见。

技能要求「只调用工具、不输出分析过程」，但部分网关默认开启思考：模型会先写出数千到上万 token 的
隐藏推理，再给出几百 token 的正文。这些推理照常计时计费，页面与日志却看不到，表现为运行缓慢、
短时限的核对步骤必然超时。只在本地约定「不启用思考」不会改变网关的默认行为，必须随请求写明。

- 各家网关的开关写法不同，一次带上通行的几种，网关只识别自己支持的；
- 严格校验参数的网关会拒绝未知字段（400/422），此时去掉开关重发，并在本进程内记住；
- langchain 会丢弃 reasoning_content，这里把它保留在 additional_kwargs，运行循环据此区分
  「正在思考」与「卡住没有输出」，不会把仍在工作的请求当作超时重发。

环境变量 RULEHUB_AGENT_MODEL_THINKING：
- selective（默认）：由运行循环逐轮决定，只在规划与纠错的轮次思考（见 mcp_run.py 的 THINKING_SKILLS），其余关闭；
- off：全部关闭；
- auto：不带开关，沿用网关默认行为。
"""

from __future__ import annotations

import logging
import os
from collections.abc import AsyncIterator, Iterator
from typing import Any

import openai
from deerflow.models.openai_response import GuardedChatOpenAI
from langchain_core.messages import AIMessageChunk
from langchain_core.outputs import ChatGenerationChunk, ChatResult

log = logging.getLogger("rulehub_agent")

THINKING_ENV = "RULEHUB_AGENT_MODEL_THINKING"
# DeepSeek、GLM 等官方接口读取 thinking.type；vLLM、SGLang 部署按模型读取 chat_template_kwargs 中的其中一个键。
# Go 端固定模型使用同一组写法，见 internal/platform/plan_model.go 的 withoutThinking。
THINKING_OFF: dict[str, Any] = {
    "thinking": {"type": "disabled"},
    "chat_template_kwargs": {"thinking": False, "enable_thinking": False},
}

THINKING_ON: dict[str, Any] = {
    "thinking": {"type": "enabled"},
    "chat_template_kwargs": {"thinking": True, "enable_thinking": True},
}

# 已确认不接受开关的网关（地址, 模型）。只在本进程内有效，重启后重新尝试。
_unsupported: set[tuple[str, str]] = set()


def thinking_mode() -> str:
    """当前的思考设置。未设置时按 selective；写错时按 off，避免因配置笔误悄悄变慢。"""
    mode = os.environ.get(THINKING_ENV, "").strip().lower() or "selective"
    return mode if mode in ("selective", "auto") else "off"


def rejects_switch(exc: Exception) -> bool:
    """网关是否因为不认识思考开关而拒绝请求。只看点名了这些字段的 400/422，其他参数错误照常上报。"""
    if not isinstance(exc, openai.APIStatusError) or exc.status_code not in (400, 422):
        return False
    text = str(exc).lower()
    return "thinking" in text or "chat_template_kwargs" in text


class RuleHubChatOpenAI(GuardedChatOpenAI):
    """在 DeerFlow 的 OpenAI 兼容模型上补充思考开关与思考增量。"""

    # 本次请求是否思考，只在 selective 下生效。默认不思考，未经运行循环指定的调用（如草稿补齐）保持关闭。
    think: bool = False

    def with_thinking(self, think: bool) -> RuleHubChatOpenAI:
        """返回按指定方式思考的副本，共用同一个连接；原模型不变，并行的运行互不影响。"""
        return self if self.think == think else self.model_copy(update={"think": think})

    def _switch_key(self) -> tuple[str, str]:
        """识别一个网关上的一个模型，用于记住它是否接受开关。"""
        return (str(self.openai_api_base or ""), self.model_name)

    def _get_request_payload(self, input_: Any, *, stop: list[str] | None = None, **kwargs: Any) -> dict:
        """在请求体中写明是否思考。config.yaml 中显式写出的 extra_body 优先。"""
        payload = super()._get_request_payload(input_, stop=stop, **kwargs)
        mode = thinking_mode()
        if mode != "auto" and self._switch_key() not in _unsupported:
            switch = THINKING_ON if self.think and mode == "selective" else THINKING_OFF
            payload["extra_body"] = {**switch, **(payload.get("extra_body") or {})}
        return payload

    def _retry_without_switch(self, exc: Exception) -> bool:
        """网关拒绝开关时记下并返回 True，由调用方重发一次；已经去掉开关仍被拒绝时返回 False。"""
        key = self._switch_key()
        if key in _unsupported or thinking_mode() == "auto" or not rejects_switch(exc):
            return False
        _unsupported.add(key)
        log.warning("model gateway rejected the thinking switch, resending without it model=%s", self.model_name)
        return True

    def _convert_chunk_to_generation_chunk(self, chunk: dict, default_chunk_class: type,
                                           base_generation_info: dict | None) -> ChatGenerationChunk | None:
        """保留网关给出的思考增量。字段名有 reasoning_content 与 reasoning 两种。"""
        out = super()._convert_chunk_to_generation_chunk(chunk, default_chunk_class, base_generation_info)
        choices = chunk.get("choices") or []
        if out is not None and choices and isinstance(out.message, AIMessageChunk):
            delta = choices[0].get("delta") or {}
            reasoning = delta.get("reasoning_content") or delta.get("reasoning")
            if isinstance(reasoning, str) and reasoning:
                out.message.additional_kwargs["reasoning_content"] = reasoning
        return out

    # 拒绝发生在返回任何增量之前，因此重发不会产生重复内容。四个入口的处理相同。

    def _stream(self, *args: Any, **kwargs: Any) -> Iterator[ChatGenerationChunk]:
        """同步流式请求。"""
        try:
            yield from super()._stream(*args, **kwargs)
        except openai.APIStatusError as exc:
            if not self._retry_without_switch(exc):
                raise
            yield from super()._stream(*args, **kwargs)

    async def _astream(self, *args: Any, **kwargs: Any) -> AsyncIterator[ChatGenerationChunk]:
        """异步流式请求，技能运行使用此入口。"""
        try:
            async for chunk in super()._astream(*args, **kwargs):
                yield chunk
        except openai.APIStatusError as exc:
            if not self._retry_without_switch(exc):
                raise
            async for chunk in super()._astream(*args, **kwargs):
                yield chunk

    def _generate(self, *args: Any, **kwargs: Any) -> ChatResult:
        """同步整段请求。"""
        try:
            return super()._generate(*args, **kwargs)
        except openai.APIStatusError as exc:
            if not self._retry_without_switch(exc):
                raise
            return super()._generate(*args, **kwargs)

    async def _agenerate(self, *args: Any, **kwargs: Any) -> ChatResult:
        """异步整段请求。"""
        try:
            return await super()._agenerate(*args, **kwargs)
        except openai.APIStatusError as exc:
            if not self._retry_without_switch(exc):
                raise
            return await super()._agenerate(*args, **kwargs)
