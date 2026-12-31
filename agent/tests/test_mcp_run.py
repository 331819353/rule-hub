"""rule-configuration 运行循环测试：脚本化的假模型 + 假 Rule Hub MCP 服务，不连接模型网关。

覆盖：工具发现与调用、只写说明时的催促、提交与查数混发被拦、提交被退回后修正、
最后机会标记、结论增量流与作废、401 立即终止、轮次上限，以及三种响应格式。
运行：python -m agent_tests.test_mcp_run（镜像内 /app/agent_tests）。
"""

from __future__ import annotations

import asyncio
import json
from types import SimpleNamespace
from typing import Any

import httpx
import openai
from deerflow.agents.middlewares.llm_error_handling_middleware import LLMErrorHandlingMiddleware
from deerflow.models.openai_response import STREAM_TRUNCATED_METADATA_KEY
from langchain_core.language_models.chat_models import BaseChatModel
from langchain_core.messages import AIMessage, AIMessageChunk, ToolMessage
from langchain_core.outputs import ChatGeneration, ChatGenerationChunk, ChatResult

from rulehub_agent.conclusion_stream import ConclusionHtmlStream, ConclusionStreamParser, conclusion_answer_html, public_conclusion
from rulehub_agent import mcp_run
from rulehub_agent.mcp_client import McpTool
from rulehub_agent.mcp_run import SOFT_CONTEXT_SHARE, SOFT_KEEP_RECENT, prune_tool_results, RunEvents, RunFailure, RunRequest, RunState, run_mcp_skill


def new_guard(fallbacks: tuple[Any, ...] = (), threshold: int = 10) -> LLMErrorHandlingMiddleware:
    """新建一个不等待的 DeerFlow 错误处理，次数与 config.yaml 一致。"""
    return LLMErrorHandlingMiddleware(primary_model_name="main", fallback_models=fallbacks, app_config=SimpleNamespace(
        circuit_breaker=SimpleNamespace(failure_threshold=threshold, recovery_timeout_sec=20),
        llm_call=SimpleNamespace(retry_max_attempts=4, retry_base_delay_ms=0, retry_cap_delay_ms=0, burst_retry_base_delay_ms=0, max_concurrent_calls=0)))


# 每次运行使用新的实例，避免熔断计数在用例之间累积；验证共用实例的用例自行替换。
mcp_run._model_guard = new_guard

CONCLUSION = {"title": "出院人次分析", "sections": [
    {"heading": "总体", "layout": "bullets", "items": ["共 <strong>12</strong> 人", "环比上升"]},
    {"heading": "明细", "layout": "table", "columns": ["科室", "人次"], "rows": [["内科", "7"], ["外科", "5"]]},
]}


class ScriptedModel(BaseChatModel):
    """按脚本逐轮返回 AIMessage；流式时把工具参数切成小段，模拟真实增量。"""

    script: list[Any]
    seen: list[Any] = []

    @property
    def _llm_type(self) -> str:
        return "scripted"

    def bind_tools(self, tools, **kwargs):
        """测试模型忽略工具声明，直接按脚本返回。"""
        return self

    def _next(self, messages) -> AIMessage:
        self.seen.append(list(messages))
        step = self.script.pop(0) if self.script else {"text": "我想先想想。"}
        calls = [{"name": n, "args": a, "id": f"call_{len(self.seen)}_{i}", "type": "tool_call"} for i, (n, a) in enumerate(step.get("calls", []))]
        return AIMessage(content=step.get("text", ""), tool_calls=calls)

    def _generate(self, messages, stop=None, run_manager=None, **kwargs) -> ChatResult:
        return ChatResult(generations=[ChatGeneration(message=self._next(messages))])

    def _stream(self, messages, stop=None, run_manager=None, **kwargs):
        drop = self.script.pop(0)["drop"] if self.script and "drop" in self.script[0] else None
        # end 为这条回复的结束信息，用于模拟截断、传输中断与安全策略截停。
        end = self.script[0].get("end") if self.script else None
        message = self._next(messages)
        mid = f"run-{len(self.seen)}"
        if message.content:
            yield ChatGenerationChunk(message=AIMessageChunk(content=message.content, id=mid))
        for index, call in enumerate(message.tool_calls):
            text = json.dumps(call["args"], ensure_ascii=False)
            pieces = [text[i:i + 7] for i in range(0, len(text), 7)] or [""]
            for n, piece in enumerate(pieces):
                chunk = {"index": index, "args": piece, "type": "tool_call_chunk"}
                if n == 0:
                    chunk.update(name=call["name"], id=call["id"])
                yield ChatGenerationChunk(message=AIMessageChunk(content="", id=mid, tool_call_chunks=[chunk]))
                if drop is not None and n == len(pieces) // 2:
                    # 传到一半时断开：脚本放回原处，重发时返回同一条回复。
                    self.script.insert(0, {"calls": [(c["name"], c["args"]) for c in message.tool_calls]})
                    raise drop
        if end:
            yield ChatGenerationChunk(message=AIMessageChunk(content="", id=mid, response_metadata=end))


class FakeMcp:
    """最小的 Streamable HTTP MCP 服务：记录调用，按规则返回结果。"""

    def __init__(self, reject_first_submit: bool = True, status: int = 200,
                 tools: tuple[str, ...] = ("get_unit_context", "query_dataset", "submit_unit_conclusion")) -> None:
        self.tools = tools
        self.calls: list[tuple[str, dict[str, Any]]] = []
        self.reject_first_submit = reject_first_submit
        self.status = status
        self.auth: set[str] = set()

    def handler(self, request: httpx.Request) -> httpx.Response:
        self.auth.add(request.headers.get("authorization", ""))
        body = json.loads(request.content)
        method, rid = body["method"], body.get("id")
        if method == "notifications/initialized":
            return httpx.Response(202)
        if method == "initialize":
            return httpx.Response(200, json={"jsonrpc": "2.0", "id": rid, "result": {}}, headers={"mcp-session-id": "s1"})
        if method == "tools/list":
            tools = [{"name": n, "description": n, "inputSchema": {"type": "object", "properties": {"x": {"type": "string"}}}}
                     for n in self.tools]
            return httpx.Response(200, json={"jsonrpc": "2.0", "id": rid, "result": {"tools": tools}})
        name, args = body["params"]["name"], body["params"]["arguments"]
        self.calls.append((name, args))
        if self.status != 200:
            return httpx.Response(self.status, text="expired")
        if name.startswith("submit_"):
            if self.reject_first_submit and sum(1 for c in self.calls if c[0] == name) == 1:
                result = {"content": [{"type": "text", "text": "退回"}], "structuredContent": {"accepted": False, "feedback": "缺少明细板块"}, "isError": True}
            else:
                result = {"content": [{"type": "text", "text": "ok"}], "structuredContent": {"accepted": True, "conclusion": {**CONCLUSION, "evidence": ["p1"]}}}
        else:
            result = {"content": [{"type": "text", "text": json.dumps({"tool": name, "rows": 3})}]}
        # 用 SSE 返回 tools/call，覆盖两种响应体
        return httpx.Response(200, text="event: message\ndata: " + json.dumps({"jsonrpc": "2.0", "id": rid, "result": result}) + "\n\n",
                              headers={"content-type": "text/event-stream"})


def request(skill: str = "rule-configuration") -> RunRequest:
    return RunRequest(skill=skill, mcp_url="http://rulehub:8080/internal/v1/mcp/rule-config", token="tok-1", title="单元一")


