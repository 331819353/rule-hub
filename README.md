# 规则管理平台（Rule Hub）

业务人员在管理台登记数据源与结果表、配置分析单元和规则、按业务思路编排分析主题，并对外提供结构化业务结论接口。平台采用「**确定性 Go 系统能力底座 + 固定 LLM 规则润色 + 雙域 Skills/MCP/Service + 全局统一 Pi Agent**」架构：管理端使用 React，业务底座与 MCP Service 使用 Go，平台数据保存于 PostgreSQL，规则与主题结论推理统一由单个 Pi Agent 运行时通过标准 MCP 工具按需拉取上下文与聚合数据完成。

## 核心架构特性

- **系统能力底座（Go）**：确定性实现资产管理（PostgreSQL / MySQL / StarRocks / Oracle / HTTP API 数据源、全局与局部参数、结果表登记、字段与组织级权限控制）、分析单元（数据范围、过滤绑定与授权样本预览）、固定专用 LLM 规则润色（字段字典核对 + 当日 Redis 缓存）及对外结论网关（API Key 鉴权、限流、异步作业与审计）。
- **双域 `Skills + MCP + Service`**：
  - **规则配置（单元结论）**：方法论规范位于 [skills/rule-configuration/SKILL.md](skills/rule-configuration/SKILL.md)，Go 提供 `/internal/v1/mcp/rule-config`（JSON-RPC 2.0 over HTTP），暴露 `get_unit_context`（带编号的润色规则 `L1…`/`S1…`）、`process_dataset`（按润色后的逻辑规则执行声明式加工步骤：筛选、派生、分组汇总、排序、选取、截取与跨数据集关联（`join`，两侧来源行均可溯源），条件与分类分支可写比较/逻辑表达式，并可通过 `{param:编码}` 引用 `get_unit_context` 返回的本次参数值，由 Go 确定性计算并保存为带原始行映射的加工结果集 `p1…`，每步标注 `ruleRef` 并记录输入/输出行数）、`declare_assertions`（润色未生成断言的规则，由 Agent 在加工前先声明断言）、`verify_processing`（平台确定性核验加工：规则是否已实现或说明无需加工、`ruleRef` 是否有效，并在加工结果背后的原始数据行上执行润色生成的规则断言，含条件符合、排除、完整纳入与独立重算合计）、`query_dataset`（Go 侧确定性筛选、分组聚合与带行号采样，可查询原始数据集与加工结果集）、`compute`（以有理数精确计算占比、差额、增速等派生数字，运算数须取自本次加工、查询或计算结果）和 `submit_unit_conclusion`（提交时对账结论中的每个数字：按展示精度、百分比与万/亿单位，在本次加工结果集、查询结果、`compute` 结果与设计/规则阈值组成的数字台账中查找出处；`RULEHUB_NUMBER_CHECK=enforce`（默认）退回无法溯源的数字至多 2 次后标记为未完全验证，`audit` 只记录，`off` 关闭；并自动执行加工核验，未通过退回修正，最多退回 2 次后标记为未经验证交付；最后执行独立重算：另起一个 Pi 会话（[skills/recompute/SKILL.md](skills/recompute/SKILL.md)，`/internal/v1/mcp/recompute`），只拿到规则、设计思路、参数、原始数据集与遮盖了数字的结论句子，在原始数据的只读 SQLite 副本上用 SQL 独立推导每个数字，平台自行执行其 SQL 取值并按显示精度比对，差异退回主 Agent 修正或按编号说明争议，`RULEHUB_RECOMPUTE=enforce`（默认）/`audit`/`off`；结构规范化、证据行关联原始数据行，并随结论保存加工结果集与核验结果供预览核对）。固定 LLM 规则润色同时为每条逻辑规则生成加工核验断言（字段经字典核对后随润色结果保存），并为规定了输出表述的规则生成结论表述断言（`statements`：按对象定位数据行、按互斥组与优先级判定应命中的分支，核对固定文案、数值（展示精度、万/亿）、正负号、红色标注、对象顺序与范围；维度层级等需分析得出的取值以 `{ctx:名称}` 声明，由 Agent 分析后随提交的 `context` 提供），提交结论时与加工核验共用退回闸门。
  - **分析主题（最终结论）**：方法论规范位于 [skills/analysis-topic/SKILL.md](skills/analysis-topic/SKILL.md)，Go 提供 `/internal/v1/mcp/analysis-topic`，暴露 `get_topic_context`、`get_unit_conclusions`（并发实时调度单元结论，向主题层屏蔽原始明细行；总量较大时先返回单元摘要）、`get_unit_conclusion_detail`（按单元读取完整结论）和 `submit_topic_conclusion`。
  - **大型单元与主题**：上下文过大时 `get_unit_context` 分层返回（设计思路摘录与大纲、规则索引），其余内容经 `get_unit_context_part` 按需读取；逻辑规则过多的单元拆为共享加工结果与数字台账的分组子任务和一个汇总阶段，汇总失败时拼接分组发现交付；Pi 端按上下文预算省略较早的工具结果（只省略、不摘要，数据可重新读取），模型报告上下文超限时省略后重发，详见 [docs/development-guide.md](docs/development-guide.md)。
