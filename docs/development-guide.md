# 技术开发文档

## 编制与回归入口

规则计划的受限算子、精度和分组见 [calculation.go](../internal/engine/calculation.go)。新算子必须同时验证静态覆盖、授权明细路径、分组下推路径和业务解释。每个算子都须归入一个用途类别（[operator_category.go](../internal/platform/operator_category.go) 的 `operatorCategoryOf`，漏填时 `TestEveryOperatorHasCategory` 失败）；已发布的自订与组合算子按首步推导类别，不写入定义，版本指纹不变。Agent 用 `GET /api/v1/studio/operators?category=<类别键或中文名>&q=<关键词>` 按用途检索，返回类别清单与匹配的算子卡片。对外内容经 [compiledPayload](../internal/platform/compiled_runtime.go) 转义，不能向调用方暴露原始记录、内部 SQL 或模型文本。运行 [离线检查](../scripts/check-rulehub) 和 [本机验收](test-plan.md)，保留共用实例及项目 Schema。

> 外部 PostgreSQL 和 Redis 的连接参数见 [.env.example](../.env.example)。本机 `RULEHUB_DB_SCHEMA=rulehub`，平台启动时在该 Schema 内执行原有的[应用迁移](../internal/platform/migration.sql)。现有的业务数据源白名单和测试入口见[部署说明](deployment-guide.md)与[验收说明](test-plan.md)。历史连接类型仍可解析。

本文约定 Rule Hub 的核心模块边界、持久化模型、统一结果表连接器、DeerFlow 规则润色、双域 `Skills + MCP + Service` 实现以及并发发布语义。系统全景见[项目架构](project-architecture.md)，HTTP 与 MCP 协议细节见[接口文档](api-contract.md)，前端交互见[产品设计](product-design.md)。

## 核心模块与分层职责

| 分层 | 代码位置 | 职责 |
| --- | --- | --- |
| Go 系统能力底座 | `cmd/rulehub`、`internal/platform`、`internal/engine`、`internal/connectors` | 身份与会话、数据源与结果表连接器、字段/组织授权、分析单元样本预览、DeerFlow 规则润色（`rule_polisher.go`）、规则配置与主题发布事务、对外结论网关（限流/异步作业/审计） |
| 双域 MCP Server | `internal/platform/`（`/internal/v1/mcp/rule-config`、`/internal/v1/mcp/analysis-topic`） | 签发短时 `Scoped Execution Token`，按 JSON-RPC 2.0 over HTTP 暴露确定性工具：`get_unit_context`、`declare_assertions`、`process_dataset`、`verify_processing`、`query_dataset`、`compute`、`submit_unit_conclusion` 与 `get_topic_context`、`get_unit_conclusions`、`submit_topic_conclusion` |
| 标准 Skills | `skills/rule-polish/SKILL.md`、`skills/rule-configuration/SKILL.md`、`skills/analysis-topic/SKILL.md` | 声明规则润色（四类规则）、单分析单元结论生成与跨单元主题综合结论的方法论、证据引用与自然中文表达规范 |
| DeerFlow 智能体服务 | `agent/rulehub_agent/`（底座 `agent/deerflow/`，固定上游版本） | Python + FastAPI 服务，暴露 `POST /internal/v1/agent/run`。`mcp_run.py` 以 DeerFlow 的 `create_deerflow_agent` 建图，中间件负责轮次与退回上限、上下文预算和顺序执行工具；`mcp_client.py` 为 MCP HTTP JSON-RPC 2.0 客户端；`conclusion_stream.py` 产生对外 SSE 结论流 |
| React 管理台 | `frontend/src/` | 资产管理、分析单元（含规则配置页签：DeerFlow 润色 + 结构化单元结论预览）、分析主题（仅结论输出 + 主题结论预览）、版本与 API Key 管理（无工作区排错助手） |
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

## 规则润色技能（rule-polish）