# 其余三个技能：各自的上下文、查数与提交工具
OTHER_SKILLS = {
    "analysis-topic": ("get_topic_context", "get_unit_conclusions", "submit_topic_conclusion"),
    "recompute": ("get_recompute_context", "record_recomputation", "submit_recomputation"),
    "arbitration": ("get_arbitration_context", "run_sql", "submit_verdicts"),
    # 规则润色没有查数工具：第二轮重读上下文
    "rule-polish": ("get_polish_context", "get_polish_context", "submit_polished_rules"),
    "rule-review": ("get_review_request", "get_review_request", "submit_review"),
    "output-plan": ("get_output_request", "get_output_request", "submit_output_plan"),
    "processing-plan": ("get_unit_context", "run_processing_plan", "submit_processing_plan"),
    "operator-authoring": ("get_operator_request", "test_operator", "submit_operator"),
    "operator-composition": ("get_composition_request", "test_composition", "submit_composition"),
}


async def other_skills() -> None:
    """三个技能都按同一循环运行：先读上下文、再查数、提交一次被退回后修正交付；系统提示带各自的运行约束。"""
    for skill, (context, work, submit) in OTHER_SKILLS.items():
        # 上下文由平台在第一次请求模型前读好，脚本从查数开始。
        script = [
            {"calls": [(work, {"x": "1"})]},
            {"calls": [(submit, CONCLUSION)]},
            {"calls": [(submit, CONCLUSION)]},
        ]
        model = ScriptedModel(script=script, seen=[])
        mcp = FakeMcp(tools=(context, work, submit))
        result = await run_mcp_skill(request(skill), "技能正文", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler))
        assert result["title"] == CONCLUSION["title"], (skill, result)
        assert [c[0] for c in mcp.calls] == [context, work, submit, submit], (skill, mcp.calls)
        first = model.seen[0]
        system = first[0].content if isinstance(first[0].content, str) else ""
        prompt = first[1].content
        assert [c["name"] for c in first[2].tool_calls] == [context] and first[3].tool_call_id == first[2].tool_calls[0]["id"], first
        assert f"先调用 {context}" in prompt and submit in prompt, (skill, prompt)
        if skill == "recompute":
            assert "record_recomputation 分批保存" in system, system
        elif skill == "arbitration":
            assert "一次性提交全部编号的裁定" in system, system
        elif skill == "operator-authoring":
            assert "写出完整内容后用 test_operator 测试" in system, system
        elif skill == "operator-composition":
            assert "写出完整内容后用 test_composition 测试" in system, system
        elif skill == "rule-review":
            assert "只依据规则文字与字段字典" in system, system
        elif skill == "processing-plan":
            assert "先想清楚要交付哪些输出、各用在哪些图形与结论中" in system and "不撰写结论" in system, system
        elif skill == "output-plan":
            assert "只做规划，不撰写结论" in system, system
        elif skill == "rule-polish":
            assert "计算规则、过滤规则、展示规则、样式渲染规则四类卡片" in system and "不设计算子链" in system, system
        else:
            assert "topicDesign 是作者对主题结论的设计" in system, system


async def recompute_wrap_up() -> None:
    """recompute 临近轮次上限时提示保存已算出的结果（不论是否已提交）。"""
    model = ScriptedModel(script=[], seen=[])
    tools = OTHER_SKILLS["recompute"]
    try:
        await run_mcp_skill(request("recompute"), "x", RunEvents(), model=model, transport=httpx.MockTransport(FakeMcp(tools=tools).handler))
    except RunFailure as failure:
        assert failure.reason == "turn_limit", failure
        texts = [getattr(m, "content", "") for m in model.seen[-1]]
        assert any(isinstance(t, str) and "用 record_recomputation 保存所有已能写出 SQL 的编号" in t for t in texts)
        return
    raise AssertionError("expected failure")


async def happy_path() -> None:
    script = [
        {"text": "我已读取上下文，下一步查询。"},  # 只写说明 → 被催促
        {"calls": [("query_dataset", {"x": "a"}), ("submit_unit_conclusion", CONCLUSION)]},  # 混发 → 提交被拦
        {"calls": [("submit_unit_conclusion", {"title": "草稿", "sections": []})]},  # 被平台退回
        {"calls": [("submit_unit_conclusion", CONCLUSION)]},
    ]
    model = ScriptedModel(script=script, seen=[])
    mcp = FakeMcp()
    activity, deltas, resets = [], [], []
    events = RunEvents(activity=lambda s, m, a, step="": activity.append((s, m, step)), delta=deltas.append, reset=lambda: resets.append(1))
    result = await run_mcp_skill(request(), "技能正文", events, model=model, transport=httpx.MockTransport(mcp.handler))
    assert result["title"] == "出院人次分析" and result["evidence"] == ["p1"], result
    names = [c[0] for c in mcp.calls]
    assert names == ["get_unit_context", "query_dataset", "submit_unit_conclusion", "submit_unit_conclusion"], names
    assert all(c[1]["platformFinalSubmission"] is False for c in mcp.calls if c[0] == "submit_unit_conclusion")
    assert mcp.auth == {"Bearer tok-1"}
    # 催促消息与退回反馈都进入了后续请求
    texts = [getattr(m, "content", "") for m in model.seen[-1]]
    assert any("请继续当前任务并调用 submit_unit_conclusion" in t for t in texts if isinstance(t, str)), texts
    assert any("缺少明细板块" in t for t in texts if isinstance(t, str))
    assert any("请先完成其他工具查询" in t for t in texts if isinstance(t, str))
    assert resets, "rejected stream must be reset"
    stages = {s for s, _, _ in activity}
    assert {"planning", "executing", "validating", "repairing", "reviewing"} <= stages, stages
    assert any("已交付" in m for _, m, _ in activity)
    # 页面按业务步骤显示进度：读取、查询、提交与退回修正都要带步骤标识。
    steps = {step for _, _, step in activity if step}
    assert {"read", "analyze", "submit", "revise"} <= steps, steps
    # 同一段退回说明只出现一次。
    for _, m, _ in activity:
        if "被退回" in m:
            assert m.count("缺少明细板块") == 1, m
    # 最后一份提交的增量渲染出与完整结论一致的 HTML
    stream, html = ConclusionHtmlStream(), ""
    last = [d for d in deltas]
    for d in last:
        html += stream.push(d)
    html += stream.finish()
    assert conclusion_answer_html(public_conclusion(CONCLUSION)) in html, html


async def preload_fallback() -> None:
    """预读上下文失败时不放弃运行：由模型照常调用读取工具。"""

    class Flaky(FakeMcp):
        """第一次读取上下文返回错误，之后正常。"""

        def handler(self, req: httpx.Request) -> httpx.Response:
            response = super().handler(req)
            if len(self.calls) == 1 and json.loads(req.content)["method"] == "tools/call":
                error = {"content": [{"type": "text", "text": "暂时不可用"}], "isError": True}
                return httpx.Response(200, json={"jsonrpc": "2.0", "id": json.loads(req.content)["id"], "result": error})
            return response

    script = [{"calls": [("get_unit_context", {})]}, {"calls": [("submit_unit_conclusion", CONCLUSION)]}]
    model, mcp = ScriptedModel(script=script, seen=[]), Flaky(reject_first_submit=False)
    result = await run_mcp_skill(request(), "x", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler))
    assert result["title"] == CONCLUSION["title"] and len(model.seen[0]) == 2, model.seen[0]
    assert [c[0] for c in mcp.calls] == ["get_unit_context", "get_unit_context", "submit_unit_conclusion"], mcp.calls


