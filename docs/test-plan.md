# 测试文档

本文定义 Rule Hub 的自动化回归层级、核心验收矩阵、本地部署核验口径与发布门槛。[需求文档](product-requirements.md) · [接口文档](api-contract.md) · [部署文档](deployment-guide.md)

## 核心自动化测试与回归命令

| 层级 | 命令 | 覆盖范围 |
| --- | --- | --- |
| 后端离线检查 | `scripts/check-rulehub` | 不启动外部数据服务，检查引擎、平台、连接器和应用入口，构建 `cmd` 与 `internal` 下的全部 Go 包，不含 `output` 中的历史证据 |
| 浏览器验收数据 | `export RULEHUB_E2E_DATA="$(python3 -B scripts/browser_fixture.py --prepare)"`，跑完用例后执行 `python3 -B scripts/browser_fixture.py --cleanup` | 在共享 MySQL 建立项目表 `rulehub_e2e_events`，登记并加入数据集目录，供 `scene-data-preview`、`rule-polish-on-save`、`parameter-editor`、`parameter-applicability`、`rule-dataset-aliases`、`rule-plan-publish`、`structured-conclusion` 七个用例文件使用。清理会删除引用该数据的单元与主题、用例参数和登记，并把第二个本机测试账号恢复为普通用户，保留数据表。`parameter-editor` 与 `parameter-applicability` 使用固定参数编码，每次复跑前先清理再准备。`parameter-editor` 会短暂调整测试账号的角色，不要与成员流程同时运行。`parameter-editor` 与 `rule-plan-publish` 会调用配置的模型 |
| Oracle 试点 | `python3 -B scripts/seed_rulehub_pilots.py --apply` | 仅对已核准的共享实例装载项目表。复跑不覆盖已有行，先核对表身份和预期行数 |
| 经营分析模拟数据 | `python3 -B scripts/business_analysis_fixtures.py --apply` | 重建共享 MySQL、StarRocks 中以 `rulehub_biz_` 开头的项目表（区域、产品线、渠道明细，预算、费用、同比与年内走势），不影响其他表。`--expected` 输出独立计算的期望值，用于核对结论、数据与图形卡片 |
| 经营分析矩阵 | 先运行 `python3 -B scripts/business_matrix_reference.py > <证据目录>/reference.json`，再以 `RULEHUB_E2E_BASE_URL=http://127.0.0.1:18080`、`RULEHUB_E2E_BROWSER_CHANNEL=chrome`、`RULEHUB_MATRIX_ROUND=<轮次>`、`RULEHUB_MATRIX_OUT=<证据目录>` 在 `frontend` 运行 `node node_modules/@playwright/test/cli.js test business-matrix.spec.ts --workers 3` | 普通成员从零建立 7 个单元、3 个多单元主题并发布重开，覆盖 MySQL、StarRocks 与筛选数据集、双维度、比率、占比、同比、汇总后筛选及元与万元混用。逐格比对独立 SQL 的期望值、顺序与最高最低说法；会调用配置的模型并留下测试单元 |
| 跨账号隔离 | `python3 -B scripts/smoke_isolation.py` | 以两个本机测试账号核对他人单元与主题的读取、预览、修改、发布、转移和删除均被拒绝，清单不含他人内容，预览结论只向数据授权相同的协作者展示，且他人的读取不改变本人的结论，缺少防伪令牌的写入被拒绝。只操作本次新建并在结束时删除的临时对象 |
| 对外接口 | `python3 -B scripts/smoke_release_api.py --param biz_period=2026-11 --variant biz_period=2026-08` | 签发一组只授权指定主题的临时 API Key，核对换票与拒绝、授权范围、数据分页、图形卡片、结论流、异步幂等与历史取回、省略参数等于默认值、重置密码与撤销后失效，结束时撤销凭据。签发前须取得同意，会调用配置的模型 |
| 重新生成结论 | `python3 -B scripts/smoke_regenerate.py --code <主题编号> --background`（单独发布的单元加 `--unit`） | 传 `"refresh": false` 的调用沿用成品；默认调用（省略 `refresh`）在数据没有变化时也重新撰写，之后传 `false` 的调用得到新结论；后台核对只更新核对时间，不重写。以应用库中成品的生成时间为准。会调用配置的模型，`--background` 会把本次成品的核对时间提前以触发核对 |
| Oracle 编排 | `python3 -B scripts/smoke_oracle_orchestration.py` | 普通成员以共享 Oracle 试点表建立临时单元，经润色与编排后逐格比对直接查询的结果。会调用配置的模型 |
| 数据库核验 | 在已接入 `mock-data` 的 Go 构建环境传入 `RULEHUB_ORACLE_PASSWORD` 和 `RULEHUB_VERIFY_ORACLE=1`，运行 `go test -count=1 ./internal/dbconnection -run '^TestOraclePilot'` | 两个月逐一核对门店、国内和海外预算。断言对错误分支、错置金额和对象的拒绝 |
| 本机管理端验收 | `python3 -B scripts/smoke_rulehub_review.py` | 见 [README](../README.md) 的连接配置。首次仅创建两个本机验收版本，验证必填确认、过期摘要和幂等。以后复用已发布对象核对范围、试算和版本，不重复发布 |
| 业务审阅页面 | `npm run test:e2e --prefix frontend` | 用 `RULEHUB_E2E_BASE_URL` 指定已运行的本机测试登录实例。双路编制、两次确认、窄屏、退出重开和 HTTP API 未授权状态，浏览器不实际发布 |
| 管理台与智能体 | `npm run build --prefix frontend`；智能体镜像内 `python -m agent_tests.test_contract` 与 `python -m agent_tests.test_mcp_run` | 前端类型检查和构建，智能体协议、运行循环与工具回归（脚本化模型 + 模拟 MCP） |

