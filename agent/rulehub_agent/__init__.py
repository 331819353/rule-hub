"""Rule Hub 智能体服务：以 DeerFlow 为底座，实现 Rule Hub 的内部智能体契约。

Go 后端通过 POST /internal/v1/agent/run 调用本服务，请求体与已移除的 pi 服务一致（契约沿用）
（skill、mcpUrl、executionToken、task），另可携带 input 传入无需工具的结构化上下文。
各技能的业务说明来自仓库 skills/<name>/SKILL.md，DeerFlow 自身的技能扫描不读取它们。
"""
