"""Rule Hub MCP 客户端：Streamable HTTP 上的 JSON-RPC（initialize、tools/list、tools/call）。

行为与已移除的 pi 服务的 MCP 客户端一致：每次运行使用 Go 端签发的短期执行令牌（Bearer），
记住服务端返回的 Mcp-Session-Id，兼容 JSON 与 SSE 两种响应体，禁止重定向。
"""

from __future__ import annotations

import json
from dataclasses import dataclass, field
from typing import Any
from urllib.parse import urlsplit

import httpx

PROTOCOL_VERSION = "2025-03-26"


class McpError(Exception):
    """MCP 调用失败。status 为 HTTP 状态码（401/403 表示令牌失效，运行须立即终止）。"""

    def __init__(self, message: str, code: str | int | None = None, status: int | None = None) -> None:
        super().__init__(message)
        self.code = code
        self.status = status


@dataclass
class McpTool:
    """tools/list 返回的一个工具：名称、说明与输入的 JSON Schema。"""

    name: str
    description: str
    input_schema: dict[str, Any]


@dataclass
class McpResult:
    """tools/call 的结果：文本内容拼接、可选的结构化内容与错误标志。"""

    text: str
    structured: Any = None
    is_error: bool = False
    content: list[dict[str, str]] = field(default_factory=list)


def validate_mcp_url(raw: str) -> str:
    """只接受不带凭据和片段的 http(s) 地址。"""
    parts = urlsplit(raw)
    if parts.scheme not in ("http", "https") or not parts.hostname or parts.username or parts.password or parts.fragment:
        raise McpError("MCP URL must be a plain HTTP(S) URL without credentials", "invalid_mcp_url")
    return raw


def _normalize_schema(schema: Any) -> dict[str, Any]:
    """补齐缺失的 type/properties，保证可作为工具参数声明。"""
    if not isinstance(schema, dict):
        return {"type": "object", "properties": {}}
    out = dict(schema)
    if not isinstance(out.get("type"), str):
        out["type"] = "object"
    if out["type"] == "object" and not isinstance(out.get("properties"), dict):
        out["properties"] = {}
    return out


def _parse_sse(body: str, expected_id: int) -> dict[str, Any]:
    """从 SSE 响应体中找出与请求 id 对应的 JSON-RPC 信封；找不到时取最后一个带结果的信封。"""
    matched = fallback = None
    for block in body.replace("\r\n", "\n").split("\n\n"):
        lines = [line[5:].lstrip() for line in block.split("\n") if line.startswith("data:")]
        raw = "\n".join(lines).strip()
        if not raw or raw == "[DONE]":
            continue
        try:
            parsed = json.loads(raw)
        except ValueError:
            continue
        if not isinstance(parsed, dict):
            continue
        if parsed.get("id") == expected_id:
            matched = parsed
            break
        if "result" in parsed or "error" in parsed:
            fallback = parsed
    chosen = matched or fallback
    if chosen is None:
        raise McpError("MCP SSE response did not contain a JSON-RPC payload", "invalid_sse_response")
    return chosen


