# 项目架构

Rule Hub 采用「**确定性 Go 系统能力底座 + 固定 LLM 规则润色 + 雙域 Skills/MCP/Service + 全局统一 Pi Agent**」架构。Go 负责身份与授权、资产与分析单元管理、固定 LLM 规则润色、版本发布、MCP 工具执行与对外结论网关；全局统一的 Pi Agent 按任务装载对应领域的标准 `SKILL.md`，通过 MCP JSON-RPC 工具按需拉取上下文与确定性聚合结果，输出经过溯源校验的结构化业务结论。

## 核心控制流与设计取舍

本架构基于三项核心聚焦：

1. **移除预编译 JS 加工脚本管线**：不再在规则发布阶段生成和试跑 JS 加工脚本，也不依赖 QuickJS 沙箱或分块 reducer。规则配置发布改为确定性校验与快照冻结；运行时数据筛选、分组聚合与采样由 Go 引擎通过 MCP 工具 `query_dataset` 确定性执行，消除大模型心算幻觉与脚本编译脆弱性。
2. **对外输出收敛为「仅结论」**：分析主题对外仅管理与发布结论服务（`conclusions`），下线对外规则服务（`rules` / `rule-services`）和加工数据服务（`data` / `data-services`）。历史数据库 JSONB 中的旧输出配置保持静默兼容反序列化，供审计留存。
3. **移除工作区排错助手**：取消前端聊天侧栏/抽屉、页面诊断钩子及后端 `/api/v1/admin/.../assistant/*` 与 Pi `page-help` 链路，收敛运行时复杂度。

## 系统全景与服务边界

```mermaid
flowchart TD
    subgraph Client["前端与外部调用方"]
        UI["React 管理台"]
        Caller["外部业务方 / Python SDK / MCP Adapter (仅结论接口)"]
    end

    subgraph SystemBase["Go 系統能力底座 (cmd/rulehub + internal)"]
        Assets["资产管理 (数据源 / 参数 / 结果表与行列授权)"]
        Units["分析单元 (数据范围 / 筛选绑定 / 样本预览)"]
        Polisher["固定 LLM 规则润色 (OpenAI 兼容接口 + 字段字典核对 + 当日缓存)"]
        Gateway["对外结论接口网关 (API Key 鉴权 / 限流 / 异步作业 / 审计)"]
    end

    subgraph Capabilities["双域标准能力封装 (Service + MCP + Skills)"]
        Svc1["规则配置 Service & MCP (/internal/v1/mcp/rule-config)"]
        Skill1["skills/rule-configuration/SKILL.md"]
        Svc2["分析主题 Service & MCP (/internal/v1/mcp/analysis-topic)"]
        Skill2["skills/analysis-topic/SKILL.md"]
    end

    subgraph AgentRuntime["全局统一推理引擎 (assistant)"]
        Pi["全局统一 Pi Agent (POST /internal/v1/agent/run + MCP Client + Skill Loader)"]
    end

    UI -->|"管理配置 / 触发润色 / 效果预览"| SystemBase
    Caller -->|"X-API-Key / Bearer 结论查询"| Gateway
    Polisher -->|"temperature=0 结构化调用"| FixedLLM["固定润色 LLM"]
    Gateway -->|"签发短时 Scoped Execution Token 调度任务"| Pi
    UI -.->|"规则/主题结论预览经由 Go 调度"| Pi
    Pi -->|"装载"| Skill1
    Pi -->|"装载"| Skill2
    Pi -->|"MCP JSON-RPC 2.0 tools/call"| Svc1
    Pi -->|"MCP JSON-RPC 2.0 tools/call"| Svc2
    Svc1 --> Units
    Units --> Assets
    Svc1 --> Polisher
    Svc2 -->|"并发调度单元结论"| Gateway
    Assets -->|"只读连接器"| Sources["PostgreSQL / MySQL / StarRocks / Oracle / HTTP API"]
    SystemBase -->|"持久化与语义索引"| PG[(PostgreSQL + pgvector)]
    SystemBase -.->|"可选的当日润色缓存"| Redis[(Redis)]
```