async def unauthorized() -> None:
    """执行令牌失效时在请求模型之前就结束。"""
    model = ScriptedModel(script=[{"calls": [("get_unit_context", {})]}], seen=[])
    mcp = FakeMcp(status=401)
    try:
        await run_mcp_skill(request(), "x", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler))
    except RunFailure as failure:
        assert (failure.status, failure.error, failure.reason) == (502, "model_run_failed", "incomplete"), failure
        assert len(model.seen) == 0, "run must stop after 401"
        return
    raise AssertionError("expected failure")


class Broken(ScriptedModel):
    """每次请求都以同一错误失败。"""

    error: Any

    def _stream(self, messages, stop=None, run_manager=None, **kwargs):
        self.seen.append(messages)
        raise self.error
        yield


def status_error(status: int, headers: dict[str, str] | None = None, message: str = "rejected") -> openai.APIStatusError:
    """构造网关返回的 HTTP 错误。"""
    response = httpx.Response(status, headers=headers or {}, request=httpx.Request("POST", "http://gateway/v1/chat/completions"))
    return openai.APIStatusError(message, response=response, body=None)


async def reconnects() -> None:
    """模型连接在传输途中断开时只重发当前请求：工具不重复执行，半截结论作废；超时与持续中断仍按失败上报。"""
    lost = httpx.RemoteProtocolError("peer closed connection without sending complete message body (incomplete chunked read)")
    script = [
        {"drop": lost}, {"calls": [("query_dataset", {"x": "abcdefghijklmnopqrst"})]},
        {"drop": lost}, {"calls": [("submit_unit_conclusion", CONCLUSION)]},
    ]
    model, mcp = ScriptedModel(script=script, seen=[]), FakeMcp(reject_first_submit=False)
    deltas: list[Any] = []
    events = RunEvents(delta=deltas.append, reset=deltas.clear)
    result = await run_mcp_skill(request(), "x", events, model=model, transport=httpx.MockTransport(mcp.handler))
    assert result["title"] == CONCLUSION["title"], result
    assert [c[0] for c in mcp.calls] == ["get_unit_context", "query_dataset", "submit_unit_conclusion"], mcp.calls
    assert len(model.seen) == 4 and model.seen[0] == model.seen[1] and model.seen[2] == model.seen[3], len(model.seen)
    stream = ConclusionHtmlStream()
    html = "".join(stream.push(d) for d in deltas) + stream.finish()
    assert html == conclusion_answer_html(public_conclusion(CONCLUSION)), html

    # 编排预览的时间足够，超时只重发当前这一轮；其他运行超时仍直接上报。
    service = request()
    service.mode = "service"
    for error, attempts, req in ((lost, 4, request()), (httpx.ReadTimeout("slow"), 3, request()),
                                 (httpx.ReadTimeout("slow"), 1, service), (ValueError("bad"), 1, request())):
        broken = Broken(script=[], seen=[], error=error)
        try:
            await run_mcp_skill(req, "x", RunEvents(), model=broken, transport=httpx.MockTransport(FakeMcp().handler))
        except RunFailure as failure:
            assert failure.reason == "model_stopped" and len(broken.seen) == attempts, (error, failure, len(broken.seen))
        else:
            raise AssertionError("expected failure")


async def incomplete_calls() -> None:
    """输出达到上限、传输中断或被安全策略截停时，参数残缺的工具调用一律不执行，说明原因后由模型重写。"""
    submit = {"calls": [("submit_unit_conclusion", CONCLUSION)]}
    for end, hint in (({"finish_reason": "length"}, "超出输出长度"), ({STREAM_TRUNCATED_METADATA_KEY: True}, "传输中中断"),
                      ({"finish_reason": "content_filter"}, "安全策略截停")):
        model, mcp, resets = ScriptedModel(script=[{**submit, "end": end}, submit], seen=[]), FakeMcp(reject_first_submit=False), []
        events = RunEvents(delta=lambda d: None, reset=lambda: resets.append(1))
        result = await run_mcp_skill(request(), "x", events, model=model, transport=httpx.MockTransport(mcp.handler))
        assert result["title"] == CONCLUSION["title"] and resets, (end, resets)
        assert [c[0] for c in mcp.calls] == ["get_unit_context", "submit_unit_conclusion"], (end, mcp.calls)
        assert said(model.seen[1], hint) and not any(getattr(m, "tool_calls", None) for m in model.seen[1][4:]), (end, model.seen[1])


def sse_reply(name: str, args: str, finish: str | None, done: bool) -> httpx.Response:
    """按模型网关的 SSE 格式返回一次工具调用；finish 为 None 表示没有结束原因，done 为 False 表示连 [DONE] 也没有。"""
    def event(delta: dict[str, Any], reason: str | None = None) -> str:
        body = {"id": "chatcmpl-1", "object": "chat.completion.chunk", "created": 1, "model": "m",
                "choices": [{"index": 0, "delta": delta, "finish_reason": reason}]}
        return "data: " + json.dumps(body, ensure_ascii=False) + "\n\n"

    def call(function: dict[str, str], **extra: Any) -> dict[str, Any]:
        return {"tool_calls": [{"index": 0, "function": function, **extra}]}

    text = event({"role": "assistant", **call({"name": name, "arguments": ""}, id="call_1", type="function")})
    text += "".join(event(call({"arguments": args[i:i + 7]})) for i in range(0, len(args), 7))
    text += (event({}, finish) if finish else "") + ("data: [DONE]\n\n" if done else "")
    return httpx.Response(200, content=text.encode(), headers={"content-type": "text/event-stream"})


async def interrupted_stream() -> None:
    """经真实的模型客户端解析网关回复：结论只传到一半就结束时，不得把补全成合法 JSON 的半截结论提交给平台。

    截断点选在第一个板块之后：LangChain 会把剩余括号补齐，参数看起来完整，实际少了一个板块。
    """
    from rulehub_agent.chat_model import RuleHubChatOpenAI

    full = json.dumps(CONCLUSION, ensure_ascii=False)
    half = full[:full.index(', {"heading": "明细"')]
    cases = {"连接静默结束": (None, False), "缺少结束原因": (None, True), "安全策略截停": ("content_filter", True), "达到输出上限": ("length", True)}
    leaked = []
    for label, (finish, done) in cases.items():
        replies = [sse_reply("submit_unit_conclusion", half, finish, done), sse_reply("submit_unit_conclusion", full, "tool_calls", True)]
        mcp = FakeMcp(reject_first_submit=False)
        async with httpx.AsyncClient(transport=httpx.MockTransport(lambda _: replies.pop(0))) as gateway:
            model = RuleHubChatOpenAI(model="m", base_url="http://gateway/v1", api_key="test", max_retries=0, streaming=True, http_async_client=gateway)
            await run_mcp_skill(request(), "x", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler))
        submitted = [len(args["sections"]) for name, args in mcp.calls if name == "submit_unit_conclusion"]
        if submitted != [len(CONCLUSION["sections"])]:
            leaked.append(f"{label}：提交的板块数 {submitted}")
    assert not leaked, leaked


