"""HTTP 服务：实现与 pi 相同的 /healthz 与 POST /internal/v1/agent/run 契约。

状态码与错误体沿用 pi 的约定，Go 端的失败映射无需区分底座：
401 unauthorized、415 expected_json、400 invalid_input、503 model_not_configured、
504 model_run_failed/timeout、502 model_provider_rejected / model_output_invalid / model_run_failed。
已迁移的技能分两类：
- 结构化技能（dataset-draft）：请求体带 input，直接返回 JSON 结果；
- MCP 技能（rule-configuration、analysis-topic、recompute、arbitration、rule-polish、rule-review、output-plan、chain-recompute、processing-plan、claim-check、conclusion-revision、operator-authoring、operator-composition）：请求体带 mcpUrl/executionToken/task，智能体通过 Rule Hub MCP 查数并提交结论。
  按 Accept 返回 JSON 结果、NDJSON 进度流（编辑器预览）或 SSE 结论流（结论 API 透传），格式与 pi 相同。
其他技能名返回 400（skill_not_migrated）。
"""

from __future__ import annotations

import asyncio
import hmac
import json
import logging
import re
from collections.abc import Awaitable, Callable
from typing import Any

from fastapi import FastAPI, Request
from fastapi.responses import JSONResponse, StreamingResponse

from . import dataset_draft
from .conclusion_stream import ConclusionHtmlStream, conclusion_answer_html, public_conclusion, remaining_answer
from .mcp_client import McpError, validate_mcp_url
from .mcp_run import REPAIR_FEEDBACK, RunEvents, RunFailure, RunRequest, run_mcp_skill
from .runner import InvalidOutput, ModelFailure, SkillRunner, load_skill
from .settings import Settings

log = logging.getLogger("rulehub_agent")

INPUT_LIMIT = 512 * 1024
DEFAULT_BUDGET_MS = 90_000
MAX_BUDGET_MS = 1_800_000  # 与平台后台任务的总时限 agentRunLimit 一致；各次运行的实际时限由平台给出

# 已迁移到 DeerFlow 的技能：名称 -> (任务说明, 校验器工厂)。后续迁移的技能在此登记。
SKILLS = {
    "dataset-draft": (dataset_draft.TASK, dataset_draft.make_validator),
}

# 已迁移到 DeerFlow 的 MCP 技能及未给出预算时的默认运行时长（毫秒），与 pi 一致。
MCP_SKILLS = {"rule-configuration": 175_000, "analysis-topic": 330_000, "recompute": 140_000, "arbitration": 85_000, "rule-polish": 240_000, "operator-authoring": 200_000, "operator-composition": 200_000, "rule-review": 150_000, "output-plan": 40_000,
              "chain-recompute": 110_000, "processing-plan": 360_000, "claim-check": 50_000, "conclusion-revision": 60_000}

SSE_TYPE = "text/event-stream"
NDJSON_TYPE = "application/x-ndjson"


def _error(status: int, error: str, reason: str = "") -> JSONResponse:
    """生成与 pi 一致的错误体。"""
    body: dict[str, Any] = {"error": error}
    if reason:
        body["reason"] = reason
    return JSONResponse(body, status_code=status)


def _budget_ms(request: Request, default: int = DEFAULT_BUDGET_MS) -> int:
    """读取 Go 端给出的本次预算（毫秒），不合法时用默认值，并限制上限。"""
    header = request.headers.get("x-rulehub-pi-budget-ms", "").strip()
    if re.fullmatch(r"\d{4,9}", header):
        return min(int(header), MAX_BUDGET_MS)
    return default


def _public_error(status: int, error: str) -> dict[str, str]:
    """SSE 已开始后的失败事件：与 pi 的 publicRunError 相同的公开错误码。"""
    if status == 504:
        return {"code": "PI_TIMEOUT", "message": "分析结果暂未生成"}
    if error == "model_not_configured":
        return {"code": "PI_NOT_CONFIGURED", "message": "分析模型尚未配置"}
    if error == "model_provider_rejected":
        return {"code": "PI_PROTOCOL_ERROR", "message": "分析结果暂不可用"}
    if error == "model_output_invalid":
        return {"code": "INVALID_PI_OUTPUT", "message": "分析结果暂未生成"}
    return {"code": "PI_RUN_FAILED", "message": "分析结果暂未生成"}


