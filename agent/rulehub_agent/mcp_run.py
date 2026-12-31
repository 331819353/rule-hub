"""MCP 技能运行：在 DeerFlow 上执行 rule-configuration 等「查数 → 提交」类技能。

流程沿用已移除的 pi 服务（agent-runner）：
1. 用 Go 端签发的执行令牌连接 Rule Hub MCP，列出本次作用域内的工具；
2. 用 DeerFlow 的 create_deerflow_agent 组装智能体：工具即这些 MCP 工具，中间件链为
   DeerFlow 的 DanglingToolCall（补齐悬空调用）、LLMErrorHandling（重试、熔断、备用模型）、
   ModelLengthFinishReason 与 SafetyFinishReason（去掉截断、中断或被安全策略截停的残缺工具调用），
   加上本模块的 RuleHubRunMiddleware（工具错误由后者统一转成错误结果，
   不使用 ToolErrorHandling，以免它向系统提示追加英文的工具结果约定，保持提示与 pi 一致）；
3. 中间件负责：轮次计数与上限、提交门禁（与查数混发、同轮多次提交、提交次数上限）、
   最后一次提交标记 platformFinalSubmission、只写说明文字时的催促、临近上限的收尾提示、
   上下文预算裁剪与超长重发、工具调用与结果的进度日志；
4. 提交工具返回 accepted 即完成，下一次模型调用前结束运行；
5. 流式输出模型增量：说明文字和工具参数写进进度日志，提交工具的参数交给结论流解析器。

失败统一抛 RunFailure，status/error/reason 与 pi 的错误体一致，Go 端映射无需区分底座。
"""

from __future__ import annotations

import asyncio
import json
import logging
import re
import time
import uuid
from collections.abc import Callable
from dataclasses import dataclass, field
from functools import lru_cache
from types import SimpleNamespace
from typing import Any

import httpx
import openai
from deerflow.agents.middlewares.llm_error_handling_middleware import LLMErrorHandlingMiddleware, _extract_retry_after_ms
from deerflow.agents.middlewares.model_length_finish_reason_middleware import MODEL_LENGTH_TERMINATION_MARKER, ModelLengthFinishReasonMiddleware
from deerflow.agents.middlewares.model_length_termination_detectors import StreamTruncatedToolCallDetector
from deerflow.agents.middlewares.safety_finish_reason_middleware import SAFETY_TERMINATION_MARKER, SafetyFinishReasonMiddleware
from langchain.agents.middleware import AgentMiddleware
from langchain.agents.middleware.types import hook_config
from langchain_core.messages import AIMessage, AIMessageChunk, HumanMessage, ToolMessage
from langchain_core.messages.utils import count_tokens_approximately
from langchain_core.tools import StructuredTool

from .chat_model import RuleHubChatOpenAI, thinking_mode
from .conclusion_stream import ConclusionStreamParser
from .mcp_client import McpClient, McpError, McpTool

log = logging.getLogger("rulehub_agent")

# ---- 与 pi 保持一致的运行参数 ----
MAX_TURNS = 24
REPAIR_TURNS_PER_REJECTION = 6
MAX_REPAIR_TURNS = 18
WRAP_UP_TURNS = 4
# 撰写结论的运行常在已有足够依据后继续逐个对象查询，直到收尾提示才提交：线上近三成单元运行、八成以上主题运行如此，
# 个别运行连收尾提示也不理会，用满轮次而没有提交。因此提前提醒一次查齐，并在最后几轮收回查询工具。
WRITING_SKILLS = {"rule-configuration", "analysis-topic"}
QUERY_CHECK_TURNS = (8, 14)  # 仍未动笔时提醒收敛的轮次
CLOSED_TURNS = 3  # 最后几轮不再提供读取与查询工具；最后一轮只能提交
MAX_SUBMISSIONS = 5
# ---- 编排预览按进展停止：轮次只防失控，正常任务由「没有新结果」与剩余时间决定何时收尾 ----
RUNAWAY_TURNS = 100
STALL_TURNS = 8  # 连续多少轮没有得到新的有效结果就停止
STALL_WARNING_TURNS = 2  # 停止前提前几轮提示用已有结果提交
EXPLORE_TURNS = 5  # 设计加工时连续查询多少轮仍没有交出设计，提示立即交出
# 重复报错的熔断，适用于全部技能：一轮中只有已出现过的错误、没有任何新内容时计一次。
REPEAT_ERROR_WARNING = 2  # 连续几轮后提示换一种做法
REPEAT_ERROR_TURNS = 4  # 连续几轮后停止；连同首次报错，同一错误最多出现在五轮中
WRAP_UP_SECONDS = 180.0  # 剩余时间少于此值时提示提交；慢时一轮约 60 秒，留出约三轮
WRAP_UP_SHARE = 0.25  # 短预算（如补做计算）按比例收尾，避免一开始就进入收尾
LIVE_WRAP_UP_SHARE = 0.35  # 对外结论等有连接在等待的运行时限较短，留出约三分之一写完并提交
LIVE_FINAL_SHARE = 0.15  # 剩余时间不足此比例时已来不及再改一轮，提交标记为最后机会
MODEL_SILENCE_SECONDS = 180.0  # 一次模型请求持续没有任何输出的上限，超过则重发这一轮
# 结论复核的输入小、回复短，正常几秒内就有输出；总时限只有约一分钟，沿用上面的上限等于不重发，
# 一次卡住的请求会让整批用语漏核。
REVIEW_SILENCE_SECONDS = 15.0
# 主题综合总时限较短且没有连接逐字接收，模型卡住时尽早重发，不让一次卡顿耗尽整次运行。
TOPIC_SILENCE_SECONDS = 60.0
BACKGROUND_SKILLS = {"analysis-topic", "processing-plan"}  # 没有连接逐字接收、模型静默时可以重发的技能
REVIEW_SKILLS = {"claim-check", "conclusion-revision", "output-plan"}
MAX_TIMEOUT_RESENDS = 2
# 模型长时间没有写完一轮时，重发附带的说明。温度为 0，原样重发往往再次写出同样停不下来的内容，必须让请求有所不同。
RESEND_HINT = ("上一次回复长时间没有写完，已中止，其中的工具调用都没有执行。通常是一次写得过长或反复写了相同的条目。"
               "请换一种写法：只写结论需要的内容，不要逐行列举整张表，也不要重复条目；内容较多时分几次调用，每次只完成一部分。")
# 需要判断口径、规划步骤或查找错因的技能，只在规划与纠错的轮次思考；其余轮次照已定的做法执行，不思考。
# 未列入的技能输入明确、时限很短（用语核对、输出规划、结论修正），始终不思考；对外接口有连接在等待，同样不思考。
THINKING_SKILLS = {"rule-configuration", "processing-plan", "analysis-topic", "chain-recompute", "recompute", "arbitration",
                   "rule-polish", "rule-review", "operator-authoring", "operator-composition"}
MAX_THINKING_TURNS = 4  # 一次运行中思考的轮次上限，避免反复退回时每轮都思考而耗尽时限
FINAL_SUBMISSION_ARG = "platformFinalSubmission"
MAX_TOOL_TEXT_CHARS = 48_000
MAX_RESULT_BYTES = 128 * 1024
MAX_OVERFLOW_RETRIES = 2
OVERFLOW_SHRINK_RATIO = 0.6
ACTIVITY_BYTES = 1800
CONTEXT_WINDOW = 131_072
MAX_OUTPUT_TOKENS = 32_768  # 上下文预算中为回复预留的空间；单次回复的实际上限更低，见 config.yaml 的 max_tokens
KEEP_RECENT_RESULTS = 3
# 每一轮都会重发全部对话，轮次多时累计输入远大于窗口。对话超过预算的 SOFT_CONTEXT_SHARE 就开始省略较早的工具结果，
# 一次省到 SOFT_TRIM_SHARE，之后若干轮前缀不变，可以命中模型的前缀缓存。任务上下文与最近几条结果不在此时省略。
SOFT_CONTEXT_SHARE = 0.6
SOFT_TRIM_SHARE = 0.35
SOFT_KEEP_RECENT = 6
MIN_PRUNABLE_CHARS = 600

SKILL_LABELS = {
    "rule-configuration": "规则配置分析",
    "analysis-topic": "分析主题综合",
    "recompute": "独立重算核对",
    "arbitration": "争议仲裁",
    "rule-polish": "规则润色",
    "operator-authoring": "算子编写",
    "operator-composition": "算子组合",
    "rule-review": "规则独立复核",
    "output-plan": "输出规划",
    "claim-check": "比较用语核对",
    "chain-recompute": "独立重算",
    "processing-plan": "加工设计",
    "conclusion-revision": "结论修正",
}
SUBMIT_TOOLS = {
    "rule-configuration": "submit_unit_conclusion",
    "analysis-topic": "submit_topic_conclusion",
    "recompute": "submit_recomputation",
    "arbitration": "submit_verdicts",
    "rule-polish": "submit_polished_rules",
    "operator-authoring": "submit_operator",
    "operator-composition": "submit_composition",
    "rule-review": "submit_review",
    "output-plan": "submit_output_plan",
    "claim-check": "submit_claims",
    "chain-recompute": "submit_recompute",
    "processing-plan": "submit_processing_plan",
    "conclusion-revision": "submit_revision",
}
CONTEXT_TOOLS = {
    "rule-configuration": "get_unit_context",
    "analysis-topic": "get_topic_context",
    "recompute": "get_recompute_context",
    "arbitration": "get_arbitration_context",
    "rule-polish": "get_polish_context",
    "operator-authoring": "get_operator_request",
    "operator-composition": "get_composition_request",
    "rule-review": "get_review_request",
    "output-plan": "get_output_request",
    "claim-check": "get_claim_task",
    "chain-recompute": "get_unit_context",
    "processing-plan": "get_unit_context",
    "conclusion-revision": "get_revision_task",
}
CONTEXT_READ_TOOLS = {"get_claim_task", "get_revision_task", "get_polish_context", "get_operator_request", "get_composition_request", "get_review_request", "get_output_request", "get_unit_context", "get_unit_context_part", "get_group_findings", "get_topic_context", "get_unit_conclusion_detail"}
TOOL_LABELS = {
    "get_unit_context": "读取分析单元上下文",
    "declare_assertions": "声明规则断言",
    "compute": "精确计算",
    "query_dataset": "查询聚合数据",
    "search_operators": "检索可用算子",
    "request_operator": "请求开发算子",
    "submit_unit_conclusion": "提交单元结论",
    "get_unit_context_part": "分批读取单元上下文",
    "get_group_findings": "读取分组分析发现",
    "get_topic_context": "读取分析主题上下文",
    "get_unit_conclusions": "获取分析单元结论",
    "get_unit_conclusion_detail": "读取单元结论详情",
    "save_topic_section": "保存主题板块",
    "submit_topic_conclusion": "提交主题结论",
    "get_recompute_context": "读取独立重算任务",
    "run_sql": "执行只读 SQL",
    "record_recomputation": "保存重算结果",
    "get_arbitration_context": "读取仲裁任务",
    "submit_verdicts": "提交仲裁裁定",
    "submit_recomputation": "提交重算结果",
    "get_polish_context": "读取规则草稿与字段字典",
    "submit_polished_rules": "提交润色后的规则",
    "get_operator_request": "读取编写要求",
    "test_operator": "测试算子",
    "submit_operator": "提交算子",
    "get_composition_request": "读取组合要求",
    "test_composition": "逐步测试",
    "submit_composition": "提交组合算子",
    "get_review_request": "读取待复核的规则",
    "submit_review": "提交复核结果",
    "get_output_request": "读取规划材料",
    "submit_output_plan": "提交输出计划",
    "get_claim_task": "读取待核对的用语",
    "submit_claims": "提交可计算的声明",
    "submit_recompute": "提交独立重算",
    "run_processing_plan": "执行加工设计",
    "submit_processing_plan": "提交加工设计",
    "get_revision_task": "读取须修正的文字",
    "submit_revision": "提交修正后的文字",
}