async def provider_errors() -> None:
    """限流与服务异常重试后可恢复；明确拒绝不重试；等待时间超过剩余时限时立即结束；上下文超长只裁剪工具结果。"""
    ok = [{"calls": [("submit_unit_conclusion", CONCLUSION)]}]

    class Flaky(ScriptedModel):
        """前几次请求依次失败，之后按脚本回复。"""

        errors: list[Any]

        def _stream(self, messages, stop=None, run_manager=None, **kwargs):
            if self.errors:
                self.seen.append(messages)
                raise self.errors.pop(0)
            yield from super()._stream(messages)

    model = Flaky(script=[*ok], seen=[], errors=[status_error(429), status_error(503), httpx.ConnectError("down")])
    await run_mcp_skill(request(), "x", RunEvents(), model=model, transport=httpx.MockTransport(FakeMcp(reject_first_submit=False).handler))
    assert len(model.seen) == 4, len(model.seen)

    timed = request()
    timed.budget = 100.0
    for error, req, expected in ((status_error(401), request(), ("model_provider_rejected", "")), (status_error(400), request(), ("model_provider_rejected", "")),
                                 (status_error(429, {"retry-after": "3600"}), timed, ("model_run_failed", "model_stopped")),
                                 (status_error(400, message="maximum context length is 131072 tokens"), request(), ("model_run_failed", "context_overflow"))):
        broken = Broken(script=[], seen=[], error=error)
        failure = await failure_of(req, broken, FakeMcp())
        assert (failure.error, failure.reason or "") == expected and len(broken.seen) == 1, (error, failure.error, failure.reason, len(broken.seen))

    # 超长后裁剪较早的查询结果重发：任务上下文必须保留。
    class Bulky(FakeMcp):
        """查询结果很长，可供裁剪。"""

        def handler(self, req: httpx.Request) -> httpx.Response:
            response = super().handler(req)
            body = json.loads(req.content)
            if body["method"] == "tools/call" and body["params"]["name"] == "query_dataset":
                result = {"content": [{"type": "text", "text": f"第{len(self.calls)}次" + "数" * 5000}]}
                return httpx.Response(200, json={"jsonrpc": "2.0", "id": body["id"], "result": result})
            return response

    class Overflow(ScriptedModel):
        """第 7 次请求报告上下文超长。"""

        def _stream(self, messages, stop=None, run_manager=None, **kwargs):
            if len(self.seen) == 6:
                self.seen.append(messages)
                raise status_error(400, message="maximum context length is 131072 tokens")
            yield from super()._stream(messages)

    queries = [{"calls": [("query_dataset", {"x": str(i)})]} for i in range(6)]
    model = Overflow(script=[*queries, *ok], seen=[])
    await run_mcp_skill(request(), "x", RunEvents(), model=model, transport=httpx.MockTransport(Bulky(reject_first_submit=False).handler))
    before, after = model.seen[6], model.seen[7]
    assert len(before) == len(after) and before[:4] == after[:4], "context must survive the overflow retry"
    assert sum(len(str(m.content)) for m in after) < sum(len(str(m.content)) for m in before)


async def guard_shared() -> None:
    """熔断跨运行累计，断开后不再请求默认模型；配置了备用模型时自动切换并完成，下一次运行重新从默认模型开始。"""
    original = mcp_run._model_guard
    try:
        guard = new_guard(threshold=2)
        mcp_run._model_guard = lambda: guard
        broken = Broken(script=[], seen=[], error=httpx.ConnectError("down"))
        for expected in (4, 8, 8):
            failure = await failure_of(request(), broken, FakeMcp())
            assert failure.reason == "model_stopped" and len(broken.seen) == expected, (failure.reason, len(broken.seen))

        backup = ScriptedModel(script=[{"calls": [("query_dataset", {"x": "1"})]}, {"calls": [("submit_unit_conclusion", CONCLUSION)]}], seen=[])
        guard = new_guard((SimpleNamespace(name="backup", model=backup, context_window=None, output_cap=None),))
        broken = Broken(script=[], seen=[], error=httpx.ConnectError("down"))
        await run_mcp_skill(request(), "x", RunEvents(), model=broken, transport=httpx.MockTransport(FakeMcp(reject_first_submit=False).handler))
        assert (len(broken.seen), len(backup.seen)) == (4, 2), (len(broken.seen), len(backup.seen))
        model = ScriptedModel(script=[{"calls": [("submit_unit_conclusion", CONCLUSION)]}], seen=[])
        await run_mcp_skill(request(), "x", RunEvents(), model=model, transport=httpx.MockTransport(FakeMcp(reject_first_submit=False).handler))
        assert (len(model.seen), len(backup.seen)) == (1, 2)
    finally:
        mcp_run._model_guard = original


async def failure_of(req: RunRequest, model: ScriptedModel, mcp: FakeMcp) -> RunFailure:
    """执行一次必定失败的运行，返回失败原因。"""
    try:
        await run_mcp_skill(req, "x", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler))
    except RunFailure as failure:
        return failure
    raise AssertionError("expected failure")


def said(messages, text: str) -> bool:
    """对话中是否出现过指定文字。"""
    return any(text in m.content for m in messages if isinstance(getattr(m, "content", ""), str))


class NewRowsMcp(FakeMcp):
    """每次查询都返回不同的结果。"""

    def handler(self, req: httpx.Request) -> httpx.Response:
        response = super().handler(req)
        return httpx.Response(response.status_code, text=response.text.replace('\\"rows\\": 3', f'\\"rows\\": {len(self.calls)}'), headers=response.headers)