def parse_mcp_request(body: dict[str, Any], request: Request) -> RunRequest:
    """校验 MCP 技能的请求体（与 pi 的 parseRunRequest 相同），不合法时抛 ValueError。"""
    url, token, task = body.get("mcpUrl"), body.get("executionToken"), body.get("task", {})
    if not isinstance(url, str) or not url.strip():
        raise ValueError("mcpUrl is required")
    try:
        validate_mcp_url(url.strip())
    except McpError as exc:
        raise ValueError(str(exc)) from exc
    if not isinstance(token, str) or not token.strip():
        raise ValueError("executionToken is required")
    if not isinstance(task, dict):
        raise ValueError("task must be an object")
    title, mode, notes = task.get("title", ""), task.get("mode", "preview"), task.get("notes", [])
    if not isinstance(title, str) or mode not in ("preview", "service"):
        raise ValueError("invalid task")
    if not isinstance(notes, list) or not all(isinstance(n, str) for n in notes):
        raise ValueError("task.notes must be an array of strings")
    request_id = request.headers.get("x-request-id", "")
    return RunRequest(
        skill=body["skill"], mcp_url=url.strip(), token=token.strip(), title=title, mode=mode, notes=notes,
        feedback=REPAIR_FEEDBACK.get(request.headers.get("x-rulehub-pi-feedback", ""), ""),
        request_id=request_id if re.fullmatch(r"req-[A-Za-z0-9_-]{16,64}", request_id) else "",
    )


async def _disconnected(request: Request) -> None:
    """等到调用方断开连接。请求体须已读完，此后 receive 只会等来断开消息。"""
    while (await request.receive())["type"] != "http.disconnect":
        pass


async def run_mcp_response(req: RunRequest, instructions: str, accept: str, budget: float, runner=run_mcp_skill,
                           disconnected: Callable[[], Awaitable[None]] | None = None):
    """执行 MCP 技能并按 Accept 组织响应。

    运行在后台任务中，事件经队列交给响应体：第一条事件之前失败时返回带状态码的 JSON 错误（与 pi 一致），
    之后的失败写成 NDJSON error 帧或 SSE error 事件。

    平台断开（不再需要结果，或改由新的请求重试）时立即取消运行。响应体开始发送后由 StreamingResponse 发现断开；
    在此之前（JSON 模式的整段运行）由 disconnected 监视。否则运行会继续占用模型，直到执行令牌被平台收回才以 401 结束，
    重试时还会有两次运行同时操作同一份加工状态。
    """
    accept = accept.lower()
    mode = "sse" if SSE_TYPE in accept else "ndjson" if NDJSON_TYPE in accept else "json"
    queue: asyncio.Queue = asyncio.Queue()
    answer = ConclusionHtmlStream()
    state = {"sent": "", "paused": False}

    def activity(stage: str, message: str, attempt: int, step: str = "") -> None:
        data: dict[str, Any] = {"stage": stage, "message": message}
        if attempt:
            data["modelAttempt"] = attempt
        if step:
            data["step"] = step
        queue.put_nowait(("event", {"type": "data", "data": data}))

    def delta(d: dict[str, Any]) -> None:
        if state["paused"]:
            return
        html = answer.push(d)
        if html:
            state["sent"] += html
            queue.put_nowait(("event", {"event": "message", "answer": html}))

    def reset() -> None:
        state["paused"] = True

    events = RunEvents(activity=activity if mode == "ndjson" else None,
                       delta=delta if mode == "sse" else None,
                       reset=reset if mode == "sse" else None)

    async def work() -> None:
        try:
            req.budget = budget  # 运行循环据此在时限前收尾
            result = await asyncio.wait_for(runner(req, instructions, events), timeout=budget)
            queue.put_nowait(("done", result))
        except asyncio.TimeoutError:
            queue.put_nowait(("fail", RunFailure(504, "model_run_failed", "timeout")))
        except RunFailure as failure:
            queue.put_nowait(("fail", failure))
        except Exception as exc:  # 兜底：任何意外都按运行失败返回，细节只写日志
            log.exception("mcp skill run crashed: %s", type(exc).__name__)
            queue.put_nowait(("fail", RunFailure(502, "model_run_failed")))

    task = asyncio.create_task(work())

    async def watch() -> None:
        """平台断开时停止运行，并放入一条结果让等待中的处理函数返回；此时响应已无人接收。"""
        await disconnected()
        req.disconnected = True
        task.cancel()
        queue.put_nowait(("fail", RunFailure(499, "model_run_failed", "cancelled")))

    watcher = asyncio.create_task(watch()) if disconnected else None
    try:
        first = await queue.get()
        while mode == "json" and first[0] == "event":
            first = await queue.get()
    except asyncio.CancelledError:
        req.disconnected = True
        task.cancel()
        raise
    finally:
        if watcher:
            watcher.cancel()
    if first[0] == "fail":
        return _error(first[1].status, first[1].error, first[1].reason)
    if mode == "json":
        return JSONResponse(first[1])

    def encode(kind: str, value: Any) -> bytes:
        if mode == "sse":
            if kind == "done":
                conclusion = public_conclusion(value)
                full = conclusion_answer_html(conclusion)
                out = b""
                rest = remaining_answer(state["sent"], full)
                if rest:
                    out += _sse({"event": "message", "answer": rest})
                return out + _sse({"event": "message_end", "answer": full, "conclusion": conclusion})
            if kind == "fail":
                return _sse({"event": "error", **_public_error(value.status, value.error)})
            return _sse(value)
        if kind == "done":
            frame: dict[str, Any] = {"type": "complete", "data": value}
        elif kind == "fail":
            frame = {"type": "error", "status": value.status, "error": value.error}
            if value.reason:
                frame["reason"] = value.reason
        else:
            frame = value
        return (json.dumps(frame, ensure_ascii=False) + "\n").encode()

    async def body():
        item = first
        try:
            while True:
                yield encode(*item)
                if item[0] != "event":
                    return
                item = await queue.get()
        finally:
            # 已结束的运行不受影响；仍在运行说明平台提前断开。
            req.disconnected = not task.done()
            task.cancel()

    media = SSE_TYPE + "; charset=utf-8" if mode == "sse" else NDJSON_TYPE
    return StreamingResponse(body(), media_type=media, headers={"Cache-Control": "no-store"})


