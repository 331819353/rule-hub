"""结论流：把 submit_* 工具调用参数的 JSON 增量解析成结构化增量，再渲染成 HTML 片段。

逐行移植自已移除的 pi 服务（conclusion-stream-parser / conclusion-html-stream），保证 Go 端与外部调用方
收到的 SSE 片段与原实现一致：
- ConclusionStreamParser 只提取公开字段（title、sections[].heading/layout/items/columns/rows），忽略其他字段；
- ConclusionHtmlStream 把增量转成 <h3>/<section>/<h4>/<p>/<ul>/<table> 片段，任意时刻拼接都是可渲染的 HTML；
- conclusion_answer_html 用同一渲染器回放完整结论，供 message_end 使用。
"""

from __future__ import annotations

from collections.abc import Callable
from typing import Any

Delta = dict[str, Any]
VALID_LAYOUTS = {"paragraphs", "bullets", "table"}
_WS = " \t\n\r"
_HEX = set("0123456789abcdefABCDEF")
_ESCAPES = {'"': '"', "\\": "\\", "/": "/", "b": "\b", "f": "\f", "n": "\n", "r": "\r", "t": "\t"}


class ConclusionStreamParser:
    """增量 JSON 解析器。遇到不合法输入后停止产出（broken），不抛异常。"""

    def __init__(self, on_delta: Callable[[Delta], None]) -> None:
        self._on_delta = on_delta
        self._stack: list[dict[str, Any]] = []
        self._string: dict[str, Any] | None = None
        self._escape = False
        self._unicode: str | None = None
        self._high: int | None = None
        self._primitive = False
        self._root = False
        self._broken = False

    def push(self, chunk: str) -> None:
        """处理一段参数文本。"""
        if self._broken or not chunk:
            return
        for ch in chunk:
            if self._string is not None:
                self._consume_string(ch)
                if self._broken:
                    return
                continue
            if self._primitive:
                if ch in _WS or ch in ",}]":
                    self._primitive = False
                    self._finish_value()
                    if ch in _WS:
                        continue
                else:
                    continue
            if ch in _WS:
                continue
            if not self._root:
                if ch == "{":
                    self._root = True
                    self._stack.append({"kind": "object", "state": "key_or_end", "key": None})
                else:
                    self._broken = True
                continue
            if not self._stack:
                self._broken = True
                return
            top = self._stack[-1]
            if top["kind"] == "object":
                self._object_char(top, ch)
            else:
                self._array_char(top, ch)
            if self._broken:
                return
        self._flush_pending()

    def finish(self) -> None:
        """参数结束时输出缓冲中的剩余文本。"""
        if self._broken:
            return
        self._flush_surrogate()
        self._flush_pending()

    def _object_char(self, frame: dict[str, Any], ch: str) -> None:
        state = frame["state"]
        if state == "key_or_end":
            if ch == "}":
                self._stack.pop()
                self._finish_value()
            elif ch == '"':
                self._string = {"role": "key", "buffer": ""}
            else:
                self._broken = True
        elif state == "colon":
            if ch == ":":
                frame["state"] = "value"
            else:
                self._broken = True
        elif state == "value":
            self._start_value(ch)
        elif ch == ",":
            frame["key"] = None
            frame["state"] = "key_or_end"
        elif ch == "}":
            self._stack.pop()
            self._finish_value()
        else:
            self._broken = True

    def _array_char(self, frame: dict[str, Any], ch: str) -> None:
        if frame["state"] == "value_or_end":
            if ch == "]":
                self._stack.pop()
                self._finish_value()
            else:
                self._start_value(ch)
        elif ch == ",":
            frame["index"] += 1
            frame["state"] = "value_or_end"
        elif ch == "]":
            self._stack.pop()
            self._finish_value()
        else:
            self._broken = True

    def _start_value(self, ch: str) -> None:
        if ch == '"':
            self._string = {"role": "value", "target": self._resolve_target(), "pending": ""}
        elif ch == "{":
            self._stack.append({"kind": "object", "state": "key_or_end", "key": None})
        elif ch == "[":
            self._stack.append({"kind": "array", "state": "value_or_end", "index": 0})
        elif ch == "-" or ch.isdigit() or ch in "tfn":
            self._primitive = True
        else:
            self._broken = True

    def _finish_value(self) -> None:
        if self._stack:
            self._stack[-1]["state"] = "comma_or_end"

    def _resolve_target(self) -> dict[str, Any] | None:
        """判断当前字符串值属于哪个公开字段。"""
        s = self._stack
        if len(s) == 1:
            return {"kind": "title"} if s[0]["kind"] == "object" and s[0]["key"] == "title" else None
        if len(s) < 3 or s[0]["kind"] != "object" or s[0]["key"] != "sections" or s[1]["kind"] != "array" or s[2]["kind"] != "object":
            return None
        section = s[1]["index"]
        key = s[2]["key"]
        if len(s) == 3:
            if key == "heading":
                return {"kind": "section_heading", "index": section}
            if key == "layout":
                return {"kind": "section_layout", "index": section, "buffer": ""}
            return None
        if len(s) == 4 and s[3]["kind"] == "array":
            if key == "items":
                return {"kind": "section_item", "index": section, "itemIndex": s[3]["index"]}
            if key == "columns":
                return {"kind": "section_column", "index": section, "columnIndex": s[3]["index"]}
            return None
        if len(s) == 5 and key == "rows" and s[3]["kind"] == "array" and s[4]["kind"] == "array":
            return {"kind": "section_cell", "index": section, "rowIndex": s[3]["index"], "columnIndex": s[4]["index"]}
        return None

    def _consume_string(self, ch: str) -> None:
        if self._unicode is not None:
            if ch not in _HEX:
                self._broken = True
                return
            self._unicode += ch
            if len(self._unicode) == 4:
                unit = int(self._unicode, 16)
                self._unicode = None
                self._append_unit(unit)
            return
        if self._escape:
            self._escape = False
            if ch == "u":
                self._unicode = ""
            elif ch in _ESCAPES:
                self._flush_surrogate()
                self._append(_ESCAPES[ch])
            else:
                self._broken = True
            return
        if ch == "\\":
            self._escape = True
            return
        if ch == '"':
            self._flush_surrogate()
            mode = self._string
            self._string = None
            if mode["role"] == "key":
                parent = self._stack[-1] if self._stack else None
                if not parent or parent["kind"] != "object":
                    self._broken = True
                    return
                parent["key"] = mode["buffer"]
                parent["state"] = "colon"
            else:
                target = mode["target"]
                if target and target["kind"] == "section_layout":
                    layout = target["buffer"].strip()
                    if layout in VALID_LAYOUTS:
                        self._on_delta({"type": "section_layout", "index": target["index"], "layout": layout})
                else:
                    self._emit(mode)
                self._finish_value()
            return
        self._flush_surrogate()
        self._append(ch)

    def _append_unit(self, unit: int) -> None:
        """处理 \\uXXXX，代理对合成一个字符，孤立的高位代理按原样输出。"""
        if self._high is not None:
            high, self._high = self._high, None
            if 0xDC00 <= unit <= 0xDFFF:
                self._append(chr(0x10000 + ((high - 0xD800) << 10) + (unit - 0xDC00)))
                return
            self._append(chr(high))
        if 0xD800 <= unit <= 0xDBFF:
            self._high = unit
            return
        self._append(chr(unit))

    def _flush_surrogate(self) -> None:
        if self._high is not None:
            high, self._high = self._high, None
            self._append(chr(high))

    def _append(self, text: str) -> None:
        mode = self._string
        if not mode or not text:
            return
        if mode["role"] == "key":
            mode["buffer"] += text
        elif mode["target"]:
            if mode["target"]["kind"] == "section_layout":
                mode["target"]["buffer"] += text
            else:
                mode["pending"] += text

    def _flush_pending(self) -> None:
        if self._string and self._string["role"] == "value":
            self._emit(self._string)

    def _emit(self, mode: dict[str, Any]) -> None:
        target = mode["target"]
        if not target or not mode["pending"] or target["kind"] == "section_layout":
            return
        delta, mode["pending"] = mode["pending"], ""
        kind = target["kind"]
        out: Delta = {"type": kind, "delta": delta}
        for key in ("index", "itemIndex", "columnIndex", "rowIndex"):
            if key in target:
                out[key] = target[key]
        self._on_delta(out)