async def progress_limits() -> None:
    """编排预览按进展停止：有新结果时超过 24 轮仍可交付；没有新结果时先提示收尾再停止；时间将尽时提示提交并标记最后机会。"""
    queries = [{"calls": [("query_dataset", {"x": str(i)})]} for i in range(40)]
    submit = {"calls": [("submit_unit_conclusion", CONCLUSION)]}

    model, mcp = ScriptedModel(script=[*queries, submit], seen=[]), NewRowsMcp(reject_first_submit=False)
    result = await run_mcp_skill(request(), "x", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler))
    assert result["title"] == CONCLUSION["title"] and len(model.seen) == 41, len(model.seen)
    assert mcp.calls[-1][1]["platformFinalSubmission"] is False, "steady progress is not a last chance"

    # 换了参数但结果相同，不算进展：读取上下文与首次查询各算一次，此后连续 8 轮没有新结果即停止。
    model = ScriptedModel(script=[*queries], seen=[])
    failure = await failure_of(request(), model, FakeMcp())
    assert failure.reason == "stalled" and len(model.seen) == 9, (failure, len(model.seen))
    assert said(model.seen[-1], "已连续多轮没有得到新的结果且尚未提交") and not said(model.seen[6], "尚未提交"), len(model.seen)

    # 设计加工时一直只查询：提示立即交出设计；交出过（即使有误）就不再提示。
    tools = ("get_unit_context", "query_dataset", "run_processing_plan", "submit_processing_plan")
    done = {"calls": [("submit_processing_plan", CONCLUSION)]}
    model = ScriptedModel(script=[*queries[:7], done], seen=[])
    await run_mcp_skill(request("processing-plan"), "x", RunEvents(), model=model, transport=httpx.MockTransport(NewRowsMcp(reject_first_submit=False, tools=tools).handler))
    assert said(model.seen[-1], "还没有交出加工设计") and not said(model.seen[4], "还没有交出加工设计"), len(model.seen)
    model = ScriptedModel(script=[{"calls": [("run_processing_plan", {"x": "1"})]}, *queries[:7], done], seen=[])
    await run_mcp_skill(request("processing-plan"), "x", RunEvents(), model=model, transport=httpx.MockTransport(NewRowsMcp(reject_first_submit=False, tools=tools).handler))
    assert not said(model.seen[-1], "还没有交出加工设计")

    # 提示后立即提交：标记为最后机会，平台据此交付而不是再次退回。
    model, mcp = ScriptedModel(script=[*queries[:7], submit], seen=[]), FakeMcp(reject_first_submit=False)
    await run_mcp_skill(request(), "x", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler))
    assert mcp.calls[-1][1]["platformFinalSubmission"] is True, mcp.calls[-1]

    # 时间将尽：把收尾窗口放大到整个时限，第一轮就应提示。
    share, seconds = mcp_run.WRAP_UP_SHARE, mcp_run.WRAP_UP_SECONDS
    mcp_run.WRAP_UP_SHARE, mcp_run.WRAP_UP_SECONDS = 1.0, 1000.0
    try:
        timed = request()
        timed.budget = 600.0
        model, mcp = ScriptedModel(script=[submit], seen=[]), FakeMcp(reject_first_submit=False)
        await run_mcp_skill(timed, "x", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler))
        assert said(model.seen[0], "剩余时间不多且尚未提交") and mcp.calls[-1][1]["platformFinalSubmission"] is True
    finally:
        mcp_run.WRAP_UP_SHARE, mcp_run.WRAP_UP_SECONDS = share, seconds

    # 对外结论与其他技能同样在时限前提示；时间还够再改一轮时不标记为最后机会，不够时才标记。
    share, final = mcp_run.LIVE_WRAP_UP_SHARE, mcp_run.LIVE_FINAL_SHARE
    mcp_run.LIVE_WRAP_UP_SHARE = 1.0
    try:
        for last in (False, True):
            mcp_run.LIVE_FINAL_SHARE = 1.0 if last else final
            timed = request()
            timed.mode, timed.budget = "service", 100.0
            model, mcp = ScriptedModel(script=[queries[0], submit], seen=[]), FakeMcp(reject_first_submit=False)
            await run_mcp_skill(timed, "x", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler))
            assert said(model.seen[0], "剩余时间不多且尚未提交"), model.seen[0]
            assert mcp.calls[-1][1]["platformFinalSubmission"] is last, mcp.calls[-1]
    finally:
        mcp_run.LIVE_WRAP_UP_SHARE, mcp_run.LIVE_FINAL_SHARE = share, final
    # 时间充裕时不提示。
    timed = request()
    timed.mode, timed.budget = "service", 100.0
    model = ScriptedModel(script=[queries[0], submit], seen=[])
    await run_mcp_skill(timed, "x", RunEvents(), model=model, transport=httpx.MockTransport(FakeMcp(reject_first_submit=False).handler))
    assert not said(model.seen[-1], "剩余时间不多"), model.seen[-1]

    # 一直有新结果却不提交，由失控上限兜底。
    cap = mcp_run.RUNAWAY_TURNS
    mcp_run.RUNAWAY_TURNS = 12
    try:
        failure = await failure_of(request(), ScriptedModel(script=[*queries], seen=[]), NewRowsMcp())
        assert failure.reason == "turn_limit", failure
    finally:
        mcp_run.RUNAWAY_TURNS = cap


async def query_forever() -> None:
    """对外结论一直查询不提交：中途提醒收敛，最后几轮收回查询工具，使模型只能撰写提交，而不是用满轮次后什么都没有。"""

    class Bound(ScriptedModel):
        """记录每次请求声明的工具；一直查询，直到查询工具不再提供才提交。"""

        offered: list[list[str]] = []
        stubborn: bool = False

        def bind_tools(self, tools, **kwargs):
            self.offered.append([t.name for t in tools])
            return self

        def _next(self, messages) -> AIMessage:
            closed = "query_dataset" not in self.offered[-1]
            stop = closed and (not self.stubborn or len(self.offered[-1]) == 1)
            self.script.insert(0, {"calls": [("submit_unit_conclusion", CONCLUSION)] if stop else [("query_dataset", {"x": str(len(self.seen))})]})
            return super()._next(messages)

    for stubborn, turns in ((False, 22), (True, 24)):
        service, model = request(), Bound(script=[], seen=[], offered=[], stubborn=stubborn)
        service.mode = "service"
        mcp = NewRowsMcp(reject_first_submit=False, tools=("get_unit_context", "query_dataset", "compute", "submit_unit_conclusion"))
        result = await run_mcp_skill(service, "x", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler))
        assert result["title"] == CONCLUSION["title"] and len(model.seen) == turns, len(model.seen)
        assert "query_dataset" in model.offered[20] and model.offered[21] == ["compute", "submit_unit_conclusion"], model.offered[20:]
        # 停用后仍照着前文调用查询时不执行，只说明应当提交。
        assert sum(1 for c in mcp.calls if c[0] == "query_dataset") == 21, len(mcp.calls)
        assert not said(model.seen[6], "还没有提交") and said(model.seen[7], "已进行 8 轮，还没有提交"), model.seen[7][-1]
        assert not stubborn or said(model.seen[-1], "已停止")

    # 编排预览按进展停止，不受影响；已提交过的运行被退回后仍可查询补齐依据。
    state = SimpleNamespace(patient=False, req=SimpleNamespace(skill="rule-configuration"), submissions=1, turns=24, submit_tool="s", turn_limit=lambda: 24)
    assert not RunState.withheld(state, "query_dataset")
    state.submissions, state.patient = 0, True
    assert not RunState.withheld(state, "query_dataset")


async def same_rejections() -> None:
    """因相同原因连续退回时提示换一种改法，首次退回不提示。"""

    class Stubborn(FakeMcp):
        """前两次提交都以相同原因退回。"""

        def handler(self, request: httpx.Request) -> httpx.Response:
            # 沿用基类的「首次退回」，并让第二次提交再以同样的原因退回。
            done = sum(1 for c in self.calls if c[0] == "submit_unit_conclusion")
            response = super().handler(request)
            if done == 1 and sum(1 for c in self.calls if c[0] == "submit_unit_conclusion") == 2:
                rejected = {"content": [{"type": "text", "text": "退回"}], "structuredContent": {"accepted": False, "feedback": "缺少明细板块"}, "isError": True}
                return httpx.Response(200, json={"jsonrpc": "2.0", "id": json.loads(request.content)["id"], "result": rejected})
            return response

    submit = {"calls": [("submit_unit_conclusion", CONCLUSION)]}
    model = ScriptedModel(script=[{"calls": [("query_dataset", {"x": "1"})]}, submit, submit, submit], seen=[])
    result = await run_mcp_skill(request(), "x", RunEvents(), model=model, transport=httpx.MockTransport(Stubborn().handler))
    assert result["title"] == CONCLUSION["title"], result
    assert not said(model.seen[2], "完全相同的原因") and said(model.seen[3], "连续第 2 次因完全相同的原因"), model.seen[-1]