def _sse(data: dict[str, Any]) -> bytes:
    """一条 SSE 事件：单行 data，JSON 中的 event 字段给出事件名。"""
    return ("data: " + json.dumps(data, ensure_ascii=False) + "\n\n").encode()


def create_app(settings: Settings, runner: SkillRunner | None = None, mcp_runner=run_mcp_skill) -> FastAPI:
    """组装应用。runner 与 mcp_runner 可注入替身，便于在不连接模型的情况下测试契约。"""
    app = FastAPI(docs_url=None, redoc_url=None, openapi_url=None)
    runner = runner or SkillRunner(settings.config_path)
    expected = ("Bearer " + settings.token).encode()

    @app.get("/healthz")
    async def healthz() -> dict[str, str]:
        """存活检查，不访问模型或数据库。"""
        return {"status": "ok"}

    @app.post("/internal/v1/agent/run")
    async def run(request: Request):
        """校验令牌与请求体后执行技能：结构化技能返回 JSON，MCP 技能按 Accept 返回 JSON、NDJSON 或 SSE。"""
        if not hmac.compare_digest(request.headers.get("authorization", "").encode(), expected):
            return _error(401, "unauthorized")
        if request.headers.get("content-type", "").split(";")[0].strip().lower() != "application/json":
            return _error(415, "expected_json")
        raw = await request.body()
        if len(raw) > INPUT_LIMIT:
            return _error(400, "invalid_input")
        try:
            body = await request.json()
        except ValueError:
            return _error(400, "invalid_input")
        skill = body.get("skill") if isinstance(body, dict) else None
        payload = body.get("input") if isinstance(body, dict) else None
        if skill in MCP_SKILLS:
            try:
                req = parse_mcp_request(body, request)
            except ValueError:
                return _error(400, "invalid_input")
            if not settings.model_ready:
                return _error(503, "model_not_configured")
            try:
                instructions = load_skill(settings.skills_dir, skill)
            except OSError:
                log.error("skill file missing skill=%s", skill)
                return _error(503, "model_not_configured", "skill_missing")
            budget = _budget_ms(request, MCP_SKILLS[skill]) / 1000
            return await run_mcp_response(req, instructions, request.headers.get("accept", ""), budget, mcp_runner,
                                          lambda: _disconnected(request))
        if skill not in SKILLS:
            return _error(400, "invalid_input", "skill_not_migrated")
        if not isinstance(payload, dict):
            return _error(400, "invalid_input")
        if not settings.model_ready:
            return _error(503, "model_not_configured")
        task, make_validator = SKILLS[skill]
        try:
            skill_text = load_skill(settings.skills_dir, skill)
        except OSError:
            log.error("skill file missing skill=%s", skill)
            return _error(503, "model_not_configured", "skill_missing")
        budget = _budget_ms(request) / 1000
        try:
            result = await asyncio.wait_for(
                asyncio.to_thread(runner.run, skill_text, task, payload, make_validator(payload)), timeout=budget)
        except asyncio.TimeoutError:
            return _error(504, "model_run_failed", "timeout")
        except InvalidOutput:
            return _error(502, "model_output_invalid", "validation_limit")
        except ModelFailure as failure:
            if failure.reason == "provider_rejected":
                return _error(502, "model_provider_rejected")
            return _error(502, "model_run_failed")
        return JSONResponse(result)

    return app