| 组件 | 职责与边界 |
| --- | --- |
| React + TypeScript 管理台 | 提供资产管理、分析单元编辑与样本预览、规则配置与固定 LLM 润色确认、结构化单元/主题结论预览、版本与 API Key 管理。所有写操作和推理调度均经由 Go 发起 |
| Go 系统能力底座 | 承载管理端 HTTP API、对外结论网关、数据源连接器、固定 LLM 规则润色客户端（`internal/platform/rule_polisher.go`）、双域 MCP Server、版本快照事务、限流、异步作业与审计 |
| 双域 Skills（`skills/`） | 仓库内标准方法论规范：`skills/rule-configuration/SKILL.md` 规范单分析单元结论生成与溯源；`skills/analysis-topic/SKILL.md` 规范跨单元主题综合结论与限制声明 |
| 全局统一 Pi Agent（`assistant/`） | 单一 Node.js + TypeScript 运行时，暴露 `GET /healthz` 和 `POST /internal/v1/agent/run`（支持 `Accept: application/x-ndjson` 活动流；对外结论接口使用 `Accept: text/event-stream`，Pi 直接输出对外 SSE 契约，由 Go 原样转发）。根据入参装载对应 Skill，通过内置 MCP Client 连接 Go MCP 端点动态发现并调用工具，直至 `submit_*` 提交成功（平台不再做业务校验） |
| PostgreSQL 与 pgvector | 保存身份、会话、内容草稿与发布快照、结果表登记与数据授权、API Key 与调用统计、限流配额、异步作业、执行结果及分析单元语义向量索引 |
| Redis（可选，默认关闭） | 保存固定 LLM 规则润色结果与规则配置预览的当日缓存（`Asia/Shanghai` 次日 00:00 到期）；分析主题的单元/主题结论不缓存，每次实时生成。Redis 不可用时降级为直连执行 |
| 业务数据源 | 已登记的 PostgreSQL、Oracle、MySQL、StarRocks 或 HTTP API 结果集。Go 连接器按登记的只读目标、字段类型、组织范围和稳定排序键读取数据 |

## 双域 `Skills + MCP + Service` 边界

Go 在每次调度全局 Pi Agent 时签发短时 `Scoped Execution Token`，该令牌严格绑定当前任务的租户/作用域、操作者或外部服务账号身份、有效表级与组织授权、目标草稿或固定发布版本以及归一化业务参数。Pi Agent 仅凭该令牌访问对应域的 MCP 端点，无法越权读取其他表、组织或未授权字段。

| 能力域 | Skill 文件 | Go MCP 端点与工具 | 底层 Go Service 职责 |
| --- | --- | --- | --- |
| **规则配置（单元结论）** | `skills/rule-configuration/SKILL.md` | `POST /internal/v1/mcp/rule-config`<br>1. `get_unit_context`<br>2. `declare_assertions`<br>3. `process_dataset`<br>4. `verify_processing`<br>5. `query_dataset`<br>6. `compute`<br>7. `submit_unit_conclusion` | 返回单元设计思路、带编号的润色后逻辑/样式规则、数据集元数据与有界样本及本次生效的参数值；上下文过大时分层返回，其余内容经 `get_unit_context_part` 按需读取；逻辑规则过多时拆为共享执行状态的分组子任务与汇总阶段（汇总阶段经 `get_group_findings` 读取分组发现）；按 Agent 依逻辑规则声明的步骤（筛选、派生、分组汇总、排序、选取、截取、跨数据集关联，条件可为表达式并可引用参数）确定性加工数据集，保存为带原始行映射与步骤日志的加工结果集 `p1…`；按润色生成（或 Agent 加工前自声明）的规则断言与统一检查确定性核验加工，提交结论时强制执行核验，并按润色生成的表述断言逐对象核对结论文案、数值、正负号、红色、顺序与对象范围（`{ctx:…}` 由 Agent 随提交提供），未通过退回修正；结论中的数字按数字台账（加工结果集、查询结果、`compute` 结果与规则阈值）对账；再由独立重算会话（技能 `recompute`，`POST /internal/v1/mcp/recompute`，看不到加工过程与结论数值）依据规则与原始数据用只读 SQLite 重算被遮盖的数字并比对，差异退回修正或由主 Agent 按编号说明争议，争议交由仲裁会话（技能 `arbitration`，`POST /internal/v1/mcp/arbitration`）依据规则与原始数据裁定；在 Go 内对授权行执行确定性筛选、分组聚合（`count/sum/avg/min/max/count_distinct`）、排序与带 1-based `_row` 的采样；接收提交结论（不做业务校验，无效引用忽略），组装规范化单元结论 |
| **分析主题（最终结论）** | `skills/analysis-topic/SKILL.md` | `POST /internal/v1/mcp/analysis-topic`<br>1. `get_topic_context`<br>2. `get_unit_conclusions`<br>3. `submit_topic_conclusion` | 返回主题设计思路与有序单元列表；并发以独立子任务调用全局 Pi Agent（`rule-configuration`）生成单元结论（带 `complete`/`partial`/`missing`/`failed` 状态），全程向主题层屏蔽原始明细行；单元结论总量较大时先返回摘要，完整结论经 `get_unit_conclusion_detail` 按单元读取；接收提交结论（不做业务校验，无效引用忽略），组装主题最终结论 |