class McpClient:
    """一次运行一个客户端；连接在运行结束时由 aclose() 释放。"""

    def __init__(self, url: str, token: str, *, transport: httpx.AsyncBaseTransport | None = None) -> None:
        self._url = validate_mcp_url(url)
        if not token or not token.strip():
            raise McpError("MCP executionToken is required", "missing_execution_token")
        self._token = token.strip()
        self._next_id = 1
        self._session: str | None = None
        # 不设读取超时：analysis-topic 的 get_unit_conclusions 会在调用内运行各单元分析，可能持续数分钟；
        # 整次运行由服务端的预算（asyncio.wait_for）约束，超时取消时连接随之关闭。
        self._http = httpx.AsyncClient(timeout=httpx.Timeout(None, connect=10.0), follow_redirects=False, transport=transport)

    async def aclose(self) -> None:
        """关闭底层连接池。"""
        await self._http.aclose()

    async def _request(self, method: str, params: dict[str, Any] | None, expect: bool) -> Any:
        """发送一次 JSON-RPC 请求；通知（expect=False）不读取结果。"""
        body: dict[str, Any] = {"jsonrpc": "2.0", "method": method}
        request_id = None
        if expect:
            request_id = self._next_id
            self._next_id += 1
            body["id"] = request_id
        if params is not None:
            body["params"] = params
        headers = {"Content-Type": "application/json", "Accept": "application/json, text/event-stream",
                   "Authorization": "Bearer " + self._token}
        if self._session:
            headers["Mcp-Session-Id"] = self._session
        try:
            response = await self._http.post(self._url, headers=headers, content=json.dumps(body, ensure_ascii=False).encode())
        except httpx.HTTPError as exc:
            raise McpError(f"MCP transport failure calling {method}: {type(exc).__name__}", "transport_error") from exc
        session = response.headers.get("mcp-session-id", "").strip()
        if session:
            self._session = session
        if response.is_redirect or response.status_code >= 400 or response.status_code < 200:
            detail = response.text[:1000].strip()
            raise McpError(f"MCP HTTP {response.status_code} on {method}{': ' + detail if detail else ''}", "http_error", response.status_code)
        if not expect:
            return None
        if "text/event-stream" in response.headers.get("content-type", "").lower():
            envelope = _parse_sse(response.text, request_id)
        else:
            try:
                envelope = response.json()
            except ValueError as exc:
                raise McpError(f"Invalid JSON returned by MCP server on {method}", "invalid_json", response.status_code) from exc
            if not isinstance(envelope, dict):
                raise McpError(f"Expected JSON-RPC object from MCP server on {method}", "invalid_jsonrpc", response.status_code)
        if envelope.get("error"):
            error = envelope["error"] if isinstance(envelope["error"], dict) else {}
            raise McpError(error.get("message") or f"MCP JSON-RPC error on {method}", error.get("code", "jsonrpc_error"), response.status_code)
        return envelope.get("result")

    async def initialize(self) -> dict[str, Any]:
        """握手并发送 initialized 通知。"""
        result = await self._request("initialize", {
            "protocolVersion": PROTOCOL_VERSION, "capabilities": {},
            "clientInfo": {"name": "rulehub-deerflow-agent", "version": "1.0.0"}}, True)
        await self._request("notifications/initialized", None, False)
        return result if isinstance(result, dict) else {}

    async def list_tools(self) -> list[McpTool]:
        """列出当前令牌作用域内的工具。"""
        result = await self._request("tools/list", {}, True)
        if not isinstance(result, dict) or not isinstance(result.get("tools"), list):
            raise McpError("MCP tools/list response missing tools array", "invalid_tools_list")
        tools = []
        for entry in result["tools"]:
            if isinstance(entry, dict) and isinstance(entry.get("name"), str) and entry["name"].strip():
                tools.append(McpTool(entry["name"].strip(), entry.get("description") or "", _normalize_schema(entry.get("inputSchema"))))
        return tools

    async def call_tool(self, name: str, args: dict[str, Any]) -> McpResult:
        """调用工具，返回文本内容、结构化内容与是否出错。"""
        result = await self._request("tools/call", {"name": name, "arguments": args}, True)
        if not isinstance(result, dict):
            raise McpError(f'MCP tools/call "{name}" returned non-object result', "invalid_tool_result")
        content = [{"type": "text", "text": part["text"]} for part in result.get("content") or []
                   if isinstance(part, dict) and part.get("type") == "text" and isinstance(part.get("text"), str)]
        structured = result.get("structuredContent")
        text = "\n".join(part["text"] for part in content).strip()
        if not text and structured is not None:
            text = json.dumps(structured, ensure_ascii=False)
        return McpResult(text=text, structured=structured, is_error=result.get("isError") is True, content=content)