async def silent_model() -> None:
    """模型长时间没有任何输出时只重发这一轮；有输出的慢速回复不受影响。"""

    class Slow(ScriptedModel):
        """按脚本回复，其中指定的请求先静默或缓慢输出。"""

        pauses: dict[int, tuple[int, float]]

        async def _astream(self, messages, stop=None, run_manager=None, **kwargs):
            ticks, wait = self.pauses.pop(len(self.seen) + 1, (0, 0.0))
            if ticks == 0 and wait:
                self.seen.append(list(messages))
                await asyncio.sleep(wait)
                raise AssertionError("the silent request must be cancelled")
            for _ in range(ticks):
                await asyncio.sleep(wait)
                yield ChatGenerationChunk(message=AIMessageChunk(content="想", id=f"slow-{len(self.seen)}"))
            for chunk in self._stream(messages):
                yield chunk

    silence, mcp_run.MODEL_SILENCE_SECONDS = mcp_run.MODEL_SILENCE_SECONDS, 0.4
    try:
        script = [{"calls": [("query_dataset", {"x": "1"})]}, {"calls": [("submit_unit_conclusion", CONCLUSION)]}]
        # 第 1 次请求缓慢但持续输出（合计 0.8 秒）；第 2 次完全静默，由第 3 次重发。
        model, mcp = Slow(script=script, seen=[], pauses={1: (8, 0.1), 2: (0, 30.0)}), FakeMcp(reject_first_submit=False)
        result = await asyncio.wait_for(run_mcp_skill(request(), "x", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler)), 15)
        assert result["title"] == CONCLUSION["title"] and len(model.seen) == 3, len(model.seen)
        assert [c[0] for c in mcp.calls] == ["get_unit_context", "query_dataset", "submit_unit_conclusion"], mcp.calls
    finally:
        mcp_run.MODEL_SILENCE_SECONDS = silence

    # 结论复核使用更短的静默上限，首次请求卡住时重发，不漏核整批用语。
    review, mcp_run.REVIEW_SILENCE_SECONDS = mcp_run.REVIEW_SILENCE_SECONDS, 0.3
    try:
        model = Slow(script=[{"calls": [("submit_claims", CONCLUSION)]}], seen=[], pauses={1: (0, 30.0)})
        mcp = FakeMcp(reject_first_submit=False, tools=("get_claim_task", "query_dataset", "submit_claims"))
        await asyncio.wait_for(run_mcp_skill(request("claim-check"), "x", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler)), 15)
        assert len(model.seen) == 2 and [c[0] for c in mcp.calls] == ["get_claim_task", "submit_claims"], (len(model.seen), mcp.calls)
    finally:
        mcp_run.REVIEW_SILENCE_SECONDS = review

    # 主题综合卡住时同样只重发这一轮；收尾仍按对外结论的比例，为写完并提交留出时间。
    topic, mcp_run.TOPIC_SILENCE_SECONDS = mcp_run.TOPIC_SILENCE_SECONDS, 0.3
    try:
        model = Slow(script=[{"calls": [("save_topic_section", {"layout": "bullets", "items": ["x"]})]}, {"calls": [("submit_topic_conclusion", CONCLUSION)]}], seen=[], pauses={1: (0, 30.0)})
        mcp = FakeMcp(reject_first_submit=False, tools=("get_topic_context", "save_topic_section", "submit_topic_conclusion"))
        await asyncio.wait_for(run_mcp_skill(request("analysis-topic"), "x", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler)), 15)
        assert len(model.seen) == 3 and [c[0] for c in mcp.calls] == ["get_topic_context", "save_topic_section", "submit_topic_conclusion"], (len(model.seen), mcp.calls)
        # 重发不能与卡住的请求完全相同，否则温度为 0 时往往再次卡住；说明只随该次请求发出，不留在之后的对话中。
        first, resent, later = model.seen
        assert not said(first, mcp_run.RESEND_HINT) and said(resent, mcp_run.RESEND_HINT) and not said(later, mcp_run.RESEND_HINT), model.seen
        assert resent[:-1] == first, resent
    finally:
        mcp_run.TOPIC_SILENCE_SECONDS = topic


async def turn_limit() -> None:
    """对外结论等其他运行沿用原有的轮次上限。"""
    model = ScriptedModel(script=[], seen=[])
    service = request()
    service.mode = "service"
    try:
        await run_mcp_skill(service, "x", RunEvents(), model=model, transport=httpx.MockTransport(FakeMcp().handler))
    except RunFailure as failure:
        assert failure.reason == "turn_limit", failure
        assert len(model.seen) == 24, len(model.seen)
        assert any("只剩 4 轮且尚未提交" in getattr(m, "content", "") for m in model.seen[-1] if isinstance(getattr(m, "content", ""), str))
        return
    raise AssertionError("expected failure")


class RejectingMcp(FakeMcp):
    """加工一律被拒：错误文字由参数中的 error 决定；其余调用照常成功。"""

    def handler(self, req: httpx.Request) -> httpx.Response:
        body = json.loads(req.content)
        response = super().handler(req)
        params = body.get("params") or {}
        if body["method"] != "tools/call" or params["name"] != "run_processing_plan" or "error" not in params["arguments"]:
            return response
        result = {"content": [{"type": "text", "text": params["arguments"]["error"]}], "isError": True}
        return httpx.Response(200, json={"jsonrpc": "2.0", "id": body["id"], "result": result})


async def repeated_errors() -> None:
    """重复报错的熔断：先提示换做法再停止；改写后得到新错误、换新调用成功或及时提交时照常进行。"""
    tools = ("get_unit_context", "run_processing_plan", "submit_recompute")
    submit = {"calls": [("submit_recompute", CONCLUSION)]}

    def process(error: str, name: str = "") -> tuple[str, dict[str, Any]]:
        return "run_processing_plan", {"error": error, "name": name}

    def fake() -> RejectingMcp:
        return RejectingMcp(reject_first_submit=False, tools=tools)

    async def finishes(script: list[Any]) -> tuple[ScriptedModel, RejectingMcp]:
        model, mcp = ScriptedModel(script=script, seen=[]), fake()
        await run_mcp_skill(request("chain-recompute"), "x", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler))
        return model, mcp

    # 同一轮并行重交、只改名称都不算改写：首次报错后再重复 4 轮即停止，不再耗到 24 轮。
    for script in ([{"calls": [process("too long")] * 3} for _ in range(24)],
                   [{"calls": [process("too long", str(i))]} for i in range(24)]):
        model = ScriptedModel(script=script, seen=[])
        failure = await failure_of(request("chain-recompute"), model, fake())
        assert failure.reason == "stalled" and len(model.seen) == 5, (failure, len(model.seen))
        assert said(model.seen[3], "得到的都是同样的错误") and not said(model.seen[2], "得到的都是同样的错误")

        assert said(model.seen[3], "分成几次提交") and not said(model.seen[2], "分成几次提交")

    # 编排预览同样适用，早于「连续 8 轮没有新结果」停止。
    model = ScriptedModel(script=[{"calls": [process("too long")]} for _ in range(24)], seen=[])
    preview = RejectingMcp(tools=("get_unit_context", "run_processing_plan", "submit_unit_conclusion"))
    failure = await failure_of(request(), model, preview)
    assert failure.reason == "stalled" and len(model.seen) == 5, (failure, len(model.seen))

    # 每次都得到不同的错误，说明在改写，不停止。
    model, _ = await finishes([*({"calls": [process(f"{900 - i} characters")]} for i in range(10)), submit])
    assert len(model.seen) == 11 and not said(model.seen[-1], "得到的都是同样的错误")
    # 期间有新的成功调用，重新计数。
    failing = [{"calls": [process("too long")]}] * 3
    await finishes([*failing, {"calls": [("run_processing_plan", {"x": "改写"})]}, *failing, submit])
    # 提示后提交，照常交付。
    model, mcp = await finishes([*failing, submit])
    assert mcp.calls[-1][0] == "submit_recompute" and said(model.seen[-1], "得到的都是同样的错误")