- 自订算子的编写同样是 Skill + MCP 能力：技能说明在 `skills/operator-authoring/SKILL.md`，MCP 端点 `POST /internal/v1/mcp/operator-authoring`（`internal/platform/mcp_script_author.go`），提供 `get_operator_request`、`test_operator`、`submit_operator`。技能自行测试并修正，平台在提交时重新校验与测试；用户提供的测试数据只用于执行，取值不返回给技能。组合算子使用 `skills/operator-composition/SKILL.md` 与 `POST /internal/v1/mcp/operator-composition`（`get_composition_request`、`test_composition`、`submit_composition`），与编写技能共用同一个处理器。
- 编排中的算子检索与开发：`search_operators`（`operator_search.go`）按词与汉字二元组匹配，配置 `RULEHUB_OPERATOR_EMBEDDING_MODEL` 后叠加语义相似度（`operator_vectors.go`）：发布时在后台计算算子向量存入 `rulehub_operator_embeddings`，检索时只计算查询向量。相似度换算的上下限按 `Qwen3-Embedding-4B` 实测确定，换模型时须重新校准。`request_operator`（`operator_requests.go`）在工具调用内同步运行 `operator-authoring` 技能，等待时间由 `operatorDevelopAllowance` 加给编排运行；需求中的实际字段只用于平台试跑，不传给开发智能体。发布在独立事务中完成。
- 组合算子（`internal/platform/composite_operators.go`）的步骤保存在定义的 `flow` 中。`mapStep` 按位置识别取值应为字段、数字、表达式等，校验与代入入参都经过它；新增步骤类型或键时须同步 `slotOf` 与前端 `CompositeSteps.tsx`。执行时代入入参后逐步调用 `runProcessStep`，与分析单元的加工是同一套实现。核验前由 `expandSteps` 展开内部各步，因此截取、比率求和等检查与直接编排一致；新增读取步骤记录的检查时也要先展开。一步可以标注多条规则（`L1、L2`），读取编号一律用 `ruleRefs`。编排预览的当日缓存键包含可用算子的说明，发布或停用算子后不会命中旧结果。新增 MCP 域时须同时登记路由、`mcpEndpointURL` 与 `public_origin.go` 的内部入口。
- 规则润色是 DeerFlow 智能体的一个 Skill + MCP 能力：技能说明在 `skills/rule-polish/SKILL.md`，MCP 端点 `POST /internal/v1/mcp/rule-polish`（`internal/platform/mcp_rule_polish.go`），每次润色签发一个短时执行令牌。
- **只做规则整理**：技能把逻辑与样式草稿润色为四类卡片。数据加工阶段：计算规则（`category: calculation`，指标口径、统计方式、分组与公式）、过滤规则（`filter`，哪些数据或对象参与）、展示规则（`display`，加工结果的排序、取前几项、字段、单位与精度）；结论输出阶段：样式渲染规则（`render`）。一条草稿同时含过滤与计算时拆成多张卡片；样式草稿只能润色为展示规则或样式渲染规则。
- **样式渲染规则**（`engine.RenderRule`，`internal/engine/render_rule.go`，渲染卡片的 `renders`）：结构化的「条件 → 作用对象 → 样式」，条件沿用断言的字段 + 运算符写法，`target` 为整行 `row` 或字段 `field`，样式为调色板颜色（red、orange、yellow、green、blue、gray）、加粗与标签，同一张卡片按顺序取第一条命中规则。提交时平台按字段字典核对字段（字段名或业务标签，统一为字段名）。全部润色为渲染卡片的规则在覆盖矩阵中标记 `rendered`，发布编制不要求算子链覆盖。套用与核对见 `internal/platform/render_rules.go`：发布后的明细表逐行套用安全行内样式（文字先转义，整行标签只附首列）；单元分析上下文的卡片附 `category` 与 `renders`（含可直接使用的 `css`），`submit_unit_conclusion` 对包含条件字段列的结论表格逐行核对样式，缺失时以 `RENDER_STYLE_MISSING` 退回。润色不设计算子链、不查询业务数据，算子链在发布时由润色后的规则独立编制两路并试算核对。
- **工具**：`get_polish_context` 返回单元名称、草稿（`ruleId`、名称、指令、适用数据集）、数据集名称、登记字段字典（含少量样例取值，不含业务数据行或凭据）与参数；`submit_polished_rules` 提交 `summary`、`logicCards`、`styleCards`、`changes`、`conflicts`、`fieldNotes`、`validationNotes`、`statementContext`。平台先逐条指出可修正的问题（缺少类别、类别与分组不符、引用不存在或其他分组的草稿、草稿未被覆盖），再按 `ValidateRuleOptimization` 的规则校验结构、数据集范围与断言字段，未通过时把反馈退回技能重新提交。
- **独立复核是另一个技能**：断言与表述判定的入库复核由 DeerFlow 的 `rule-review` 技能完成（`skills/rule-review/SKILL.md`，MCP 端点 `POST /internal/v1/mcp/rule-review`，`internal/platform/mcp_rule_review.go`），提供 `get_review_request`、`submit_review`。每次复核是新的会话，只下发规则文字、字段字典与参数，不含润色者写的断言；提交时平台核对字段与条件表达式，问题逐条退回。抽样发现表述断言有问题时，修订交回 `rule-polish` 技能（上下文 `task` 为 `revise_statements`），断言格式只在该技能中维护。未启用智能体时记录标为未独立复核。固定模型客户端（`internal/platform/rule_polisher.go`）只用于规则编制与旧版主题计划，配置优先读取 `RULEHUB_POLISH_MODEL_*`，未配置时回退至 `RULEHUB_PI_MODEL_*`。
- 旧版润色保存的 `operatorChains` / `chainNote` 仅为读取已保存的草稿与版本而保留，平台不再使用；旧卡片没有 `category` 时，逻辑卡片按计算规则、样式卡片按展示规则展示，重新润色后按四类整理。
- **缓存**　本机 Compose 默认使用共享 Redis 7.4 的 DB 0。按人员、数据授权、草稿及字段字典隔离润色和预览，使用 `rulehub:local:` 前缀及 `Asia/Shanghai` 次日零点到期时间。正式主题结论不使用预览缓存。宿主机运行可直接传入 `RULEHUB_REDIS_*`。兼容旧的 `RULEHUB_REDIS_URL` 仅限同一共享实例，不可混用两组配置。

## 双域 MCP 工具与确定性计算

### 1. 短时 Scoped Execution Token

Go 在发起规则配置效果预览、分析主题效果预览或对外结论查询前，先完成身份、权限、参数归一化与版本解析，然后签发短时单任务令牌 `executionToken`（绑定租户、操作者/调用方、有效表与组织授权、目标草稿或固定发布版本及归一化参数），并在任务结束或超时取消时立即失效。

### 2. 规则配置域（`/internal/v1/mcp/rule-config`）

