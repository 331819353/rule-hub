# 技术开发文档

本文约定 Rule Hub 的核心模块边界、持久化模型、统一结果表连接器、固定 LLM 规则润色、双域 `Skills + MCP + Service` 实现以及并发发布语义。系统全景见[项目架构](project-architecture.md)，HTTP 与 MCP 协议细节见[接口文档](api-contract.md)，前端交互见[产品设计](product-design.md)。

## 核心模块与分层职责

| 分层 | 代码位置 | 职责 |
| --- | --- | --- |
| Go 系统能力底座 | `cmd/rulehub`、`internal/platform`、`internal/engine`、`internal/connectors` | 身份与会话、数据源与结果表连接器、字段/组织授权、分析单元样本预览、固定 LLM 规则润色（`rule_polisher.go`）、规则配置与主题发布事务、对外结论网关（限流/异步作业/审计） |
| 双域 MCP Server | `internal/platform/`（`/internal/v1/mcp/rule-config`、`/internal/v1/mcp/analysis-topic`） | 签发短时 `Scoped Execution Token`，按 JSON-RPC 2.0 over HTTP 暴露确定性工具：`get_unit_context`、`declare_assertions`、`process_dataset`、`verify_processing`、`query_dataset`、`submit_unit_conclusion` 与 `get_topic_context`、`get_unit_conclusions`、`submit_topic_conclusion` |
| 双域标准 Skills | `skills/rule-configuration/SKILL.md`、`skills/analysis-topic/SKILL.md` | 声明单分析单元结论生成与跨单元主题综合结论的方法论、证据引用与自然中文表达规范 |
| 全局统一 Pi Agent | `assistant/src/` | 单一 Node.js + TypeScript 服务，基于 `@earendil-works/pi-agent-core` 与 `@earendil-works/pi-ai` 暴露 `POST /internal/v1/agent/run`，内置 Skill Loader 与 MCP HTTP JSON-RPC 2.0 Client（无 QuickJS 沙箱或预编译脚本执行器） |
| React 管理台 | `frontend/src/` | 资产管理、分析单元、规则配置（固定 LLM 润色 + 结构化单元结论预览）、分析主题（仅结论输出 + 主题结论预览）、版本与 API Key 管理（无工作区排错助手） |
| 外部 SDK 与 MCP 适配器 | `sdk/rulehub.py`、`sdk/mcp_server.py` | 零第三方依赖的 Python 仅结论客户端，以及基于官方 MCP Python SDK 的只读 stdio 适配器 |

## 数据源、登记与授权

| 记录 | 最小字段及约束 |
| --- | --- |
| 数据源 | `tenantId`、`sourceId`、`name`、`connectorType`（`postgresql`/`mysql`/`oracle`/`starrocks`/`api`）、连接配置、加密凭据、状态及最近测试记录 |
| 结果表登记 | `tenantId`、`sourceId`、`tableId`、`kind`、`metadataRevision`、`sortKeyFieldIds`、`organizationFieldId`。支持数据库表/视图及 HTTP API 自动识别或手动登记的结果映射 |
| 字段登记 | `fieldId`、`columnName`、`type`、`alias`、`enum`、可选样本取值 `sampleValues`。所有登记字段在读取时均允许为空；管理端内部配置使用 `fieldId`，对外契约与结论证据使用业务别名 |
| 数据授权 | 按 `tenantId`、主体（成员或服务账号）及 `tableId` 维护 `organizationIds`、`usableFieldIds`、`readableFieldIds`。实时权限检查在连接器查询、MCP 工具执行与执行结果重取时生效 |

### 统一结果表连接器契约

- 所有连接器（PostgreSQL、MySQL、StarRocks、Oracle、HTTP API）提供连接测试、目录浏览、字段元数据发现和按稳定排序键的授权行读取。
- 物理列裁剪在校验完整表结构后执行，仅读取本次查询所需的展示列、规则/过滤列、组织列与排序键列，防止未授权字段泄漏并及时发现列漂移（返回 `409 CONFIGURATION_UNAVAILABLE`）。
- 授权条件（`organizationIds` 与可计算/可读字段）始终与固定过滤条件、业务参数条件取交集。

## 固定 LLM 规则润色能力