def soft_context_limit() -> None:
    """对话较长时提前省略较早的普通结果：任务上下文与最近几条保留，之后几轮省略的内容不变。"""
    def result(i: int, name: str = "query_dataset") -> ToolMessage:
        return ToolMessage(content="x" * 8000, name=name, tool_call_id=f"t{i}")
    messages = [result(0, "get_unit_context"), *(result(i) for i in range(1, 16))]
    dropped: set[str] = set()
    budget = 50_000
    out, tokens, pruned = prune_tool_results(messages, budget, {"get_unit_context"}, {"submit"}, {}, dropped)
    assert pruned == len(dropped) > 0 and tokens < budget * SOFT_CONTEXT_SHARE
    assert out[0] is messages[0] and out[-SOFT_KEEP_RECENT:] == messages[-SOFT_KEEP_RECENT:]
    first = set(dropped)
    again, _, _ = prune_tool_results([*messages, result(16)], budget, {"get_unit_context"}, {"submit"}, {}, dropped)
    assert dropped == first and [m.content for m in again[:len(out)]] == [m.content for m in out]
    # 没有超过软上限时不省略；不传 dropped 时只按预算处理。
    assert prune_tool_results(messages[:4], budget, set(), set(), {}, set())[2] == 0
    assert prune_tool_results(messages, budget, set(), set(), {})[2] == 0


def repeated_calls() -> None:
    """重复识别：参数与结果都相同的调用第二次起提示。"""
    tools = [McpTool(name=n, description=n, input_schema={}) for n in ("get_unit_context", "run_processing_plan", "submit_unit_conclusion")]
    run = RunState(request(), RunEvents(), None, tools)
    assert run.repeat_notice("run_processing_plan", {}, False, "a") == ""
    assert run.repeat_notice("run_processing_plan", {}, False, "b") == ""
    assert "第 2 次" in run.repeat_notice("run_processing_plan", {}, False, "b")
    run.record("compute", "缺少出处")
    assert run.trace == ["compute✗缺少出处"]


def parser_roundtrip() -> None:
    """结论解析器：任意切分方式下增量拼接结果相同，转义与代理对正确。"""
    text = json.dumps({"title": "a\\n\"b\" 😀", "sections": [{"heading": "h", "layout": "paragraphs", "items": ["x\ny"], "extra": [1, {"k": "v"}]}]})
    expected = None
    for size in (1, 3, 1000):
        out = []
        parser = ConclusionStreamParser(out.append)
        for i in range(0, len(text), size):
            parser.push(text[i:i + size])
        parser.finish()
        stream = ConclusionHtmlStream()
        html = "".join(stream.push(d) for d in out) + stream.finish()
        expected = expected or html
        assert html == expected
    assert expected == '<h3>a\\n"b" 😀</h3><section><h4>h</h4><p>x<br>y</p></section>', expected
    # 没有标题的板块：流式与完整结论一致，都不输出空的 <h4>。
    blank = {"title": "t", "sections": [{"heading": "", "layout": "paragraphs", "items": ["x"]}]}
    out = []
    parser = ConclusionStreamParser(out.append)
    parser.push(json.dumps(blank))
    parser.finish()
    stream = ConclusionHtmlStream()
    html = "".join(stream.push(d) for d in out) + stream.finish()
    assert html == conclusion_answer_html(public_conclusion(blank)) == "<h3>t</h3><section><p>x</p></section>", html


async def responses() -> None:
    """服务端三种响应：SSE 先流片段再补全并给出 message_end；NDJSON 进度 + complete；首个事件前失败返回状态码。"""
    from fastapi.testclient import TestClient
    from pathlib import Path
    import tempfile

    from rulehub_agent.server import create_app
    from rulehub_agent.settings import Settings

    async def fake(req, instructions, events):
        assert req.budget > 0, "the server passes the run budget on"
        if req.title == "fail":
            raise RunFailure(502, "model_run_failed", "turn_limit")
        if events.activity:
            events.activity("planning", "开始", 0)
        if events.delta:
            events.delta({"type": "title", "delta": "出院"})
        return CONCLUSION

    with tempfile.TemporaryDirectory() as tmp:
        skill = Path(tmp) / "rule-configuration"
        skill.mkdir()
        (skill / "SKILL.md").write_text("---\nname: x\n---\n正文", encoding="utf-8")
        settings = Settings(host="127.0.0.1", port=0, token="t", skills_dir=Path(tmp), config_path=Path(tmp) / "c.yaml", model_ready=True)
        client = TestClient(create_app(settings, runner=object(), mcp_runner=fake))
        body = {"skill": "rule-configuration", "mcpUrl": "http://rulehub:8080/mcp", "executionToken": "e", "task": {"title": "t", "mode": "preview", "notes": []}}
        auth = {"Authorization": "Bearer t"}
        sse = client.post("/internal/v1/agent/run", json=body, headers={**auth, "Accept": "text/event-stream"})
        events = [json.loads(line[6:]) for line in sse.text.split("\n\n") if line.startswith("data: ")]
        assert [e["event"] for e in events] == ["message", "message", "message_end"], events
        assert "".join(e["answer"] for e in events[:2]) == events[2]["answer"] == conclusion_answer_html(public_conclusion(CONCLUSION))
        assert events[2]["conclusion"]["sections"][1]["rows"] == [["内科", "7"], ["外科", "5"]]
        nd = client.post("/internal/v1/agent/run", json=body, headers={**auth, "Accept": "application/x-ndjson"})
        frames = [json.loads(line) for line in nd.text.splitlines()]
        assert frames[0] == {"type": "data", "data": {"stage": "planning", "message": "开始"}} and frames[-1]["type"] == "complete", frames
        plain = client.post("/internal/v1/agent/run", json=body, headers=auth)
        assert plain.json()["title"] == "出院人次分析"
        failed = client.post("/internal/v1/agent/run", json={**body, "task": {"title": "fail"}}, headers={**auth, "Accept": "text/event-stream"})
        assert failed.status_code == 502 and failed.json() == {"error": "model_run_failed", "reason": "turn_limit"}, failed.text
        bad = client.post("/internal/v1/agent/run", json={**body, "mcpUrl": "http://u:p@x/"}, headers=auth)
        assert bad.status_code == 400