- `get_unit_context`：返回单元名称、Markdown `designMarkdown`、润色后的逻辑/样式规则（逻辑规则编号 `L1…`、样式规则编号 `S1…`，供加工步骤的 `ruleRef` 引用）及字段提示、各数据集元数据（`id`、`datasetId`、`name`、`rowCount`、`partial`、`columns` 及有界 `sampleRows`）。
- `process_dataset`（`internal/platform/mcp_process.go`、表达式求值 `mcp_expr.go`）：接收 `{ dataset, name?, steps: [...], limit? }`，`dataset` 为授权数据集 `d1…` 或已有加工结果集 `p1…`。按顺序执行声明式步骤：`filter`（`conditions` + `match: all|any`）、`derive`（`field` + `expr` 表达式，`{字段}` 引用字段，支持 `+ - * / ( )`、比较 `> >= < <= == !=`（成立为 1、否则为 0）、`and`/`or`/`not`、`round`、`abs`、`pct`、`growth`、`min`、`max`、`range_min`/`range_max`（取第 i 至 j 个参数的极值，范围为空时为空）、`if`、`is_null`/`is_not_null`、`days_between`、`hours_between` 与空值字面量 `null`，基于 `big.Rat` 精确计算，任一操作数为空或除零时结果为空，`and`/`or` 把空视为不成立；或 `field` + `cases`/`default` 分类）、`aggregate`（`groupBy` + `metrics`）、`sort`、`select`、`limit`、`join`（`with` + `on`，按键把另一数据集或加工结果集（可为自身，如按父编码关联父节点）的字段带入每一行；对方键重复时报错，要求先汇总或筛选；同源行并入 `_src`，异源行记入 `JoinedLineage`，并贯穿后续派生、选取与汇总）。条件（`filter` 与 `cases[].when`、`query_dataset` 的 `filters`）可写 `{ expr }`，由 `compileFilterConditions` 统一编译。单元参数由 `resolveUnitParameters`（`unit_parameters.go`）按单元 `unifiedParameterBindings` 解析（调用方传值优先，否则取参数资产默认值），随 `get_unit_context` 返回；`process_dataset`、`query_dataset` 与 `compute` 在执行前把 `{param:编码}`（日期参数可取 `.year/.month/.day`）替换为参数值，参数值同时登记进数字台账。每步可带 `ruleRef`（对应逻辑规则编号）与 `note`，并记录 `inputRows`/`outputRows` 与步骤明细。结果保存为本次执行内的加工结果集 `p1、p2…`，每行保留对原始授权数据集 1-based 行号的映射（链式加工时仍映射到最初的数据集）。返回步骤日志、字段与预览行（每行附 `_row`、`_src` 与 `_srcCount`）。单次执行至多 20 个加工结果集、每次至多 20 个步骤。
- 汇总指标 `median`（`aggregate`、`pivot` 与查询工具均可用，偶数个取中间两个的平均）；表述断言表达式另有 `median(x)`、整体汇总 `all_sum`/`all_avg`/`all_median`/`all_min`/`all_max(x)` 与 `all_count()`（对表述所在数据集按本次参数取到的全部行汇总，用于「高于全网中位数」这类对象与整体的比较；入库复核时以全部抽样行作为数据集）与 `nth_last(k, {排序字段}, x)`（对象各行按排序字段升序后倒数第 k 行的 x，用于「连续 N 期」「上月」类规则，配合对象条件 `期间 lte {param:…}`）、`max_streak({排序字段}, 条件)`（按排序字段相邻的行中条件连续成立的最长行数，空值中断）与 `streak_start`/`streak_end`（该段首/末行的排序字段数值，等长取最早一段）、`rank_desc`/`rank_asc(值, {分区字段}, 参与条件)`（对象的值在该表述定位到的、同分区且满足参与条件的对象中的竞争排名，并列同名次、下一名次跳过；入库抽样时每行视为一个对象）；两个时间字段可在比较中直接比较先后（按时刻）；断言条件值写成对象形式的占位（`{"param": "month"}`）时归一为 `"{param:month}"`；独立重算的 SQLite 数值列用 REAL 存储，整数值相除不再按整数除法截断。表述断言的「不应输出」按对象最后一次被提及的句子核对。润色结果中引用未声明参数的断言与表述（`{param:上月}` 之类）在入库前去除并给出提示，写成参数显示名的改写为参数编码（`param_refs.go`）；分析者在轮次上限前 4 轮仍未提交时，运行器提示其用已有结果提交，未通过的核验由最终提交标注为未完全验证。日期类参数另有 `{param:编码.prev_month}`、`{param:编码.prev_year}`（上一个月、去年同期，格式与参数值相同，月末日期截到目标月最后一天），引用未知部分的断言同样在入库前去除；参数可只声明不绑定字段（上下文参数），用于需要保留多期数据的环比类规则。表述断言的 `count(x)` 计 x 有值的行数；表述核对把对象所在列表的引导语（同一句中对象前最后一个冒号之前的文字，中间没有分号、且引导语不点名其他对象）计入关键词检查，不计入数值。独立阅读无法编译、但其输出分支全部带判定条件时，润色给出的无条件、未分组的「应输出」表述会被去除并提示。加工的 `window` 另有 `run_id` / `run_length`（对 0/1 标记字段按 `orderBy` 相邻连成段，给出段号与段长，非标记行为空），用于「连续 N 小时/期」；`rank` 规则要求并列同名次时 `orderBy` 不加区分并列的字段。表格行的表述核对以该板块标题作为引导语（如「各班总分前三名」）；表述数值核对也认带「时、月、名、第」等的数字（如「18时至21时」中的 18、21），数字台账仍把它们当文字；按排名列筛选（名次 <= 3）与 limit 一样视为截取，covers 与 total 断言不适用。
- 分析类加工步骤（`mcp_process_ops.go`）：`window`（`partitionBy` + `orderBy` + `windows`：`row_number`/`rank`/`dense_rank`、`cumsum`、`lag`/`lead`（`offset`）、`share`（占分区合计 × `scale`，默认 100）、`partition_sum/avg/min/max/count`；保留全部输入行与各自血缘，名次与累计类函数必须有 `orderBy`）、`compare_period`（`period` + `mode: mom|yoy` + `partitionBy` + `fields`：`previousPeriod` 按期间自身格式推算上一期或上年同期，支持 `YYYY`、`YYYY-MM`/`YYYYMM`/`YYYY/M`、`YYYY年M月`、ISO 周 `YYYY-Www`（跨年按该年 52/53 周）、`YYYYQn`、`YYYY-MM-DD`（闰日同比取 2 月末），生成 `<字段>_上期/_环比` 或 `_同期/_同比`，变化率 = (本期−基期)/|基期|×100，基期缺失或为 0 时为空；同一对象同一期间多行时报错）、`pivot`（`groupBy` + `field` + 恰好一个指标，取值按值排序展开为列，至多 60 列，行血缘为组内全部行）；`aggregate` 与 `pivot` 的指标另支持 `ratio_of_sums`（`field` 分子、`denominator` 分母、`scale`），即组的整体比率 sum(分子)/sum(分母)×scale。
- `process_dataset` 仅运行结构化步骤。旧 `sql` 步骤已停用，历史降级标记保留。Oracle 试点在 `internal/dbconnection/oracle_rule_plan.go` 按白名单编译参数化查询，调用者无法提交 SQL。
- 规则断言（`engine.RuleAssertion`，随润色结果保存在逻辑卡片 `assertions` 中）：DeerFlow 润色按卡片适用的数据集生成 0–6 条断言，平台先做结构校验（`DropInvalidAssertions`），再按字段字典核对字段并绑定数据集（`sanitizeRuleAssertions`），无法核对的断言被丢弃而不影响润色结果。类型：`rows_match`（参与结果的源数据行都满足条件）、`rows_exclude`（都不满足条件）、`covers`（输入中满足条件的源数据行都被纳入，含 `limit` 的结果不检查）、`total`（结果字段合计等于对输入中满足条件的源数据独立重算的求和或计数，含 `limit` 的结果不检查；结果字段或求和字段是比率、占比、平均值等不可相加的指标时（`nonAdditiveName`，按「率/占比/比例/平均/%」与 rate、ratio、pct、avg 等词判断），该断言必然失败，清洗时丢弃）。`total` 只在含该结果字段的加工结果上核对：一条规则常由多个结果集实现（逐项明细与合计），没有合计列的结果集不报告；实现该规则的结果集都没有该字段时，合并为一条 `ASSERTION_NOT_APPLICABLE` 警告并列出这些结果集。断言在加工结果的行级来源（lineage）上求值，因此分组汇总与链式加工后依然有效。
- 断言入库复核（`assertion_qualification.go`，润色未命中缓存时执行，结果随润色保存为 `assertionQualification`，润色页「断言入库复核」展示）：独立断言编写者（`rule-review` 技能、单独的系统提示词）只看到逻辑卡片的规则文字与字段字典，看不到润色断言与任何数据，为每条规则写行断言，经同样的结构与字段清洗；随后对每个卡片 × 数据集：① 由两种理解中出现的条件生成边界数据（数值阈值取 v−δ、v、v+δ，文本取命中值与其他值，包含类取含/不含，空值仅用于 is_null 类；先构造满足该理解的基准行，再逐个字段替换为各边界值；被汇总字段赋 2 的幂，使任意行子集的合计互不相同；≤ 60 行）；② 按该理解实现（筛选 + 合计列）作为参照，断言须在参照上全部通过，否则为 `invalid`（自相矛盾）；③ 变异测试：逐个条件翻转运算符（> 与 ≥、= 与 ≠、in 与 not in 等）、数值阈值向内移一步（漏掉紧贴边界的有效行）、去掉条件或整条筛选/排除、不筛选、结果为空，与参照选出相同行的变异记为等价、不计分，其余须至少一条断言不通过（被识别），有未识别的变异为 `weak`；④ 与润色断言逐行比较选择结果，不一致为 `disputed`。`invalid` 与 `disputed` 带具体边界行反馈退回编写者重写（每条规则至多 3 轮），`weak` 退回一次以补充 `covers`/`total`（编写者可说明理由保持不变）。最终 `qualified`/`weak` 采用编写者的断言；`disputed` 与 `invalid` 在润色断言自身通过边界与变异测试时沿用润色断言（`source: polisher`），否则不生成；`disputed` 另写入校验意见请业务确认；编写者擅自添加、另一方没有的数据质量条件（不为空、大于 0 等）在比较前去除（`reconcileGuards`）；文本条件取值须是字段的已知取值（枚举，或不超过 12 个的样例值），否则判为 `invalid` 并附已知取值退回重写；编写者不可用时保留润色断言并对其做边界与变异测试（`unavailable`）。表述断言另有入库复核，见下条。
- 表述断言入库复核（`statement_qualification.go`，在行断言复核之后执行，记录为 `statementQualification`，润色页「表述断言入库复核」展示）：独立阅读者（`rule-review` 技能、单独提示词）只看到规则文字、字段字典与参数说明，写出各卡片的分支判定逻辑（group、priority、when、present/absent），不写文案与对象定位。表达式变量经 `statementVarResolver` 归一：字段名、标签、来源名对应到字段，`{数据集:字段}` 去掉数据集前缀，`{param:…}`/`{ctx:…}` 原样作变量；独立阅读引用字段字典中没有的字段时不做比较（`unavailable`），其余检查照常。抽样数据：收集两种理解条件中的变量与数值字面量，以及对象定位条件中的文本取值（文本字段取比较值与字段已知取值，无已知取值时另加「其他」），每个字面量取自身、±1、±0.01 与相反数，另加 0、±1、2、±100、±1000；先取基准行（数值 100），逐个变量替换为各候选值，再加 300 行定种子随机组合，用真实表达式求值（含按对象汇总函数）。分支只作用于其对象定位条件命中的行。不判定的行：直接作除数（`/` 右侧或 `pct` 第二参数）的字段不为正、任一比较取不到值（空值或除零）；比较时另跳过违反任一方「字段 > 0 / ≥ 0 / ≠ 0」类守卫条件的行，并去掉 `round()` 后比较（是否先保留小数再判断不算分歧）。比较：每行按各分组选出的输出分支（absent 与无分支都视为不输出）得到签名，一方的划分细化另一方时视为一致（措辞拆分更细不算分歧），否则列出一方合并、另一方区分的数据行对；另外，一方完全不输出而另一方输出的行总是列出（规则要求的输出没有断言核对）；有上述情况记为分歧（`disputed`）。缺口：具名分组在其对象的可判定行上没有任何分支成立。错分支变异：同组中应写 A 却写成 B（核对内容完全相同的分支不计）以及应写 A 却未写，A 的关键词缺失、A 的 forbidden 或不输出分支的关键词出现、或 A 的数值表达式不同即可识别，否则为未识别；缺口或未识别变异为 `weak`。有问题时把具体数据行交给修订调用（润色模型与提示词，单卡片），修订版经 `DropInvalidStatements` 与 `sanitizeRuleStatements` 清洗，问题评分（分歧 ×100 + 缺口 ×10 + 未识别变异）更低且保留原有全部对象时才采用，至多 2 轮；仍有分歧时保留当前表述断言并写入校验意见。
- 表述断言（`engine.StatementAssertion`，逻辑卡片 `statements`，顶层 `statementContext` 声明 `{ctx:名称}`）：润色生成后经 `DropInvalidStatements` 结构校验与 `sanitizeRuleStatements` 字段核对（条件字段、表达式中的 `{字段}` 归一为字段名并试编译，单数据集卡片自动绑定）。`statement_check.go` 在提交时求值：结论文本按要点/段落、表格行（`列名：单元格；…`）切成单元并记录红色片段（`critical`/`below` 类、红色 CSS 颜色、styled tone）；对象按 name/aliases 的出现位置切分片段；每个对象按 conditions 定位唯一数据行（`{param:…}`、`{ctx:…}` 先替换；数值可带自己的 `datasetId`，在该数据集中按同一组条件定位对象行后计算，用于一行文案跨收入、利润等多个数据集），文本条件若写在了并列的编码列上（如把「Haier-制冷」写在 ENTITY 而非 ENTITY_NAME），核对时按本次实际数据纠正到唯一包含这些取值的列（规则断言与对象定位同样适用；润色时若字段有样例值也会先行纠正）；order/presence 的对象名单只要在本次任一数据集中能定位到即视为本期存在，同组内按 priority 取第一个 `when` 成立的分支；`present` 要求关键词、数值（期望值按展示精度比较，带万/亿时按基础单位换算）、正负号与红色，`absent` 要求不出现关键词；`order` 检查各板块以对象开头的单元顺序（同时提到多个对象的总结句不计入，失败反馈附出错的句子），`presence` 检查有数据的对象被提及；两者列出的都是规则的完整对象清单，清单中本期无数据的对象（如制冷产业的 Ferroli）不得带数字出现。整条断言的对象一个都定位不到时给出警告（多为定位条件与数据不符），不会静默通过；对象条件定位到多行时（如层级表按产业编码筛出该产业下全部节点），借用同一对象在其他断言中的定位条件（字段在本数据集也存在时）收窄，优先用能定位到唯一行的条件，定位不到行的条件可收窄为本期无该对象，收窄后仍定位到多行的 `statement` 对象视为「逐行对象」（如每条产线、每个分行、各科室；上限 100 行）：名称含 `{字段}` 占位时按每行取值命名（字段名忽略大小写与下划线），否则自动选结论中提及最多的取值列（同分时优先名称类、取值更多的列）为每行命名；同名多行（如门店的每个品类行）合并为一个跨多行的对象，对象名本身出现在每一行某列上时（如按「华东」定位到该大区的全部明细行）同样视为一个跨多行的对象；表述表达式可用对象汇总函数 `sum`/`avg`/`min_of`/`max_of`/`count()`/`sum_once({键},x)`（`compileStatementExpr` 专用，加工步骤中不可用），对该对象全部行计算，汇总之外的字段读对象的首行，须在各行一致，否则记为无法检查并提示按对象汇总；判定条件与数值可用 `{数据集ID:字段}` 引用其他数据集的字段（润色时校验并归一字段，生成结论时映射为 d-id），平台按对象条件中该数据集也有的字段以及两表共有、在对象各行取值一致的文本字段（编码、名称、期间等，按字段名或标签忽略大小写与下划线对应，数值列不作键）找到对应行，各对应行的被引用字段须一致；`values` 的独立 `datasetId` 在按条件定位不到唯一行时同样按此对应；order/presence 不展开；无法命名时才记为无法检查；结论中出现「不输出…文案」「不作提示」「按…口径输出…文案」等规则内部表述时以 `RULE_WORDING` 退回；与规则无关的文本不变量（`text_invariants.go`）：句中「未达/低于/不足/高于/超过 Y%」「处于 A%~B% 区间」与其所指的百分数矛盾时（所指为紧邻其前的百分数，带「均/都」时为句中此前全部百分数）以 `TEXT_COMPARISON` 退回，无论单元是否有表述断言；同一 group 中缺少 `when` 的分支排在其他分支之前或与之同级时（其后分支永远不会被选中，平台会据此要求错误的文案），`dropShadowedGroups` 丢弃整组；润色结果中只有对象不同的表述断言（组名、描述、数值标签中的对象名除外）在截断前合并为一条（`engine.MergeObjectStatements`），避免每对象一套分支超出每卡 24 条上限而丢掉后面的对象；`absent` 分支检查前会先屏蔽同一对象其他已命中分支要求的固定文案。期望值只在退回反馈中给出。测试见 `statement_check_test.go`。
- `declare_assertions`：仅对没有润色断言的逻辑规则开放，须在任何加工步骤实现该规则之前调用；断言字段按源数据集校验，来源记为 `agent`（较低核验等级）。
- `verify_processing`（`internal/platform/processing_verification.go`）：接收 `{ waivers?: [{ ruleRef, reason }] }`，对未被替换（`replaces`）的加工结果集执行统一检查与断言：每条逻辑规则与样式卡片中的展示规则（`S1`…，`chainCardRefs`；样式渲染规则除外）在其适用且有数据的数据集上须由某个加工结果集的步骤 `ruleRef` 实现或被 waiver 说明；`ruleRef` 须为已知且适用于该数据集的规则；断言逐个在实现该规则的结果集上求值。提示项包括实现规则后结果为空、派生字段过半为空、局部数据与断言无法检查。另对每个结果集执行与规则无关的通用不变量（`processing_invariants.go`）：汇总把层级表的节点与其下级一起计入（按父级字段识别层级，`HIERARCHY_DOUBLE_COUNT`）、汇总把合计/小计行与明细一起计入（`TOTAL_ROW_MIXED`）、对比率字段求和（`RATE_SUMMED`）、派生表达式对不同单位（元/万元/亿元/%）的字段做加减（`UNIT_MIXED`）均判为未通过；对比率取简单平均（`RATE_AVERAGED`）、未排序就取前 N（`LIMIT_WITHOUT_SORT`）为提示项。join 键不唯一时 `process_dataset` 已直接拒绝，不会放大行数。核验未通过时提交闸门固定退回 2 次，之后只要未通过项数比上一次退回时减少就继续退回，最多 4 次（`allowGateRejection`）；表述类反馈末尾附按对象汇总的待改清单。返回 `{ status: passed|warnings|failed, failures, warnings, rules: [{ ruleRef, level: polish|agent|none, implementations, waived, assertions: [{ status, detail }] }] }`。
- **规则共同约束同一份结果**（`rule_scope.go`）：核对计算规则的完整性与合计时，扣除同一链路中其他规则按自身断言排除的源行，因此「汇总全部月份」与「只取三月报表」不会互相矛盾。每份最终输出都须落实适用的筛选规则，漏筛时报 `FILTER_NOT_APPLIED`；筛选只针对个别指标时在 `waivers` 说明理由，理由作为提示保留。按汇总结果筛选（如只保留收入超过 100 万的组合）之后，完整性按筛选前核对，合计标为无法比较。相同未通过项连续出现时返回 `stalled`，不再要求返工。
- **取值写法**（`value_vocabulary.go`）：润色与复核读取各字段在授权数据中的实际取值（至多 5000 行、30 个取值，未读全时标 `samplesPartial`）。断言中的「2026年1月」「工程」按字段实际写法改为「2026-01」「工程渠道」，有歧义或是编码时不改。读取失败会记录 `field samples unavailable`。
- **整体值与占比**（`overall_values.go`）：`process_dataset` 用同一条链路去掉分组重算整体值，连同各行占比以 `overall` 返回，登记到数字台账并随重放带入主题；核对「高于整体」时用 `againstOverall`。只保留部分对象或多级汇总时不给出。
- **可推出的数字**（`derived_figures.go`）：台账中找不到的数字，按句中点名的对象、指标与运算用语验算（合计、占比、差额、倍数、均值）。没有点名对象或指标不符时仍算没有出处。
- **加工复用**（`process_reuse.go`）：一次任务内相同的加工请求沿用已有结果；以相同步骤并设置 `replaces` 可让已有结果取代多余的输出，不重算。独立重算不与主编排共用。
- **范围随数据传递**（`relation_claims.go`）：每份结果记录汇总前的取数条件 `scope` 与汇总后的入选条件 `selection`，随加工结果和主题材料交给撰写者。占比的基数只是入选对象时不能写成全部范围；两个指标「同向、反向、顺序相反」的说法按各对象逐对核对。
- **重复调用**：平台对相同加工保持幂等。智能体运行循环（`agent/rulehub_agent/mcp_run.py`）逐个执行工具，同一结果第二次被原样重交时终止加工；每次运行的日志带工具轨迹 `trace`，退回与出错附原因，用于定位多余往返。
- **无逐行条件的规则**：润色与独立复核都没有给出断言的规则（排序、小数位、按汇总结果筛选），`assertionSource` 为 `reviewed`，加工者不再自拟断言；复核有分歧或未润色的规则仍为 `none`，须先声明。
  - `FILTER_VALUE_PINNED`（`pinned_values.go`）：落实规则的 `filter` 步骤写死了规则与设计思路没有写明的对象或期间时判为失败，例如规则是「达成率低于 90% 的区域」，步骤却筛选 `区域 = 华南`。链路会用新的数据和参数重放，这类取值须由步骤算出（先筛出对象再 `join`、用 `dense_rank` 取最新一期）或引用 `{param:编码}`。状态码等未作分组的字段不检查。