## 权威状态与版本依赖

| 状态 | 权威来源与一致性要求 |
| --- | --- |
| 平台用户与会话 | PostgreSQL 保存 IAM 主体、平台角色、停用状态及管理会话。降级或停用操作强约束保留至少一名有效平台管理员 |
| 内容与所有者 | 管理请求按内容所有权隔离：普通用户管理自有对象，平台管理员可全局查看与转移所有权 |
| 结果表与数据授权 | 平台库存储连接配置（密码/令牌经部署密钥加密）、结果表登记及成员/服务账号的组织范围、可计算字段和可返回字段。Go 在查询和 MCP 工具执行前实时校验 |
| 外部服务账号与 API Key | 平台库存储主题结论订阅（仅 `conclusions`）、服务版本绑定、长期换票账号（`username`）、加盐密码哈希（`password_hash`）与 `token_version`（无固定过期时间，有效直至撤销）。密码仅在创建或重置时展示一次；重置密码或撤销立即递增 `token_version` 作废所有已签发票据 |
| 草稿、发布指针、版本快照及审计 | PostgreSQL 事务内递增值版本号并冻结配置快照。分析单元、规则配置、分析主题独立发布编号；规则配置发布时冻结分析单元引用与规则/润色快照，阻断未解决的 `conflicts`（422 `RULE_OPTIMIZATION_CONFLICTS`）。新审计事件与业务变更同事务写入独立审计表 |
| 分析单元搜索 | 对当前账号可见的候选单元按关键词和标签检索；配置 `RULEHUB_EMBEDDING_*` 时复用 pgvector 补充业务描述语义排序 |

## 鉴权与数据隔离

1. **管理端用户**：Go 验证企业 IAM 身份并建立管理会话，写请求校验同源 `Origin` 与 CSRF Token。
2. **确定性样本预览与规则润色**：分析单元的「效果预览」直接在 Go 引擎执行授权查询并返回样本行；规则润色由 Go 固定 LLM 客户端仅基于规则草稿与登记字段字典执行，不传输原始业务行。
3. **结论推理与 MCP 隔离**：规则配置效果预览、分析主题效果预览及对外结论 API 均由 Go 先完成身份、版本、参数与表级权限核验，再签发单次任务 `Scoped Execution Token` 调度全局 Pi Agent。所有业务数据读取与聚合均在 Go MCP Server 内按该令牌的实时授权裁剪。
4. **外部调用与换票认证**：外部调用方先以长期 `username` + `password` 调用 `POST /api/v1/auth/token` 换取短时签名加密票据（`rht_...`），再持 `Authorization: Bearer <accessToken>` 访问 `/api/v1/topics/*` 结论接口（默认 SSE 流式仅输出纯净结论）。支持 `Prefer: respond-async` 异步作业；按 `executionId` 取回历史结果时重新核验票据、`token_version`、订阅与当前表级数据授权。

## 故障范围与运行取舍

| 故障或取舍 | 影响与处理 |
| --- | --- |
| 平台 PostgreSQL 不可用 | `/healthz` 失败，无法核验身份、权限、配置、配额或版本，相关请求失败 |
| Redis 不可用 | 规则润色自动回退直连固定 LLM，主题与单元结论本就实时生成，不受影响 |
| 固定润色 LLM 不可用 | 规则润色返回 `fallback`（保留原草稿），分析单元、样本预览与已有发布版本不受影响 |
| 全局 Pi Agent 或推理模型故障 | 影响规则配置结论预览、分析主题结论预览与对外结论生成；资产管理、分析单元样本预览和固定 LLM 规则润色保持可用。主题中个别单元失败或无数据时，以 `missing`/`failed` 状态记录限制说明，不阻断其余单元 |
| 业务源不可用、超时或字段漂移 | 返回明确的源错误或配置不可用错误；主题结论生成时跳过故障数据集/单元并在结论限制说明中披露，全部失败时返回错误 |
| 审计与调用追踪 | Go 统一关联 `requestId`、主体、作用域、对象版本、章节、状态与耗时；凭据、连接密钥与原始样本不进入常规日志 |
