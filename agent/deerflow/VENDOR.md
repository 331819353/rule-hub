# DeerFlow 内置副本

- 来源：官方仓库 https://github.com/bytedance/deer-flow.git
- 固定提交：`2c0d1cbdecbd4ea4579003bb660133cd90dd8961`（2026-12-17，版本 2.3.0-dev）
- 内容：`backend/packages`（harness、extension-api，未含测试）、`backend/pyproject.toml`、`backend/uv.lock`、`backend/README.md`、`LICENSE`（MIT）。
- 规则：Rule Hub 不直接修改本目录。定制放在 `agent/rulehub_agent/`，以中间件、技能或配置实现；
  升级时从官方仓库取新提交整体替换本目录，并更新上面的提交号。