- 即时检查与蜕变测试：`process_dataset` 每生成一个结果集就立即执行通用不变量（返回 `invariants.failures/warnings`），并做蜕变测试（`metamorphic.go`，输入 ≤ 20000 行时）：输入行倒序与轮换后重跑，结果（按值的多重集合，忽略列序）须不变，否则为 `METAMORPHIC_PERMUTATION`（常见于排序键并列时取前 N、名次与累计值）；首步为 all 筛选时加入一行不满足该筛选的数据，结果须不变（`METAMORPHIC_IRRELEVANT`）；仅含文本筛选、汇总、透视、排序、选取、截取的线性加工把全部数值输入乘以 7 重跑，各结果列须整体放大 7 倍或保持不变（`METAMORPHIC_SCALING`）。发现项随响应返回为 `metamorphic`，并在核验中作为提示项。核验报告另含规则覆盖：每条规则每个数据集的 `coverage`（按该规则断言的选择条件求出规则适用的源数据行数与实现该规则的结果集实际使用的行数，无选择条件时以全部输入行为基数，SQL 实现记为 `downgraded`），以及汇总 `coverage`（已实现/豁免/未实现规则数、断言与表述通过数、适用行与使用行），在预览页「规则覆盖」中展示。
- `compute`（`internal/platform/number_ledger.go`）：接收 `{ items: [{ label, expr }] }`（至多 20 项），表达式语法同 `derive`，另有 `pct(a,b)=a/b*100`、`growth(a,b)=(a-b)/b*100`，以 `{c1}` 引用之前的结果；表达式中的每个数字须在数字台账中按其书写精度找到（0–12 的整数与 10 的整数次幂除外），否则整次调用被拒绝；拒绝时一次列出全部找不到出处的数字，数字与台账值只差 10 的整数次幂时提示应写的换算式（如 `39788000 / 10000`）。结果编号 `c1…` 登记进台账。
- 数字台账与结论对账：台账由设计思路与规则中的阈值（含百分比的比例形式）、各数据集总行数与上下文样例行、未被替换的加工结果集单元格与步骤行数、`query_dataset` 返回的计数与行、`compute` 结果，以及源数据集（非截断）与未被替换加工结果集的整列合计组成。整列合计只收录可相加的数值列：文本或时间类型、含非数字值的列，以及名称含率/占比/比例/平均/均值/单价/名次/编码等的列不计合计。不收录 Agent 没有看到的原始行，避免偶然命中；整列合计每列只有一个值，偶然命中的机会远小于逐行收录，而模型最常写的正是这类合计。提交时从标题、板块标题、条目与表格中抽取数字（支持千分位、`%`/`‰`/「个百分点」、`千/万/百万/千万/亿/万亿`、`k`），排除日期与时间、序号与排名（第/前/后 N，N 年/月/日/名/期等）、标识符（L1、p2、Q3、TOP5）与 10 以内的整数；表格中列名为排名/名次/序号/编号等的整数单元格不参与对账，不带单位的单元格沿用列名末尾写明的单位（如「销售额（万元）」下的 1813.00 按 1813 万比对）。按显示精度的四舍五入区间比对绝对值（不带小数、单位与百分号且小于 1000 的整数视为计数，须与台账值完全相等）。模式由 `RULEHUB_NUMBER_CHECK` 控制：`enforce`（默认）退回至多 2 次后以 `unverified` 交付，`audit` 只记录，`off` 关闭。保存的单元结论附 `numberCheck`（`{ mode, status: passed|unmatched|unverified, total, matched, unmatched, traced, rejections }`），返回给 Agent 的结论与对外接口均不包含。
- 结论复核编排（`conclusion_review.go`）：由平台按检查结果决定调用哪个智能体，没有信号时不增加模型调用。
  - 结论含比较用语（`claim_check.go` 的 `claimPhrase`）→ `claim-check`，按用语数分批并行；平台用 `evaluateClaim` 计算真假。算得不成立时，由看不到上次结果的另一次运行重新对应，两次都不成立才算错误；修正智能体发现依据没有对应原文时可以说明理由保留原文。
  - 数字、归属、单位、趋势或比较有错，且能逐处定位（至多 12 段）→ `conclusion-revision`，一次改完全部问题，最多两次；提交次数用完仍有数字对不上时，平台只删去那一句；问题更多时仍由主题综合重写。
  - 用在主题结论（预览与正式请求）和作者编排单元时的结论；正式请求中的单元结论只是综合材料，不单独复核。结果记录在 `claimCheck`，不随对外接口返回。
