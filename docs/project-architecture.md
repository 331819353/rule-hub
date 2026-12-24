# 项目架构

## 已编制版本的执行路径

[规则编制](../internal/platform/compiled_release.go)读取完整适用表，使用配置好的结构化模型接口发起隔离的两次请求。通用计算只接受逻辑字段和有界算子。Oracle 试点由固定业务定义和独立公式检查决定能否套用模板。查询文本由 Go 生成，授权、试算和正式执行使用同一套数据源登记。跨源结果先聚合再按业务键与期间关联。

[主题执行](../internal/platform/compiled_topic.go)在发布时锁定章节与预算。预览、同步和异步读取 [同一执行器](../internal/platform/compiled_runtime.go)。直接模式交付已核实指标，模板按规则汇总提示。可选模型只提交事实编号与动作，最终数字和样式由服务端组装。调用预留按执行和角色去重，失败不重发。下文的智能体交互路径用于旧版和编辑过程，不负责新执行包的正式取数与计算。

Rule Hub 采用「**确定性 Go 系统能力底座 + Skills/MCP/Service 能力封装 + DeerFlow 智能体服务 + 固定 LLM 规则编制**」架构。Go 负责身份与授权、资产与分析单元管理、版本发布、MCP 工具执行与对外结论网关；规则润色、单元分析与主题综合均由 DeerFlow 智能体装载对应技能完成，固定 LLM 只承担与智能体相互独立的断言复核和算子链编制；全局统一的 Pi Agent 按任务装载对应领域的标准 `SKILL.md`，通过 MCP JSON-RPC 工具按需拉取上下文与确定性聚合结果，输出经过溯源校验的结构化业务结论。

## 核心控制流与设计取舍

本架构基于三项核心聚焦：

1. **移除预编译 JS 加工脚本管线**：不再在规则发布阶段生成和试跑 JS 加工脚本，也不依赖 QuickJS 沙箱或分块 reducer。规则配置发布改为确定性校验与快照冻结；运行时数据筛选、分组聚合与采样由 Go 引擎通过 MCP 工具 `query_dataset` 确定性执行，消除大模型心算幻觉与脚本编译脆弱性。
2. **对外输出为结论、数据与图形卡片**：分析主题在同一个 Release 中开放 `/conclusions`、`/data`、`/charts` 三个接口，后两者直接取自规则加工结果，不调用模型。独立的规则服务（`rule-services`）与数据服务（`data-services`）已下线。历史数据库 JSONB 中的旧输出配置保持静默兼容反序列化，供审计留存。
3. **移除工作区排错助手**：取消前端聊天侧栏/抽屉、页面诊断钩子及后端 `/api/v1/admin/.../assistant/*` 与原 pi 服务的 `page-help` 链路，收敛运行时复杂度。

## 系统全景与服务边界