# 工具 → 业务步骤。页面按步骤向业务人员显示进度，不依赖日志文字；未列出的工具不改变当前步骤。
TOOL_STEPS = {
    "run_processing_plan": "process",
    "declare_assertions": "process",
    "search_operators": "process",
    "request_operator": "process",
    "compute": "analyze",
    "query_dataset": "analyze",
    "test_operator": "test",
    "test_composition": "test",
    "save_topic_section": "write",
}


def tool_step(name: str) -> str:
    """工具对应的业务步骤：读取上下文为 read，提交为 submit，其余查 TOOL_STEPS。"""
    if name.startswith("get_"):
        return "read"
    if name.startswith("submit_"):
        return "submit"
    return TOOL_STEPS.get(name, "")


# 平台重试时通过 X-RuleHub-Pi-Feedback 传来的反馈代码 → 给模型的补充说明。
REPAIR_FEEDBACK = {
    "retry_turn_limit": "上次运行在允许的轮次内没有完成。请先快速读取上下文与核心汇总，尽早提交最小可校验的结论，避免反复修改。",
    "retry_validation": "上次提交的结论没有可输出的内容。请确保提交包含非空标题和至少一个有内容的板块。",
    "retry_timeout": "上次运行未在时限内完成。请精简查询步骤与推理，优先提交准确且可校验的结论。",
    "retry_stalled": "上次运行连续多轮没有得到新的结果。请不要重复相同的查询或加工；调用报错时按错误说明改写参数，不要原样重交。按 datasetRules 直接定位数据集，尽早提交准确且可校验的结论。",
    "retry_incomplete": "上次运行未提交最终结论。请简化流程，确保通过提交工具完成交付。",
    "retry_context_overflow": "上次运行的对话超出了模型上下文长度。请分批读取上下文（只读取当前要处理的规则或单元），查询时使用筛选、聚合与较小的 limit，读过的内容不要重复读取，尽早提交结论。",
}

STAGES = {"planning", "executing", "validating", "repairing", "reviewing", "retrying"}
_INLINE_HTML = re.compile(r"</?(?:span|strong|b|em|i|u|s|del|mark)\b[^>]*>", re.I)


class RunFailure(Exception):
    """运行失败：status/error/reason 直接作为 pi 兼容的错误体返回。"""

    def __init__(self, status: int, error: str, reason: str = "") -> None:
        super().__init__(f"{status} {error} {reason}".strip())
        self.status = status
        self.error = error
        self.reason = reason


@dataclass
class RunRequest:
    """一次 MCP 技能运行的输入，与 pi 的请求体字段一一对应。"""

    skill: str
    mcp_url: str
    token: str
    title: str = ""
    mode: str = "preview"
    notes: list[str] = field(default_factory=list)
    feedback: str = ""
    request_id: str = ""
    budget: float = 0.0  # 本次运行的时限（秒），由服务端填写；0 表示未知，不按剩余时间收尾
    disconnected: bool = False  # 平台已断开连接、不再需要结果；日志据此把取消与超时分开


@dataclass
class RunEvents:
    """运行过程的回调。均为可选：未设置时不产生对应输出。"""

    activity: Callable[[str, str, int, str], None] | None = None  # (stage, message, modelAttempt, step)
    delta: Callable[[dict[str, Any]], None] | None = None  # 结论结构化增量
    reset: Callable[[], None] | None = None  # 已流出的结论作废（提交被退回）


# ---------------------------------------------------------------------------
# 文本工具
# ---------------------------------------------------------------------------


def clip_activity(text: str, keep: str = "head", limit: int = ACTIVITY_BYTES) -> str:
    """去掉行内 HTML 与多余空白，按 UTF-8 字节截断，保留开头或结尾。"""
    clean = re.sub(r"\s+", " ", _INLINE_HTML.sub("", text)).strip()
    if len(clean.encode()) <= limit:
        return clean
    budget = limit - len("…".encode())
    chars = clean if keep == "head" else clean[::-1]
    out, used = [], 0
    for ch in chars:
        used += len(ch.encode())
        if used > budget:
            break
        out.append(ch)
    kept = "".join(out)
    return kept + "…" if keep == "head" else "…" + kept[::-1]


def summarize_args(args: Any) -> str:
    """把工具参数压缩成一行摘要，供进度日志和裁剪占位符使用。"""
    if not isinstance(args, dict):
        return ""

    def value(v: Any) -> str:
        if isinstance(v, str):
            plain = re.sub(r"\s+", " ", _INLINE_HTML.sub("", v)).strip()
            return f"{plain[:60]}…（{len(plain)} 字）" if len(plain) > 80 else plain
        if isinstance(v, list):
            if v and all(isinstance(i, str) for i in v):
                more = f" 等 {len(v)} 项" if len(v) > 3 else ""
                return "[" + "、".join(value(i) for i in v[:3]) + more + "]"
            return f"{len(v)} 项"
        if isinstance(v, dict):
            return "{" + "、".join(list(v)[:4]) + "}"
        return json.dumps(v, ensure_ascii=False) if isinstance(v, bool) or v is None else str(v)

    return "；".join(f"{k}={value(v)}" for k, v in args.items())


def truncate_tool_text(text: str) -> str:
    """单次工具结果的字符上限，超出部分提示缩小查询。"""
    if len(text) <= MAX_TOOL_TEXT_CHARS:
        return text
    return text[:MAX_TOOL_TEXT_CHARS] + "…（结果过长已截断，请缩小查询范围或增加筛选/聚合条件）"


def _rejection_feedback(payload: Any, fallback: str) -> str:
    """提取平台退回提交时的反馈说明。"""
    if isinstance(payload, dict):
        parts = []
        if isinstance(payload.get("feedback"), str) and payload["feedback"].strip():
            parts.append(payload["feedback"].strip())
        if isinstance(payload.get("errors"), list):
            # 平台常把同一段说明同时放在 feedback 与 errors；只补充说明中没有的条目，避免原文重复一遍。
            errs = [e.strip() for e in payload["errors"] if isinstance(e, str) and e.strip() and not any(e.strip() in p for p in parts)]
            if errs:
                parts.append("；".join(errs))
        if not parts and isinstance(payload.get("message"), str) and payload["message"].strip():
            parts.append(payload["message"].strip())
        if parts:
            return "：".join(parts)
    return fallback.strip() or "提交的结论没有可输出的内容，请补全后重新提交。"


def extract_accepted(result) -> tuple[bool, Any]:
    """解析提交工具的结果：返回 (True, 结论) 或 (False, 退回反馈)。与原 pi 的 extractAcceptedConclusion 相同。"""
    parsed = result.structured
    if parsed is None:
        text = result.text.strip()
        if text.startswith("{") or text.startswith("["):
            try:
                parsed = json.loads(text)
            except ValueError:
                parsed = None
    if result.is_error:
        return False, _rejection_feedback(parsed, result.text)
    if isinstance(parsed, dict):
        if parsed.get("accepted") is False:
            return False, _rejection_feedback(parsed, result.text)
        if parsed.get("accepted") is True:
            for key in ("conclusion", "report", "result"):
                if isinstance(parsed.get(key), dict):
                    return True, parsed[key]
            return False, "平台返回 accepted=true 但缺少有效的 conclusion 结构。"
        if isinstance(parsed.get("title"), str) and isinstance(parsed.get("sections"), list):
            return True, parsed
    return False, _rejection_feedback(parsed, result.text)


def _json_object(text: str) -> Any:
    """工具只返回文字时尝试解析为 JSON 对象，失败返回 None。"""
    try:
        value = json.loads(text) if text.lstrip().startswith("{") else None
    except ValueError:
        return None
    return value if isinstance(value, dict) else None


def _message_text(message: Any) -> str:
    """ToolMessage 等消息的纯文本内容。"""
    content = getattr(message, "content", "")
    if isinstance(content, str):
        return content
    return "".join(part.get("text", "") for part in content if isinstance(part, dict))


def prune_tool_results(messages: list, budget: int, pinned: set[str], kept: set[str], call_args: dict[str, Any],
                       dropped: set[str] | None = None) -> tuple[list, int, int]:
    """对话过长时把较早的工具结果替换为占位符，返回 (消息列表, 估算 token 数, 替换条数)。不修改传入的消息对象。

    分两级：超过预算的 SOFT_CONTEXT_SHARE 时，只省略较早的普通结果；仍超过预算时，再依次省略其余普通结果与上下文读取，
    最近 3 条与提交结果始终不动。dropped 保存已省略的调用编号，使各轮省略的内容一致；不传时只按预算处理。
    """
    out, tokens, pruned = list(messages), 0, 0
    if dropped is not None:
        out, tokens, pruned = _omit_results(out, 0, pinned | kept, call_args, 0, only=dropped)
        if tokens > budget * SOFT_CONTEXT_SHARE:
            out, tokens, more = _omit_results(out, int(budget * SOFT_TRIM_SHARE), pinned | kept, call_args, SOFT_KEEP_RECENT, dropped=dropped)
            pruned += more
    for skipped in (pinned | kept, kept):
        out, tokens, more = _omit_results(out, budget, skipped, call_args, KEEP_RECENT_RESULTS, dropped=dropped)
        pruned += more
    return out, tokens, pruned