- 独立重算（`chain_recompute.go`）：作者编排单元时，`chain-recompute` 与主编排并行，只依据规则草稿再编一条链，用平台内置算子计算，不建数据库。`compareChains` 先按对象、再按取值对应指标，命名与元／万元不同仍可比较。不一致时列出差异请作者确认，不裁决。旧的 `recompute`、`arbitration` 仍停用。
- 试点核对由 `oracle_trial.go` 在共享 Oracle 的同一只读事务中执行。门店用明细重算，预算用来源完成率和逐月数据独立核对。当前未启用双 Agent，旧内嵌数据库已移除。
- 未验证交付的标注与审计：`runUnitAnalysis` 在结论交付时汇总未通过的检查（加工核验未通过、数字未对上），写入结论的 `unverified`（对外接口同样包含），主题合成时在该单元的 `notes` 中注明，并经 `store.audit` 写入一条审计事件 `conclusion.unverified`（`rulehub_audit_events`，对象为单元标题与原因，预览与正式运行均记录；写入失败只记日志）。
- `query_dataset`：在 Go 侧对已授权数据行执行确定性筛选、分组（`groupBy`）、精确数值聚合（`count`/`sum`/`avg`/`min`/`max`/`count_distinct`）、排序（`orderBy`）、分页（`limit`/`offset`）和采样，每条明细行附 1-based `_row` 行号供证据引用。所有算术聚合均在 Go 内完成，禁止模型心算。
- `submit_unit_conclusion`：接收 `{ title, sections, references?: [{ dataset, row }], tones? }`（`dataset` 可为 `d1…` 或 `p1…`；引用加工结果集的行时证据附 `sourceDataset`、`sourceRows`、`sourceRowCount` 指向原始数据行），不做业务校验，仅结构规范化（无效引用忽略）后返回 `{ accepted: true, conclusion }`。提交时自动执行同样的核验：`failed` 时退回（`accepted: false`，`feedback` 列出未通过项），同一次执行最多退回 2 次，之后照常交付并将核验状态标记为 `unverified`。平台保存的单元结论另附 `verification`（核验报告）与 `processedDatasets`（每个加工结果集的步骤日志、字段及至多 100 行预览与来源行号；单元效果预览保留在用结果集的全部行，单个至多 5000 行、一次预览合计至多约 20000 行，超出标记 `truncated`），仅供管理端预览，返回给 Agent 的结论与对外结论接口均不包含；仅当没有任何可输出板块时返回 `{ accepted: false, errors, feedback }`（`isError: true`）。