def _answer_text(text: str) -> str:
    """换行转为 <br>，模型写的行内 HTML 原样保留（调用方按白名单清洗）。"""
    return text.replace("\r\n", "\n").replace("\r", "\n").replace("\n", "<br>")


class ConclusionHtmlStream:
    """结构化增量 → HTML 片段。字段切换时关闭上一个标签，finish() 关闭全部。"""

    def __init__(self) -> None:
        self.title_open = False
        self.section = -1
        self.section_open = False
        self.heading_open = False
        self.layout = ""
        self.container = ""
        self.item = -1
        self.item_tag = ""
        self.thead_open = False
        self.header_cell = -1
        self.th_open = False
        self.tbody_open = False
        self.row = -1
        self.row_open = False
        self.cell = -1
        self.td_open = False

    def push(self, d: Delta) -> str:
        """返回一个增量对应的 HTML 片段。"""
        kind = d["type"]
        if kind == "title":
            out = self._close_section()
            if not self.title_open:
                out += "<h3>"
                self.title_open = True
            return out + _answer_text(d["delta"])
        if kind == "section_heading":
            out = self._enter(d["index"])
            if not self.heading_open:
                out += self._close_container() + "<h4>"
                self.heading_open = True
            return out + _answer_text(d["delta"])
        if kind == "section_layout":
            out = self._enter(d["index"]) + self._close_heading()
            self.layout = d["layout"]
            return out
        if kind == "section_item":
            out = self._enter(d["index"]) + self._close_heading()
            tag = "li" if self.layout == "bullets" else "p"
            if tag == "li" and self.container != "ul":
                out += self._close_container() + "<ul>"
                self.container = "ul"
            if d["itemIndex"] != self.item or not self.item_tag:
                out += self._close_item() + f"<{tag}>"
                self.item = d["itemIndex"]
                self.item_tag = tag
            return out + _answer_text(d["delta"])
        if kind == "section_column":
            out = self._enter(d["index"]) + self._close_heading() + self._open_table()
            if self.tbody_open:
                return out + _answer_text(d["delta"])
            if not self.thead_open:
                out += "<thead><tr>"
                self.thead_open = True
            if d["columnIndex"] != self.header_cell or not self.th_open:
                if self.th_open:
                    out += "</th>"
                out += "<th>"
                self.th_open = True
                self.header_cell = d["columnIndex"]
            return out + _answer_text(d["delta"])
        if kind == "section_cell":
            out = self._enter(d["index"]) + self._close_heading() + self._open_table() + self._close_thead()
            if not self.tbody_open:
                out += "<tbody>"
                self.tbody_open = True
            if d["rowIndex"] != self.row or not self.row_open:
                out += self._close_row() + "<tr>"
                self.row_open = True
                self.row = d["rowIndex"]
                self.cell = -1
            if d["columnIndex"] != self.cell or not self.td_open:
                if self.td_open:
                    out += "</td>"
                out += "<td>"
                self.td_open = True
                self.cell = d["columnIndex"]
            return out + _answer_text(d["delta"])
        return ""

    def finish(self) -> str:
        """关闭仍打开的全部标签；最后一个增量之后调用一次。"""
        return self._close_title() + self._close_section()

    def _close_title(self) -> str:
        if not self.title_open:
            return ""
        self.title_open = False
        return "</h3>"

    def _enter(self, index: int) -> str:
        if self.section_open and index == self.section:
            return ""
        out = self._close_title() + self._close_section() + "<section>"
        self.section, self.section_open, self.layout = index, True, ""
        return out

    def _close_heading(self) -> str:
        if not self.heading_open:
            return ""
        self.heading_open = False
        return "</h4>"

    def _close_item(self) -> str:
        if not self.item_tag:
            return ""
        out = f"</{self.item_tag}>"
        self.item_tag = ""
        return out

    def _open_table(self) -> str:
        if self.container == "table":
            return ""
        out = self._close_container() + "<table>"
        self.container = "table"
        return out

    def _close_thead(self) -> str:
        if not self.thead_open:
            return ""
        out = ("</th>" if self.th_open else "") + "</tr></thead>"
        self.th_open = self.thead_open = False
        return out

    def _close_row(self) -> str:
        out = ("</td>" if self.td_open else "") + ("</tr>" if self.row_open else "")
        self.td_open = self.row_open = False
        return out

    def _close_container(self) -> str:
        out = self._close_item()
        if self.container == "ul":
            out += "</ul>"
        if self.container == "table":
            out += self._close_thead() + self._close_row()
            if self.tbody_open:
                out += "</tbody>"
            out += "</table>"
        self.container = ""
        self.item = self.header_cell = self.row = self.cell = -1
        self.tbody_open = False
        return out

    def _close_section(self) -> str:
        if not self.section_open:
            return ""
        out = self._close_heading() + self._close_container() + "</section>"
        self.section_open = False
        return out