def _omit_results(messages: list, budget: int, skipped: set[str], call_args: dict[str, Any], keep: int,
                  only: set[str] | None = None, dropped: set[str] | None = None) -> tuple[list, int, int]:
    """从最早的工具结果开始替换，直到不超过 budget。skipped 是不替换的工具，keep 是保留的最近条数。

    only 限定只替换这些调用编号；本次替换的编号写入 dropped。已经是占位符的结果很短，不会重复替换。
    """
    sizes = [count_tokens_approximately([m]) for m in messages]
    tokens = sum(sizes)
    results = [i for i, m in enumerate(messages) if isinstance(m, ToolMessage)]
    protected = set(results[-keep:]) if keep else set()
    out = list(messages)
    pruned = 0
    for i in results:
        if tokens <= budget:
            break
        message = out[i]
        name = message.name or ""
        if i in protected or name in skipped or only is not None and message.tool_call_id not in only:
            continue
        length = len(_message_text(message))
        if length < MIN_PRUNABLE_CHARS or getattr(message, "additional_kwargs", {}).get("omitted"):
            continue
        args = summarize_args(call_args.get(message.tool_call_id))
        placeholder = message.model_copy(update={"additional_kwargs": {**message.additional_kwargs, "omitted": True}, "content": (
            f"[为控制上下文长度，已省略这次「{name}」调用的较早结果（约 {length} 字符）"
            f"{'；调用参数：' + args if args else ''}。数据仍保存在平台，需要时请用相同工具重新读取"
            "（加工结果集可按编号用 query_dataset 查询），不要凭记忆引用其中的数字。]")})
        out[i] = placeholder
        size = count_tokens_approximately([placeholder])
        tokens += size - sizes[i]
        sizes[i] = size
        pruned += 1
        if dropped is not None:
            dropped.add(message.tool_call_id)
    return out, tokens, pruned


def _is_context_overflow(exc: Exception) -> bool:
    """模型网关返回的上下文超长错误。"""
    text = str(exc).lower()
    return any(k in text for k in ("context length", "context_length", "maximum context", "too many tokens", "prompt is too long", "context window"))


def _is_model_timeout(exc: Exception) -> bool:
    """模型请求超时：连接层读取超时，或持续没有输出（见 _call_model）。"""
    return isinstance(exc, (httpx.TimeoutException, openai.APITimeoutError, TimeoutError))


class ModelGiveUp(Exception):
    """本次模型请求不应再重试：时限不允许，或上下文已无法再缩减。DeerFlow 把未知类型的错误视为不可重试。"""


def _is_provider_rejection(error: dict[str, Any]) -> bool:
    """按 DeerFlow 的错误分类判断网关是否明确拒绝：鉴权、额度、参数错误等，重跑也不会成功。"""
    status = error.get("error_status_code")
    return error.get("error_reason") in ("auth", "quota") or (
        error.get("error_reason") == "generic" and isinstance(status, int) and 400 <= status < 500)


@lru_cache(maxsize=1)
def _model_guard():
    """DeerFlow 的模型错误处理：分类、退避重试、熔断与备用模型，参数取自 config.yaml。

    熔断按连续失败计数，因此整个进程共用一个实例；备用模型的切换状态保存在各次运行的 context 中，互不影响。
    """
    from deerflow.config import get_app_config
    from deerflow.models.fallbacks import resolve_model_fallbacks

    config = get_app_config()
    name = config.models[0].name
    return LLMErrorHandlingMiddleware(app_config=config, primary_model_name=name,
                                      fallback_models=resolve_model_fallbacks(name, app_config=config))


# ---------------------------------------------------------------------------
# 运行状态与中间件
# ---------------------------------------------------------------------------


class RunState:
    """一次运行的计数器与输出。中间件、工具执行与流式处理共享同一个实例。"""

    def __init__(self, req: RunRequest, events: RunEvents, client: McpClient, tools: list[McpTool]) -> None:
        self.req = req
        self.events = events
        self.client = client
        self.submit_tool = self._pick(SUBMIT_TOOLS[req.skill], "submit_", tools, required=True)
        self.context_tool = self._pick(CONTEXT_TOOLS[req.skill], "get_", tools, required=False)
        self.labels = {t.name: TOOL_LABELS.get(t.name, t.name) for t in tools}
        self.stage = "planning"
        self.turns = 0
        self.tool_calls = 0
        self.tool_seconds = 0.0  # 等待平台工具的合计时间；运行总时间减去它，大致就是模型用时
        self.submissions = 0
        self.rejected = 0
        self.tool_errors = 0
        self.last_rejection = ""  # 最近一次退回的原因，运行失败时写入日志便于定位
        self.last_feedback, self.same_rejections = "", 0  # 最近一次退回的完整原因，及它连续出现的次数
        self.trace: list[str] = []  # 工具调用轨迹：名称，出错时附原因摘要；只写入运行日志，用于定位多余的往返
        self.text_only_turns = 0
        self.context_loaded = False
        self.completed: dict[str, Any] | None = None
        self.failure = "incomplete"
        self.mcp_fatal: McpError | None = None
        self.entries = 0
        self.designed = False  # 是否已把加工设计交给平台执行
        self.failed_calls: dict[str, int] = {}
        self.seen_errors: set[tuple[str, str]] = set()  # 出现过的（工具, 错误）
        self.seen_calls: set[str] = set()  # 成功过的调用（工具与参数）
        self.turn_fresh = False  # 本轮是否有新的成功调用、新的错误或提交
        self.turn_repeated_error = False  # 本轮是否再次出现已有的错误
        self.repeat_error_turns = 0  # 已连续多少轮只有重复的错误
        self.same_results: dict[str, tuple[str, int]] = {}  # 调用参数 → (上次结果, 连续得到相同结果的次数)
        self.call_args: dict[str, Any] = {}
        self.budget_tokens = 10**9
        self.pruned = 0
        self.dropped: set[str] = set()  # 已从发送内容中省略结果的调用编号
        self.overflow_retries = 0
        self.thinking = False  # 本轮是否思考
        self.thinking_turns = 0  # 已思考的轮次数
        self.rethink = False  # 上一轮被退回、核验未通过或重复报错，下一轮需要查找原因
        self.stray_reasoning = 0  # 未要求思考的轮次中仍出现的思考 token
        self.reconnects = 0  # 模型请求失败后重发的次数
        self.attempts = 0  # 当前轮已向模型发出的请求数
        self.timeouts = 0  # 当前轮模型超时的次数
        self.streamed = False
        self.started = time.monotonic()
        # 编排预览在后台执行，偶尔变慢仍能得出结论，因此按进展而不是轮次停止；其他技能沿用原有轮次上限。
        self.patient = req.skill == "rule-configuration" and req.mode == "preview"
        # 允许模型静默的时长，0 表示不监视：对外接口等运行超时直接上报。
        self.silence = (MODEL_SILENCE_SECONDS if self.patient else REVIEW_SILENCE_SECONDS if req.skill in REVIEW_SKILLS
                        else TOPIC_SILENCE_SECONDS if req.skill in BACKGROUND_SKILLS else 0.0)
        self.progress_turn = 0  # 最近一次得到新结果的轮次
        self.seen_results: set[int] = set()  # 已得到过的结果，用于识别换了参数但没有新信息的调用
        self.drafted = False  # 是否已开始分板块保存结论
        self.wrap_up_sent: set[str] = set()  # 已提示过的收尾原因，每种只提示一次
        self.last_output = self.started  # 模型最近一次输出内容的时刻
        self.writing = ""  # 本次请求中模型已开始写的内容：工具名称或「说明文字」，空值表示还没有任何输出
        # cached 为网关前缀缓存命中的输入，reasoning 为输出中的隐藏思考；网关不提供明细时为 0。
        self.tokens = {"input": 0, "cached": 0, "output": 0, "reasoning": 0}
        self.written: dict[str, int] = {}  # 各工具参数累计写出的字数，用于看清输出花在哪一步
        # 同一轮的多个工具调用按模型给出的顺序逐个执行（与 pi 的 sequential 一致）：
        # 加工结果集编号 p1、p2… 按调用顺序分配，模型引用时不会错位，平台侧状态也不会并发修改。
        self.tool_lock = asyncio.Lock()

    @staticmethod
    def _pick(preferred: str, prefix: str, tools: list[McpTool], *, required: bool) -> str:
        """优先使用约定名称的工具，否则退回同前缀的第一个。"""
        names = [t.name for t in tools]
        if preferred in names:
            return preferred
        fallback = next((n for n in names if n.startswith(prefix)), None)
        if fallback:
            return fallback
        if required:
            raise McpError(f"MCP server did not expose a {prefix}* tool", "missing_submit_tool")
        return names[0] if names else preferred

    def log(self, message: str, stage: str | None = None, attempt: int = 0, step: str = "") -> None:
        """写一条进度日志（仅在调用方要求进度流时）。step 为业务步骤，空值表示沿用当前步骤。"""
        at = stage or self.stage
        if not self.events.activity or not message or at not in STAGES:
            return
        self.events.activity(at, clip_activity(message), attempt, step)

    def reset_stream(self) -> None:
        """已流出的结论作废：通知调用方暂停实时片段，最终消息补发完整答案。"""
        if self.streamed:
            self.streamed = False
            if self.events.reset:
                self.events.reset()

    def turn_limit(self) -> int:
        """当前轮次上限：编排预览只防失控；其他技能每次被退回追加修复轮次，总量有上限。"""
        if self.patient:
            return RUNAWAY_TURNS
        return MAX_TURNS + min(self.rejected * REPAIR_TURNS_PER_REJECTION, MAX_REPAIR_TURNS)

    def query_check(self) -> bool:
        """撰写结论的运行查询多轮仍未动笔，本轮应提醒收敛。编排预览按进展停止，不在此列。"""
        return (not self.patient and self.req.skill in WRITING_SKILLS and not self.submissions and not self.drafted
                and self.turns in QUERY_CHECK_TURNS)

    def withheld(self, name: str) -> bool:
        """最后几轮仍未提交时，该工具是否已停用：先停用读取与查询，最后一轮只留提交。被退回后可再查询，用于补齐依据。"""
        left = self.turn_limit() - self.turns  # 本轮之后还剩几轮
        if self.patient or self.req.skill not in WRITING_SKILLS or self.submissions or left >= CLOSED_TURNS or name == self.submit_tool:
            return False
        return left <= 0 or name.startswith(("get_", "query_"))

    def plan_thinking(self) -> bool:
        """决定本轮是否思考：首轮规划，以及需要查找错因的轮次。

        时间不多、达到轮次上限，或上次尝试已超时的重试不再思考，优先保证交付。
        """
        wanted = self.turns == 1 or self.rethink
        self.rethink = False
        self.thinking = (wanted and thinking_mode() == "selective" and self.req.skill in THINKING_SKILLS
                         and self.req.mode != "service" and self.req.feedback != REPAIR_FEEDBACK["retry_timeout"]
                         and self.thinking_turns < MAX_THINKING_TURNS and not self.short_of_time())
        self.thinking_turns += self.thinking
        return self.thinking

    def remaining(self) -> float:
        """本次运行剩余的秒数；时限未知时为无穷大。"""
        return self.started + self.req.budget - time.monotonic() if self.req.budget > 0 else float("inf")

    def short_of_time(self) -> bool:
        """剩余时间是否只够收尾。"""
        # 监视静默的运行须为重发留出时间，沿用原比例。
        share = WRAP_UP_SHARE if self.silence and self.req.skill != "analysis-topic" else LIVE_WRAP_UP_SHARE
        return self.remaining() <= min(WRAP_UP_SECONDS, self.req.budget * share)

    def out_of_time(self) -> bool:
        """剩余时间是否已不够退回后再修改一轮，只用于时限较短的运行。"""
        return self.remaining() <= self.req.budget * LIVE_FINAL_SHARE

    def idle_turns(self) -> int:
        """已连续多少轮没有得到新的有效结果。"""
        return self.turns - self.progress_turn

    def note_progress(self, name: str, text: str) -> None:
        """得到从未出现过的结果才算进展；重复查询与内容相同的退回不算。"""
        key = hash((name, text))
        if key not in self.seen_results:
            self.seen_results.add(key)
            self.progress_turn = self.turns

    def closing(self) -> bool:
        """编排预览是否已到收尾阶段：时间不多、即将因没有进展而停止，或接近失控上限。"""
        return (self.short_of_time() or self.idle_turns() >= STALL_TURNS - STALL_WARNING_TURNS
                or self.turns >= RUNAWAY_TURNS - WRAP_UP_TURNS)

    def note_outcome(self, name: str, args: Any, error: str = "") -> None:
        """记下一次调用是否带来新内容，供 settle_turn 判断本轮是否在重复报错。

        错误按原文比较：只改名称等无关参数而错误不变，仍算重复；真正改写过的参数通常得到不同的错误（如字数变化）。
        成功的调用只要参数没有用过就算新内容，保存类工具的回执相同也不会误判。
        """
        if error:
            if (name, error) in self.seen_errors:
                self.turn_repeated_error = True
            else:
                self.seen_errors.add((name, error))
                self.turn_fresh = True
            return
        key = name + "\0" + json.dumps(args, ensure_ascii=False, sort_keys=True, default=str)
        if key not in self.seen_calls:
            self.seen_calls.add(key)
            self.turn_fresh = True

    def settle_turn(self) -> None:
        """在下一次请求模型前结算上一轮。按轮计数：同一轮的多个调用发出时，模型还没有看到错误。"""
        if self.turn_fresh:
            self.repeat_error_turns = 0
        elif self.turn_repeated_error:
            self.repeat_error_turns += 1
            self.rethink = True
        self.turn_fresh = self.turn_repeated_error = False

    def record(self, name: str, error: str = "") -> None:
        """记录一次工具调用。轨迹有上限，错误只留开头。"""
        if len(self.trace) < 60:
            self.trace.append(f"{name}✗{clip_activity(error, 'head', 240)}" if error else name)

    def repeat_notice(self, name: str, args: Any, failed: bool, result: str = "") -> str:
        """同一参数连续失败第三次起提示换参数或换方式；同一参数第二次得到完全相同的结果时提示不要再重复。"""
        key = name + "\0" + json.dumps(args, ensure_ascii=False, sort_keys=True, default=str)
        if not failed:
            self.failed_calls.pop(key, None)
            previous, count = self.same_results.get(key, ("", 0))
            count = count + 1 if count and previous == result else 1
            self.same_results[key] = (result, count)
            if count < 2:
                return ""
            return (f"\n\n注意：这是第 {count} 次用完全相同的参数调用，结果没有变化。不要再重复这次调用，"
                    "请直接使用已有结果进入下一步；若仍有问题未解决，请改变做法。")
        count = self.failed_calls.get(key, 0) + 1
        self.failed_calls[key] = count
        if count < 3:
            return ""
        return (f"\n\n注意：这是第 {count} 次用完全相同的参数调用并得到同样的错误。不要原样重试：请按错误信息修改参数"
                "（例如改用错误中列出的可用字段，或换用包含所需字段的数据集），或换一种加工方式。")


