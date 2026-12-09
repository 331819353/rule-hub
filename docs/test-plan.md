# 测试文档

本文定义 Rule Hub 的自动化回归层级、核心验收矩阵、本地部署核验口径与发布门槛。[需求文档](product-requirements.md) · [接口文档](api-contract.md) · [部署文档](deployment-guide.md)

## 核心自动化测试与回归命令

| 层级 | 命令 | 覆盖范围 |
| --- | --- | --- |
| Go 后端单元与集成测试 | `go test ./...` | 资产连接器、结果表与行列授权、分析单元预览、固定 LLM 规则润色（含 `RULEHUB_POLISH_MODEL_*` 回退与缓存）、双域 MCP Server（`rule-config` & `analysis-topic`）、确定性规则发布、结论网关、限流、异步作业、审计与 `docs` 检索 |
| 全局统一 Pi Agent 测试 | `npm run build --prefix assistant && npm test --prefix assistant` | `GET /healthz`、`POST /internal/v1/agent/run`（JSON 与 NDJSON 活动流）、Skill 加载（`rule-configuration` / `analysis-topic`）、MCP HTTP JSON-RPC Client（Mock MCP + Mock OpenAI 模型端点）、校验重试与错误处理 |
| 前端类型检查与构建 | `npx tsc --noEmit && npm run build --prefix frontend` | 无工作区助手残留、仅结论输出与 API Key UI、规则润色与结构化单元结论预览、分析主题结论预览 |
| Python SDK 与 MCP 适配器测试 | `python3 -m unittest discover -s sdk` | 仅结论 Python SDK 客户端（`discover_topics`、`openapi`、`parameters`、`query`/`conclusions`、异步 `job`/`execution`、拒绝 `rules`/`data`）与只读 stdio MCP 工具协议回归（安装 `sdk/requirements-mcp.txt` 时运行完整协议测试） |
| 结论新鲜度脚本离线回归 | `python3 -m unittest scripts/test_check_freshness.py` | `check_freshness.py` 以异步任务（提交、轮询、取回执行结果）查询 `output: "conclusions"`，覆盖新鲜/过期/缺失/非法/未来判定、任务失败、响应结构不符、总时长超时及拒绝旧版 `rules`/`data` 配置 |
| 本地工单闭环冒烟 | `python3 scripts/smoke.py` | 结果表登记与权限、数据库连接生命周期、分析单元预览与发布、规则配置确定性发布、仅结论主题发布、API Key 发现/OpenAPI/参数/撤权、所有权转移，以及确认助手和旧版 `rules`/`data`/`execution-plan` 已下线 |
| 五源端到端参数与权限回归 | `python3 scripts/smoke_five_sources.py` | PostgreSQL、Oracle、MySQL、StarRocks 和 HTTP API 五种数据源（各 12,004 条合成记录）的 31 项统一参数类型/映射/区间/空值、组织与字段权限、PostgreSQL 物理列裁剪及仅结论外部参数契约 |
| 规则配置发布与结论契约回归 | `python3 scripts/smoke_rule_plans.py` | MySQL + HTTP 双源下规则配置空规则拒绝、未解决润色冲突阻断（`422 RULE_OPTIMIZATION_CONFLICTS`）、无脚本确定性发布、仅结论 API Key 与多版本固定读取（支持 `--release-binary` 复验正式构建） |
| 统一参数前端 E2E 与 IAM 回归 | `npm run test:e2e --prefix frontend`（调用 `scripts/smoke_parameter_editor.py`） | Playwright 浏览器配置与发布统一参数、海尔 IAM OAuth 回调与会话续期、并发管理员降级保护、24 小时调用指标与混合审计日志 |

## 新架构关键验收矩阵