```mermaid
flowchart TD
    subgraph Client["前端与外部调用方"]
        UI["React 管理台"]
        Caller["外部业务方 / Python SDK / MCP Adapter (结论 / 数据 / 图形卡片)"]
    end

    subgraph SystemBase["Go 系統能力底座 (cmd/rulehub + internal)"]
        Assets["资产管理 (数据源 / 参数 / 结果表与行列授权)"]
        Units["分析单元 (数据范围 / 筛选绑定 / 样本预览)"]
        Polisher["规则润色校验 (覆盖 / 类别 / 范围 + 当日缓存)"]
        Reviewer["固定 LLM (规则编制)"]
        Gateway["对外结论接口网关 (API Key 鉴权 / 限流 / 异步作业 / 审计)"]
    end

    subgraph Capabilities["双域标准能力封装 (Service + MCP + Skills)"]
        Svc1["规则配置 Service & MCP (/internal/v1/mcp/rule-config)"]
        Skill1["skills/rule-configuration/SKILL.md"]
        Svc2["分析主题 Service & MCP (/internal/v1/mcp/analysis-topic)"]
        Skill2["skills/analysis-topic/SKILL.md"]
        Svc3["规则润色 Service & MCP (/internal/v1/mcp/rule-polish)"]
        Skill3["skills/rule-polish/SKILL.md"]
        Svc4["规则独立复核 MCP (/internal/v1/mcp/rule-review)"]
        Skill4["skills/rule-review/SKILL.md"]
        Svc5["比较用语核对 MCP (/internal/v1/mcp/claim-check)"]
        Skill5["skills/claim-check/SKILL.md"]
        Svc6["结论修正 MCP (/internal/v1/mcp/conclusion-revision)"]
        Skill6["skills/conclusion-revision/SKILL.md"]
        Svc7["独立重算 MCP (/internal/v1/mcp/chain-recompute)"]
        Skill7["skills/chain-recompute/SKILL.md"]
        Svc8["输出规划 MCP (/internal/v1/mcp/output-plan)"]
        Skill8["skills/output-plan/SKILL.md"]
        Svc9["加工方案 MCP (/internal/v1/mcp/processing-plan)"]
        Skill9["skills/processing-plan/SKILL.md"]
    end

    subgraph AgentRuntime["DeerFlow 智能体服务 (agent)"]
        Agent["DeerFlow 智能体 (POST /internal/v1/agent/run + MCP Client + Skill Loader)"]
    end

    UI -->|"管理配置 / 触发润色 / 效果预览"| SystemBase
    Caller -->|"X-API-Key / Bearer 结论查询"| Gateway
    Reviewer -->|"temperature=0 结构化调用"| FixedLLM["固定复核 LLM"]
    Gateway -->|"签发短时 Scoped Execution Token 调度任务"| Agent
    UI -.->|"规则/主题结论预览经由 Go 调度"| Agent
    Agent -->|"装载"| Skill1
    Agent -->|"装载"| Skill2
    Agent -->|"装载"| Skill3
    Agent -->|"MCP JSON-RPC 2.0 tools/call"| Svc3
    Svc3 --> Polisher
    Polisher --> Reviewer
    Agent -->|"MCP JSON-RPC 2.0 tools/call"| Svc1
    Agent -->|"MCP JSON-RPC 2.0 tools/call"| Svc2
    Svc1 --> Units
    Units --> Assets
    Svc2 -->|"并发调度单元结论"| Gateway
    Assets -->|"只读连接器"| Sources["Oracle / MySQL / StarRocks"]
    SystemBase -->|"持久化与语义索引"| PG[(外部 PostgreSQL + pgvector)]
    SystemBase -.->|"当日润色与预览缓存"| Redis[(共享 Redis DB 0)]
```

| 组件 | 职责与边界 |
| --- | --- |
| React + TypeScript 管理台 | 提供资产管理、分析单元编辑与样本预览、规则配置与润色确认（计算、过滤、展示、样式渲染四类规则）、结构化单元/主题结论预览、版本与 API Key 管理。所有写操作和推理调度均经由 Go 发起 |
| Go 系统能力底座 | 承载管理端 HTTP API、对外结论网关、数据源连接器、规则润色 MCP（`internal/platform/mcp_rule_polish.go`）、固定 LLM 客户端（`internal/platform/rule_polisher.go`）、MCP Server、版本快照事务、限流、异步作业与审计 |
| 双域 Skills（`skills/`） | 仓库内标准方法论规范：`skills/rule-configuration/SKILL.md` 规范单分析单元结论生成与溯源；`skills/analysis-topic/SKILL.md` 规范跨单元主题综合结论与限制声明 |
| DeerFlow 智能体服务（`agent/`） | Python + FastAPI 运行时（底座为固定版本的 DeerFlow），暴露 `GET /healthz` 和 `POST /internal/v1/agent/run`（支持 `Accept: application/x-ndjson` 活动流；对外结论接口使用 `Accept: text/event-stream`，智能体直接输出对外 SSE 契约，由 Go 原样转发）。根据入参装载对应 Skill，通过内置 MCP Client 连接 Go MCP 端点动态发现并调用工具，直至 `submit_*` 提交成功（平台不再做业务校验） |
| PostgreSQL 与 pgvector | 保存身份、会话、内容草稿与发布快照、结果表登记与数据授权、API Key 与调用统计、限流配额、异步作业、执行结果及分析单元语义向量索引 |
| 共享 Redis 7.4 | DB 0 保存规则润色、规则配置预览及主题样本预览的当日缓存。本机键以 `rulehub:local:` 开头，按 `Asia/Shanghai` 次日 00:00 到期。正式主题结论的成品保存在 PostgreSQL，按期重放链路核对数据，见接口文档「结论成品」 |
| 业务数据源 | 共享 Oracle、MySQL 或 StarRocks。查询按数据集、字段和组织授权取数，Oracle 试点仅接受全字段可读且无附加行限制的指定表 |