class RuleHubRunMiddleware(AgentMiddleware):
    """Rule Hub 的运行规则：轮次、提交门禁、催促、上下文预算与工具执行。"""

    def __init__(self, run: RunState) -> None:
        super().__init__()
        self.run = run

    @hook_config(can_jump_to=["end"])
    async def abefore_model(self, state, runtime) -> dict[str, Any] | None:
        """每次请求模型前：已完成或超限则结束；临近上限时插入收尾提示。"""
        run = self.run
        if run.completed is not None or run.mcp_fatal is not None:
            return {"jump_to": "end"}
        if run.submissions >= MAX_SUBMISSIONS:
            run.failure = "validation_limit"
            return {"jump_to": "end"}
        limit = run.turn_limit()
        if run.turns >= limit:
            run.failure = "turn_limit"
            return {"jump_to": "end"}
        if run.patient and run.idle_turns() >= STALL_TURNS:
            run.log(f"连续 {STALL_TURNS} 轮没有得到新的结果，停止本次运行。", "executing")
            run.failure = "stalled"
            return {"jump_to": "end"}
        run.settle_turn()
        if run.repeat_error_turns >= REPEAT_ERROR_TURNS:
            run.log("模型反复提交同样被拒绝的调用，停止本次运行。", "executing")
            run.failure = "stalled"
            return {"jump_to": "end"}
        steer = self._patient_steer() if run.patient else None
        run.turns += 1
        run.attempts = run.timeouts = 0
        if run.patient:
            pass
        elif run.req.skill == "recompute" and run.turns == limit - WRAP_UP_TURNS:
            run.log(f"剩余 {WRAP_UP_TURNS} 轮，提示保存已算出的结果并结束。", "executing")
            steer = (f"只剩 {WRAP_UP_TURNS} 轮：请立即停止探查，用 record_recomputation 保存所有已能写出 SQL 的编号，"
                     f"其余编号填写 unresolved 说明原因，然后调用 {run.submit_tool} 结束。")
        elif run.req.skill != "recompute" and run.submissions == 0 and run.turns == limit - WRAP_UP_TURNS:
            run.log(f"剩余 {WRAP_UP_TURNS} 轮仍未提交，提示用已有结果提交。", "executing")
            steer = f"只剩 {WRAP_UP_TURNS} 轮且尚未提交：{self._finish_hint()}"
        elif run.query_check():
            run.log(f"已进行 {run.turns} 轮仍未提交，提示一次查齐后撰写。", "executing")
            steer = (f"已进行 {run.turns} 轮，还没有提交。请先对照设计思路列出结论仍缺少的数字：已经够用时现在就撰写并调用 {run.submit_tool} 提交；"
                     "确有缺少时，在这一轮同时发出全部查询，几十行的结果一次查整表，计算集中成一次 compute，不要按对象逐个查或逐个算，也不要重复核对已取得的内容，下一轮就提交。")
        # 时限先于轮次用完时，此前的查询与分析会全部作废，因此时间不多也要提示提交。
        if not run.patient and not steer and not run.submissions and run.short_of_time() and "time" not in run.wrap_up_sent:
            run.wrap_up_sent.add("time")
            run.log("剩余时间不多仍未提交，提示用已有结果提交。", "executing")
            steer = f"剩余时间不多且尚未提交：{self._finish_hint()}"
        if not steer and "run_processing_plan" in run.labels and not run.designed and run.turns > EXPLORE_TURNS and "explore" not in run.wrap_up_sent:
            run.wrap_up_sent.add("explore")
            run.log("多轮查询后仍未交出加工设计，提示立即交出。", "executing")
            steer = ("已查询多轮，但还没有交出加工设计。字段、样例行与适用规则都在 get_unit_context 中，请停止继续查询，现在就用 run_processing_plan "
                     "一次交出覆盖全部类与规则的步骤；不确定的取值可在返回的抽样中核对，再修正有误的步骤。")
        if not steer and run.repeat_error_turns == REPEAT_ERROR_WARNING:
            run.log("同样的错误连续出现，提示换一种做法。", "repairing")
            steer = ("最近几轮的调用得到的都是同样的错误，再次提交不会有不同结果，继续重复将终止运行。请先对照错误说明找出被拒绝的那一步，"
                     "改写后再调用：一次提交的项数超过上限时，删去结论不会写到的项，其余分成几次提交；过长的计算拆成多个步骤并引用中间字段，需要文字结果时用 cases + default，或换用其他算子。"
                     f"其余已完成的内容不要重做；确实无法实现的部分先放下，完成其他部分后调用 {run.submit_tool}。")
        thinking = run.plan_thinking()
        run.log(f"第 {run.turns} 轮：已向模型发出请求，{'本轮先思考，' if thinking else ''}等待回复。")
        return {"messages": [HumanMessage(steer)]} if steer else None

    def _patient_steer(self) -> str | None:
        """编排预览进入收尾阶段时，每种原因提示一次：用已有结果提交，而不是等到时限切断后什么都没有。"""
        run = self.run
        if run.submissions:
            return None
        if not run.closing():
            return None
        cause = "剩余时间不多" if run.short_of_time() else "已连续多轮没有得到新的结果" if run.idle_turns() >= STALL_TURNS - STALL_WARNING_TURNS else "对话轮次即将用完"
        if cause in run.wrap_up_sent:
            return None
        run.wrap_up_sent.add(cause)
        run.log(f"{cause}，提示用已有结果提交。", "executing")
        return f"{cause}且尚未提交：{self._finish_hint()}"

    def _finish_hint(self) -> str:
        """收尾时应当做什么：设计加工的会话交出步骤并提交，撰写与其他会话依据已取得的内容提交。"""
        submit = self.run.submit_tool
        if "run_processing_plan" in self.run.labels:
            return (f"请停止查询与反复调整，把还缺少的规则在一轮内用 run_processing_plan 补齐，然后立即调用 {submit} 提交。"
                    "仍未通过的核对项由平台标注，不必继续返工。")
        return f"请停止继续查询，立即依据已取得的内容调用 {submit} 提交；没有取得依据的内容不要写。"

    async def _call_model(self, handler, request):
        """请求一次模型。编排预览、主题综合与结论复核另外监视输出，静默过久时中止。

        静默不等于网关没有响应：网关把工具参数攒到写完才一次返回，模型在参数中停不下来时同样看不到增量，
        因此超时信息注明已开始写的内容，便于区分两种情形。
        """
        run = self.run
        if not run.silence:
            return await handler(request)
        run.last_output = time.monotonic()
        run.writing = ""
        task = asyncio.ensure_future(handler(request))
        try:
            while True:
                wait = run.last_output + run.silence - time.monotonic()
                if wait <= 0:
                    raise TimeoutError(f"model output stalled for {run.silence:.0f}s while writing {run.writing}" if run.writing
                                       else f"model produced no output for {run.silence:.0f}s")
                done, _ = await asyncio.wait({task}, timeout=wait)
                if done:
                    return task.result()
        finally:
            # 静默超时或整次运行被取消时，不留下仍在等待的请求。
            if not task.done():
                task.cancel()
                await asyncio.gather(task, return_exceptions=True)

    @hook_config(can_jump_to=["model", "end"])
    async def aafter_model(self, state, runtime) -> dict[str, Any] | None:
        """模型只写了说明文字（或输出不完整）时催促它调用工具，而不是让运行就此结束。

        输出达到上限、传输中断或被安全策略截停时，DeerFlow 的两个收尾中间件已先去掉参数可能残缺的工具调用并留下标记。
        """
        run = self.run
        messages = state.get("messages") or []
        last = messages[-1] if messages else None
        if not isinstance(last, AIMessage):
            return None
        extra = last.additional_kwargs or {}
        if extra.get("deerflow_error_fallback"):
            return self._model_failed(extra)
        usage_meta = last.usage_metadata or {}
        run.tokens["input"] += usage_meta.get("input_tokens", 0)
        run.tokens["output"] += usage_meta.get("output_tokens", 0)
        run.tokens["cached"] += (usage_meta.get("input_token_details") or {}).get("cache_read") or 0
        reasoning = (usage_meta.get("output_token_details") or {}).get("reasoning") or 0
        run.tokens["reasoning"] += reasoning
        run.stray_reasoning += 0 if run.thinking else reasoning
        for call in last.tool_calls or []:
            size = len(json.dumps(call.get("args") or {}, ensure_ascii=False))
            run.written[call["name"]] = run.written.get(call["name"], 0) + size
        if last.tool_calls:
            run.text_only_turns = 0
            return None
        if run.completed is not None:
            return {"jump_to": "end"}
        cause, hint = "", ""
        if SAFETY_TERMINATION_MARKER in extra:
            cause, hint = "被模型服务的安全策略截停", "上一轮被模型服务的安全策略截停，请只使用业务用语与已取得的数据，换一种写法。"
        elif (cut := extra.get(MODEL_LENGTH_TERMINATION_MARKER)) and cut.get("detector") == StreamTruncatedToolCallDetector.name:
            cause, hint = "传输中断，工具参数不完整", "上一轮的回复在传输中中断，工具没有执行，请重新完整调用。"
        elif cut:
            cause, hint = "已达单轮输出上限", "上一轮超出输出长度，请精简内容并保持工具参数完整。"
        if cause:
            # 已流出的半截结论不会被提交，通知调用方作废。
            run.reset_stream()
        run.log(f"第 {run.turns} 轮未产生可执行的工具调用（{cause or '只有说明文字'}，输出 {usage_meta.get('output_tokens', 0)} tokens）。",
                "executing" if run.stage == "completed" else run.stage)
        next_tool = run.submit_tool if run.context_loaded else run.context_tool
        run.text_only_turns += 1
        text = (f"{hint}不要只输出说明文字，请立即调用 {next_tool} 推进或提交可校验的结论。" if run.text_only_turns >= 2
                else f"{hint}请继续当前任务并调用 {next_tool}，结果以工具提交为准。")
        # 无法解析的工具调用同样不会执行，去掉后换成催促消息重新请求模型。
        update: list[Any] = [last.model_copy(update={"invalid_tool_calls": []})] if last.invalid_tool_calls else []
        return {"messages": update + [HumanMessage(text)], "jump_to": "model"}

    def _model_failed(self, error: dict[str, Any]) -> dict[str, Any]:
        """DeerFlow 重试后仍失败时返回一条带错误标记的回复，这里据此记下失败原因并结束运行。"""
        run = self.run
        if error.get("error_type") != ModelGiveUp.__name__:  # 主动放弃时已记下原因
            run.failure = "provider_rejected" if _is_provider_rejection(error) else "model_stopped"
        log.warning("model call failed requestId=%s skill=%s turn=%d attempts=%d reason=%s status=%s error=%s detail=%s",
                    run.req.request_id, run.req.skill, run.turns, run.attempts, error.get("error_reason"),
                    error.get("error_status_code"), error.get("error_type"), str(error.get("error_detail"))[:300])
        return {"jump_to": "end"}

    def _give_up(self, reason: str, exc: Exception) -> ModelGiveUp:
        """记下失败原因，返回让 DeerFlow 停止重试的异常。"""
        self.run.failure = reason
        return ModelGiveUp(f"{type(exc).__name__}: {str(exc)[:200]}")

    async def awrap_model_call(self, request, handler):
        """发出一次模型请求：按上下文预算裁剪较早的工具结果，网关报告超长时收紧预算重发，最多两次。

        本方法位于 DeerFlow 错误处理的内层。连接中断、限流与服务异常交由外层重试，每次重试重新进入这里，
        已完成的查数、加工与对话都在 messages 中，不会重复执行。上下文超长必须在这里处理：
        外层会从最早的消息删起，可能丢掉必须保留的任务上下文。
        """
        run = self.run
        if run.attempts:
            run.reconnects += 1
            run.log(f"第 {run.turns} 轮重新向模型发送请求（第 {run.attempts} 次重发）。", "retrying")
        run.attempts += 1
        # 每次请求单独指定，切换到备用模型时同样有效；思考时超时的重发改为不思考，免得再次耗尽时间。
        if isinstance(request.model, RuleHubChatOpenAI):
            request = request.override(model=request.model.with_thinking(run.thinking and not run.timeouts))
        # 收尾阶段不再声明已停用的工具，模型只能撰写与提交。
        if any(run.withheld(name) for name in run.labels):
            request = request.override(tools=[t for t in request.tools if not run.withheld(t.name)])
        pinned = {run.context_tool, *CONTEXT_READ_TOOLS}
        kept = {run.submit_tool}
        messages, _, pruned = prune_tool_results(list(request.messages), run.budget_tokens, pinned, kept, run.call_args, run.dropped)
        if pruned > run.pruned:
            run.log(f"对话内容较长，已省略 {pruned} 条较早的工具结果（数据仍可重新读取）。", "executing")
            run.pruned = pruned
        while True:
            try:
                # 说明只加在这次请求中，不写入对话，后续轮次不受影响。
                sending = messages + [HumanMessage(RESEND_HINT)] if run.timeouts else messages
                return await self._call_model(handler, request.override(messages=sending))
            except Exception as exc:
                # 失败前已流出的半截内容作废，由重发的完整回复取代。
                run.reset_stream()
                if not _is_context_overflow(exc):
                    failure = self._retryable(exc)
                    if failure is exc:
                        raise
                    raise failure from exc
                sent = count_tokens_approximately(messages)
                run.budget_tokens = min(run.budget_tokens, int(sent * OVERFLOW_SHRINK_RATIO))
                if run.overflow_retries >= MAX_OVERFLOW_RETRIES:
                    raise self._give_up("context_overflow", exc) from exc
                messages, tokens, pruned = prune_tool_results(list(request.messages), run.budget_tokens, pinned, kept, run.call_args, run.dropped)
                if tokens >= sent:
                    raise self._give_up("context_overflow", exc) from exc
                run.overflow_retries += 1
                run.pruned = max(run.pruned, pruned)
                run.log(f"第 {run.turns} 轮请求超出模型上下文长度，已省略 {pruned} 条较早的工具结果后重新发送。", "retrying")

    def _retryable(self, exc: Exception) -> Exception:
        """返回交给 DeerFlow 的异常：时限允许时由它判断是否重试，否则改为 ModelGiveUp 立即结束。"""
        run = self.run
        if _is_model_timeout(exc):
            # 只有监视输出的运行（编排预览、结论复核、主题综合）会重发；对外接口再等一次可能耗尽时限，直接上报。
            if not run.silence or run.timeouts >= MAX_TIMEOUT_RESENDS or run.short_of_time():
                return self._give_up("model_stopped", exc)
            run.timeouts += 1
            run.log(f"第 {run.turns} 轮模型长时间没有回复。", "retrying")
            # 统一为同一种超时，使连接层超时与静默超时的重发次数一致。
            return TimeoutError(str(exc) or "model timed out")
        wait = _extract_retry_after_ms(exc)
        if wait is not None and wait / 1000 >= run.remaining():
            # 网关要求等待的时间超过剩余时限，等下去只会占住调用方直到超时。
            return self._give_up("model_stopped", exc)
        return exc

    async def awrap_tool_call(self, request, handler):
        """执行一次 MCP 工具调用（不经过 LangChain 工具本体）。同一轮的调用按顺序逐个执行。"""
        async with self.run.tool_lock:
            return await self._call_tool(request)

    async def _call_tool(self, request):
        """提交门禁、最后机会标记、MCP 调用、结果解析与日志。"""
        run = self.run
        call = request.tool_call
        name, call_id, args = call["name"], call["id"], call.get("args") or {}
        run.call_args[call_id] = args
        label = run.labels.get(name, name)
        is_submit = name == run.submit_tool

        def reply(text: str, error: bool = False) -> ToolMessage:
            if error:
                run.tool_errors += 1
            return ToolMessage(content=text, tool_call_id=call_id, name=name, status="error" if error else "success")

        if is_submit:
            blocked = self._gate_submit(request.state, call_id)
            if blocked:
                return reply(blocked, True)
        elif run.withheld(name):
            # 声明中已去掉的工具仍可能被照着前文调用，同样不执行。
            return reply(f"剩余轮次只够撰写，已停止{label}。请立即依据已取得的内容调用 {run.submit_tool} 提交；没有取得依据的内容不要写。", True)
        run.tool_calls += 1
        run.drafted = run.drafted or name.startswith("save_")
        if is_submit:
            run.submissions += 1
            run.stage = "validating"
            run.log(f"第 {run.submissions} 次提交「{label}」。", "validating", step="submit")
            last_chance = run.submissions >= MAX_SUBMISSIONS or (run.closing() if run.patient else
                           run.out_of_time() or run.turns >= MAX_TURNS + min((run.rejected + 1) * REPAIR_TURNS_PER_REJECTION, MAX_REPAIR_TURNS))
            args = {**args, FINAL_SUBMISSION_ARG: last_chance}
        else:
            run.stage = "executing"
            summary = summarize_args(args)
            run.log(f"调用「{label}」{'：' + summary if summary else ''}", "executing", step=tool_step(name))
        # 设计有误也算已动手，之后按错误说明修正即可，不必再催促。
        run.designed = run.designed or name == "run_processing_plan"
        started = time.monotonic()
        try:
            try:
                result = await run.client.call_tool(name, args)
            finally:
                run.tool_seconds += time.monotonic() - started
        except McpError as exc:
            if exc.status in (401, 403):
                # 执行令牌失效：记下后返回错误结果，下一次请求模型前结束运行。
                run.mcp_fatal = exc
                run.failure = "mcp_error"
                return reply("执行令牌已失效，运行终止。", True)
            if is_submit:
                return self._reject(f"第 {run.submissions} 次提交调用失败：{exc}", str(exc), call_id)
            run.note_outcome(name, call.get("args"), str(exc))
            run.log(f"「{label}」调用出错：{clip_activity(str(exc), 'head', 400)}", "repairing")
            return reply(str(exc), True)

        if not is_submit:
            if not result.is_error:
                if name.startswith("get_"):
                    run.context_loaded = True
                run.note_progress(name, result.text or "")
                if name == "run_processing_plan" and ((result.structured or _json_object(result.text)) or {}).get("status") == "failed":
                    run.rethink = True
            text = truncate_tool_text(result.text or ("工具执行失败" if result.is_error else "{}")) + run.repeat_notice(name, call.get("args"), result.is_error, result.text or "")
            run.record(name, result.text if result.is_error else "")
            run.note_outcome(name, call.get("args"), (result.text or "工具执行失败") if result.is_error else "")
            if result.is_error:
                run.log(f"「{label}」调用出错：{clip_activity(result.text, 'head', 400)}", "repairing")
            else:
                run.log(f"「{label}」返回（{time.monotonic() - started:.1f} 秒）：{clip_activity(result.text, 'head', 600)}", "executing")
            return reply(text, result.is_error)

        accepted, value = extract_accepted(result)
        if not accepted:
            return self._reject(f"第 {run.submissions} 次提交被退回：{value}", value, call_id)
        size = len(json.dumps(value, ensure_ascii=False).encode())
        if size > MAX_RESULT_BYTES:
            feedback = f"提交的结论体积（{size} 字节）超出上限（{MAX_RESULT_BYTES} 字节），请精简后重新提交。"
            return self._reject(f"第 {run.submissions} 次提交未通过校验，退回修正：{feedback}", feedback, call_id)
        run.completed = value
        run.record(name)
        run.log(f"第 {run.submissions} 次提交已交付。", "reviewing", step="submit")
        run.stage = "completed"
        return reply("结论已通过校验并交付。")

    def _reject(self, message: str, feedback: str, call_id: str) -> ToolMessage:
        """提交被退回：计数、作废已流出的结论、把反馈交给模型修正。"""
        run = self.run
        run.rejected += 1
        run.tool_errors += 1
        run.rethink = True
        run.turn_fresh = True  # 提交另有次数上限，退回不计入重复报错
        run.last_rejection = clip_activity(feedback, "head", 600)
        # 同一原因连续退回说明上次的改法无效。原样重复反馈时模型往往原样重交，直到用完提交次数。
        run.same_rejections = run.same_rejections + 1 if feedback == run.last_feedback else 1
        run.last_feedback = feedback
        if run.same_rejections > 1:
            feedback += (f"\n\n注意：这是连续第 {run.same_rejections} 次因完全相同的原因被退回，上次的改法没有解决问题，"
                         f"还可提交 {max(MAX_SUBMISSIONS - run.submissions, 0)} 次。不要再交同样的内容：请逐条对照上面的说明换一种改法；"
                         "用 edits 一直改不对时，改为提交完整的 title 与 sections。")
        run.note_progress(run.submit_tool, feedback)
        run.record(run.submit_tool, feedback)
        run.stage = "repairing"
        run.reset_stream()
        run.log(message, "repairing", step="revise")
        return ToolMessage(content=feedback, tool_call_id=call_id, name=run.submit_tool, status="error")

    def _gate_submit(self, state: Any, call_id: str) -> str:
        """提交门禁：与查数混发全部拦下；同轮多次提交只采用最后一次；提交次数达上限。返回拦截原因或空串。"""
        run = self.run
        messages = (state or {}).get("messages") or []
        last = next((m for m in reversed(messages) if isinstance(m, AIMessage)), None)
        calls = list(last.tool_calls) if last else []
        if any(c["name"] != run.submit_tool for c in calls):
            run.reset_stream()
            return f"请先完成其他工具查询并查看返回结果，再单独调用 {run.submit_tool} 提交结论。"
        if calls and calls[-1]["id"] != call_id:
            return f"同一轮内多次调用 {run.submit_tool}，已忽略此前的草稿，仅采用最后一次提交。"
        if run.submissions >= MAX_SUBMISSIONS:
            run.reset_stream()
            return "结论提交次数已达上限。"
        return ""