- **全局统一 Pi Agent（`assistant/`）**：单一运行时暴露 `GET /healthz` 与 `POST /internal/v1/agent/run`（支持 `Accept: application/x-ndjson` 实时活动流），内置 Skill Loader 与 MCP HTTP Client，按请求装载对应域 Skill 并动态挂载 MCP 工具完成结论生成。
- **聚焦与收敛**：
  - 移除预编译 JS 加工脚本与发布试跑管线，规则配置发布改为确定性校验与快照冻结；
  - 对外接口全面收敛为「**仅结论**」（移除对外规则服务与加工数据服务）；
  - 移除工作区排错助手，聚焦核心分析与结论交付链路。

## 用 Docker Compose 启动

安装 Docker 和 Compose 后，在仓库根目录运行以下命令。Compose 构建包含 Go 和 React 静态文件的 `rulehub` 镜像以及挂载 `skills/` 的全局 `pi` 镜像，启动 PostgreSQL 和 Redis，并等待服务就绪。

```sh
docker compose up --build -d --wait
```

打开[本地管理台](http://127.0.0.1:8080)，或运行 `curl -fsS http://127.0.0.1:8080/healthz` 检查平台库连接。按需将 `.env.example` 复制为 `.env` 并填写配置。默认使用海尔 IAM 登录，规则润色和结论生成需要配置可从容器访问的 OpenAI 兼容模型服务（规则润色支持独立配置 `RULEHUB_POLISH_MODEL_*`，未配置时自动回退复用 `RULEHUB_PI_MODEL_*`）。海尔 IAM 配置、合成样例登录和多实例端口见[本地 Compose 部署](docs/deployment-guide.md#本地-compose-部署)。

已有宿主机实例时，使用独立的 Compose 项目和备用端口启动，以保留原实例的数据和连接加密密钥。[多实例启动示例](docs/deployment-guide.md#本地-compose-部署)

## 配置、发布与 Agent 接入

1. **资产管理与分析单元**：登记数据库或 HTTP API 数据源，配置结果表及成员/服务账号的组织与字段权限。在分析单元的「数据范围」「统一参数」配置筛选与参数绑定，「效果预览」由 Go 引擎直接返回授权样本数据。
2. **规则配置与固定 LLM 规则润色**：绑定已发布分析单元，编写自然语言逻辑规则和样式规则。点击「生成润色」或「重新润色」由 Go 内置的固定 LLM 润色能力（`temperature=0` + 字段字典核对 + 当日 Redis 缓存）整理规则并标出待确认冲突与字段提示。「效果预览」经由 Go 调度全局 Pi Agent（装载 `rule-configuration` Skill + MCP）生成统一的结构化单元结论（标题、板块、表格/要点、强调色与证据行溯源）。点击「发布版本」确定性校验单元绑定、数据集范围与规则结构，冻结单元引用与已确认的润色规则快照（存在未解决的阻断冲突时提示先处理）。
3. **分析主题与对外结论 API**：组合多个已发布规则配置或分析单元并填写主题 Markdown 设计思路，「效果预览」经由 Go 调度全局 Pi Agent（装载 `analysis-topic` Skill + MCP）基于各单元结论综合生成主题最终结论。对外输出仅保留「结论」。
4. **外部调用与 SDK**：平台管理员在「API Key」为服务账号签发**长期有效**的换票凭据（`username` + `password`，无 30/90 天自动失效，支持随时重置密码或撤销）。外部业务方先调用 `POST /api/v1/auth/token` 换取短时票据（`accessToken: "rht_..."`，默认 3600 秒有效），携带 `Authorization: Bearer <accessToken>` 发现授权主题、读取结论 OpenAPI 契约、调用 `POST /api/v1/topics/{topicCode}/conclusions` 通过 **SSE（`text/event-stream`）** 仅接收纯净结论事件（`event: conclusion` 的 `title` 与 `section` + `event: done`，不泄露原始明细行、证据表或内部元数据），或通过 `Prefer: respond-async` 异步提交长任务并按 `executionId` 取回纯净结论（`{"title","sections"}`）。Python SDK（`RuleHub(url, username=..., password=...)` 自动换票、缓存并在到期或 `401` 时自动刷新，自动解析 SSE 流并提供 `stream_conclusions()`）和可选的只读 MCP stdio 适配器（读取 `RULEHUB_USERNAME`/`RULEHUB_PASSWORD`）位于 [sdk](sdk)。[调用契约](docs/api-contract.md)

## 项目文档

| 文档 | 内容 |
| --- | --- |
| [需求文档](docs/product-requirements.md) | 业务目标、R1–R11、首期范围、已确认决策及待决事项 |
| [产品设计文档](docs/product-design.md) | 管理台、租户与权限、分析单元/规则配置/分析主题编辑预览及版本管理 |
| [项目架构文档](docs/project-architecture.md) | 系统能力底座、双域 Skills/MCP/Service、全局统一 Pi Agent 及故障边界 |
| [技术开发文档](docs/development-guide.md) | 数据模型、统一结果表连接器、固定 LLM 润色、MCP 工具与并发发布语义 |
| [接口文档](docs/api-contract.md) | 管理端、对外结论服务、内部 MCP JSON-RPC 与统一 Pi Agent 接口契约 |
| [测试文档](docs/test-plan.md) | 工单样本、连接器验收矩阵、回归脚本与验收口径 |
| [部署文档](docs/deployment-guide.md) | 单机容器拓扑、环境变量（含润色模型回退与内部地址）、迁移及恢复 |

## 数据源、参数与缓存说明

- **数据库与 API 连接**：数据库支持 PostgreSQL、MySQL、StarRocks 和 Oracle（Oracle 数据库填服务名、可选 Schema，默认远程 TCPS / 回环 TCP）。API 连接支持「无鉴权」「令牌 / API Key（请求头）」和「海尔 IAM（用户授权）」，测试通过后可自动识别记录路径、字段类型与排序键并生成结果表。连接凭据使用部署密钥加密保存在平台库中。
- **局部参数与统一参数**：同一分析单元多个数据集共用条件可在「数据范围 → 局部参数」批量绑定；对外检索参数在「统一参数」关联，支持标量、清单、区间、按值映射、日期与时间戳自动转换，以及 API URL/JSON 固定查询参数映射。
- **分析单元语义搜索**：默认支持名称、描述与多标签筛选；配置 `RULEHUB_EMBEDDING_URL`、`RULEHUB_EMBEDDING_MODEL`（及可选 `RULEHUB_EMBEDDING_API_KEY`）后通过 PostgreSQL pgvector 补充语义检索。
- **当日 Redis 缓存**：规则润色按编辑人、草稿指纹、数据集元数据与字段字典自动复用当日缓存（UTC+8 午夜到期）。分析主题的单元结论与主题结论不缓存，每次调用均实时生成；Redis 不可用时润色等缓存平滑降级直连执行。

## 在宿主机运行和测试

在项目根目录仅启动容器中的数据依赖，并构建前端与 Pi Agent：

```sh
docker compose up -d --wait postgres redis
npm ci --prefix frontend && npm run build --prefix frontend
npm ci --prefix assistant && npm run build --prefix assistant
```

启动全局统一 Pi Agent（需提供共享服务令牌与模型配置）：

```sh
export RULEHUB_PI_TOKEN='local-dev-token'
export RULEHUB_PI_MODEL_URL='https://api.example.com/v1'
export RULEHUB_PI_MODEL='your-model-id'
export RULEHUB_PI_MODEL_API_KEY='your-api-key'
npm start --prefix assistant
```

在另一终端启动 Go 后端（固定 LLM 规则润色未单独配置 `RULEHUB_POLISH_MODEL_*` 时自动复用 `RULEHUB_PI_MODEL_*`）：

```sh
export RULEHUB_LOCAL_MODE=1
export RULEHUB_DATABASE_URL='postgres://rulehub:rulehub-local@127.0.0.1:55432/rulehub?sslmode=disable'
export RULEHUB_TICKET_DETAILS_URL='postgres://ticket_details_reader:ticket-details-local@127.0.0.1:55432/rulehub_ticket_details?sslmode=disable'
export RULEHUB_TICKET_DAILY_URL='postgres://ticket_daily_reader:ticket-daily-local@127.0.0.1:55432/rulehub_ticket_daily?sslmode=disable'
export RULEHUB_PI_URL='http://127.0.0.1:8091'
export RULEHUB_PI_TOKEN='local-dev-token'
export RULEHUB_INTERNAL_URL='http://127.0.0.1:8080'
go run ./cmd/rulehub
```

运行核心测试与回归：

```sh
go test ./...
npm test --prefix assistant
python3 -m unittest discover -s sdk
python3 -m unittest scripts/test_check_freshness.py
python3 scripts/smoke.py
python3 scripts/smoke_five_sources.py
python3 scripts/smoke_rule_plans.py
```

统一参数前端 E2E 回归：

```sh
npm ci --prefix frontend
npm exec --prefix frontend -- playwright install chromium
npm run test:e2e --prefix frontend
```

## 本地 Oracle 经营分析样例

使用新的平台 PostgreSQL 数据库启动并省略工单预置连接串时，首次登录创建空白本地项目。在 Oracle PDB 设置 `CURRENT_SCHEMA` 后运行 [样例 SQL](scripts/oracle-operations.sql) 生成 `OP_SALES_DETAIL_WIDE`、`OP_DAILY_KPI_WIDE` 和 `OP_MONTHLY_TARGET_WIDE` 三张合成表（按 `ORGANIZATION_ID` 隔离 `EAST`、`SOUTH`、`NORTH`、`WEST`）。登记结果表并授权后，可在规则配置与分析主题中通过统一 Pi Agent + MCP 确定性聚合完成经营分析与达标率结论生成。

规则回归可用 sbase 全面预算格式的[合成数据](scripts/sbase-budget.sql)（由 [生成脚本](scripts/sbase_budget_fixtures.py) 生成，可重复执行）：同样在设置 `CURRENT_SCHEMA` 后运行，生成全球收入/利润-国内、产品收入/利润-海外与产业利润趋势-国内/海外六张 `SB_*` 表。各表以 `ENTITY`（产业）与 `PARENT_ENTITY`（父产业）表示层级，金额单位为万元，同比与完成率为百分数；2026-11 期覆盖完成率（≤80、80–100、≥100 及边界）与亏损（年内首次亏损、较同期增亏/减亏、较目标增亏、同期盈利转亏等）规则的全部分支，生成脚本的 `CASES` 注明每个对象对应的分支。