进一步验收仅对标明本机验收的编号运行。编制和可选模式会调用配置的模型，固定模式不会。

- `python3 -B scripts/smoke_compiled.py --count 20 --delivery --optional` 检查已发布旧版本的固定报告、草稿的深度分析（`--optional`）、SSE、章节查询、异步幂等和历史取回。交付检查只为验收主题签发短暂使用的凭据，并在结束时撤销。
- `scripts/seed_rulehub_metrics.py --apply --database <项目库>` 需由 Python 3 执行。用已接入共享网络的 Go 构建环境传入两种密码、MySQL 公开证书指纹和 `RULEHUB_VERIFY_DIALECTS=1`，运行 `go test -count=1 ./internal/dbconnection -run '^TestSharedMeasureDialects$'`。对照两种单源及两个跨源方向的产线、银行、电商和住院日口径。随后按 README 执行 `smoke_cross_source.py`。
- `python3 -B scripts/verify_rulehub_switch.py` 盘点当前版本。附加 `--drill` 只允许指定零售验收主题按 v1、v2、v1 演练回切并比较报告，重复运行保留原有版本。

### 共享服务回归

核对项目 `.env` 中的连接目标和 `RULEHUB_DB_SCHEMA`。确认 Compose 只管理 Go 与 DeerFlow 智能体，应用重启沿用项目表、索引和游标密钥。预先完成三个本机试点的配置，复跑不需要加载种子数据，也不需要拉取数据库或缓存镜像。

| 命令 | 验证范围 |
| --- | --- |
| `python3 -B scripts/smoke_five_sources.py` | 核对共享 PostgreSQL、Redis、Oracle、MySQL、StarRocks。确认七个数据集可读取，同一主题的样本预览可命中缓存，正式报告独立查询 |
| `python3 -B scripts/smoke_parameter_editor.py` | 用现有数据集验证参数编辑、搜索、绑定、按数据集筛选和依赖保护 |
| `python3 -B scripts/smoke_rule_plans.py` | 调用现有模型，验证确认拦截、双路编制、幂等发布、版本回切与启停 |
| `python3 -B scripts/smoke_rule_plans.py --operators` | 只用本机跨源试点的独立验收对象，追加预警分支，检查失效凭证、撤销、两个数据集共用读取、正式报告、SSE、异步重投、历史回放与回切，结束后撤销临时凭证并清理验收对象 |
| `frontend/e2e/operator-review.spec.ts` | 在本机已发布试点核对编制、追加、试算、撤销与窄屏显示，随后退出发布窗口，保留原版本 |
| `frontend/e2e/member-journey.spec.ts` | 以普通用户身份只操作页面，从登录走到发布主题并刷新重查，核对三区金额、排序、单位与加工行数，记录操作次数、各阶段耗时、最长无进展时间和外露术语。须设置 `RULEHUB_JOURNEY_ROUND` 与 `RULEHUB_JOURNEY_OUT`；`RULEHUB_JOURNEY_REFRESH=1` 时在每个智能体任务中途刷新页面 |
| `frontend/e2e/member-resilience.spec.ts` | 编排中改标签、离开、断网后任务仍完成，停止后保留原结果且执行记录为「已停止」。须设置 `RULEHUB_RESILIENCE_UNIT` 为已编排单元的名称 |
| `python3 -B scripts/smoke_rule_polish_save.py` | 调用现有模型，检查润色的 `MISS` 和 `HIT`、保存后重读、主动刷新和规则预览缓存 |

