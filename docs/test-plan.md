# 测试文档

本文定义 Rule Hub 的自动化回归层级、核心验收矩阵、本地部署核验口径与发布门槛。[需求文档](product-requirements.md) · [接口文档](api-contract.md) · [部署文档](deployment-guide.md)

## 核心自动化测试与回归命令

| 层级 | 命令 | 覆盖范围 |
| --- | --- | --- |
| 后端离线检查 | `scripts/check-rulehub` | 不启动外部数据服务，检查引擎、平台、连接器和应用入口，构建全部 Go 包 |
| Oracle 试点 | `python3 -B scripts/seed_rulehub_pilots.py --apply` | 仅对已核准的共享实例装载项目表。复跑不覆盖已有行，先核对表身份和预期行数 |
| 数据库核验 | 在已接入 `mock-data` 的 Go 构建环境传入 `RULEHUB_ORACLE_PASSWORD` 和 `RULEHUB_VERIFY_ORACLE=1`，运行 `go test -count=1 ./internal/dbconnection -run '^TestOraclePilot'` | 两个月逐一核对门店、国内和海外预算。断言对错误分支、错置金额和对象的拒绝 |
| 本机管理端验收 | `python3 -B scripts/smoke_rulehub_review.py` | 见 [README](../README.md) 的连接配置。首次仅创建两个本机验收版本，验证必填确认、过期摘要和幂等。以后复用已发布对象核对范围、试算和版本，不重复发布 |
| 业务审阅页面 | `npm run test:e2e --prefix frontend` | 用 `RULEHUB_E2E_BASE_URL` 指定已运行的本机测试登录实例。双路编制、两次确认、窄屏、退出重开和 HTTP API 未授权状态，浏览器不实际发布 |
| 管理台与全局 Pi | `npm run build --prefix frontend` 及 `npm test --prefix assistant` | 前端类型检查和构建，Pi 协议与工具回归 |

进一步验收仅对标明本机验收的编号运行。编制和可选模式会调用配置的模型，固定模式不会。

- `python3 -B scripts/smoke_compiled.py --count 20 --delivery --optional` 检查固定报告、智慧综合、深度筛选、SSE、章节查询、异步幂等和历史取回。交付检查只为验收主题签发短暂使用的凭据，并在结束时撤销。
- `scripts/seed_rulehub_metrics.py --apply` 需由 Python 3 执行。用已接入共享网络的 Go 构建环境传入两种密码、MySQL 公开证书指纹和 `RULEHUB_VERIFY_DIALECTS=1`，运行 `go test -count=1 ./internal/dbconnection -run '^TestSharedMeasureDialects$'`。对照两种单源及两个跨源方向的产线、银行、电商和住院日口径。随后按 README 执行 `smoke_cross_source.py`。
- `python3 -B scripts/verify_rulehub_switch.py` 盘点当前版本。附加 `--drill` 只允许指定零售验收主题按 v1、v2、v1 演练回切并比较报告，重复运行保留原有版本。

### 共享服务回归

核对项目 `.env` 中的连接目标和 `RULEHUB_DB_SCHEMA`。确认 Compose 只管理 Go 与 Pi，应用重启沿用项目表、索引和游标密钥。预先完成三个本机试点的配置，复跑不需要加载种子数据，也不需要拉取数据库或缓存镜像。

| 命令 | 验证范围 |
| --- | --- |
| `python3 -B scripts/smoke_five_sources.py` | 核对共享 PostgreSQL、Redis、Oracle、MySQL、StarRocks。确认七个数据集可读取，同一主题的样本预览可命中缓存，正式报告独立查询 |
| `python3 -B scripts/smoke_parameter_editor.py` | 用现有数据集验证参数编辑、搜索、绑定、按数据集筛选和依赖保护 |
| `python3 -B scripts/smoke_rule_plans.py` | 调用现有模型，验证确认拦截、双路编制、幂等发布、版本回切与启停 |
| `python3 -B scripts/smoke_rule_polish_save.py` | 调用现有模型，检查润色的 `MISS` 和 `HIT`、保存后重读、主动刷新和规则预览缓存 |

后三项只清理本次创建的验收对象。共享服务 Go 集成测试使用应用的连接校验，按需传入相应 `RULEHUB_DB_*` 或 `RULEHUB_REDIS_*` 环境变量及 `RULEHUB_VERIFY_PGVECTOR=1` 或 `RULEHUB_VERIFY_REDIS=1`。PostgreSQL 测试需传入项目 `RULEHUB_DB_SCHEMA`，仅使用只读查询或会话内临时表，Redis 测试键使用 `rulehub:test:` 前缀及到期时间，测试后按键清理。

旧版临时建库、自动部署五源及 HTTP 数据模拟入口已移除。以下工单及多行业场景保留为业务验收参考。共享实例的验收在本机单独执行，托管 CI 不启动数据库。

## 新架构关键验收矩阵

| 验收项 | 操作 | 预期结果 |
| --- | --- | --- |
| 固定 LLM 规则润色 | 触发 `POST .../rule-configurations/{code}/rule-optimization`（分别验证独立 `RULEHUB_POLISH_MODEL_*` 与回退 `RULEHUB_PI_MODEL_*`） | 由 Go 固定 LLM 客户端执行（`temperature=0`），不调用 Pi Agent；返回 `summary`、`logicCards`、`styleCards`、`fieldNotes` 与 `conflicts`；同日同草稿二次请求命中 Redis 缓存（`X-RuleHub-Cache: HIT`） |
| 无脚本确定性发布 | 保存规则草稿，经 `/validate`、`/rule-compile`、`/rule-verify` 核对并携带 `ruleReviewDigest` 和 `verifiedDigest` 调用 `POST .../rule-configurations/{code}/publish`；另测试含未解决 `conflicts` 的草稿与旧 `/execution-plan` 路由 | 合法草稿直接冻结分析单元版本引用与规则/润色快照发布成功，无需编译或试跑 JS 脚本；存在未解决冲突返回 `422 RULE_OPTIMIZATION_CONFLICTS`；`/execution-plan` 返回 `404` |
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

首批在共享 Oracle 上运行门店及预算试点。保留历史样例构造逻辑，禁止直接执行会删除或重建对象的旧样例 SQL。制造、银行、电商、医院等待方言和跨源执行阶段迁移。