平台库和缓存是独立于项目的外部服务，连接参数由项目 `.env` 提供。Go 启动时在 `RULEHUB_DB_SCHEMA` 指定的 Schema 内自动创建表、索引并升级现有结构。业务数据源的连接与授权配置不受平台 Schema 影响。

## 双域 `Skills + MCP + Service` 边界

Go 在每次调度 DeerFlow 智能体时签发短时 `Scoped Execution Token`，该令牌严格绑定当前任务的租户/作用域、操作者或外部服务账号身份、有效表级与组织授权、目标草稿或固定发布版本以及归一化业务参数。Pi Agent 仅凭该令牌访问对应域的 MCP 端点，无法越权读取其他表、组织或未授权字段。

| 能力域 | Skill 文件 | Go MCP 端点与工具 | 底层 Go Service 职责 |
| --- | --- | --- | --- |
| **规则配置（单元结论）** | `skills/rule-configuration/SKILL.md` | `POST /internal/v1/mcp/rule-config` | 使用结构化加工、规则验证和数字台账。发布口径核对与 Oracle 固定试算由管理接口单独完成 |
| **分析主题（最终结论）** | `skills/analysis-topic/SKILL.md` | `POST /internal/v1/mcp/analysis-topic`<br>1. `get_topic_context`<br>2. `get_unit_conclusions`<br>3. `submit_topic_conclusion` | 返回主题设计思路与有序单元列表；并发以独立子任务调用 DeerFlow 智能体（`rule-configuration`）生成单元结论（带 `complete`/`partial`/`missing`/`failed` 状态），深度分析另提供各单元经规则加工后的数据集合（`query_dataset`、`compute` 只读查询），不提供加工前的原始明细；单元结论总量较大时先返回摘要，完整结论经 `get_unit_conclusion_detail` 按单元读取；接收提交结论（不做业务校验，无效引用忽略），组装主题最终结论 |

### 主智能体规划与执行

主题预览时，主智能体以 `output-plan` 技能读一次设计思路与可用的加工结果，产出一份输出计划：结论板块、点名的数据、图形要求，以及现有数据无法满足的内容。平台核对编号、指标、设计思路原文与板块约束，问题逐条退回修正，通过后保存到 `rulehub_output_plans`，发布时冻结在 Release 中（[output_plan.go](../internal/platform/output_plan.go)）。

之后按计划分头执行：各单元的结论由平台并行派给子智能体撰写，主题综合按计划的板块完成；数据与图形卡片由平台直接生成。规划由模型完成，派发、核对与交付由程序控制，因此子任务失败只影响该项，正式请求不增加规划时间。没有计划时按设计思路文字与数据选择。

## 权威状态与版本依赖

| 状态 | 权威来源与一致性要求 |
| --- | --- |
| 平台用户与会话 | PostgreSQL 保存 IAM 主体、平台角色、停用状态及管理会话。降级或停用操作强约束保留至少一名有效平台管理员 |
| 内容与所有者 | 管理请求按内容所有权隔离：普通用户管理自有对象，平台管理员可全局查看与转移所有权 |
| 结果表与数据授权 | 平台库存储连接配置（密码/令牌经部署密钥加密）、结果表登记及成员/服务账号的组织范围、可计算字段和可返回字段。Go 在查询和 MCP 工具执行前实时校验 |
| 外部服务账号与 API Key | 平台库存储主题结论订阅（仅 `conclusions`）、服务版本绑定、长期换票账号（`username`）、加盐密码哈希（`password_hash`）与 `token_version`（无固定过期时间，有效直至撤销）。密码仅在创建或重置时展示一次；重置密码或撤销立即递增 `token_version` 作废所有已签发票据 |
| 草稿、发布指针、版本快照及审计 | PostgreSQL 事务内递增值版本号并冻结配置快照。分析单元与分析主题独立发布编号；含规则的分析单元发布时在同一版本冻结规则/润色快照与计算包，阻断未解决的 `conflicts`（422 `RULE_OPTIMIZATION_CONFLICTS`）。新审计事件与业务变更同事务写入独立审计表 |
| 分析单元搜索 | 对当前账号可见的候选单元按关键词和标签检索；配置 `RULEHUB_EMBEDDING_*` 时复用 pgvector 补充业务描述语义排序 |