# ---------------------------------------------------------------------------
# 流式处理：模型增量 → 进度日志与结论流
# ---------------------------------------------------------------------------


class StreamTracker:
    """跟踪当前模型回复的增量：说明文字每秒刷新一次进度，工具参数在结束时汇总，提交参数送入结论解析器。"""

    def __init__(self, run: RunState) -> None:
        self.run = run
        self.message_id: str | None = None
        self.text: dict[str, Any] | None = None
        self.calls: dict[int, dict[str, Any]] = {}
        self.parser: ConclusionStreamParser | None = None
        self.parser_index: int | None = None

    def chunk(self, chunk: AIMessageChunk) -> None:
        """处理一个模型增量。"""
        if chunk.content or chunk.tool_call_chunks or chunk.additional_kwargs.get("reasoning_content"):
            self.run.last_output = time.monotonic()
            self.run.writing = next((p["name"] for p in chunk.tool_call_chunks or [] if p.get("name")), "") or self.run.writing or "说明文字"
        if chunk.id != self.message_id:
            self.finish()
            self.message_id = chunk.id
        content = chunk.content if isinstance(chunk.content, str) else "".join(
            p.get("text", "") for p in chunk.content if isinstance(p, dict) and p.get("type") == "text")
        if content:
            if self.text is None:
                self.run.entries += 1
                self.text = {"id": self.run.entries, "text": "", "at": 0.0}
            self.text["text"] += content
            self._flush_text(False)
        for part in chunk.tool_call_chunks or []:
            index = part.get("index") or 0
            entry = self.calls.get(index)
            if entry is None:
                self.run.entries += 1
                entry = {"id": self.run.entries, "name": "", "args": "", "at": 0.0}
                self.calls[index] = entry
            if part.get("name"):
                entry["name"] = part["name"]
            delta = part.get("args") or ""
            entry["args"] += delta
            if entry["name"] == self.run.submit_tool:
                self._submit_delta(index, delta)
                # 撰写提交内容往往是最长的一段，只报告真实字数，不输出未核对的正文。
                if delta and time.monotonic() - entry["at"] >= 1:
                    entry["at"] = time.monotonic()
                    self.run.log(f"正在撰写提交内容（已写 {len(entry['args'])} 字）。", attempt=entry["id"], step="write")
            elif delta and time.monotonic() - entry["at"] >= 1:
                entry["at"] = time.monotonic()
                label = self.run.labels.get(entry["name"], entry["name"] or "工具调用")
                self.run.log(f"正在编写「{label}」的参数（已写 {len(entry['args'])} 字）：{clip_activity(entry['args'], 'tail', 240)}", attempt=entry["id"], step=tool_step(entry["name"]))

    def _submit_delta(self, index: int, delta: str) -> None:
        """提交工具的参数逐段送入结论解析器；新的提交草稿开始时作废已流出的结论。"""
        if not self.run.events.delta:
            return
        if self.parser_index != index or self.parser is None:
            if self.run.streamed:
                self.run.reset_stream()

            def emit(d: dict[str, Any]) -> None:
                self.run.streamed = True
                self.run.events.delta(d)

            self.parser = ConclusionStreamParser(emit)
            self.parser_index = index
        if delta:
            self.parser.push(delta)

    def _flush_text(self, final: bool) -> None:
        """说明文字：进行中每秒刷新一次（显示结尾），结束时显示开头。"""
        entry = self.text
        if not entry or not entry["text"].strip():
            return
        if not final and time.monotonic() - entry["at"] < 1:
            return
        entry["at"] = time.monotonic()
        body = clip_activity(entry["text"], "head" if final else "tail", ACTIVITY_BYTES - 200)
        self.run.log("说明：" + body, attempt=entry["id"])

    def finish(self) -> None:
        """一条模型回复结束：输出说明全文、汇总各工具参数、结束结论解析。"""
        self._flush_text(True)
        self.text = None
        for entry in self.calls.values():
            label = self.run.labels.get(entry["name"], entry["name"] or "工具调用")
            try:
                summary = summarize_args(json.loads(entry["args"])) if entry["args"] else ""
            except ValueError:
                summary = ""
            self.run.log(f"已准备「{label}」参数（{len(entry['args'])} 字）{'：' + summary if summary else ''}", attempt=entry["id"])
        self.calls = {}
        if self.parser is not None:
            self.parser.finish()
        self.parser = None
        self.parser_index = None