def public_conclusion(report: dict[str, Any]) -> dict[str, Any]:
    """把通过校验的结论投影为公开的 {title, sections}，表格与列表字段总是数组。"""
    def strings(value: Any) -> list[str]:
        return [v for v in value if isinstance(v, str)] if isinstance(value, list) else []

    sections = []
    for raw in report.get("sections") if isinstance(report.get("sections"), list) else []:
        section = raw if isinstance(raw, dict) else {}
        layout = section.get("layout") if isinstance(section.get("layout"), str) and section.get("layout") else "paragraphs"
        heading = section.get("heading") if isinstance(section.get("heading"), str) else ""
        if layout == "table":
            rows = [strings(r) for r in section.get("rows")] if isinstance(section.get("rows"), list) else []
            sections.append({"heading": heading, "layout": layout, "columns": strings(section.get("columns")), "rows": rows})
        else:
            sections.append({"heading": heading, "layout": layout, "items": strings(section.get("items"))})
    return {"title": report.get("title") if isinstance(report.get("title"), str) else "", "sections": sections}


def conclusion_answer_html(conclusion: dict[str, Any]) -> str:
    """用流式渲染器回放完整结论，得到与逐段拼接完全相同的 HTML。"""
    stream = ConclusionHtmlStream()
    out = stream.push({"type": "title", "delta": conclusion["title"]}) if conclusion.get("title") else ""
    for index, section in enumerate(conclusion.get("sections", [])):
        # 没有标题的板块不输出 <h4>，与流式过程一致。
        if section.get("heading"):
            out += stream.push({"type": "section_heading", "index": index, "delta": section["heading"]})
        layout = section.get("layout") if section.get("layout") in ("table", "bullets") else "paragraphs"
        out += stream.push({"type": "section_layout", "index": index, "layout": layout})
        if layout == "table":
            for ci, column in enumerate(section.get("columns") or []):
                out += stream.push({"type": "section_column", "index": index, "columnIndex": ci, "delta": column})
            for ri, row in enumerate(section.get("rows") or []):
                for ci, cell in enumerate(row):
                    out += stream.push({"type": "section_cell", "index": index, "rowIndex": ri, "columnIndex": ci, "delta": cell})
        else:
            for ii, item in enumerate(section.get("items") or []):
                out += stream.push({"type": "section_item", "index": index, "itemIndex": ii, "delta": item})
    return out + stream.finish()


def remaining_answer(sent: str, full: str) -> str:
    """完整答案中尚未发送的部分；已发送内容不是其前缀时返回全文。"""
    return full[len(sent):] if full.startswith(sent) else full
