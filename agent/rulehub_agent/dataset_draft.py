"""dataset-draft 技能：为「直取」数据集补齐业务名称、分类、标签、说明和字段资料。

输入为 Go 端给出的来源对象结构（不含业务记录）。输出只接受输入里出现过的字段标识，
各项按长度裁剪；模型没给出的项保持空值，由人工在页面上补全。
"""

from __future__ import annotations

from typing import Any

TASK = (
    "根据输入中的来源对象结构，补齐数据集的业务定义与每个字段的业务资料。"
    "输出格式：{\"name\":…,\"category\":…,\"tags\":…,\"description\":…,"
    "\"fields\":[{\"id\":…,\"name\":…,\"unit\":…,\"description\":…}]}。"
    "fields 覆盖输入中的每个字段，id 原样使用输入的 id。"
)

LIMITS = {"name": 40, "category": 40, "tags": 80, "description": 200}
FIELD_LIMITS = {"name": 80, "unit": 20, "description": 200}


def _text(value: Any, limit: int) -> str:
    """把模型给出的值规整为去空白、按字符截断的字符串；非字符串视为未提供。"""
    return value.strip()[:limit] if isinstance(value, str) else ""


def make_validator(payload: dict[str, Any]):
    """生成针对本次输入的校验函数：字段标识必须来自输入，业务名称不能重复也不能使用保留名。"""
    known = [f.get("id") for f in payload.get("fields", []) if isinstance(f, dict)]

    def validate(output: dict[str, Any]) -> dict[str, Any]:
        result = {key: _text(output.get(key), limit) for key, limit in LIMITS.items()}
        fields = output.get("fields")
        if not isinstance(fields, list):
            raise ValueError("fields 必须是数组")
        seen: dict[str, dict[str, str]] = {}
        names: set[str] = set()
        for item in fields:
            if not isinstance(item, dict) or item.get("id") not in known or item["id"] in seen:
                continue
            column = {"id": item["id"], **{k: _text(item.get(k), n) for k, n in FIELD_LIMITS.items()}}
            if column["name"] in names or column["name"] == "__rowKey":
                column["name"] = ""  # 重名或保留名交给人工处理
            names.add(column["name"])
            seen[item["id"]] = column
        if not seen:
            raise ValueError("fields 中没有任何输入字段的 id")
        result["fields"] = [seen[i] for i in known if i in seen]
        return result

    return validate