# ---------------------------------------------------------------------------
# 入口
# ---------------------------------------------------------------------------


def _tool_declaration(tool: McpTool) -> StructuredTool:
    """把 MCP 工具声明为 LangChain 工具，只用于向模型声明参数；实际执行在中间件里完成。"""

    async def _never(**_: Any) -> str:  # 中间件不会调用 handler
        raise RuntimeError("MCP tools are executed by RuleHubRunMiddleware")

    return StructuredTool(
        name=tool.name,
        description=tool.description.strip() or f"调用 MCP 工具 {tool.name}",
        args_schema=tool.input_schema,
        coroutine=_never,
    )


def system_prompt(skill: str, instructions: str, run: RunState, feedback: str) -> str:
    """运行约束与 pi 相同：技能正文 + 按技能区分的约束 + 平台重试反馈。"""
    suffix = f"\n\n平台对上次运行的补充反馈：{feedback}" if feedback else ""
    submit, context = run.submit_tool, run.context_tool
    if skill == "recompute":
        return (f"{instructions}\n\n运行约束：\n- 只通过当前挂载的 MCP 工具工作：先调用 {context}，用少量 run_sql 弄清数据结构，"
                f"然后把每个编号的 SQL 直接写进 record_recomputation 分批保存（每批 10–15 个，平台会执行并返回取值，不必先用 run_sql 试算同一条 SQL），"
                f"全部保存后调用 {submit} 结束。\n- 轮数有限：尽早开始保存，算出一批就保存一批；已保存的结果在任何情况下都会被采用。\n"
                f"- 数字只能来自 SQL 的执行结果，不要心算、估算或手写数字；平台会重新执行你提交的 SQL 取值。\n"
                f"- 若 {submit} 返回错误，只需按反馈补交缺少或出错的编号，不要仅用纯文本结束。{suffix}")
    if skill == "arbitration":
        return (f"{instructions}\n\n运行约束：\n- 只通过当前挂载的 MCP 工具工作：先调用 {context}，用 run_sql 在原始数据上核对双方口径，"
                f"最后调用 {submit} 一次性提交全部编号的裁定。\n- 只依据规则原文、参数与原始数据裁定，设计思路只用来理解原句；裁定结论方正确时必须附上得出该数字的 SQL。\n"
                f"- 若 {submit} 返回错误，请按反馈修正后重新提交全部编号，不要仅用纯文本结束。{suffix}")
    if skill == "rule-polish":
        return (f"{instructions}\n\n运行约束：\n- 只通过当前挂载的 MCP 工具工作：先调用 {context} 读取规则草稿与字段字典，"
                f"把草稿润色为计算规则、过滤规则、展示规则、样式渲染规则四类卡片（样式渲染规则须写结构化 renders）后调用 {submit} 一次性提交全部内容。\n"
                "- 只整理规则，不设计算子链、不写 SQL，也不查询业务数据。\n"
                "- 上下文含 previous（已生成的润色规则）时在其基础上增强，含 suggestion（修改建议）时逐条落实并在 changes 中说明；草稿始终是规则依据。含 design（设计思路）时把它要求的指标整理到 metrics，口径不明确的标 missing，不要编造口径。\n"
                "- 上下文的 task 为 revise_statements 时，只按技能中的「复核修订」修订表述断言，提交 statements，不重新润色。\n"
                "- 上下文的 task 为 arrange_steps 时，只按技能中的「按数据集整理步骤」把已润色的规则整理成 focus 这一个数据集的步骤，提交 flows 与 skips，不改写规则、不提交卡片。\n"
                "- 所有输出内容必须使用简体中文。\n"
                f"- 若 {submit} 返回错误，请按反馈逐条修正后重新提交全部内容，不要仅用纯文本结束。{suffix}")
    if skill == "rule-review":
        return (f"{instructions}\n\n运行约束：\n- 只通过当前挂载的 MCP 工具工作：先调用 {context} 读取任务，只依据规则文字与字段字典完成，再调用 {submit} 一次性提交全部规则。\n"
                f"- 字段只能取自字段字典；没有可写内容的规则也要提交空数组。\n"
                f"- 若 {submit} 返回错误，请按反馈修正后重新提交全部规则，不要仅用纯文本结束。{suffix}")
    if skill == "output-plan":
        return (f"{instructions}\n\n运行约束：\n- 只通过当前挂载的 MCP 工具工作：先调用 {context} 读取材料，再调用 {submit} 一次性提交完整计划。只做规划，不撰写结论，不写任何业务数值。\n"
                f"- 编号与指标名称只能取自材料，basis 逐字摘录设计思路。\n"
                f"- 不要输出分析过程。若 {submit} 返回错误，请只修正反馈列出的问题后重新提交完整计划，不要仅用纯文本结束。{suffix}")
    if skill == "chain-recompute":
        return (f"{instructions}\n\n运行约束：\n- 只通过当前挂载的 MCP 工具工作：先调用 {context}，用 run_processing_plan 一次交出覆盖全部逻辑规则的步骤，通过后调用 {submit} 结束。不撰写结论，忽略上下文中与结论设计、版式有关的内容。\n"
                f"- 修正时只提交要改的步骤，不要重交全部步骤；不要输出分析过程。\n"
                f"- 若 {submit} 返回错误，请按反馈修正加工后重新提交，不要仅用纯文本结束。{suffix}")
    if skill == "processing-plan":
        return (f"{instructions}\n\n运行约束：\n- 只通过当前挂载的 MCP 工具工作：先调用 {context}，先想清楚要交付哪些输出、各用在哪些图形与结论中，再用 run_processing_plan 一次交出覆盖全部类与规则的步骤、输出与用途，通过并确认后调用 {submit} 结束。不撰写结论。\n"
                f"- 修正时只提交要改的步骤，不要重交整份设计；不要输出分析过程。\n"
                f"- 若 {submit} 返回错误，请按反馈修正设计后重新执行并提交，不要仅用纯文本结束。{suffix}")
    if skill == "claim-check":
        return (f"{instructions}\n\n运行约束：\n- 只通过当前挂载的 MCP 工具工作：先调用 {context}，把全部用语翻译成声明后调用 {submit} 一次提交。任务已给出数据行，能直接看清对象与字段时不要再查询。\n"
                f"- 只如实翻译原文，不判断真假，不为让声明成立而调整范围、方向或个数。\n"
                f"- 不要输出分析过程。若 {submit} 返回错误，只重新提交反馈列出的声明，不要仅用纯文本结束。{suffix}")
    if skill == "conclusion-revision":
        return (f"{instructions}\n\n运行约束：\n- 只通过当前挂载的 MCP 工具工作：先调用 {context}，改好后调用 {submit} 一次提交全部 edits。问题说明已给出事实时直接使用，不要重复查询。\n"
                f"- 只改有问题的部分，其余文字、数字与行内 HTML 逐字保留；必须遵守 requirements。\n"
                f"- 不要输出分析过程。若 {submit} 返回错误，请按反馈修正后重新提交全部 edits，不要仅用纯文本结束。{suffix}")
    if skill in ("operator-authoring", "operator-composition"):
        test = "test_operator" if skill == "operator-authoring" else "test_composition"
        return (f"{instructions}\n\n运行约束：\n- 只通过当前挂载的 MCP 工具工作：先调用 {context} 读取要求，写出完整内容后用 {test} 测试，"
                f"通过且输出符合要求后调用 {submit} 提交。测试次数有限，每次先想清楚再改。\n"
                f"- {test} 与 {submit} 都要提交完整内容，不能只给改动部分；{submit} 每轮仅调用一次。\n"
                "- 说明、注释与 summary 使用简体中文；字段名称与用户给出的名称原样保留。\n"
                f"- 若 {submit} 返回错误，请按反馈修正后重新提交，不要仅用纯文本结束。{suffix}")
    design = "topicDesign" if skill == "analysis-topic" else "designMarkdown"
    evidence = "各单元结论、证据与加工后的数据集合（datasets，可用 query_dataset 查询、compute 换算）" if skill == "analysis-topic" else "上下文 results 中的加工结果与 query_dataset 查到的数据"
    # 单元的设计思路只设计结论，数据加工由规则定义；主题没有加工环节，设计思路决定怎样用单元结论与加工后的数据编排结论。
    guide = ("作者对主题结论的设计：说明要回答什么、按什么思路编排、关注哪些指标与维度。材料只有各单元结论与加工后的数据集合，口径以单元规则为准。" if skill == "analysis-topic"
             else "作者对结论的设计：说明要回答什么、按什么思路展开、写哪些内容、怎样排版。数据加工已按 polishedRules 完成，results 的 usedBy 写明每份结果要回答的问题，本会话只撰写、不加工。")
    return (f"{instructions}\n\n运行约束：\n"
            f"- 请严格通过当前挂载的 MCP 工具完成上下文获取、数据查询与结论交付；最终结论必须调用 {submit} 提交，提交即交付。\n"
            "- 查询前先对照设计思路列出结论要写的数字，同一轮一次发出全部查询；几十行以内的结果一次查整表，计算同样集中提交，不要按对象逐个查或逐个算，也不要重复核对已取得的内容。"
            f"依据够用就立即撰写提交，不要为求完整继续探查。提交类工具 {submit} 每轮仅调用一次。\n"
            f"- 若 {submit} 返回错误，平台已保留上次提交：只用 edits 提交要改的部分（sections 与 references 填空数组），不要重写整份结论，也不要仅用纯文本结束。\n"
            "- 所有输出内容（标题、板块标题、正文、表头与单元格）必须严格使用简体中文，不得输出繁体中文。\n"
            "- 落实样式规则时请直接在文本中使用安全白名单行内 HTML（如 <span class=\"badge critical\">高危</span>、"
            "<span style=\"color:#d93025;font-weight:bold\">77.77%</span>、<strong>重点</strong>），不要输出未渲染的 Markdown **加粗** 语法。\n"
            f"- 当 defaultDesign=false 时，{design} 是{guide}"
            f"请先理解其意图，再依据{evidence}用自己的话写出发现与判断；不要复述、摘抄或仅改排版地搬运设计思路原文，文案模板与示例数值须换成真实结果。\n"
            "- 板块严格遵守上下文的 structureRequirement：作者写明要哪些内容、板块或格式时，只输出这些，作者写明的明细必须逐项写出，作者没有要求的明细、补充说明、风险、建议等板块不得增加；只给出方向时才按分析结果自行组织。"
            "sectionRequirements 只用于理解各板块要回答什么；要求填写 designBasis 时，逐字摘录设计思路原文。\n"
            "- 撰写前先结合数据情况与设计意图确定展示的结构层级（板块 → 要点 → 必要明细），再按该结构用数据逐项丰富结论；结构只是工作提纲，不要输出提纲本身。"
            f"{suffix}")