## 鉴权与数据隔离

1. **管理端用户**：Go 验证企业 IAM 身份并建立管理会话，写请求校验同源 `Origin` 与 CSRF Token。
2. **确定性样本预览与规则润色**：分析单元的「效果预览」直接在 Go 引擎执行授权查询并返回样本行；规则润色由 DeerFlow 的 `rule-polish` 技能经 MCP 仅读取规则草稿与登记字段字典，整理为计算、过滤、展示（数据加工）与样式渲染（结论输出）四类规则，不传输原始业务行、不生成算子链；样式渲染规则在结论输出时由平台按条件套用并核对；算子链在发布时由规则独立编制并试算核对。
3. **结论推理与 MCP 隔离**：规则配置效果预览、分析主题效果预览及对外结论 API 均由 Go 先完成身份、版本、参数与表级权限核验，再签发单次任务 `Scoped Execution Token` 调度 DeerFlow 智能体。所有业务数据读取与聚合均在 Go MCP Server 内按该令牌的实时授权裁剪。
4. **外部调用与换票认证**：外部调用方先以长期 `username` + `password` 调用 `POST /api/v1/auth/token` 换取短时签名加密票据（`rht_...`），再持 `Authorization: Bearer <accessToken>` 访问 `/api/v1/topics/*` 结论接口（默认 SSE 流式仅输出纯净结论）。支持 `Prefer: respond-async` 异步作业；按 `executionId` 取回历史结果时重新核验票据、`token_version`、订阅与当前表级数据授权。

## 故障范围与运行取舍

| 故障或取舍 | 影响与处理 |
| --- | --- |
| 平台 PostgreSQL 不可用 | `/healthz` 失败，无法核验身份、权限、配置、配额或版本，相关请求失败 |
| Redis 不可用 | 缓存读取失败时标记 `BYPASS`，直接执行润色或读取预览数据，无需启动其他实例 |
| 固定 LLM 不可用 | 规则编制不可用；断言的独立复核由 `rule-review` 技能完成，智能体不可用时标记为未独立复核；分析单元、样本预览与已有发布版本不受影响 |
| DeerFlow 智能体或推理模型故障 | 影响规则润色（返回 `fallback`，保留原草稿）、规则配置结论预览、分析主题结论预览与对外结论生成；资产管理、分析单元样本预览与已有发布版本保持可用。主题中个别单元失败或无数据时，以 `missing`/`failed` 状态记录限制说明，不阻断其余单元 |
| 业务源不可用、超时或字段漂移 | 返回明确的源错误或配置不可用错误；主题结论生成时跳过故障数据集/单元并在结论限制说明中披露，全部失败时返回错误 |
| 审计与调用追踪 | Go 统一关联 `requestId`、主体、作用域、对象版本、章节、状态与耗时；凭据、连接密钥与原始样本不进入常规日志 |

## 脚本执行器

自订算子的 Python 脚本由独立服务 `scripts`（`sandbox/`）执行，平台不在自身进程或智能体容器中运行用户代码。该容器没有网络（`network_mode: none`）、没有任何密钥或数据库连接，根文件系统只读，只通过共享卷中的 unix socket 与平台通信，socket 仅平台用户可连接。每次执行使用新的进程与专用系统用户，限制 CPU 与墙钟时间 30 秒、内存 512 MB、输出 48 MB、行数 50,000，结束后清理该用户的全部进程。标准库之外的模块由 `sandbox/requirements.txt` 声明，只在构建镜像时安装。测试时核对脚本符合算子模板（`internal/platform/operator_template.py`）：只有一个 `run(rows, params)` 方法，模块在方法内导入；已发布的版本照常执行。执行器不可用时返回 503，不会改在其他地方运行脚本。隔离测试见 `sandbox/test_isolation.py`。