后三项只清理本次创建的验收对象。共享服务 Go 集成测试使用应用的连接校验，按需传入相应 `RULEHUB_DB_*` 或 `RULEHUB_REDIS_*` 环境变量及 `RULEHUB_VERIFY_PGVECTOR=1` 或 `RULEHUB_VERIFY_REDIS=1`。PostgreSQL 测试需传入项目 `RULEHUB_DB_SCHEMA`，仅使用只读查询或会话内临时表，Redis 测试键使用 `rulehub:test:` 前缀及到期时间，测试后按键清理。

旧版临时建库、自动部署五源及 HTTP 数据模拟入口已移除。以下工单及多行业场景保留为业务验收参考。共享实例的验收在本机单独执行，托管 CI 不启动数据库。

## 新架构关键验收矩阵

| 验收项 | 操作 | 预期结果 |
| --- | --- | --- |
| 规则润色技能 | 触发 `POST .../scenes/{code}/rule-optimization` | 由 DeerFlow `rule-polish` 技能经 `/internal/v1/mcp/rule-polish` 读取草稿与字段字典并提交；每张卡片带 `category`（计算、过滤、展示、样式渲染），样式渲染卡片带结构化 `renders` 且字段在字典中（`TestPolishRenderIssues`），结果不含算子链；发布明细表按渲染规则逐行套色、智能体结论表格逐行核对（`TestRenderDetailRows`、`TestCheckConclusionRenders`），渲染规则不要求算子链覆盖（`TestRenderedRulesNeedNoChain`）；缺少类别或漏覆盖草稿的提交被逐条退回（`TestRulePolishSkillOverMCP`）；同日同草稿二次请求命中 Redis 缓存（`X-RuleHub-Cache: HIT`） |
| 规则独立复核技能 | 同一润色请求未命中缓存时自动执行 | `rule-review` 技能经 `/internal/v1/mcp/rule-review` 只读取规则文字与字段字典，请求不含润色者的断言（`TestSkillReviewer`）；缺少规则、字段不在字典或条件无法解析的提交被逐条退回（`TestRuleReviewSubmit`）；表述断言的修订交回 `rule-polish` |
| 加工设计 | 编排含规则的单元；修改设计思路中的图形要求后再发布；删除一条规则后再次编排 | 先由 `processing-plan` 技能写明步骤、输出与用途，平台执行并核验后才撰写（`TestDesignThenWrite`）；来源、粒度、字段或图形不符的设计退回（`TestOutputProblems`）；图形按用途绘制，未安排的结果只在主题点名时展示（`TestDesignedCharts`）；图形要求变化须重新编排；沿用的设计在最新数据上重新执行（`TestInheritedDesignSettles`）；链路页可查看输出用途并导出 YAML |
| 输出规划 | 填写设计思路后预览主题的结论或图形卡片，再发布 | `output-plan` 技能提交的计划逐项核对，漏掉图形要求、摘录不实或编号不存在都会退回（`TestOutputPlanSubmit`）；三类输出按计划执行（`TestOutputPlanExecution`）；并发预览只规划一次，失败时照常交付（`TestPreviewOutputPlan`）；发布后正式请求不调用规划 |
| 单元、链路与 Release | 依次发布单元、编排并发布链路、发布主题与 R1；修改规则后只发布单元，再重新编排发布链路并发布 R2，最后切回 R1；另用同一 API Key 以 `serviceVersion` 分别调用 | 主题发布不开放接口；链路未跟上时主题沿用旧组合且 Release 返回 `422 RELEASE_BLOCKED`；R1 始终使用锁定的单元与链路，切换后默认调用随之改变；被锁定的单元版本不能下线 |
| 对外接口拆分与分页 | 以同一 API Key 分别调用 `/conclusions`、`/data`、`/charts`，并测试异步执行后取回；用返回的 `executionId` 逐页读取 `/data/{executionId}` 直到末页；再取消「数据」后重新发布重试 | 结论为 SSE，数据与图形卡片为 JSON；各页行数相加等于 `total` 且无重复；向 `/conclusions` 传 `type: "data"` 返回 400，未开放的接口返回 `409 OUTPUT_TYPE_UNAVAILABLE` |
| 单元版本的结论样式 | 发布含规则的单元后调用 `GET .../scenes/{code}/versions/{version}/conclusion`，再重新编排草稿后重试；另用数据授权不同的账号读取 | 始终返回发布时的结论且 `matched` 为真；授权不一致时返回 `exists:false` |
| 分析单元规则结论预览 | 调用 `POST .../scenes/{code}/rule-conclusion-preview`（带 `Accept: application/x-ndjson`） | Go 签发短时 `Scoped Execution Token` 调度 DeerFlow 智能体（`skill: "rule-configuration"`），通过 `/internal/v1/mcp/rule-config` 的 `get_unit_context`、`query_dataset`、`submit_unit_conclusion` 产出通过行号与数字溯源校验的 `unitConclusion` |
| 主题结论的期间与明细 | 主题设计写明「需要列出…明细」，材料、规则与参数均未说明期间，分别执行效果预览与正式结论请求 | 两处结论都含该明细表，对象齐全，缺少时由平台按加工结果补上；正文不出现「本月」「今年」等没有依据的期间用语；限定标题、板块数或篇幅的设计不增加明细板块 |
| 固定骨架缺行 | 单元设计思路列出「输出结构（仅此骨架，逐行渲染）」与多行带占位符的文案，让部分行没有对象命中、部分行缺少数据，执行效果预览 | 有命中的行全部写出；没有写出的行只在结论下方提示「本次未命中」或「缺少数据」，正文与对外接口不含这些说明 |
| 主题结论的金额写法 | 分别执行效果预览与正式结论请求，结果中含以元计的金额列 | 标题与正文中能与结果精确对应的金额都带「元」并统一两位小数，表格由表头标明单位；数量、占比及无法对应的数值保持原样；设计或规则另有单位、小数要求时按要求书写 |
| 长期账号密码换票与对外 SSE 结论查询 | 签发长期 API Key（无过期时间），调用 `POST /api/v1/auth/token` 换票；以错误密码、原始密码、有效票据调用 `POST /api/v1/topics/{code}/conclusions`；再分别执行密码重置与撤销 | 换票返回 `200 {accessToken:"rht_...", tokenType:"Bearer", expiresIn, expiresAt}`；错误密码与原始密码直调均返回 `401`；有效票据返回 `Content-Type: text/event-stream` 且只推送单行 `data:` JSON 的 `{"event":"message","answer":...}` 事件，按序拼接 `answer` 得到完整 HTML（综合多个单元时核对后一次推送），连接关闭即结束，无原始行/证据/元数据泄露；密码重置或撤销后旧票据立即返回 `401`；异步提交返回 `202` 且 `executionId` 重取仅返回纯净结论 |
| 旧对外接口下线 | 使用 API Key 请求 `GET /api/v1/topics`、`openapi.json`，以及尝试访问 `/rules`、`/api/v1/rule-services/*`、`/api/v1/data-services/*` | `outputs` 与 OpenAPI 只列出发行版开放的接口；旧规则与按服务编码的数据路由返回 `404`；签发 API Key 传入非 `conclusions` 输出类型被拒绝 |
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