| 验收项 | 操作 | 预期结果 |
| --- | --- | --- |
| 固定 LLM 规则润色 | 触发 `POST .../rule-configurations/{code}/rule-optimization`（分别验证独立 `RULEHUB_POLISH_MODEL_*` 与回退 `RULEHUB_PI_MODEL_*`） | 由 Go 固定 LLM 客户端执行（`temperature=0`），不调用 Pi Agent；返回 `summary`、`logicCards`、`styleCards`、`fieldNotes` 与 `conflicts`；同日同草稿二次请求命中 Redis 缓存（`X-RuleHub-Cache: HIT`） |
| 无脚本确定性发布 | 保存合法规则草稿后调用 `POST .../rule-configurations/{code}/publish`；另测试含未解决 `conflicts` 的草稿与旧 `/execution-plan` 路由 | 合法草稿直接冻结分析单元版本引用与规则/润色快照发布成功，无需编译或试跑 JS 脚本；存在未解决冲突返回 `422 RULE_OPTIMIZATION_CONFLICTS`；`/execution-plan` 返回 `404` |
| 规则配置单元结论预览 | 调用 `POST .../rule-configurations/{code}/rule-conclusion-preview`（带 `Accept: application/x-ndjson`） | Go 签发短时 `Scoped Execution Token` 调度全局 Pi Agent（`skill: "rule-configuration"`），通过 `/internal/v1/mcp/rule-config` 的 `get_unit_context`、`query_dataset`、`submit_unit_conclusion` 产出通过行号与数字溯源校验的 `unitConclusion` |
| 长期账号密码换票与对外 SSE 结论查询 | 签发长期 API Key（无过期时间），调用 `POST /api/v1/auth/token` 换票；以错误密码、原始密码、有效票据调用 `POST /api/v1/topics/{code}/conclusions`；再分别执行密码重置与撤销 | 换票返回 `200 {accessToken:"rht_...", tokenType:"Bearer", expiresIn, expiresAt}`；错误密码与原始密码直调均返回 `401`；有效票据返回 `Content-Type: text/event-stream` 且只推送单行 `data:` JSON 的 `{"event":"message","answer":...}` 事件，逐 token 推送 HTML 增量，连接关闭即结束，无原始行/证据/元数据泄露；密码重置或撤销后旧票据立即返回 `401`；异步提交返回 `202` 且 `executionId` 重取仅返回纯净结论 |
| 对外接口仅保留结论 | 使用 API Key 请求 `GET /api/v1/topics`、`openapi.json`、`conclusions/parameters`，以及尝试访问 `/rules`、`/data`、`/api/v1/rule-services/*`、`/api/v1/data-services/*` | 仅返回 `outputs: { conclusions: <v> }` 与结论 OpenAPI 契约；旧规则与数据服务路由均返回 `404`；签发 API Key 传入非 `conclusions` 输出类型被拒绝 |
| 工作区排错助手彻底移除 | 检查前端页面顶栏/编辑页，并请求 `POST /api/v1/admin/records/{scope}/assistant/contexts` | 前端无任何助手按钮、聊天抽屉或诊断钩子；后端助手路由返回 `404` |
| 数据隔离与表级授权 | 收窄/撤销成员或服务账号的组织或字段权限后，重新执行分析单元预览、单元/主题结论生成与 `executionId` 重取 | 实时生效：仅读取授权组织与字段，越权或撤权返回 `403 FORBIDDEN`，历史执行结果重取同样被拒 |
| 管理员与审计保护 | 对最后两名有效 IAM 管理员并发降级；重启重跑迁移；查询调用统计与审计日志 | 始终保留至少一名有效管理员，不因重启恢复旧角色；24 小时调用统计与事务审计表完整可查 |

## 工单验收基准数据

本地工单闭环与冒烟脚本使用以下 7 条基准工单明细（`tbl_ticket_list`）及对应每日汇总（`tbl_ticket_daily`）：

| 工单号 | 组织 | 地区 | 创建时间（上海） | 优先级 | 测试工单 |
| --- | --- | --- | --- | --- | --- |
| T100 | org_a | east | 2026-11-03 10:15 | P1 | 否 |
| T101 | org_a | east | 2026-11-03 11:00 | P2 | 否 |
| T102 | org_a | west | 2026-11-03 12:00 | P1 | 否 |
| T103 | org_a | east | 2026-11-03 13:00 | P1 | 是 |
| T104 | org_b | east | 2026-11-03 14:00 | P1 | 否 |
| T105 | org_a | east | 2026-11-08 00:00 | P1 | 否 |
| T106 | org_a | east | 2026-11-01 00:00 | P2 | 否 |

标准筛选 `region = east`、`startDate = 2026-11-01`、`endDateExclusive = 2026-11-08`、固定条件 `is_test = false` 及组织授权 `org_a` 下，授权明细固定为 `T100`、`T101`、`T106`，每日统计为 11 月 1 日 1 条与 11 月 3 日 2 条。

## 本地部署与发布门槛

- 每次代码变更通过上述测试后，按当前本地服务管理方式重新构建并部署受影响组件（Go、前端静态资源、Pi Agent 镜像与 `skills/`）。
- 服务启动后必须检查 Go `/healthz`（`ready`）和 Pi `/healthz`（`ok`），并实测管理台页面与核心闭环接口（无工作区助手、分析单元样本预览、固定 LLM 规则润色与无脚本发布、单元结论预览、主题结论与仅结论对外 API）。
- 权限绕过、数据越权、发布版本损坏、测试或部署验证失败均阻断交付，并需记录具体阻塞原因与请求 ID。

## 多行业场景回归

`scripts/industry_fixtures.py` 生成零售（门店销售与目标）、制造（产线产量、良率与停机）、银行（分支机构贷款质量，总行→分行→支行层级）、电商（渠道周度转化与投放）、医院（科室运营与标准）五个行业的 Oracle 测试数据（`scripts/industry-scenes.sql`），`--expected` 按各场景规则输出期望结论数字与分支。各场景使用不同的参数（月份、工厂、周次）、数据形态（明细行重复属性、合计行、层级汇总、零值分母、加权平均）与规则写法，用于验证润色、表述断言（逐行对象）、独立重算与仲裁不依赖某一场景。将 SQL 以 HA_ANALYST 执行后注册结果表、配置场景与规则，再对比预览结论与期望值。