def initial_prompt(skill: str, run: RunState, task: dict[str, Any]) -> str:
    """首条用户消息：说明本次任务的执行顺序并附任务信息。"""
    label, submit, context = SKILL_LABELS[skill], run.submit_tool, run.context_tool
    info = json.dumps(task, ensure_ascii=False)
    if skill == "rule-polish":
        body = f"先调用 {context} 读取任务（task 为 revise_statements 时只修订表述断言，为 arrange_steps 时只整理 focus 数据集的步骤）。润色时读取规则草稿、字段字典与参数，把每条草稿按用途润色为计算规则、过滤规则、展示规则或样式渲染规则卡片，并通过 {submit} 提交。"
    elif skill == "rule-review":
        body = f"先调用 {context} 读取任务与规则文字，独立写出断言或判定逻辑，并通过 {submit} 提交全部规则。"
    elif skill == "output-plan":
        body = f"先调用 {context} 读取设计思路与可用材料，列明要交付的结论板块、数据与图形，并通过 {submit} 提交完整计划。"
    elif skill == "chain-recompute":
        body = f"先调用 {context} 读取逻辑规则与数据集，只依据规则文字独立编排加工，落实全部规则后通过 {submit} 结束。"
    elif skill == "processing-plan":
        body = f"先调用 {context} 读取规则、数据集类别与算子，先定输出与用途，再写出覆盖全部类与规则的加工步骤，用 run_processing_plan 交平台执行，按结果修正后通过 {submit} 结束。"
    elif skill == "claim-check":
        body = f"先调用 {context} 读取结论文字与数据，把每个比较用语写成可计算的声明，并通过 {submit} 一次提交。"
    elif skill == "conclusion-revision":
        body = f"先调用 {context} 读取须修正的文字与问题，只改正有问题的部分，并通过 {submit} 提交全部修改。"
    elif skill == "operator-authoring":
        body = f"先调用 {context} 读取要求、模板与当前内容，写好或改好算子后用 test_operator 测试并修正，再通过 {submit} 提交。"
    elif skill == "operator-composition":
        body = f"先调用 {context} 读取要求、可用算子与当前内容，写好或改好步骤与统一入参后用 test_composition 逐步测试并修正，再通过 {submit} 提交。"
    elif skill == "arbitration":
        body = f"先调用 {context} 读取规则、设计思路、原始数据表与争议，逐个找出双方口径的分歧点并对照规则原文，用 run_sql 核对后通过 {submit} 为每个编号提交裁定。"
    elif skill == "recompute":
        body = (f"先调用 {context} 读取规则、设计思路、原始数据表与待重算的数字，按规则口径独立推导每个被遮盖的数字："
                f"用少量 run_sql 弄清数据结构后，把得出各编号的 SQL 用 record_recomputation 分批保存，全部保存后调用 {submit} 结束。")
    elif skill == "analysis-topic":
        body = f"先调用 {context} 读取上下文与 topicDesign，理解作者的分析意图后获取各单元结论，需要支撑明细时查询各单元加工后的数据集合（datasets），按设计思路做跨单元深度分析，并通过 {submit} 提交结论。"
    else:
        body = f"先调用 {context} 读取 designMarkdown 与已加工好的 results，按作者的分析意图撰写结论，需要补充明细或派生数字时再查询与计算并通过 {submit} 提交。"
    return f"请执行本次「{label}」任务：{body}\n任务信息：{info}"