### 3. 分析主题域（`/internal/v1/mcp/analysis-topic`）

- `get_topic_context`：返回主题名称、`topicDesign` 以及按章节排序的单元清单 `[{ id, sectionCode, title, design }]`。
- `get_unit_conclusions`：每次调用都由 Go 为各单元签发独立的 `rule-config` 执行令牌并并发调度 DeerFlow 智能体（`skill="rule-configuration"`）生成单元结论。向主题层仅返回 `[{ id, sectionCode, unit, status ("complete"|"partial"|"missing"|"failed"), notes, design, conclusion }]`，严格屏蔽底层原始明细行。
- `submit_topic_conclusion`：接收 `{ title, sections, references?: [string], tones? }`，不做业务校验，无效的单元/证据 ID 直接忽略，结构规范化后返回主题结论；仅当没有任何可输出板块时返回错误。

**章节与设计思路一致**（`internal/platform/design_gate.go`）：`designRuleOf` 把设计思路解析为三类约束——声明了展示标题（`Titles`，须完全一致并保持顺序）、写明板块数（`Count`）、写明内容或格式但没有标题（`Cited`，每个章节用 `designBasis` 逐字摘录各自对应的设计原文，不能重叠）。`submit_unit_conclusion`（分组阶段除外）与 `submit_topic_conclusion` 共用 `applyDesignRule`：不符时退回，至多 2 次；之后限定了标题的由平台删去多余章节并按声明顺序排列，其余照常交付并记录日志。`designBasis` 核对后清空，不随结论交付。「分析维度」「分析重点」下的列表只说明分析要点，不作为限制，除非另外写明「只要」等字样。