async def thinking_turns() -> None:
    """只在规划与纠错的轮次思考：逐轮核对实际发给网关的开关，并确认短时限技能、对外接口与超时重试不思考。"""
    import os

    from rulehub_agent import chat_model

    async def flags(skill: str, script: list[Any], mcp: FakeMcp, **changes: Any) -> list[bool]:
        """按脚本执行一次运行，返回每轮请求是否要求思考。"""
        sent: list[bool] = []

        def gateway(req: httpx.Request) -> httpx.Response:
            sent.append(json.loads(req.content)["thinking"]["type"] == "enabled")
            calls = [{"index": i, "id": f"c{len(sent)}_{i}", "type": "function", "function": {"name": n, "arguments": json.dumps(a)}}
                     for i, (n, a) in enumerate(script[len(sent) - 1])]
            frame = {"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "m",
                     "choices": [{"index": 0, "delta": {"role": "assistant", "tool_calls": calls}, "finish_reason": "tool_calls"}]}
            return httpx.Response(200, text="data: " + json.dumps(frame) + "\n\ndata: [DONE]\n\n", headers={"content-type": "text/event-stream"})

        model = chat_model.RuleHubChatOpenAI(model="turns", base_url="http://gw/v1", api_key="k", max_retries=0,
                                             http_async_client=httpx.AsyncClient(transport=httpx.MockTransport(gateway)))
        req = request(skill)
        for key, value in changes.items():
            setattr(req, key, value)
        await run_mcp_skill(req, "x", RunEvents(), model=model, transport=httpx.MockTransport(mcp.handler))
        return sent

    saved = os.environ.pop(chat_model.THINKING_ENV, None)
    try:
        query, submit = [("query_dataset", {"x": "1"})], [("submit_unit_conclusion", CONCLUSION)]
        # 首轮规划思考，执行不思考，被退回后再思考。
        script = [query, submit, submit]
        assert await flags("rule-configuration", script, FakeMcp()) == [True, False, True]
        assert await flags("rule-configuration", script, FakeMcp(), mode="service") == [False] * 3
        assert await flags("rule-configuration", script, FakeMcp(), feedback=mcp_run.REPAIR_FEEDBACK["retry_timeout"]) == [False] * 3

        # 首次报错按说明改写即可，不思考；同样的错误再次出现才思考。
        tools = ("get_unit_context", "run_processing_plan", "submit_recompute")
        failing, done = [("run_processing_plan", {"error": "too long"})], [("submit_recompute", CONCLUSION)]
        mcp = RejectingMcp(reject_first_submit=False, tools=tools)
        assert await flags("chain-recompute", [failing, failing, done], mcp) == [True, False, True]

        # 短时限的核对始终不思考，退回后也一样。
        claims = [("submit_claims", CONCLUSION)]
        assert await flags("claim-check", [claims, claims], FakeMcp(tools=("get_claim_task", "query_dataset", "submit_claims"))) == [False, False]
    finally:
        if saved is not None:
            os.environ[chat_model.THINKING_ENV] = saved

    # 思考轮次有上限；时间不多时不思考。
    names = [McpTool(name=n, description=n, input_schema={}) for n in ("get_unit_context", "submit_unit_conclusion")]
    run = RunState(request(), RunEvents(), None, names)
    planned = []
    for run.turns in range(1, 8):
        run.rethink = True
        planned.append(run.plan_thinking())
    assert planned == [True] * 4 + [False] * 3, planned
    late = request()
    late.budget = 0.001
    run = RunState(late, RunEvents(), None, names)
    run.turns = 1
    await asyncio.sleep(0.01)
    assert run.plan_thinking() is False


async def thinking_switch() -> None:
    """请求写明是否思考，off 时一律关闭；网关不认识开关时去掉后重发并记住，其他参数错误照常上报；auto 不带开关；思考增量可见。"""
    import os

    import openai

    from rulehub_agent import chat_model

    seen: list[dict[str, Any]] = []
    mode = {"reject": ""}

    def gateway(req: httpx.Request) -> httpx.Response:
        """假网关：可拒绝指定字段，否则先流出一段思考，再给出正文与用量明细。"""
        body = json.loads(req.content)
        seen.append(body)
        if mode["reject"] and (mode["reject"] in body or mode["reject"] == "temperature"):
            return httpx.Response(400, json={"error": {"message": f"Unrecognized request argument: {mode['reject']}"}})
        frames = [{"choices": [{"index": 0, "delta": {"role": "assistant", "reasoning_content": "先想"}}]},
                  {"choices": [{"index": 0, "delta": {"content": "好"}, "finish_reason": "stop"}]},
                  {"choices": [], "usage": {"prompt_tokens": 10, "completion_tokens": 8, "total_tokens": 18,
                                            "prompt_tokens_details": {"cached_tokens": 6}, "completion_tokens_details": {"reasoning_tokens": 5}}}]
        text = "".join("data: " + json.dumps({"id": "c", "object": "chat.completion.chunk", "created": 1, "model": "m", **f}) + "\n\n" for f in frames)
        return httpx.Response(200, text=text + "data: [DONE]\n\n", headers={"content-type": "text/event-stream"})

    async def ask(name: str, think: bool = False) -> list[AIMessageChunk]:
        """用指定模型名发一次流式请求；开关是否可用按模型分别记住。"""
        model = chat_model.RuleHubChatOpenAI(model=name, base_url="http://gw/v1", api_key="k", max_retries=0, stream_usage=True,
                                             http_async_client=httpx.AsyncClient(transport=httpx.MockTransport(gateway)))
        return [c async for c in model.with_thinking(think).astream("你好")]

    saved = os.environ.pop(chat_model.THINKING_ENV, None)
    try:
        chunks = await ask("a")
        assert seen[-1]["thinking"] == {"type": "disabled"} and seen[-1]["chat_template_kwargs"]["thinking"] is False, seen[-1]
        assert "".join(c.additional_kwargs.get("reasoning_content", "") for c in chunks) == "先想", chunks
        usage = next(c.usage_metadata for c in chunks if c.usage_metadata)
        assert usage["output_token_details"]["reasoning"] == 5 and usage["input_token_details"]["cache_read"] == 6, usage

        await ask("a", think=True)
        assert seen[-1]["thinking"] == {"type": "enabled"} and seen[-1]["chat_template_kwargs"]["enable_thinking"] is True, seen[-1]
        for value in ("off", "offf"):
            os.environ[chat_model.THINKING_ENV] = value
            await ask("a", think=True)
            assert seen[-1]["thinking"] == {"type": "disabled"}, (value, seen[-1])
        os.environ.pop(chat_model.THINKING_ENV)

        seen.clear()
        mode["reject"] = "chat_template_kwargs"
        await ask("b")
        assert ["thinking" in r for r in seen] == [True, False], seen
        await ask("b")
        assert len(seen) == 3 and "thinking" not in seen[-1], "the rejection is remembered"

        seen.clear()
        mode["reject"] = "temperature"
        try:
            await ask("c")
            raise AssertionError("other parameter errors must surface")
        except openai.BadRequestError:
            assert len(seen) == 1, seen

        mode["reject"] = ""
        os.environ[chat_model.THINKING_ENV] = "auto"
        await ask("d")
        assert "thinking" not in seen[-1] and "chat_template_kwargs" not in seen[-1], seen[-1]
    finally:
        os.environ.pop(chat_model.THINKING_ENV, None)
        if saved is not None:
            os.environ[chat_model.THINKING_ENV] = saved


async def abandoned_run() -> None:
    """平台在 JSON 模式下断开时立即取消运行，不再占用模型；正常完成的运行不受监视影响。"""
    from rulehub_agent.server import run_mcp_response

    stopped = asyncio.Event()

    async def slow(req, instructions, events):
        try:
            await asyncio.sleep(30)
        except asyncio.CancelledError:
            assert req.disconnected, "a cancelled run must be told apart from a timeout"
            stopped.set()
            raise

    async def leave() -> None:
        await asyncio.sleep(0.05)

    response = await asyncio.wait_for(run_mcp_response(request("chain-recompute"), "x", "application/json", 60, slow, leave), 5)
    await asyncio.wait_for(stopped.wait(), 5)
    assert response.status_code == 499, response.status_code

    async def quick(req, instructions, events):
        return CONCLUSION

    async def stay() -> None:
        await asyncio.Event().wait()

    req = request("claim-check")
    response = await asyncio.wait_for(run_mcp_response(req, "x", "application/json", 60, quick, stay), 5)
    assert response.status_code == 200 and not req.disconnected


async def main() -> None:
    parser_roundtrip()
    repeated_calls()
    soft_context_limit()
    await happy_path()
    await preload_fallback()
    await unauthorized()
    await reconnects()
    await incomplete_calls()
    await interrupted_stream()
    await provider_errors()
    await guard_shared()
    await turn_limit()
    await repeated_errors()
    await progress_limits()
    await query_forever()
    await same_rejections()
    await silent_model()
    await other_skills()
    await recompute_wrap_up()
    await responses()
    await thinking_switch()
    await thinking_turns()
    await abandoned_run()
    print("mcp run ok")


if __name__ == "__main__":
    asyncio.run(main())