- 实现位于 Go 后端（`internal/platform/rule_polisher.go`），直接调用 OpenAI 兼容 Chat Completions 接口（固定 `temperature=0`、严格 JSON Schema 结构化输出），不经过 Pi Agent。
- **配置回退**：优先读取 `RULEHUB_POLISH_MODEL_URL`、`RULEHUB_POLISH_MODEL`、`RULEHUB_POLISH_MODEL_API_KEY`（或 `RULEHUB_POLISH_MODEL_API_KEY_FILE`）；任一项未配置时自动回退至 `RULEHUB_PI_MODEL_*`，并兼容带或不带 `/v1` 后缀的基础地址。
- **输入与校验**：仅向模型提交逻辑/样式规则草稿、适用数据集范围与登记字段字典（不含任何原始业务行或凭据）；结果经过 `validateRuleOptimization` 校验并输出 `summary`、`logicCards`、`styleCards`、`changes`、`conflicts`、`fieldNotes` 与 `validationNotes`。
- **缓存**：通过校验的润色结果按编辑人、草稿指纹、数据集元数据与字段字典写入当日 Redis 缓存（`Asia/Shanghai` 23:59:59 到期）；原稿回退结果不入缓存。

## 双域 MCP 工具与确定性计算

### 1. 短时 Scoped Execution Token

Go 在发起规则配置效果预览、分析主题效果预览或对外结论查询前，先完成身份、权限、参数归一化与版本解析，然后签发短时单任务令牌 `executionToken`（绑定租户、操作者/调用方、有效表与组织授权、目标草稿或固定发布版本及归一化参数），并在任务结束或超时取消时立即失效。

### 2. 规则配置域（`/internal/v1/mcp/rule-config`）

- `get_unit_context`：返回单元名称、Markdown `designMarkdown`、润色后的逻辑/样式规则（逻辑规则编号 `L1…`、样式规则编号 `S1…`，供加工步骤的 `ruleRef` 引用）及字段提示、各数据集元数据（`id`、`datasetId`、`name`、`rowCount`、`partial`、`columns` 及有界 `sampleRows`）。
- `process_dataset`（`internal/platform/mcp_process.go`、表达式求值 `mcp_expr.go`）：接收 `{ dataset, name?, steps: [...], limit? }`，`dataset` 为授权数据集 `d1…` 或已有加工结果集 `p1…`。按顺序执行声明式步骤：`filter`（`conditions` + `match: all|any`）、`derive`（`field` + `expr` 算术表达式，`{字段}` 引用字段，支持 `+ - * / ( )`、`round`、`abs`、`days_between`、`hours_between`，基于 `big.Rat` 精确计算，任一操作数为空或除零时结果为空；或 `field` + `cases`/`default` 分类）、`aggregate`（`groupBy` + `metrics`）、`sort`、`select`、`limit`。每步可带 `ruleRef`（对应逻辑规则编号）与 `note`，并记录 `inputRows`/`outputRows` 与步骤明细。结果保存为本次执行内的加工结果集 `p1、p2…`，每行保留对原始授权数据集 1-based 行号的映射（链式加工时仍映射到最初的数据集）。返回步骤日志、字段与预览行（每行附 `_row`、`_src` 与 `_srcCount`）。单次执行至多 20 个加工结果集、每次至多 20 个步骤。
- 规则断言（`engine.RuleAssertion`，随润色结果保存在逻辑卡片 `assertions` 中）：固定 LLM 润色按卡片适用的数据集生成 0–6 条断言，平台先做结构校验（`DropInvalidAssertions`），再按字段字典核对字段并绑定数据集（`sanitizeRuleAssertions`），无法核对的断言被丢弃而不影响润色结果。类型：`rows_match`（参与结果的源数据行都满足条件）、`rows_exclude`（都不满足条件）、`covers`（输入中满足条件的源数据行都被纳入，含 `limit` 的结果不检查）、`total`（结果字段合计等于对输入中满足条件的源数据独立重算的求和或计数，含 `limit` 的结果不检查）。断言在加工结果的行级来源（lineage）上求值，因此分组汇总与链式加工后依然有效。
- `declare_assertions`：仅对没有润色断言的逻辑规则开放，须在任何加工步骤实现该规则之前调用；断言字段按源数据集校验，来源记为 `agent`（较低核验等级）。
- `verify_processing`（`internal/platform/processing_verification.go`）：接收 `{ waivers?: [{ ruleRef, reason }] }`，对未被替换（`replaces`）的加工结果集执行统一检查与断言：每条逻辑规则在其适用且有数据的数据集上须由某个加工结果集的步骤 `ruleRef` 实现或被 waiver 说明；`ruleRef` 须为已知且适用于该数据集的规则；断言逐个在实现该规则的结果集上求值。提示项包括实现规则后结果为空、派生字段过半为空、局部数据与断言无法检查。返回 `{ status: passed|warnings|failed, failures, warnings, rules: [{ ruleRef, level: polish|agent|none, implementations, waived, assertions: [{ status, detail }] }] }`。
- `query_dataset`：在 Go 侧对已授权数据行执行确定性筛选、分组（`groupBy`）、精确数值聚合（`count`/`sum`/`avg`/`min`/`max`/`count_distinct`）、排序（`orderBy`）、分页（`limit`/`offset`）和采样，每条明细行附 1-based `_row` 行号供证据引用。所有算术聚合均在 Go 内完成，禁止模型心算。
- `submit_unit_conclusion`：接收 `{ title, sections, references?: [{ dataset, row }], tones? }`（`dataset` 可为 `d1…` 或 `p1…`；引用加工结果集的行时证据附 `sourceDataset`、`sourceRows`、`sourceRowCount` 指向原始数据行），不做业务校验，仅结构规范化（无效引用忽略）后返回 `{ accepted: true, conclusion }`。提交时自动执行同样的核验：`failed` 时退回（`accepted: false`，`feedback` 列出未通过项），同一次执行最多退回 2 次，之后照常交付并将核验状态标记为 `unverified`。平台保存的单元结论另附 `verification`（核验报告）与 `processedDatasets`（每个加工结果集的步骤日志、字段及至多 100 行预览与来源行号），仅供管理端预览，返回给 Agent 的结论与对外结论接口均不包含；仅当没有任何可输出板块时返回 `{ accepted: false, errors, feedback }`（`isError: true`）。