**主题深度分析**（`internal/platform/topic_materials.go`）：新发布的主题统一使用 `topic-plan/v2`。`compiledUnit` 为每个单元同时给出结论与 `material`（重放算子链得到的全部结果集；旧计算包为指标表与明细，明细至多 1000 行；没有规则的单元为授权数据）。`composeDeep` 先按单元设计思路撰写单元结论，再以 `analysis-topic` 技能综合。`newTopicMaterials` 把各单元的数据集合统一编号为 `d1…`，`get_topic_context` 返回 `datasets` 清单，并额外开放只读的 `query_dataset` 与 `compute`。提交时用数字台账核对，来源为单元结论、数据集合的行数与合计、查询和计算结果；退回 2 次仍未通过，或综合失败时，交付各单元结论并附说明。已发布的 `topic-plan/v1` 仍按原四种方式执行。没有生成方式、所引用单元也没有计算包的历史草稿沿用原来的综合流程，只提供单元结论。

### 4. 大型单元与主题：上下文分层、分组子任务与上下文预算

单元的设计思路、规则或数据量过大时，三层机制保证一次模型会话装得下、任务不中断（`internal/platform/unit_context_paging.go`、`topic_context_paging.go`，智能体端 `agent/rulehub_agent/mcp_run.py`）：