- 每次代码变更通过上述测试后，按当前本地服务管理方式重新构建并部署受影响组件（Go、前端静态资源、DeerFlow 智能体镜像与 `skills/`）。
- 服务启动后必须检查 Go `/healthz`（`ready`）和智能体 `/healthz`（`ok`），并实测管理台页面与核心闭环接口（无工作区助手、分析单元样本预览、规则润色技能与无脚本发布、单元结论预览、主题结论与仅结论对外 API）。
- 权限绕过、数据越权、发布版本损坏、测试或部署验证失败均阻断交付，并需记录具体阻塞原因与请求 ID。

## 多行业场景回归

首批在共享 Oracle 上运行门店及预算试点。保留历史样例构造逻辑，禁止直接执行会删除或重建对象的旧样例 SQL。制造、银行、电商、医院等待方言和跨源执行阶段迁移。


### HTTP API 数据源回归

- `scripts/check-rulehub` 覆盖地址与协议校验、查询串编码、可控参数、字段推断、同步失败保护及编制依赖。`TestDatabaseAddressUnrestricted`、`TestBusinessAddressUnrestricted` 和 `TestAPIAddressUnrestricted` 防止地址白名单被重新加入。`TestOracleHostnameFollowsRedirect` 用本机回环上的模拟监听器核对主机名数据源可跟随 SCAN 重定向，`TestOracleRejectedRedirectIsExplained` 核对越界重定向的提示，`TestConnectionFailureLog` 核对日志不含用户名和密码。API 数据源不走数据库聚合下推。记录路径、游标或数据集单独引用的参数资产改变后，需要重新核对试算。
- 确认 `RULEHUB_DB_*` 指向现有共享 PostgreSQL 和项目 Schema 后，可运行 `RULEHUB_VERIFY_PGVECTOR=1 go test -count=1 ./internal/apiconnection -run '^TestSourceAPIWithSharedPostgres$'`。测试按请求游标执行只读序列查询，检查三页的鉴权、嵌套参数、重复键、字段映射、预览和完整读取，并确认第二页失败时不能完成登记。整个过程不监听 HTTP 端口，不访问外部接口，不写表。
- 运行 `RULEHUB_E2E_BROWSER_CHANNEL=chrome RULEHUB_E2E_BASE_URL=http://127.0.0.1:18080 npm run test:e2e --prefix frontend -- --grep 'HTTP API'`。验证完整地址粘贴、GET 和 POST 切换、JSON 正文校验、不设基址白名单、分页、请求预览、窄屏及凭据清理。已登记本机示例时另查 HTTP 204 与 401、保存凭据试连及不覆盖原配置的草稿试连。
- [本机 HTTP 示例](deployment-guide.md#本机-http-api-示例)导入后，运行 `RULEHUB_VERIFY_PGVECTOR=1 RULEHUB_VERIFY_HTTP_DEMO=1 go test -tags rulehub_testlogin ./internal/platform -run '^TestHTTPDemo'`。在共用 PostgreSQL 对照订单、门店、已完成金额、排行。运行 `python3 -B scripts/register_http_examples.py` 核对已登记的四个来源。

### 算子执行核对

- `TestOperatorLibraryApplications` 与 `TestOperatorChain*` 覆盖清单的四个属性、调用样式、引号转义、同名字段、分组计数、分月、跨源公式、两路提案、API 数据集授权与自定义固定版本。未授权字段、错误类型、超长链、内联实现和错误的串接顺序均须被拒绝。
- `frontend/e2e/operator-review.spec.ts` 在已登记的跨源规则上验证清单选择、光标插入、错误保留、编辑时禁用试算、手写链试算和撤销。核对 390 像素宽度下的弹窗及字段列表。

- 共享 PostgreSQL 测试增加 `./internal/engine` 包，运行 `-run '^(TestSourceAPIWithSharedPostgres|TestOperator.*)$'`。用数据库独立查询核对跨批平均、去重和计数。两个月份各三页，两份方案共六次进程内请求，月报保留十二组，预警取前五名。
- 在现有 `mock-data` 网络使用共享连接运行 `TestSharedMeasureDialects` 和 `TestOraclePilotReadOnly`。前者对每侧九个输入逐组比较完整明细、SQL 及两个版本的公式。后者核对固定 Oracle 试点的两个期间。测试不创建数据源。
- 旧版和新版的不可变摘要、修改授权、分月列表、资源边界、排序暂存释放和错误中断由 `scripts/check-rulehub` 覆盖。未授权的真实 HTTP 业务端点继续保持禁用。
- `python3 -B scripts/smoke_rule_plans.py --operators --agent` 额外触发算子设计和从清单串接两次模型调用。通过独立验收编号检查草稿不可直接发布、试算后登记、按版本复用、串接与停用后的固定版本执行。结束后仅停用本次创建的算子版本，保留注册审计信息。

### 数据中心整体验收

对照[附录 B](rule-sql-compilation-refactor.md#附錄-b-數據中心整合改造計畫)逐项验收。以下命令面向本机已运行的 Rule Hub 和已登记的共享试点。运行前确认本机测试登录可用、试点身份匹配、前端依赖与 Chrome 已安装。模型相关用例使用已配置的 Pi 并消耗调用额度。不要用启动新数据源的方式补齐环境。

```sh
scripts/check-rulehub
go vet ./...
npm run typecheck --prefix frontend
python3 -B scripts/smoke_centers.py --rules
python3 -B scripts/smoke_rule_plans.py --operators --count 3 --agent
python3 -B scripts/smoke_rule_polish_save.py
(
  cd frontend
  export RULEHUB_E2E_BASE_URL=http://127.0.0.1:18080
  export RULEHUB_E2E_BROWSER_CHANNEL=chrome RULEHUB_E2E_DESIGN_OPERATOR=1
  node node_modules/@playwright/test/cli.js test centers.spec.ts operator-review.spec.ts oracle-rule-review.spec.ts \
    scene-dataset-removal.spec.ts topic-unit-picker.spec.ts --trace off --reporter=line
)
```

- `smoke_centers.py` 默认检查基础数据集、多层过滤、局部及统一参数、修订与删除保护、错误断言、单步凭证拒绝、发布加工结果、再次聚合、双侧公式及组合算子的测试与发布。加入 `--rules` 可检查两个规则输入、四项润色成果、保存重开、独立试算、发布、服务调用及历史重播。重播前新建无关数据集，验证权限核对仍能通过。
- `TestRuleGrantScope` 和 `TestServiceAssetGrants` 验证无关建集、旧版本、双侧依赖、已撤回的上游权限。`TestArchivedAuthorizationTracksEverySourceBinding` 验证停用来源后原授权失效。
- Chrome 用例逐页遍历六组导航并在 1300 和 390 像素检查整页宽度。核对新建、过滤、分析单元选择、清单插入、拖动、修改后撤销试算凭证、服务契约和普通账号可见范围。其余用例覆盖单元与规则的一对一绑定、主题多选、移除数据集后的参数修复、Agent 版本复用、Oracle 和禁用外部 HTTP 端点的表单。
- 本机写入验收使用独立编号。脚本结束时移除创建的业务对象、停用测试算子并撤销临时授权。版本、执行统计及审计记录按系统保留规则处理。

### API 明细与 SQL 等价性

- 核对现有共享 PostgreSQL 的连接和项目 Schema 后运行 `RULEHUB_VERIFY_PGVECTOR=1 go test -count=1 -v ./internal/apiconnection -run '^(TestOperatorRelationSQL|TestSourceAPIWithSharedPostgres)$'`。检查四页输入与 30 组 SQL 的列顺序、空值、重复次数、统计、关联、窗口及透视。另查中途失败、同源复用、超限、取消和按月完整读取。测试不启动 HTTP 服务或临时库。
- `scripts/check-rulehub` 校验受限表达式和编译，包括三值逻辑、同名字段、授权、分月绑定、计划序列化与防篡改。`python3 -B scripts/smoke_centers.py --rules` 对现有本机试点验证多列加工发布、再次聚合、子链关联、规则调整、服务调用及回放。`centers.spec.ts` 的目录建集用例在桌面和 390 像素视口核对多列表格，再切回原单指标流程。

### 大规模 API 回归

确认现有共享 PostgreSQL 连接、项目 Schema 与凭据后，在项目根目录执行。集成用例从既有 PostgreSQL 查询分页数据，在进程内传入连接器。无额外数据库或监听服务。

```sh
RULEHUB_VERIFY_PGVECTOR=1 RULEHUB_LARGE_SCAN=1 go test -count=1 -timeout 30m -v ./internal/apiconnection -run '^TestOperator(LargeScan|RelationSQL|MetricPages|SnapshotScope|BrokenPages)$'
go test -count=1 ./internal/engine ./internal/platform -run '^Test(OperatorSpillGuards|StudioTaskIsolationAndCancel|CompleteSource)'
```

- `LargeScan` 按 49,999、50,000、50,001、10 万、100 万、500 万和 1,000 万行核对扫描与求和。10 万使用宽文本，100 万使用高基数分组，两者都验证跨页关联、排序、窗口、精确分位和排名。
- `RelationSQL` 在普通模式比较 18 行的小表、强制多段归并和独立 SQL。大规模模式对 50,001 行分 126 页读取，改变算子批次边界，逐格核对独立 SQL。
- `MetricPages` 核对 13 个月、52,104 行的跨期、左右值、集合、发布版本组合算子和名次。`SnapshotScope` 核对样本外字段和分片快照。`BrokenPages` 确保异常页不产生可交付结果。`OperatorSpillGuards` 核对匿名文件、认证失败、预算、取消与空间回收。
- 本地部署后复核 `/healthz`、`scripts/smoke_centers.py --rules --relations`、Chrome 的 `centers.spec.ts` 和 `oracle-rule-review.spec.ts`。同步与后台结果必须逐行相等，后台凭证可发布，重复查询不重新执行。

### 服务参数和算子链回归

- 执行 `scripts/check-rulehub`，检查类型和默认值、固定入参、日期和码表、清单和区间、同源分支隔离、具名形参、非法位置与错误查询。用 `go test -race ./internal/platform -run '^TestOperatorParameter' -count=1` 检查并发调用。
- 确认 `RULEHUB_DB_*` 指向既有共享 PostgreSQL 和 Rule Hub 项目 Schema 后运行下面的集成检查。测试仅在项目事务内临时写入加密查询模板，结束回滚。进程内检查正式连接器准备发出的请求，用共享库查询结果逐页应答。无监听端口、无外部请求，不注册新来源。

```sh
RULEHUB_VERIFY_PGVECTOR=1 RULEHUB_LARGE_SCAN=1 go test -tags rulehub_integration ./internal/platform -count=1 -run '^TestOperatorParameterService$' -v
```

- `TestResultPagesStored` 用同样的方式运行，在回滚的事务内保存 12345 行结果，逐页取回并逐行比对，确认删除执行记录时一并删除行。
- `TestDataServicePages` 以 `RULEHUB_CHECK_TOPIC` 指定的已发布主题走完正式调用链并逐页比对。它需要部署环境的连接密钥，先用 `go test -c` 编译，再以 `scripts/rulehub-compose run --rm --no-deps --entrypoint <测试程序> rulehub` 在应用镜像中运行；凭据与授权只写在回滚的事务内。
- 两条路径分别覆盖直接绑定和目录基础、过滤数据集。检查 JSON 解码、版本和章节、统一查询和必填约束、参数映射、每页取数、第二页暂时失败重试、同源两年份独立扫描、相同分支复用、聚合、自关联、阈值与结果行数。独立 SQL 校核交付表。错误参数不能触发任何读取。
- 部署到当前本机实例后运行 `python3 -B scripts/smoke_centers.py --rules --relations`。这会使用既有试点、调用配置的 Agent、发布临时业务对象并在验收后清理。检查试算凭证、异步任务、修改默认值后的历史版本、自定义算子参数、参数契约、OpenAPI、错误请求、SSE、幂等提交及历史回放。与浏览器验收分开运行。
- `frontend/e2e/centers.spec.ts` 在真实编辑器选择参数并在光标处插入引用，输入取首项的参数后只应显示一行。试算明细应列出编码、使用步骤和取值来源，不显示实参值。
- 唯一键锁定：`go test ./internal/platform -run "LockDatasetKey|JoinRequiresLockedKey|ReplayJoinAfterNewRows|ChainKeysFrozen"` 覆盖键的取得顺序、编排时退回不稳定的关联与同环比、发布后新增数据的重放，以及旧预览须重新编排。
- 失败原因：`go test ./internal/apiconnection ./internal/platform -run "FailureReason|ReplayFailure|ReplayReason|UnitError|ChainRunErrorExplains|NamedMismatch|InternalCause"` 覆盖原因定位、单元标题、字段名授权与内部信息不外泄；`npx playwright test failure-notice.spec.ts` 覆盖页面显示。