async def _preload_context(run: RunState, tools: list[McpTool], middleware: RuleHubRunMiddleware) -> list:
    """代模型完成固定的第一步：不带参数读取上下文，返回等同于模型自行调用的一对消息，省去一次模型往返。

    内容与模型自己调用时完全相同。工具不是 get_ 类、有必填参数或读取失败时返回空列表，由模型照常调用。
    """
    tool = next((t for t in tools if t.name == run.context_tool), None)
    if tool is None or not tool.name.startswith("get_") or tool.input_schema.get("required"):
        return []
    call = {"name": tool.name, "args": {}, "id": "call_context", "type": "tool_call"}
    reply = await middleware.awrap_tool_call(SimpleNamespace(tool_call=call, state={"messages": []}), None)
    return [] if reply.status == "error" else [AIMessage(content="", tool_calls=[call]), reply]


def _create_model():
    """用 DeerFlow 的模型工厂创建默认模型（config.yaml 中的 default-llm）。是否思考由运行循环逐轮指定，不使用工厂的开关。"""
    from deerflow.models import create_chat_model

    return create_chat_model(name=None, thinking_enabled=False, attach_tracing=False)


async def run_mcp_skill(req: RunRequest, instructions: str, events: RunEvents, *, model=None, transport=None) -> dict[str, Any]:
    """执行一次 MCP 技能运行，返回提交被接受的结论；失败抛 RunFailure。

    model 与 transport 可注入替身，便于不连接模型网关和 Rule Hub 时测试。
    """
    from deerflow.agents.factory import create_deerflow_agent
    from deerflow.agents.middlewares.dangling_tool_call_middleware import DanglingToolCallMiddleware

    session = "df_" + uuid.uuid4().hex
    client = McpClient(req.mcp_url, req.token, transport=transport)
    run: RunState | None = None
    try:
        if events.activity:
            events.activity("planning", f"加载技能「{SKILL_LABELS[req.skill]}」并连接 MCP 工具服务。", 0)
        try:
            await client.initialize()
            tools = await client.list_tools()
        except McpError as exc:
            log.info(json.dumps({"event": "deerflow_agent_run", "requestId": req.request_id, "sessionId": session,
                                 "skill": req.skill, "status": "mcp_error", "error": str(exc)[:300]}, ensure_ascii=False))
            raise RunFailure(502, "model_run_failed", "incomplete") from exc
        if not tools:
            raise RunFailure(502, "model_run_failed", "incomplete")
        try:
            run = RunState(req, events, client, tools)
        except McpError as exc:
            raise RunFailure(502, "model_run_failed", "incomplete") from exc
        run.stage = "executing"
        run.log(f"已挂载 {len(tools)} 个 MCP 工具（{'、'.join(run.labels[t.name] for t in tools)}）。", "executing")

        prompt = system_prompt(req.skill, instructions, run, req.feedback)
        declared = [_tool_declaration(t) for t in tools]
        fixed = count_tokens_approximately([HumanMessage(prompt + json.dumps([t.input_schema for t in tools], ensure_ascii=False))])
        reserved = min(MAX_OUTPUT_TOKENS, CONTEXT_WINDOW // 4)
        run.budget_tokens = max(CONTEXT_WINDOW // 4, int(CONTEXT_WINDOW * 0.9) - reserved - fixed)

        middleware = RuleHubRunMiddleware(run)
        graph = create_deerflow_agent(
            model or _create_model(),
            declared,
            system_prompt=prompt,
            # 请求模型时由外到内依次经过；模型回复后则从最后一个开始：先由收尾中间件去掉残缺的工具调用，再应用运行规则。
            middleware=[DanglingToolCallMiddleware(), _model_guard(), middleware,
                        ModelLengthFinishReasonMiddleware(), SafetyFinishReasonMiddleware()],
            name="rulehub-" + req.skill,
        )
        task = {"skill": req.skill, "title": req.title, "mode": req.mode, "notes": req.notes}
        tracker = StreamTracker(run)
        try:
            messages = [HumanMessage(initial_prompt(req.skill, run, task)), *await _preload_context(run, tools, middleware)]
            async for chunk, _meta in graph.astream(
                {"messages": messages},
                config={"recursion_limit": 4 * max(RUNAWAY_TURNS, MAX_TURNS + MAX_REPAIR_TURNS) + 20, "configurable": {"thread_id": session}},
                context={"thread_id": session, "run_id": session},  # DeerFlow 在其中保存本次运行的重试与备用模型状态
                stream_mode="messages",
            ):
                if isinstance(chunk, AIMessageChunk):
                    tracker.chunk(chunk)
                elif isinstance(chunk, ToolMessage) or isinstance(chunk, AIMessage):
                    tracker.finish()
            tracker.finish()
        except McpError as exc:
            raise RunFailure(502, "model_run_failed", "incomplete") from exc
        except asyncio.CancelledError:
            # 预算用尽（服务端 wait_for 取消）记为 timeout，平台断开记为 cancelled；取消继续向上传递。
            if run.completed is None:
                run.failure = "cancelled" if req.disconnected else "timeout"
            raise
        except RunFailure:
            raise
        except Exception as exc:
            if run.completed is None:
                log.warning("deerflow run error session=%s error=%s detail=%s", session, type(exc).__name__, str(exc)[:300])
                if run.failure == "provider_rejected":
                    raise RunFailure(502, "model_provider_rejected") from exc
                reason = run.failure if run.failure in ("context_overflow", "model_stopped") else "model_stopped"
                raise RunFailure(502, "model_run_failed", reason) from exc
        if run.mcp_fatal is not None:
            raise RunFailure(502, "model_run_failed", "incomplete")
        if run.completed is not None:
            return run.completed
        if run.failure == "validation_limit":
            raise RunFailure(502, "model_output_invalid", "validation_limit")
        if run.failure == "provider_rejected":
            raise RunFailure(502, "model_provider_rejected")
        reason = run.failure if run.failure in ("model_stopped", "turn_limit", "stalled", "context_overflow") else "incomplete"
        raise RunFailure(502, "model_run_failed", reason)
    finally:
        await client.aclose()
        if run is not None:
            status = "completed" if run.completed is not None else run.failure
            log.info(json.dumps({
                "event": "deerflow_agent_run", "requestId": req.request_id, "sessionId": session, "skill": req.skill,
                "mode": req.mode, "status": status, "turns": run.turns, "toolCalls": run.tool_calls,
                "submissions": run.submissions, "rejected": run.rejected, "toolErrors": run.tool_errors,
                "prunedResults": run.pruned, "overflowRetries": run.overflow_retries, "reconnects": run.reconnects, "tokens": run.tokens, "thinkingTurns": run.thinking_turns, "writtenChars": run.written,
                "durationMs": int((time.monotonic() - run.started) * 1000), "toolMs": int(run.tool_seconds * 1000), "trace": run.trace,
                **({"lastRejection": run.last_rejection} if run.completed is None and run.last_rejection else {})}, ensure_ascii=False))
            if run.stray_reasoning * 2 > run.tokens["output"]:
                # 未要求思考的轮次仍大量思考，说明网关没有执行关闭的要求，耗时与费用会成倍增加，须在网关侧处理。
                log.warning("model spent most of its output on hidden reasoning requestId=%s skill=%s reasoning=%d output=%d; "
                            "check the gateway's thinking setting", req.request_id, req.skill, run.stray_reasoning, run.tokens["output"])