- **上下文分层**：`get_unit_context` 超过 48 KiB 时逐级降级——设计思路截为开头 2400 字并附标题大纲，仍超出则规则换成索引，再超出则省略样例行，并附 `contextPaging` 说明；Agent 用 `get_unit_context_part` 按编号或偏移读取其余内容。`get_topic_context` / `get_unit_conclusions` 超过 64 KiB 时改为单元摘要，完整结论经 `get_unit_conclusion_detail` 按单元读取。未超出预算时返回内容与以往完全一致。
- **分组子任务**：逻辑规则超过 24 条或规则文本超过 48 KiB 时，`runUnitAnalysis` 按顺序把规则打包为至多 6 组（每组至多 12 条、约 24 KiB），以并发度 3 运行分组子任务，再运行一个汇总阶段。各阶段使用独立执行令牌，但共享同一份执行状态（加工结果集 `p…`、豁免、声明断言、数字台账）。加工结果集记录建立它的阶段：同时在用的 20 个上限按阶段各自计算（单会话单元不变），含已替换在内的总上限随阶段数放宽；分组阶段的 `replaces` 只能替换本组建立的结果集，汇总阶段可替换任意结果集；上限与替换权限在保存结果时于锁内复核，避免并发分组同时越过上限。`compute` 同理：200 个计算结果的上限按阶段计算，单次调用在锁内完成编号、求值与登记，并发分组不会拿到相同的 `c…` 编号；`get_group_findings` 返回分组的计算结果（`computed`），汇总阶段可直接引用而无需重算。分组阶段只看到并只核验本组规则（其他分组的 `ruleRef` 不算未知规则），提交的是分组发现而非单元结论，按组独立计算退回次数，且不写入调用方的结论流；汇总阶段经 `get_group_findings` 逐组读取发现，撰写单元结论，提交时按全部规则执行完整闸门。汇总阶段失败时，平台把分组发现按组顺序拼接为单元结论（附全量核验结果，未通过标记为 `unverified`）交付；全部分组都失败才视为单元失败。
- **尝试时限**：单元级运行（规则配置预览、对外单元结论）首次尝试 300 秒，重试 180 秒；Go 通过请求头 `X-RuleHub-Pi-Budget-Ms` 把本次尝试的时限（比平台截止早 5 秒）告知智能体，智能体以此代替默认时限。主题级运行不变。
- **上下文预算（智能体端）**：每次请求模型前按「窗口 × 90% − 本轮输出预留（至多窗口的 1/4）− 系统提示与工具声明」估算预算；超出时把较早的工具结果（从最旧开始，先非上下文读取、后上下文读取；提交结果和最近 3 条结果始终保留）替换为一行说明，写明工具与调用参数，提示需要时重新读取。只省略、不做模型摘要，因此数字不会被转述失真。模型服务商报告上下文超限时，以更紧的预算（上次发送量的 60%）省略后重发本轮，至多 2 次；仍无法缩减时以 `context_overflow` 结束，Go 按可重试失败处理，并附 `retry_context_overflow` 反馈再试一次。`deerflow_agent_run` 日志记录 `prunedResults` 与 `overflowRetries`。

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
- **含规则的分析单元发布版本**：以效果预览为准（`internal/platform/preview_release.go`）。预览报告为每个在用结果集保存 `process_dataset` 的原始参数 `call` 与 `chainInputs`，`releaseFromPreview` 检查预览有结论、有链路，且影响链路的配置摘要 `chainDigest` 未变；发布时由 `freezePreviewChain` 冻结调用，运行时 `replayUnit` 重新读取授权数据并重放，不调用模型编制。没有规则也没有可计算指标的单元按纯单元发布。携带 `verifiedDigest` 时沿用人工编制的计算包与原有校验。
- **分析主题发布版本**：校验各章节引用的分析单元版本（含规则的版本须已冻结计算包）、统一检索参数与跨参数约束，历史数据库记录中的旧输出字段静默兼容反序列化；对外开放哪些接口在发布 Release 时选择。
- **对外接口**：结论（SSE）、数据与图表（JSON）各有独立路径。数据的完整加工结果随执行记录存入 `rulehub_result_rows`，翻页只读该表，24 小时到期后一并删除（`internal/platform/topic_result_pages.go`）。
- **版本、链路与 Release**：`internal/platform/operator_chains.go` 与 `topic_releases.go`。链路版本保存在分析单元的 `chains` 中；`tenantState.unitSnapshot` 在读取单元版本时附上应使用的链路（普通读取为适用的最新链路，Release 中为锁定的链路），`effectiveUnitVersion` 在最新单元没有链路时回到上一组匹配的版本，因此读取单元版本须经 `reference.snapshot`，不要直接使用 `Versions[n].RulePackage`。单元版本的 `chainDigest` 与链路的 `configDigest` 相同时链路仍适用。Release 是受管结论服务的版本，`lockedTopic` 保存已编制的主题配置，`releaseManifest` 锁定单元与链路；`releasesLocking` 阻止下线被锁定的版本。旧数据由 `migrateOperatorChains` 在启动时转换一次：封存的计算包转为链路版本，主题草稿改为跟随最新版本，原计算包保留给旧 Release 使用。
- **并发与幂等**：所有保存携带 `draftRevision` 做乐观锁控制；所有发布携带 `expectedCurrentVersion` 与 `Idempotency-Key` 保证并发重试幂等；历史版本可恢复为新草稿后递增发布新版本，不影响已固定引用旧版本的下游主题或 API 订阅。
- **外部 API Key 与异步作业**：外部密钥仅存 SHA-256 摘要，订阅范围仅限 `conclusions`；同步和 `Prefer: respond-async` 异步结论查询共用参数校验、配额与执行归档逻辑（主题结论不缓存，每次调用实时生成），重取 `executionId` 时实时复查当前凭据与表级数据授权。