### 3. 分析主题域（`/internal/v1/mcp/analysis-topic`）

- `get_topic_context`：返回主题名称、`topicDesign` 以及按章节排序的单元清单 `[{ id, sectionCode, title, design }]`。
- `get_unit_conclusions`：每次调用都由 Go 为各单元签发独立的 `rule-config` 执行令牌并并发调度全局 Pi Agent（`skill="rule-configuration"`）生成单元结论。向主题层仅返回 `[{ id, sectionCode, unit, status ("complete"|"partial"|"missing"|"failed"), notes, design, conclusion }]`，严格屏蔽底层原始明细行。
- `submit_topic_conclusion`：接收 `{ title, sections, references?: [string], tones? }`，不做业务校验，无效的单元/证据 ID 直接忽略，结构规范化后返回主题结论；仅当没有任何可输出板块时返回错误。

## 业务配置、字段类型与版本发布

### 字段类型与参数绑定

| 类型 | JSON 形状 | 支持比较与转换 |
| --- | --- | --- |
| `string` | 字符串（区分大小写） | `eq`、`in`、`notIn`、`isNull`；支持文本按值映射（`valueMap`） |
| `boolean` | `true` / `false`（输入兼容 `1`/`0`） | `eq`、`in`、`isNull` |
| `integer` | JSON 安全整数 | `eq`、`gt`、`gte`、`lt`、`lte`、`in`、`between`、`isNull` |
| `decimal` | 十进制精确数值字符串 | 同 `integer` |
| `date` | `YYYY-MM-DD` / `YYYYMMDD`（可自动适配源文本日期格式） | 同 `integer`，支持 `dateStartOfDay` 转换（按 `Asia/Shanghai` 零点） |
| `timestamp` | RFC 3339、本地日期时间或 Unix 毫秒时间戳 | 同 `integer` |

### 确定性发布与版本语义

- **分析单元发布版本**：校验数据范围、结果表、字段与参数绑定后，在事务内递增版本号并冻结快照。
- **规则配置发布版本**：不再编译或试跑 JS 加工脚本。发布时确定性校验已绑定的分析单元发布版本、数据集范围及已启用的规则结构，并冻结单元引用与已确认的润色规则快照。若当前 `ruleOptimization` 存在未解决的 `conflicts`，返回 HTTP 422 `RULE_OPTIMIZATION_CONFLICTS` 阻断发布；若缺少任何已启用的逻辑/样式规则，返回 HTTP 422 `INVALID_CONFIGURATION`。
- **分析主题发布版本**：校验各章节引用的规则配置或分析单元版本、统一检索参数与跨参数约束，仅允许输出类型为结论（`outputs: { conclusions: true }`；历史数据库记录中的旧字段静默兼容反序列化）。
- **并发与幂等**：所有保存携带 `draftRevision` 做乐观锁控制；所有发布携带 `expectedCurrentVersion` 与 `Idempotency-Key` 保证并发重试幂等；历史版本可恢复为新草稿后递增发布新版本，不影响已固定引用旧版本的下游主题或 API 订阅。
- **外部 API Key 与异步作业**：外部密钥仅存 SHA-256 摘要，订阅范围仅限 `conclusions`；同步和 `Prefer: respond-async` 异步结论查询共用参数校验、配额与执行归档逻辑（主题结论不缓存，每次调用实时生成），重取 `executionId` 时实时复查当前凭据与表级数据授权。
