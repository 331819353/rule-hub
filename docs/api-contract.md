# 接口文档

> 业务数据源支持 Oracle、MySQL、StarRocks 和 HTTP API，地址由有数据源管理权限的用户填写，不设部署白名单。四个本机示例从共享 PostgreSQL 的项目 Schema 查询模拟数据。

本文约定 Rule Hub 的管理端、对外结论服务、双域内部 MCP Server（JSON-RPC 2.0 over HTTP）以及 DeerFlow 智能体服务的接口契约。架构全景见[项目架构](project-architecture.md)，部署配置见[部署文档](deployment-guide.md)。

[管理端接口](#管理端接口) · [真实数据准入](#真实数据准入) · [场景与主题授权](#场景与主题授权) · [规则润色与效果预览](#规则润色与效果预览) · [内部双域 MCP 与 DeerFlow 智能体接口](#内部双域-mcp-与-deerflow-智能体接口) · [对外结论服务接口与 Agent 主题订阅](#对外结论服务接口与-agent-主题订阅)

## 当前登录和主题 API

管理台通过 `GET /api/v1/admin/auth/login` 发起海尔 IAM 登录。IAM 回调到 `/idp/callback` 后，服务端校验一次性登录状态，换取 access token，并向 IAM 的账号接口核实工号后创建会话。管理会话有效期为 12 小时，有效管理请求每隔至少 30 分钟可续期一次，沿用原会话和 CSRF 令牌。管理员在平台管理的 **API Key** 页面按已发布的分析主题签发**长期有效**的换票账号与密码（`username` + `password`，无 30/90 天自动过期，密码仅在创建或重置时展示一次）。

外部调用采用「**长期账号密码换票 + 短时 Bearer 票据**」两步认证：先调用 `POST /api/v1/auth/token` 换取短时票据 `rht_...`，再携带 `Authorization: Bearer <accessToken>`（同时兼容 `X-API-Key: <accessToken>`）访问对外结论接口：

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| POST | `/api/v1/auth/token` | 提交长期 `username` 与 `password` 换取短时票据（`accessToken`、`tokenType: "Bearer"`、`expiresIn`、`expiresAt`） |
| GET | `/api/v1/topics` | 发现当前凭据获授权的分析主题及结论服务版本 |
| GET | `/api/v1/topics/{topicCode}/openapi.json` | 获取主题结论接口的 OpenAPI 3.1 契约 |
| GET | `/api/v1/topics/{topicCode}/conclusions/parameters` | 获取结论接口参数定义 |
| POST | `/api/v1/topics/{topicCode}/conclusions` | 默认以 **SSE（`text/event-stream`）** 流式输出结论 HTML（只推送 `{"event":"message","answer":...}`，连接关闭即结束）；传 `Prefer: respond-async` 异步提交返回 `202` |
| POST | `/api/v1/topics/{topicCode}/data` | 返回加工后的数据集合，支持分页（JSON） |
| GET | `/api/v1/topics/{topicCode}/data/{executionId}` | 读取已保存数据结果的其他页 |
| POST | `/api/v1/topics/{topicCode}/charts` | 返回由加工后数据生成的图形卡片（JSON） |
| GET | `/api/v1/topics/{topicCode}/jobs/{jobId}` | 查询异步任务状态 |
| GET | `/api/v1/topics/{topicCode}/executions/{executionId}` | 按执行 ID 重取已完成纯净结论（`{"title","sections"}`，传 `Accept: text/event-stream` 时返回相同 SSE 流；实时复查凭据与表级权限） |
| — | `/api/v1/units/{unitCode}/…` | 单独对外的分析单元，路径与主题相同（结论、数据、图形卡片、参数、任务、执行结果），见「单元与数据集接口」 |
| — | `/api/v1/datasets/{datasetCode}/…` | 单独对外的数据集，只有 `data`、`data/parameters`、`data/{executionId}`、`jobs`、`executions` 与 `openapi.json` |
| POST | `/api/v1/mcp` | 对外 MCP（Streamable HTTP）：以 Haier token 认证，一次可提交多个已授权的对象并分别传参，每个对象有自己的使用说明书，见「对外 MCP」 |

> 原对外规则服务（`/api/v1/topics/{code}/rules*`、`/api/v1/rule-services/*`）、按服务编码访问的加工数据服务（`/api/v1/data-services/*`）以及工作区排错助手（`/api/v1/admin/.../assistant/*`）均已下线。每个主题的「接口文档」按当前发行版列出开放的接口、参数、示例与分享链接。

## 本机 HTTP API 示例

在「数据源管理」搜索「HTTP 示例」。这些只读接口由本机 Rule Hub 提供，使用共享 PostgreSQL 中的 `rulehub.rulehub_http_demo_stores` 和 `rulehub.rulehub_http_demo_orders`。数据源填写容器内的完整基址 `http://127.0.0.1:8080/api/v1/local-demo/` 加下表路径。从宿主机直接访问使用端口 `18080`。

| 数据源 | 请求 | 筛选与分页 | 记录路径 |
| --- | --- | --- | --- |
| 门店清单 | `GET stores` | `region` 可选，如华东。默认返回 6 家门店 | `$` |
| 订单明细 | `GET orders` | 可按 `storeId` 和 `status` 筛选。每页 `size=12`，将 `page.next` 作为下一页 `after`，末页为 null | `data.records` |
| 门店销售汇总 | `POST store-sales` | JSON 正文 `{"startDate":"2026-10-01","endDate":"2026-11-30"}`，包含起止日。可按 `region` 筛选。页码 `page` 从 1 开始，每页 `size=2`，按 `result.total` 核对笔数 | `result.items` |
| 商品销售排行 | `POST product-ranking` | JSON 正文 `{"limit":5}`，可按 `category` 筛选。需要独立的 `X-API-Key`，使用已保存连接测试 | `rows` |

各筛选条件接受一个值，省略或留空表示不限。每页笔数和排行笔数均为 1 至 100。72 笔模拟订单中有 61 笔已完成，汇总与排行仅统计已完成订单。默认期间销售额合计 361,399.00。门店编码与订单中的 `storeId` 可用于关联。

商品排行的基址验证返回 HTTP 401，表示服务已响应匿名请求。点击「测试连接」时，平台使用加密保存的凭据和请求体查询排行。其余三个基址验证返回 HTTP 204。[本机配置和复验](deployment-guide.md#本机-http-api-示例)

## 通用约定

| 调用方 | 路径前缀 | 认证与成功响应 |
| --- | --- | --- |
| React 管理台 | `/api/v1/admin`（租户/工作区业务使用 `/api/v1/admin/records/{scope}` 或 `/api/v1/admin/tenants/{tenantId}`） | 同源会话与 CSRF。JSON 成功为 `{requestId,data}`，创建返回 `201`，读取及其他操作返回 `200`；流式润色与结论预览支持 `Accept: application/x-ndjson` |
| 外部结论调用方 | `/api/v1/auth/token`、`/api/v1/topics` | 先以长期 `username` + `password` 调 `POST /api/v1/auth/token` 换取短时票据 `rht_...`，再带 `Authorization: Bearer <accessToken>` 访问 `/api/v1/topics`。流式结论默认返回 `200 text/event-stream`（只推送 `message` 增量），仅输出结论正文；异步提交返回 `202` JSON；流开始前校验错误返回标准 JSON 错误 |
| Go ↔ DeerFlow 智能体 | 智能体：`POST /internal/v1/agent/run`<br>Go MCP：`POST /internal/v1/mcp/rule-config`、`POST /internal/v1/mcp/analysis-topic` | Go 调智能体使用 `Authorization: Bearer <RULEHUB_AGENT_TOKEN>`（JSON、NDJSON 或 SSE）；智能体调 Go MCP 使用任务级短时 `Authorization: Bearer <executionToken>`（JSON-RPC 2.0 over HTTP） |

JSON 请求使用 `Content-Type: application/json`。错误响应为 `{requestId,error:{code,message,field?}}`。管理端可附 `issues` 和 `details`，字段路径使用 JSON Pointer，例如 `/config/logicRules/0/condition/fieldId`。外部业务参数沿用点路径，例如 `params.region`。管理端章节错误在 `error.details.sectionCode` 提供章节，外部在 `error.sectionCode` 提供章节。数据准入拒绝可在 `error.details.reason` 返回原因，两类接口使用相同原因值。外部响应仅提供原因和受影响的公开章节，准入及部署目录内部标识留在管理端。业务日期用 `YYYY-MM-DD`，时间点使用带偏移的 RFC 3339 字符串。

| HTTP | `error.code` | 使用场景 |
| --- | --- | --- |
| `400` | `INVALID_REQUEST` | 管理或内部请求结构、字段、路径或查询值无效 |
| `400` | `INVALID_PARAMETERS` | 业务参数缺失、类型或约束不符，或外部请求有未声明字段、显式 `null` |
| `400` | `INVALID_CURSOR` | 游标格式或完整性无效 |
| `401` | `UNAUTHENTICATED` | 会话、外部令牌或内部服务身份缺失、失效或校验失败 |
| `403` | `FORBIDDEN` | 当前主体、租户、权限、授权或 CSRF 检查不允许操作 |
| `404` | `RESOURCE_NOT_FOUND` | 资源在调用者当前作用域内不可用。外部服务停用、指定版本下线也使用此状态 |
| `409` | `CONFIGURATION_UNAVAILABLE` | 已保存的配置所依赖的登记、字段或映射不可用 |
| `409` | `CURSOR_MISMATCH` | 游标与当前主体、资源、版本或续页条件不符 |
| `409` | `DRAFT_CONFLICT`、`VERSION_CONFLICT` | 当前管理草稿修订或发布指针已更新，`error.details` 返回当前值 |
| `409` | `DEPENDENCY_CONFLICT`、`LAST_ADMIN_REQUIRED`、`DUPLICATE_CODE`、`IDEMPOTENCY_CONFLICT` | 管理操作影响可用引用、最后一名有效管理员、编码唯一性或发布幂等 |
| `410` | `CURSOR_EXPIRED`、`INVITATION_EXPIRED` | 游标过期或绑定版本已退出保留期，或邀请过期或撤回 |
| `422` | `INVALID_CONFIGURATION` | 管理配置可解析，但字段、规则、类型或依赖校验失败，`issues[]` 可附多个问题 |
| `429` | `RATE_LIMITED` | 触发限流，可返回 `Retry-After` |
| `503`、`504` | `SOURCE_UNAVAILABLE`、`SOURCE_TIMEOUT` | 源连接不可用、业务查询超时 |
| `504` | `OPERATION_TIMEOUT` | 平台处理超时，例如保存结果时数据库持续无响应 |
| `502`、`503` | `SOURCE_REJECTED`、`SOURCE_RATE_LIMITED` | 上游接口拒绝本次请求参数（其他 4xx），或上游限流（429）且重试后仍未成功 |

结论、数据与图形卡片生成后，平台复核权限并保存结果。数据库超时或断线时自动重试，最多三次，每次都重新复核权限，且只保存一份结果。对外调用失败时，调用日志（`GET /api-keys/logs`，仅管理员）记录 `errorStage`（`prepare` 校验请求、`load` 读取与加工数据、`compose` 撰写结论、`deliver` 复核与保存）、`errorMessage` 与 `errorDetail`。调用成功但没有按设计思路完成、改用备用结论时，`degraded` 说明哪部分改用了什么及原因。异步任务执行失败或改用备用结论时另记一条，`method` 为 `ASYNC`。

智能体与模型的连接中断，或网关返回限流（429）、服务异常（5xx）时，只重发当前这一次模型请求，最多三次，每次间隔约 1 至 8 秒；网关给出 `Retry-After` 时按其等待，超过剩余时限则立即结束。已完成的查数与加工不重做。

读取接口结果时，上游的非成功状态按类别说明，消息中附 HTTP 状态码：401、403 为访问凭证被拒，404 为接口地址不存在，均返回 `SOURCE_UNAVAILABLE`；408 返回 `SOURCE_TIMEOUT`；429 返回 `SOURCE_RATE_LIMITED`；其他 4xx 返回 `SOURCE_REJECTED`，提示核对分析单元的接口输入固定值和参数取值；5xx 返回 `SOURCE_UNAVAILABLE` 并说明是上游服务端出错。GET 在交付行之前会对 408、429 和部分 5xx 按 `Retry-After` 有限重试。POST 失败时不自动重发。在主题预览和结论服务中，这些错误只影响对应数据集，按单数据集失败降级。

调用权限、字段与参数的内部解析使用统一配置语义。文中的工单编码和版本来自验收基线。[开发文档](development-guide.md) · [测试文档](test-plan.md)

## 管理端接口

### 身份、会话与租户

管理登录接入企业 IAM，本地契约以 OIDC 授权码流程和 PKCE 验证。采用 OIDC 时 Go 验证一次性 `state`、`nonce`、签名、签发方、受众和有效期。目标身份适配器向 Go 提供经验证的 `issuer`、`subject` 供用户关联。用户、默认临时租户和 `tenant_admin` 成员关系在首登时原子初始化。Go 保管 IAM 客户端凭据。生产会话 Cookie 设置 `Secure`、`HttpOnly` 和 `SameSite=Lax`。修改状态或触发操作的业务请求携带 `X-CSRF-Token` 并通过同源校验，IAM 回调按认证流程单独校验。

| 角色 | 作用域和可用操作 |
| --- | --- |
| `platform_admin` 平台管理员 | 管理平台账号、租户及管理员补设。具 `tenant.manageDataAdmission` 时按指定数据负责人的核定范围管理真实数据准入。平台权限独立于租户成员资格，访问租户业务对象和数据仍须对应成员关系及授权 |
| `tenant_admin` 租户管理员 | 管理本租户成员、权限及数据源，维护场景、主题和服务草稿，发布及下线内部和对外版本，管理服务与调用身份授权。对外发布须满足租户转正条件。业务读取和预览按当前数据授权执行 |
| `user` 普通用户 | 按授权查看对象，编排场景和主题草稿、从历史版本恢复为草稿、预览及使用助手。场景、主题和服务的发布与下线要求 `tenant_admin` |
| `external_caller` 外部调用方 | 使用平台签发的访问令牌调用已授权的服务及数据范围。调用身份独立于租户成员关系和管理会话 |

本表路径相对于 `/api/v1/admin`。

| 方法与路径 | 约定 |
| --- | --- |
| `GET /auth/login` | 创建登录事务并重定向至 IAM。可携带站内 `returnTo`。注册入口按接入方支持方式进入 IAM 注册页 |
| `GET /auth/callback` | 验证回调，建立平台会话，再重定向至已验证的站内目标。失败返回可重试的登录状态 |
| `POST /auth/logout` | 注销平台会话，清除 Cookie。IAM 单点登出按接入方能力配置 |
| `GET /session` | 返回 `user`、`capabilities`、`tenants`、`tenantId` 和 `csrfToken`。`user.platformRole` 为 `platform_admin` 或 `null`。`tenants` 仅含有效成员租户，每项含 `tenantId` 及单值 `role`。无可用成员租户时当前 `tenantId` 为 `null` |
| `POST /session/tenant` | 接收 `{tenantId}`。校验目标租户及成员状态，记录最近使用，返回 `{tenantId,role,capabilities}` |
| `GET /tenants`、`GET /tenants/{tenantId}` | 平台管理员查看租户状态、管理员、创建时间和资源数量。有效成员可查询其所属租户的基本资料 |
| `POST /tenants` | 平台管理员提交 `{code,name,administratorUserId}` 创建正式租户及首位管理员 |
| `POST /tenants/{tenantId}/{convert,freeze,resume}` | 平台管理员执行转正、冻结、恢复，可提交 `{reason}`。转正沿用原 `tenantId`，冻结影响该租户的既有会话和外部调用 |
| `POST /tenants/{tenantId}/administrators` | 平台管理员按审计流程提交 `{userId,reason}` 补设租户管理员 |
| `GET /data-admission-catalog` | 具备 `tenant.manageDataAdmission` 的平台管理员分页查看可信部署目录，返回 `datasetId`、`name`、`connectorType`、规范 `columns` 和 `organizationColumnName`（如有）。响应限于准入登记所需的元数据 |
| `GET /users`、`GET /users/{userId}` | 平台管理员查询平台账户、IAM 关联信息、当前状态及租户关系 |
| `POST /users/{userId}/{disable,enable}` | 平台管理员停用或恢复该账户的整个平台访问，可提交 `{reason}` |
| `POST /invitations/{invitationId}/accept` | 已通过 IAM 认证的受邀者接受邀请。先匹配签发方 `issuer`，再匹配邀请绑定的 `subject` 或会话所含已验证邮箱。成功返回含单值 `role` 的成员关系，重复接受返回原关系 |

下文管理端业务路径相对于 `/api/v1/admin/tenants/{tenantId}`。租户和对象鉴权取当前 URL 及实时授权。切换租户只更新最近使用偏好，各浏览器标签页继续按本页 URL 工作。

每个用户在每个租户持有一个成员角色，`role` 取 `tenant_admin` 或 `user`。同一用户可同时拥有 `platform_admin` 平台角色及独立的租户成员角色。`capabilities` 由当前作用域的角色、对象与数据授权以及资源状态共同确定。仅获准查看的对象返回只读能力。

`capabilities` 是 `对象.操作` 字符串数组。`scene`、`topic`、`ruleService`、`dataService` 按适用性返回 `read`、`create`、`edit`、`preview`、`publish`、`restore`、`retire`，服务另支持 `enable`、`disable`。`source`、`member`、`caller` 按适用性提供 `read`、`create`、`edit`、`test`、`refresh`、`invite`、`remove`、`grant`，`caller` 另有 `issueToken`、`revokeToken`，平台级能力使用 `tenant`、`user`。列表和详情进一步按对象权限收窄，服务端逐次复核。

通用列表的 `data` 为 `{items,nextCursor}`。`limit` 默认 20，范围 1 至 100。续页用 `cursor`，只能由同一主体和租户在原筛选及页大小下使用。最后一页 `nextCursor` 为 `null`。

### 真实数据准入

部署目录预先登记 `datasetId`、规范列名及组织列，并绑定一个固定数据库目标与表或视图，或绑定一个固定 API 目标及 `resultMappingId`。平台级目录接口只返回登记元数据。通过目录登记的数据集由本租户的准入列表确定，Go 使用该目录条目绑定的目标。直接填写数据库或 API 地址的连接使用下文的[数据源连接配置](#数据源连接配置)。

| 方法与租户路径 | 请求或结果 |
| --- | --- |
| `GET /data-admissions`、`GET /data-admissions/{datasetId}` | `tenant_admin` 可查本租户，具 `tenant.manageDataAdmission` 的平台管理员可查目标租户。返回 `datasetId`、`name`、`connectorType`、`status`、`organizationIds`、`usableColumnNames`、`readableColumnNames`、`approvalRef`、`approvedAt` 和可选 `revokedAt`。`status` 为 `active` 或 `revoked`，只有 `active` 可用于新增登记和执行 |
| `PUT /data-admissions/{datasetId}` | 具 `tenant.manageDataAdmission` 的平台管理员提交 `{organizationIds,usableColumnNames,readableColumnNames,approvalRef}`，按指定数据负责人的核定记录批准或调整真实数据范围。Go 核对目录、正式租户资格及批准范围并记录审计。成功返回当前批准记录 |
| `DELETE /data-admissions/{datasetId}` | 具 `tenant.manageDataAdmission` 的平台管理员撤回批准并记录审计，返回 `datasetId`、`status:"revoked"` 和 `revokedAt` |

`organizationIds`、`usableColumnNames` 和 `readableColumnNames` 采用字符串数组，分别表示获批组织、可计算列及可返回列。共享数据集使用登记组织列及非空组织范围。`approvalRef` 引用指定数据负责人核定的租户、数据集、组织及列范围。批准时核对字段和范围，核定记录的提供方式按环境联调确认。写入准入只授予该租户可继续分配的上限。

例如，平台管理员为正式租户批准工单结果集，可向 `/api/v1/admin/tenants/tenant_support_a/data-admissions/ds_ticket_details` 提交以下 `PUT` 请求体。

```json
{
  "organizationIds": ["org_a"],
  "usableColumnNames": ["ticket_id", "priority", "created_at", "region_code", "is_test"],
  "readableColumnNames": ["ticket_id", "priority"],
  "approvalRef": "approval-ticket-001"
}
```

范围收窄时在同一事务内将已有用户与外部调用方的关联表级授权裁剪到新上限。撤回准入时清除关联的表级授权。再次批准时由 `tenant_admin` 按新范围重新分配用户与调用方授权。准入变更按权威记录生效，已有数据源、版本和游标继续受到当前准入核验。

| 拒绝场景 | HTTP、错误码与原因 |
| --- | --- |
| 为临时租户批准、登记、测试、读取或执行已知的真实数据源 | `403 FORBIDDEN`，`details.reason` 为 `FORMAL_TENANT_REQUIRED` |
| 正式租户在登记、测试、读取或执行时使用已知数据集，但该数据集未获批或批准已撤回 | `403 FORBIDDEN`，`details.reason` 为 `DATA_ADMISSION_REQUIRED` |
| 新增或修改表级授权时，组织、可计算列或可返回列超出获批上限 | `403 FORBIDDEN`，`details.reason` 为 `DATA_GRANT_OUT_OF_SCOPE` |
| 未知目录标识、目标租户内找不到的准入记录或超出当前租户、数据源作用域的目标 | `404 RESOURCE_NOT_FOUND` |

例如，正式租户的外部查数请求在工单明细的数据准入撤回后返回下列错误。

```json
{
  "requestId": "req-data-admission-01",
  "error": {
    "code": "FORBIDDEN",
    "message": "数据范围未获得有效准入",
    "sectionCode": "details",
    "details": {"reason":"DATA_ADMISSION_REQUIRED"}
  }
}
```

临时租户只使用平台预置、隔离的合成数据源。转正保留源、配置及版本，真实数据仍须按数据集单独批准。[开发文档](development-guide.md) · [待决事项](product-requirements.md#待决事项)

### 数据源与元数据

| 方法与路径 | 请求或结果 |
| --- | --- |
| `GET /sources`、`GET /sources/{sourceId}` | 支持按名称、类型和状态筛选。返回连接器、脱敏地址、凭据配置状态、最近连接测试结果、更新时间及引用概况 |
| `POST /sources` | `tenant_admin` 登记真实源时提交 `{name,datasetId,credential}`。Go 按当前准入及可信目录解析固定目标和连接器，返回新源的 `sourceId`、`name`、`datasetId`、`connectorType` 及脱敏状态 |
| `PATCH /sources/{sourceId}` | 更新获准的名称和凭据。轮换凭据沿用原目标，更新前复核同目标下的有效准入。更换目标使用相应已批准数据集登记新源 |
| `DELETE /sources/{sourceId}` | 租户管理员删除自行登记的数据源及平台保存的凭据，返回 `{sourceId}`。平台预置数据源返回 `403 FORBIDDEN`。此连接登记的结果表若未被场景草稿或发布版本引用，随数据源一并删除（含成员与调用方授权）；仍有引用时返回 `409 DEPENDENCY_CONFLICT`，`details.sceneCodes` 列出引用的分析单元 |
| `POST /sources/test` | `tenant_admin` 提交 `{datasetId,credential}`，按有效准入解析固定目标，测试后仅返回脱敏结果 |
| `POST /sources/{sourceId}/test` | 用已登记凭据测试。真实源默认使用登记时的数据集，也可提交同目标的 `{datasetId}`。返回 `status`、`testedAt` 和脱敏诊断，更新最近测试记录。已执行的连接探测若失败，返回 `data.status=failed` |
| `POST /sources/{sourceId}/refresh` | 刷新已登记且有效准入的数据集元数据，返回 `refreshedAt`、字段变化及受影响的可见依赖。探测失败时保留上次成功登记 |
| `GET /sources/{sourceId}/catalog` | 分页返回与当前源目标相同且获本租户有效批准的 `datasetId`、`name`、`kind` 和登记所需列。支持 `name`，数据库另支持 `database` 和 `schema` |
| `GET /sources/{sourceId}/tables`、`GET /sources/{sourceId}/tables/{tableId}` | 返回当前授权内已登记的表、视图或 API 结果集、字段、排序键、状态和可见引用。三类对象共用 `tableId`，场景选择器使用可用登记 |
| `POST /sources/{sourceId}/tables` | 真实结果表登记提交 `{datasetId,fields,sortKeyColumnNames}`。Go 复核数据集批准及其与源目标一致，从可信目录取得物理表、API 映射及组织列 |
| `PATCH /sources/{sourceId}/tables/{tableId}` | 在原数据集和准入范围内更新字段配置与排序键，返回稳定字段标识及受影响的可见依赖 |
| `POST /sources/{sourceId}/{disable,enable}`、`POST /sources/{sourceId}/tables/{tableId}/{disable,enable}` | 管理数据源或登记对象的状态。停用时返回受影响的场景、主题和服务概况，既有配置和版本历史仍可查阅 |

可信目录中的首期业务连接器为 MySQL（`mysql`）、Oracle（`oracle`）、StarRocks（`starrocks`）和 `api`，`postgresql` 可用于本地合成样例。适配器按部署配置解析连接目标。租户请求只选已批准的 `datasetId` 并提交 `credential`，Go 校验凭据的使用范围。API 接收 `{credentialRef}`，数据库接入还可允许只写的 `{username,password}`，Go 统一保存凭据引用。临时测试不保存凭据和数据源。平台预置的合成数据源使用受控目标及凭据。数据库版本、实际 API 协议、分页能力和连接配置待数据源联调确认。[待决事项](product-requirements.md#待决事项)

`kind` 为 `table`、`view` 或 `apiResult`。`columns[]` 含 `{columnName,type,nullable}`，`nullable` 仅记录来源声明，不构成读取或登记约束；字段值一律允许为空。目录与元数据只返回当前准入范围内可查看的列。`fields[]` 用规范 `columnName` 定位，附 `alias` 和可选的同类型 `enum`。Go 校验列、排序键及组织列，分配稳定 `fieldId`。响应含 `tableId`、适用的 `datasetId`、`metadataRevision`、`fields`，以及可见的 `sortKeyFieldIds` 和 `organizationFieldId`。更新登记时已有字段用 `fieldId` 定位，新增字段用规范列名。执行器可读取组织和排序列以执行约束，返回和计算权限仍按主体当前数据授权。分析单元的每个数据集引用一个已登记结果，一次执行使用其中一个数据集。[开发文档](development-guide.md)

例如，租户管理员在批准后通过 `POST /sources` 登记工单源。

```json
{"name":"工单结果源","datasetId":"ds_ticket_details","credential":{"credentialRef":"fixture-ticket-readonly"}}
```

数据源创建、凭据测试、目录、元数据、结果表启用及登记均复核当前准入。临时租户的真实源操作返回 `403 FORBIDDEN`，`details.reason` 为 `FORMAL_TENANT_REQUIRED`。正式租户只读有效批准的数据集及其范围。请求涉及已知但未获准的数据集，或当前源已无有效批准可供目录或刷新时，返回 `403 FORBIDDEN`，`details.reason` 为 `DATA_ADMISSION_REQUIRED`。既有登记与版本可保留用于授权范围内的影响查看。[真实数据准入](#真实数据准入)

### 数据源连接配置

正式租户的 `POST /sources` 和 `POST /sources/test` 接收直接连接配置。`POST /sources` 另需 `name`，`PATCH /sources/{sourceId}` 接收需要更新的字段。`GET /sources` 可用 `connectorType`、`name`、`status` 筛选。状态为 `active` 或 `disabled`。已保存连接可用原有 `/test`、`/enable`、`/disable` 和删除接口管理。

| 类型 | 字段 |
| --- | --- |
| 数据库 | `connectorType` 取 `postgresql`、`mysql`、`starrocks` 或 `oracle`，配置 `host`、`port`、`database`、`username`、`password`。Oracle 的 `database` 为服务名，支持可选 `schema` 和 `oracleProtocol`（`tcp` 或 `tcps`） |
| API | `connectorType` 为 `api`，配置 `baseUrl`、`method`（默认 GET，可选 POST）与 `authType`。按需填 `requestBody`（POST 的 JSON 文本）、`queryParams`（URL 查询串）、`recordsPath`、`headers`（字符串映射，例如 `{"Accept":"application/json"}`）以及 `options` 中的 `resultPath`、`testPath`、`nextCursorPath`、`cursorParameter` |

Oracle 新建或临时测试时省略 `oracleProtocol`，默认对远程地址使用 TCPS，对回环地址使用 TCP。编辑时省略该字段会保留已保存的选择，提交空字符串可恢复默认。TCPS 校验服务器证书和主机名。Oracle 监听器可以把会话重定向到其他实例，SCAN 地址即依靠该机制分发到 RAC 节点；平台允许此类重定向，但主机填写 IP 或主机名均可，主机名以首次建立连接的 IP 为准，目标须落在该地址的同一范围（私有地址只可重定向到私有地址，回环只可重定向到回环），且仅限报文中的全局单播地址，不接受链路本地或未指定地址，单次连接最多跟随 4 跳，端口必须与配置一致。连接失败时平台按原因区分类别：监听端口不可达、TLS 握手失败、凭据被拒、服务名不可用、重定向被拒，分别给出对应提示。无法识别的原因只显示通用提示。服务日志 `database connection check failed` 记录主机、端口、原因类别和数据库错误代码，不记录用户名、密码及驱动原文。

| 鉴权类型 | `authType` | 凭据配置 |
| --- | --- | --- |
| 无鉴权 | `none` | 省略 `authHeader`、`authPrefix` 和 `token` |
| 令牌 / API Key（请求头） | `standard` | 手动提交 `token`，可设置 `authHeader` 与 `authPrefix`。请求头默认为 `Authorization`，有值的前缀与令牌以一个空格连接 |
| 海尔 IAM（用户授权） | `haier_iam` | 使用当前登录用户授权。目标接口凭据由部署环境接入的 IAM 提供，省略 `authHeader`、`authPrefix` 和 `token` |

请求头模式发送 Bearer 令牌时，设置 `authHeader` 为 `Authorization`，`authPrefix` 为 `Bearer`。通过 `X-API-Key` 发送 API Key 时，设置 `authHeader` 为 `X-API-Key`，`authPrefix` 为空字符串。

`POST /sources/test-base-url` 只接受不含查询串的 `{"baseUrl":"https://api.example.com/v1"}`。后端校验地址格式与协议后，发送一次无凭据的 HEAD 请求，最长等待 8 秒，不跟随重定向。返回 `reachable`、`elapsedMs`、`message` 和有响应时的 `httpStatus`。收到 HTTP 401、404、405 或 5xx 也表示网络可达，界面会提示具体原因。地址不合要求时返回 400，且不会发出上游请求。验证基址不会改写上次连接测试或登记数据。创建连接、更换启用中连接的基址以及重新启用时均检查可达性。海尔 IAM 使用独立的账号信息验证。

普通 API 的 `method` 仅允许 GET 和 POST，旧连接沿用 GET。POST 仅用于只读查询，测试、字段同步和每页取数均使用配置的方法。可选的 `requestBody` 是 JSON 文本字符串，支持对象或数组，最大 64 KiB。平台默认使用 `application/json`，留空时不发送正文。正文随凭据加密保存，管理接口仅返回 `requestBodyConfigured`。同一基址的 POST 连接省略正文时保留现有值，传空字符串可移除。切换为 GET 或更换基址会清除原正文。固定查询参数、可控参数及分页参数始终通过 URL 传递。海尔 IAM 仅支持 GET。

普通 API 可以在 `baseUrl` 中提交完整 URL，或在 `queryParams` 中单独提交问号后的查询串，如 `region=east&tag=a&tag=b`。同一次请求选一种写法。参数使用 URL 表单编码，字面加号写作 `%2B`，值中的 `&` 写作 `%26`，支持重复键和空值。编码后上限为 16 KiB。平台把查询参数和连接地址分开保存。

普通 API 的固定业务查询参数默认可以由统一参数控制，不需要保存时逐个勾选。每个位置是从 URL 参数名开始的 JSON Pointer，例如 `["/year","/paramCollection/0/value"]`，数组下标从 0 开始，键名中的 `~` 和 `/` 分别写为 `~0` 和 `~1`。固定值可留空，例如 `year=`。单值 JSON 对象或数组可选择已有的子项，重复键可选择整个参数。同一数据集的同一位置可配置一组统一参数，并可同时配置入参过滤。

普通 API 可用 `queryInputFormats` 为各位置指定发送格式，例如 `{"/tags":"array","/filter":"json","/paramCollection/0/value":"array","/region":"repeat"}`。在「编辑数据源」的「可控参数」中分别选择。父项和子项不能同时配置格式。GET 和只读 POST 共用 URL 查询参数规则，固定请求体保持原样。

| 格式 | 输入示例 | 上游收到的查询值（URL 解码后） |
| --- | --- | --- |
| 文本 `text`（默认） | 多个业务值 A、B | `tags=A,B` |
| 数组 `array` | `A,B` 或 `["A","B"]` | `tags=["A","B"]`。单值也组成数组，成员含逗号时请填 JSON 数组 |
| `json` | `{"ids":[1,2]}` | `filter={"ids":[1,2]}`，要求完整对象或数组 |
| 重复参数 `repeat` | `A,B` | `region=A&region=B`，仅用于顶层 |

嵌套位置在原 JSON 内写入对应类型。未配置格式且没有动态取值时沿用原始固定查询串，包括已有重复键。配置格式后，非空固定值与运行时传值使用相同规则。

结果表的 `queryInputs` 列出固定业务查询参数和可寻址的 JSON 子项，排除认证与已配置的分页参数。已有连接保存的 `queryInputs` 声明继续兼容。候选范围随固定查询参数更新。同一分析单元内，各数据集按自己的 `datasetId` 独立配置，可重复使用相同的入参和参数资产。

实际登记了游标分页的结果表，第一页使用连接默认值，后续页使用上游返回的游标。其他入参在续页时保持本次查询的取值。

拥有数据源管理权限的用户可以调用 `GET /sources/{sourceId}/query-parameters` 读取普通 API 的固定查询参数。返回的 `data` 为 `{"parameters":{"year":null,"paramCollection":[{"name":null,"value":null}]},"queryParams":"year=2026&jspCode=bcb4"}`。`parameters` 保留字段结构，对象保留字段名，数组保留元素位置，所有标量都返回 `null`；`queryParams` 是保存的原始查询串，供编辑表单回填。固定查询参数属于请求参数而非密钥，会出现在上游请求日志中，因此以明文返回；令牌、密码和公共请求头仍不回显。

在分析单元的 `unifiedParameterBindings[].bindings` 中填 `{"datasetId":"sales","apiInput":"/paramCollection/0/value"}`。调用方按统一参数编码传值，例如 `{"params":{"region":"华北"}}`。该值在读取上游结果前写入指定位置，每个数据集独立解析其绑定。省略可选参数时保留保存的值。清单按该位置的 `queryInputFormats` 发送，区间使用含 `min` 或 `max` 的 JSON 对象。数值和布尔值按统一参数类型发送，日期使用 `YYYY-MM-DD`，时间戳使用 UTC 的 RFC 3339 格式。显式传入 `null` 时，顶层发送文本 `null`，嵌套位置写入 JSON 空值。

接口数据源的数据集以 `connectorType` 为 `api` 标识，只接受 `apiInput` 形式的统一参数关联、`datasets[].apiInputFilters` 入参过滤和 `datasets[].apiInputParams` 可控参数绑定。平台在读取上游前赋值，不会对返回记录再做本地筛选，因此这类数据集不支持筛选条件：分析单元的 `datasets[].filter`、旧版 `dataScope.fixedFilter` 以及字段关联均返回配置错误。数据库数据源的数据集可以同时使用筛选条件和字段关联。

`options.resultPath` 是 Base URL 下的相对取数路径，留空时读取基址。自动登记与后续取数共用该路径。分页接口同时填写 `options.nextCursorPath`（例如 `page.next`）与 `options.cursorParameter`（例如 `after`），末页游标返回空字符串或 null。留空 `recordsPath` 时从首个响应识别常用数组路径，后续页固定使用同一路径。根数组不能同时配置游标。手工登记保留各自的路径、游标和字段范围。海尔 IAM 仅用于当前用户连接测试。

普通接口成功登记结果后，平台按物理结果自动建立一个基础数据集，沿用来源负责人的可用字段和授权。升级时用已登记字段补建缺失的基础数据集，不访问上游。已有一份或多份基础定义时全部保留，不再补建。停用或还没有可用字段的接口在启用或同步成功后补建。新增可见字段时，系统维护的基础集生成同编码的新修订，原有修订和人工定义继续保留。

同一响应可以同时含有 `data.orders` 和 `data.items` 等多组记录。在来源详情点「添加记录路径」明确选择其他数组，各自生成基础数据集，共用请求、查询参数与分页配置。平台不会把分页信息或字段中的普通数组自动登记成数据集。移除额外记录路径时，仅会一并移除未被引用且仍由来源负责人持有的自动基础集。人工定义或下游引用会阻止移除。

停用期间修改自动登记的取数路径、记录路径或分页方式时，保留原登记并推迟同步。再次启用时先验证新映射，失败则保持停用。带组织隔离的数据集不展示从整个响应采集的分类样本。数据集列表仅显示有读取权限的字段样本。

API 测试默认向取数地址发出所选的 GET 或 POST 请求。若另填 `options.testPath`，则相对于 Base URL 单独构造测试地址。测试要求返回 HTTP 2xx。填写 `recordsPath` 时同时要求对应值为 JSON 数组，响应大小上限为 1 MiB。普通 API 使用连接配置中的 HTTPS 地址，本地模式也支持回环 HTTP 地址。

海尔 IAM 的 `GET /auth/haier/start` 需要有效平台会话。用户在 IAM 完成授权后，通过登记的 `/idp/callback` 返回。Go 使用一次性状态绑定当前浏览器会话，交换授权码并在服务端暂存用户令牌。当前验证目标为部署配置的 IAM 主机上的 `/api/oauth/account/info`，`recordsPath` 留空。测试结果即时返回给当前用户。缺少部署配置时返回 `503 IAM_USER_AUTHORIZATION_UNAVAILABLE`，用户尚未授权或授权失效时返回 `401 IAM_USER_AUTHORIZATION_REQUIRED`。

数据库密码、手动填写的令牌或 API Key 和公共请求头仅写入，响应通过 `credentialConfigured`、`headersConfigured` 指示是否已配置。固定查询参数也加密保存，只返回 `queryParamsConfigured` 和去掉查询串的 `baseUrl`。编辑同一地址时，省略 `queryParams` 会沿用已有参数，传空字符串可清除。更换 Base URL 时按新提交的参数保存。数据库连接参数改变时需重新提供密码。API 保留原 Base URL 和 `standard` 鉴权时，省略 `token` 表示沿用，从 `haier_iam` 切换到 `standard` 需要重新提供令牌或 API Key。保留原 Base URL 时，省略 `headers` 表示沿用，提交空对象可清空。更换 Base URL 时需重新填写所需令牌及公共请求头。修改连接配置会清空最近测试记录，已完成的连接测试会更新记录。

### API Key 调用统计

平台管理员通过 `GET /api/v1/admin/api-keys/metrics` 读取最近 24 小时的调用统计，通过 `GET /api/v1/admin/api-keys/{keyId}/metrics` 查看单个凭据。返回 `from`（含）、`to`（不含）和 `items`。每行按服务账号、内容范围和主题分组；同一账号使用多个凭据时，全局统计合并计数。旧凭据和没有绑定账号的主题或发现请求按 Key ID 分组。统计范围为平台可识别凭据的已记录请求。

`calls` 统计总次数，`successPercent` 为 HTTP 2xx 次数占比（0 至 100）。`p95Ms` 为已记录耗时的离散第 95 百分位毫秒数。`timeouts` 计入 HTTP 408 和 504，`rateLimited` 计入 HTTP 429，含分钟配额和并发配额。

### 结果表和 API 结果登记

正式租户管理员可通过已保存的 PostgreSQL、Oracle、MySQL、StarRocks 和 HTTP API 连接登记结果。目录、登记、字段取值与结果查询均使用连接中配置的主机与端口。Oracle 的目录、登记与结果查询沿用该数据源的连接协议。其余三种数据库的远程连接校验服务器证书。MySQL 和 StarRocks 的结果表限已配置数据库。MySQL 使用主键或唯一索引，StarRocks 使用主键或唯一键模型；键字段是否可空不再限制登记，空键值排在所有值之后。Oracle `DATE` 含时分秒，登记时映射为时间戳。以下路径相对于租户前缀。

| 方法与路径 | 请求或结果 |
| --- | --- |
| `GET /result-table-registrations/catalog?sourceId=…` | 使用该连接的已保存凭据列举可读取的数据库表。加上 `schema` 与 `table` 可校验指定表并取得列类型和排序键 |
| `GET /result-table-registrations/discover?sourceId=…` | 调用接口一次并返回推断出的 `recordsPath`、字段清单（含推断类型与来源声明的可空性，仅供参考、不限制读取）、`sortKey` 及 `sortKeyReason`。不写入登记，供界面预览 |
| `GET /sources/{sourceId}/datasets` | 接口来源列出已登记的结果与可用参数，含记录路径 `recordsPath`、额外路径标志 `additionalRecords` 及可见基础集的最新修订 `baseDatasetIds`。刷新列表不请求上游 |
| `POST /sources/{sourceId}/datasets/ensure` | 没有登记时识别接口结果，缺少基础数据集时自动补建。已有主路径时可传 `{"recordsPath":"data.items","name":"订单明细"}` 添加另一组记录，名称选填，重复路径返回 409。传 `{"refresh":true}` 时逐一读取已登记端点，全部通过后再更新。自动生成的数据集可增加新字段，保留原标识、别名、类型和排序键。空响应、未授权、游标错误或字段类型不符时保留原登记并返回错误 |
| `POST /sources/{sourceId}/test` | 接口连接测试通过后自动生成结果表，响应中的 `generatedTableId` 为新建登记；生成失败时 `generateMessage` 说明原因且不影响测试结果本身。生成成功时 `generateNotes[]` 列出未登记的字段及原因、展开登记的嵌套字段，以及建议填写业务名称的少值文本字段。已有登记时不重复生成 |
| `POST /result-table-registrations/auto` | 只需 `sourceId`，可选 `name`、`organizationColumn`、`organizationIds`、`isolated`。平台读取真实响应后自动推断记录路径、字段类型、来源声明的可空性（不构成约束）和稳定排序键并完成登记。记录路径在同一份响应中按常见包装（`$.rows`、`$.data.list` 等）依次识别；排序键优先取标识类、无空值且每行唯一的字段，再取其他每行唯一的字段（含可空字段，空值参与唯一性判断），单字段不唯一时自动组合，若仍无唯一组合则退化并在 `sortKeyReason` 说明。以带引号文本返回的数值、`YYYY-MM-DD` 日期和带分隔符的时间戳按内容推断为数值、日期和时间戳，字段名表明是编码、带前导零或超过 15 位的数字保持文本。对象字段展开一层，登记为 `customer.region` 这样的点分字段，别名转为 `customerRegion`；若响应本身已有同名点分键，以原键为准。数组和更深层的对象不登记，响应的 `discoveryNotes[]` 和 `GET …/discover` 的 `excludedFields[]` 说明原因。取值不超过 20 个且平均每个至少出现两次的文本字段记录样本取值 `sampleValues`，只供规则润色参考，不作为字段枚举，也不限制取值。默认按租户独占登记 |
| `POST /result-table-registrations` | 提交 `sourceId` 和 `name`。数据库使用 `schema`、`table`。HTTP API 使用 `api` 对象。可通过 `fields` 选取公开和可筛选的来源字段并指定别名。共享结果须提供 `organizationColumn` 和 `organizationIds`，租户独占结果用 `isolated:true` |
| `GET /result-table-registrations`、`GET /result-table-registrations/{tableId}` | 查询登记、字段、排序键、`metadataRevision`、可授予的组织范围，以及接口登记时记录的 `sampleValues`（按字段标识） |
| `PATCH /result-table-registrations/{tableId}` | 修正接口结果表的字段类型，提交 `{metadataRevision,fields:[{fieldId,type}]}`，`type` 取 `string`、`integer`、`decimal`、`boolean`、`date` 或 `timestamp`。平台先按新类型读取一次完整的接口结果，所有授权记录都能读取才保存，否则返回 422 并指出第几条记录的哪个字段无法按该类型读取。保存后 `metadataRevision` 加一，改了类型的字段清除登记枚举，改为非文本的字段清除样本取值。`metadataRevision` 不是当前值时返回 409 `VERSION_CONFLICT`。组织字段须保持文本，数据库结果表的类型由数据库定义，不能修改。响应的 `affectedSceneCodes` 列出引用该结果表的分析单元，其中使用改动字段的已发布规则须重新发布，否则对应数据集返回 `RULE_PACKAGE_SCHEMA_CHANGED` |
| `POST /result-table-registrations/{tableId}/reinfer` | 按当前接口响应对已登记的接口结果表重新执行自动推断。提交 `{metadataRevision}` 时只读取接口，返回建议 `{metadataRevision,changes:[{kind,columnName,fieldId?,alias,from?,to,nullable?}],sampleValues?,missingColumns?,skippedColumns?,notes?}`：`kind` 为 `type` 表示已登记字段的类型变更，为 `added` 表示登记中缺少的接口字段（如展开一层的嵌套字段），为 `nullable` 表示接口会省略该字段或返回 null，登记由非空放宽为可空；类型变更同时需要放宽时附 `nullable:true`。可空性只放宽、不收紧。仅放宽可空性时，下游数据集保持可用。提交 `{metadataRevision,apply:true,columns?}` 时保存所选字段的变更（省略 `columns` 表示全部），并刷新文本字段的样本取值。保存前按新类型读取一次完整接口结果，与完整数据不符的类型自动撤回（新增字段改为文本）并在 `revertedChanges` 中说明，最多校验 5 轮。字段标识、别名和排序键不变，接口不再返回的已登记字段只在 `missingColumns` 中提示、不会移除；组织字段保持文本。保存后 `metadataRevision` 加一，响应附 `appliedChanges` 与 `affectedSceneCodes`。数据库结果表返回 422，`metadataRevision` 不是当前值时返回 409 `VERSION_CONFLICT` |
| `GET /result-table-registrations/{tableId}/grants` | 列出成员及调用方的数据授权 |
| `PUT /result-table-registrations/{tableId}/grants/{member,caller}/{subjectId}`、相同路径的 `DELETE` | 写入或撤回组织、可计算字段和可返回字段的授权 |
| `GET /result-tables` | 返回当前成员已获授权且连接启用的结果表，供场景选择 |
| `GET /result-tables/{tableId}/values?fieldId=…` | 返回当前成员授权组织范围内最多 50 个非空的不同字段值。字段须同时具有可用和读取权限 |
| `DELETE /result-table-registrations/{tableId}` | 删除未被场景草稿或版本引用的登记，并移除关联授权 |

统一参数的按值映射通过 `GET /result-tables/{tableId}/values?fieldId=…&limit=100&offset=0` 读取结果表的实际去重值。管理台自动沿 `nextOffset` 读到末页并逐行显示。分页响应为 `{values,nextOffset?}`，`limit` 为 1 到 100，末页省略 `nextOffset`。字段须同时具有可用和读取权限，取值按当前组织授权读取，并包括实际出现的 `null` 和空字符串。超出安全整数范围的值以文本返回，供识别源数据。

登记、发布和查数校验字段类型及稳定键。数据库查数会将可安全执行的转换和组织授权绑定到 SQL。API 读取已保存的来源，平台按登记字段类型、当前组织权限和同一套筛选规则处理响应。

HTTP API 按连接配置发起 GET 或 POST 查询，使用已保存的免鉴权或请求头鉴权连接。`api.path` 相对来源 Base URL，留空读取 Base URL。固定查询参数随每页请求发送。分页游标与固定参数同名时，首个请求使用配置值，后续请求用上游返回的游标替换该键。`api.recordsPath` 继承来源的记录路径，根数组用 `$`。字段定义是 `api.columns:[{columnName,type,nullable}]`，字段名对应每条记录的顶层键。类型支持 `string`、`integer`、`decimal`、`boolean`、`date` 和 `timestamp`。日期使用 `YYYY-MM-DD`。时间戳可使用带偏移的 RFC 3339 或常见的本地日期时间，无偏移时按 `Asia/Shanghai` 解释。小数可以使用 JSON 数字或十进制字符串。字段值一律允许为空：记录缺省该键或返回 `null` 时一律读作空值，`nullable` 仅作记录、不限制读取。`api.sortKeyColumnNames` 按顺序指定业务排序字段，平台在读取时补充行身份并保留重复记录，键字段允许为空，空键值排在所有值之后；组织字段为空或非文本的记录不属于任何获准范围，直接跳过。

游标分页配置 `api.nextCursorPath` 和 `api.cursorParameter`，平台把返回的字符串或数值游标作为查询参数读取下一页。末页返回 `null` 或空字符串。游标缺失、重复或字段类型不符时返回配置错误。登记、发布契约校验以及完整加工查询一直读到末页，单页响应上限为 16 MiB，整个读取受超时约束。接口读取的超时按业务聚合耗时设定：连接测试和结果登记的 HTTP 请求等待 60 秒，登记校验与预览读取等待 90 秒；TCP/TLS 建连单独限制为 5 秒，因此不可达主机仍然快速失败。连接测试超时的响应会在 `message` 中给出实际等待时长。旧连接器 ReadResult 仍只适用于小型交互读取。登记、算子和目录使用完整扫描。预览受展示行数限制。统计、规则以及调用方参数的筛选在平台完成。[数据源接入与联调](product-requirements.md#待决事项)

### 成员、邀请与调用授权

| 方法与路径 | 请求或结果 |
| --- | --- |
| `GET /members`、`GET /members/{userId}` | 返回当前租户成员的 `userId`、单值 `role` 及 `status`，列表支持按 `role`、`status` 筛选 |
| `PATCH /members/{userId}`、`DELETE /members/{userId}` | `tenant_admin` 修改 `{role?,status?}` 或移除成员。降权、停用或移除时保留至少一名有效 `tenant_admin`，否则返回 `409 LAST_ADMIN_REQUIRED`。变更对已建会话生效。移除成员同时清理其对象授权，停用按当前成员状态拒绝访问 |
| `GET /members/{userId}/data-grants`、`PUT /members/{userId}/data-grants/{tableId}`、`DELETE /members/{userId}/data-grants/{tableId}` | `tenant_admin` 在其可授予范围内查看、授予或撤销成员表级范围，写入 `{organizationIds,usableFieldIds,readableFieldIds}` |
| `GET /invitations`、`POST /invitations`、`POST /invitations/{invitationId}/revoke` | `tenant_admin` 查看、创建或撤回邀请。创建传 `{invitee,role,expiresAt}`，返回单值 `role` 及可使用的邀请入口 |
| `GET /callers`、`GET /callers/{callerId}` | `tenant_admin` 查看当前租户调用方的 `callerId`、名称、状态及授权概况 |
| `POST /callers` | `tenant_admin` 提交 `{name}`，在当前租户创建调用方 |
| `DELETE /callers/{callerId}` | 删除调用方，同时撤销其全部令牌及授权。后续请求使用这些令牌返回 `401 UNAUTHENTICATED` |
| `PATCH /callers/{callerId}` | `tenant_admin` 提交 `{name?,status?}`，更新名称或启停调用方。停用后，后续调用和续页均拒绝 |
| `GET /callers/{callerId}/tokens` | `tenant_admin` 分页查看令牌元数据，包含 `tokenId`、`createdAt`、`expiresAt`、`status` 和可选 `revokedAt`。`status` 为 `active`、`expired` 或 `revoked`，已撤销的令牌显示为 `revoked` |
| `POST /callers/{callerId}/tokens` | `tenant_admin` 提交必填的 `{expiresAt}`，使用 RFC 3339。Go 按签发时服务器时间检查剩余有效期大于 `0` 且不超过 `90 × 24` 小时。缺失、格式错误或期限超出时返回 `400 INVALID_REQUEST`，定位 `/expiresAt`。签发成功返回 `201` 与 `Cache-Control: no-store`，`data` 为 `{tokenId,token,expiresAt}` |
| `DELETE /callers/{callerId}/tokens/{tokenId}` | `tenant_admin` 撤销令牌。返回 `200`，`data` 为 `{tokenId,status:"revoked",revokedAt}`。重复撤销返回相同撤销状态及时间 |
| `GET /callers/{callerId}/grants`、`PUT /callers/{callerId}/grants/{serviceType}/{serviceCode}`、`DELETE /callers/{callerId}/grants/{serviceType}/{serviceCode}` | 查看、更新或取消单个输出订阅。服务类型为 `ruleService`、`conclusionService`、`dataService`，可选的 `outputTypes` 分别为 `["rules"]`、`["conclusions"]`、`["data"]`。`allowedVersions` 为非空版本号数组，省略时允许该服务所有仍可用的发布版本 |
| `GET /output-skills` | 列出当前可用的处理和结论 Skill，返回 `{id,name,version,outputType}` |
| `GET /callers/{callerId}/data-grants`、`PUT /callers/{callerId}/data-grants/{tableId}`、`DELETE /callers/{callerId}/data-grants/{tableId}` | 为调用身份管理独立表级范围，形状与成员表级授权相同。数据和规则请求同时校验服务版本授权及表级权限 |

`invitee` 使用 `{issuer,subject}` 或 `{issuer,email}`。真实数据的成员或调用方表级授权仍提交 `organizationIds`、`usableFieldIds` 和 `readableFieldIds`。Go 在当前租户按 `tableId` 解析准入和字段，分别检查组织范围、可计算列和可返回列是相应批准范围的子集。越界返回 `403 FORBIDDEN`，`details.reason` 为 `DATA_GRANT_OUT_OF_SCOPE`。临时租户操作真实数据时使用 `FORMAL_TENANT_REQUIRED`。正式租户的数据集已撤回或未准入时使用 `DATA_ADMISSION_REQUIRED`。目标成员、调用方或表在当前租户内找不到时返回 `404 RESOURCE_NOT_FOUND`。[真实数据准入](#真实数据准入) · [开发文档](development-guide.md)

平台用密码学安全随机数生成高熵不透明令牌，服务端保存 SHA-256 摘要及必要的归属和状态元数据。令牌明文仅在签发成功响应的 `data.token` 展示一次。列表、撤销响应和日志只使用非敏感元数据。管理端签发表单预填从当前起 `30 × 24` 小时的到期时间，并对距离到期不足或等于 `7 × 24` 小时的有效令牌提示轮换。轮换时为同一 `callerId` 签发新令牌，验证替换后再撤销旧令牌。[开发文档](development-guide.md)

成员变更和邀请中的 `role` 必须为单个有效的租户角色。`PATCH /members/{userId}` 可提交 `{"role":"user"}`。角色值为数组或超出成员角色范围时返回 `400 INVALID_REQUEST`，`error.field` 为 `/role`。

临时租户可按当前权限保存个人草稿、试跑预览并发布场景和主题内部版本。创建成员邀请和发布规则服务或数据服务前须先转为正式租户。Go 对临时租户的 `POST /invitations` 及 `POST /{rule-services,data-services}/{serviceCode}/publish` 返回 `403 FORBIDDEN`，错误的 `details.reason` 为 `FORMAL_TENANT_REQUIRED`，并提示先转正。

### 场景与主题授权

场景和主题的对象授权以当前租户、对象及 `userId` 定位。普通用户创建对象时在同一事务中获得 `edit`。其他普通用户按本对象的显式授权获得访问权。`read` 允许查看配置、版本及已授权依赖。`edit` 包含读取、维护草稿及将历史版本恢复为草稿的权限。预览仍须通过独立的数据授权。`tenant_admin` 在本租户管理场景和主题的配置与授权，发布及下线沿用管理员权限，执行预览同样复核数据授权。

| 方法与租户路径 | 请求或结果 |
| --- | --- |
| `GET /scenes/{code}/grants`、`GET /topics/{code}/grants` | `tenant_admin` 分页查看当前对象授权，返回 `userId` 和 `access` |
| `PUT /scenes/{code}/grants/{userId}`、`PUT /topics/{code}/grants/{userId}` | `tenant_admin` 向同租户成员授予或更新 `{access:"read"}` 或 `{access:"edit"}`，返回该授权。非法 `access` 返回 `400 INVALID_REQUEST`，定位 `/access` |
| `DELETE /scenes/{code}/grants/{userId}`、`DELETE /topics/{code}/grants/{userId}` | `tenant_admin` 撤销成员的对象授权，记录撤销并返回 `userId` |

例如，向工单场景的同租户成员 `user_support_b` 授予读取权限。

```http
PUT /api/v1/admin/tenants/tenant_support_a/scenes/ticket_list/grants/user_support_b
Content-Type: application/json
X-CSRF-Token: <session-token>

{"access":"read"}
```

列表、详情、版本与比较、依赖和引用、助手页面及检索均按当前对象读取权限过滤。跨租户对象、未知对象和无法读取的详情返回 `404 RESOURCE_NOT_FOUND`。有读取权限但无编辑、预览或所需数据权限时返回 `403 FORBIDDEN`。响应只列出当前可见的依赖，授权变化后不再返回该依赖配置。历史版本沿用对象当前授权。移除成员资格同时清除其对象授权，暂时停用按成员当前状态拒绝访问。

主题章节选择器列出当前成员有 `scene.read` 权限、当前已发布且未停用的分析单元。规则随分析单元发布：含已启用规则的单元版本冻结规则计算包，主题按该包计算；没有规则的单元版本按数据集展示授权记录数。主题写入时校验新增或变更引用，预览时逐章复查当前 `scene.read` 及对应数据授权。具有主题权限但已失去某章场景读取权限时，预览返回 `403 FORBIDDEN`，以该主题的 `sectionCode` 定位，响应省略受限场景配置。外部规则和数据服务使用独立的服务版本授权、数据准入及调用方表级数据授权。[应用效果预览](#应用效果预览) · [对外服务接口](#对外服务接口)

### 草稿、发布与版本

规则编辑器按分析单元中的 `datasetId` 和顺序列出数据集，同一结果表的多次引用各自保留别名和筛选条件。新建规则时，尚未发布的单元修订可作为草稿引用。设置 `config.analysisUnitUseDraft: true` 并将 `analysisUnitVersion` 设为 0 可保存这个选择，重新打开时会读取最新的分析单元草稿。

**分析单元与算子链路分别编号。** `/scenes/{code}/publish` 产生单元版本，不要求先有效果预览；最近一次 `rule-conclusion-preview` 仍适用且加工步骤有变化时，同时产生新的链路版本。返回 `{version,currentVersion,chain:{state,unitVersion,version?},chainNotice?}`，`state` 为 `ready`、`stale`（链路待更新）、`missing`（尚无链路）或 `none`（没有规则，不需要链路）；`chainNotice` 说明没有产生链路的原因。`/validate` 返回 `preview: { ready, reason?, generatedAt?, title?, outputs?, notes? }`，`ready` 为假不阻止发布单元。规则冲突与预览中未通过的核对项只作提示。只影响名称、说明或设计思路文字的新版本沿用原链路。

| 方法与路径 | 请求或结果 |
| --- | --- |
| `GET /catalog/chains` | 当前账号可见的算子链路，每个已发布单元一条：`{items:[{code,name,scope,version,unitVersion,currentVersion,state,publishedAt,flow}]}`。`flow` 为 `{datasets:[{id,name,input,source,steps}],names,rules?,note?,design?}`，供逐步说明链路；`rules` 每项为 `{ruleRef,title,kind?,instruction?,metrics?}`，是步骤的设计依据与它服务的指标；`design` 为加工设计 `{outputs:[{from,grain,fields,charts:[{intent,card?}],focuses}],unmet?,yaml}`，早于加工设计发布的链路没有 |
| `GET /scenes/{code}/chains/{version}` | 一个链路版本的概要与 `flow` |
| `GET /catalog/chain-runs` | 最近 200 条链路执行：`{items:[{id,scope,kind,sceneCode,sceneName,topicCode?,actor,actorName?,requestId,unitVersion?,chainVersion?,releaseVersion?,steps,sourceRows,outputRows,error?,durationMs,at}]}`。`kind` 为 `orchestrate`（单元编排）或 `service`（对外调用，每个单元一条，仅管理员）。只存统计与失败原因，不含业务数据、参数值与结论 |
| `GET /scenes/{code}/chains` | `{items:[{version,unitVersion,steps?,changeNote,publishedAt,publishedBy}],chain,publishable?}`，`publishable` 说明最近一次编排能否单独发布 |
| `POST /scenes/{code}/chains` | `{expectedChainVersion,changeNote?}`，首次为 0。把最近一次编排发布为单元最新版本的链路；预览不可用返回 `422 PREVIEW_REQUIRED`，步骤没有变化返回 `409 CHAIN_UNCHANGED`；现有链路未通过核验而这次编排已通过时，步骤相同也会产生新版本。未通过核验的链路可以发布，其 `unverified` 列出原因，但所在主题不能发布 Release |
| `GET /topics/{code}/releases` | `{items,currentVersion,canPublish,candidate}`。`items` 为各 Release 锁定的 `topicVersion`、`units:[{sectionCode,code,version,chainVersion?}]` `assets:[{kind,id,code?,name,version?,upstream?,composite?}]` 与 `outputTypes`；`products:{ready,pending,failed,verifiedAt?}` 为该 Release 结论成品的数量；`assets` 为用到的数据集修订与算子版本，`kind` 为 `dataset` 或 `operator`，内置算子没有 `version`；`candidate` 为下次发布将锁定的版本、`problems?`、`changed` 与 `digest` |
| `POST /topics/{code}/releases` | `{expectedCurrentVersion,digest,outputTypes,changeNote?}` 与 `Idempotency-Key`。链路待更新、单元结论未通过核验、接口入参在省略参数时为空、缺少输出计划等问题返回 `422 RELEASE_BLOCKED`，待锁定内容已变化返回 `409 RELEASE_CHANGED` |
| `POST /topics/{code}/releases/{version}/activate` | `{expectedCurrentVersion}`，切换对外生效的 Release |
| `POST /topics/{code}/releases/deactivate` | `{expectedCurrentVersion}`，停止对外服务，历史保留 |

**主题版本只在平台内使用。** `/topics/{code}/publish` 不再需要 `topicReviewDigest`，也不会开放接口；每个章节按 `followCurrent: true`、`sceneVersion: 0` 跟随单元与链路的最新版本，提交的指定版本会被改为跟随。对外调用使用 Release：它保存为主题受管结论服务的版本，接口地址、API Key 与 `serviceVersion` 参数不变，`serviceVersion` 即 Release 号。

**接口仍支持人工编制计算包（管理台不再提供入口）。** 固定同一草稿修订号，按以下顺序执行，并在发布时提交 `ruleReviewDigest` 与 `verifiedDigest`。

1. 调用 `/validate`，核对 `ruleReview.datasets`、`changes` 和每条规则的 `applied`、`excluded`、`notSelected`、`steps`。
2. 调用 `/rule-compile`，业务人员核对 `summary`、`checks`、期间和范围。两路提案失败或有疑问时不发放候选。
   通用候选返回 `operators.format=rule-plan/v2`。可在同一草稿上反复调用 `/rule-adjust`，每次以新返回的候选为准。固定 Oracle 模板和已发布的 v1 保留原路径。
3. 同意试算后调用 `/rule-verify`。核对返回的 `rows`，不一致或来源缺失时退回修改。候选有效期为 30 分钟，服务端不保存试算原始行。
4. 最终确认后将 `ruleReview.digest` 和 `verifiedDigest` 原样送入 `/publish`。缺少有效试算返回 `409 COMPILATION_STALE`。幂等重试保持原请求正文与键。只有已发布版本才可供正式主题引用。版本接口只给出计算包摘要，不返回查询语句。

**主题配置** 的结论生成方式统一为深度分析（`executionMode: "deep"`）。草稿中旧的 `direct`、`template`、`synthesis` 及 `executionBudget`、`executionUSD` 仍可提交，但校验、预览与发布时一律按深度分析处理。主题的 `/validate` 返回 `units`（各章节的链路状态）。单元设计用明确句式写了执行门槛（如「仅当 rowParamOrg = BU09263 时执行」），且两个单元按同一参数互斥时，互斥的单元都须设置执行条件 `when`，否则 `/validate` 与 `/publish` 返回 422 `INVALID_CONFIGURATION`，`field` 指向缺少条件的单元，发行管理中同样列为待处理问题；设计只写「入参」而单元绑定了多个文本参数时，依据参数默认值、已设置的执行条件或设计中点名参数写出的编码确定所指参数，不能唯一确定时只在 `warnings` 中提示。读不出明确门槛的不拦截。单元设计写死的编码与参数默认值不一致时，两个接口返回 `warnings`（字符串数组），不影响发布。效果预览的 `notices` 会列出没有绑定某个入参、因而没有按它筛选的数据集。执行计划 `compiledTopicPlan`（`format: "topic-plan/v2"`）在发布 Release 时由服务端生成，并锁定章节版本。每次请求先取得各单元结论（`written` 为按单元设计思路撰写的单元数）与经规则加工后的数据集合，再由智能体按主题设计思路综合；主题结论的 `method` 为 `topic-analysis`。数字逐个核对，未通过、超时或智能体不可用时改为交付各单元结论（`method: "compiled"`，首节为说明）。已发布的 `topic-plan/v1` 版本保留发布时的方式，重新发布后采用新方式。单章节查询直接交付本章结果。只选一个数据集时不得读取其他数据集，无法构成完整指标时拒绝执行。

发布引用草稿的规则时，服务端核验分析单元当前草稿修订的发布记录。未发布时返回 `422 INVALID_CONFIGURATION`，`details.reason` 为 `ANALYSIS_UNIT_DRAFT_UNPUBLISHED`，并给出单元编码及草稿修订。校验通过后，`/validate` 的 `dependencies` 给出具体单元版本。确认发布可传 `expectedAnalysisUnitVersion` 复核该版本，版本变更时返回 `409 VERSION_CONFLICT`。规则发布快照固定引用通过校验的版本，规则草稿仍可继续引用单元草稿。

`{resource}` 取 `scenes` 或 `topics`。规则配置已并入分析单元：逻辑规则 `agentLogicRules`、样式规则 `agentStyleRules` 与润色成果 `ruleOptimization` 直接保存在分析单元配置中，随单元的草稿修订、发布编号和当前版本一起管理，不再有独立的 `rule-configurations` 资源。旧的规则配置在服务启动时迁移：每个规则版本追加为所绑分析单元的新版本，主题章节和结论服务的引用改写为对应单元版本。主题按 `sections` 顺序添加分析单元；章节 `followCurrent:true` 表示发布后继续跟随单元当前发布版本。

| 方法与路径 | 请求或结果 |
| --- | --- |
| `GET /{resource}` | 支持按 `code`、`name` 和 `status` 筛选。分析单元另支持文本检索 `q` 和可重复的精确标签 `tag`。每项包含编码、名称、状态、`draftRevision`、`currentVersion` 及可用操作 |
| `POST /{resource}` | `{code?,config}`。创建时建立草稿并返回资源详情。普通用户同事务取得新对象的 `edit` |
| `GET /{resource}?view=versions` | 一次返回当前操作人可访问的已发布资源的全部未下线版本，供选择器使用。每项与 `GET /{resource}/{code}/versions` 的条目相同，另含 `kind` 和 `disabled`（资源已停用，仅供旧引用回显）。没有配置查看权限时 `config` 只含名称。不支持其他筛选参数 |
| `GET /{resource}/{code}` | 返回 `{code,draftRevision,currentVersion,config,issues,capabilities}`，可附经授权可见的依赖与引用概况 |
| `DELETE /{resource}/{code}` | 租户管理员删除分析单元或分析主题。仍有草稿或发布版本引用时返回 `409 DEPENDENCY_CONFLICT` |
| `PUT /{resource}/{code}/draft` | `{draftRevision,config}`。乐观锁校验后整体保存，返回新 `draftRevision` 和配置诊断 |
| `POST /{resource}/{code}/validate` | 提交 `{draftRevision,config?}` 校验发布依赖。含已启用规则的分析单元另返回 `ruleReview`，未覆盖全部适用数据集时返回 `422 RULE_SCOPE_INCOMPLETE` |
| `POST /{resource}/{code}/publish` | 提交 `{draftRevision,expectedCurrentVersion,changeNote?}`，须带 `Idempotency-Key`。含规则或设计思路指标的分析单元按最近一次效果预览的算子链路发布，没有可用预览返回 `422 PREVIEW_REQUIRED`；提交 `ruleReviewDigest` 和 `verifiedDigest` 时改用人工编制的计算包，未确认返回 `422 RULE_REVIEW_REQUIRED`，内容变化返回 `409 RULE_REVIEW_CHANGED`，润色冲突返回 `422 RULE_OPTIMIZATION_CONFLICTS`。没有规则的单元按纯单元发布 |
| `POST /scenes/{code}/rule-compile` | 提交 `{draftRevision,ruleReviewDigest,config?,period?,scope?}`，返回 `candidateDigest`、口径说明、核对点与可填写的试算参数。试点须指定期间与范围 |
| `POST /scenes/{code}/rule-adjust` | 同一编制输入加 `candidateDigest` 和 `edit`，或提交 `undo:true` 撤销一次。返回新的未验证候选、业务口径和分支。调整和撤销都会使离开分支的试算凭证失效 |
| `POST /scenes/{code}/rule-verify` | 提交同一输入及 `candidateDigest`、可选 `params`。核对通过返回 `{rows,matches,verifiedDigest}`。新版另有 `operators` 记录读取、分组、分页、耗时和比对数量 |
| `POST /scenes/{code}/rule-trial` | 对已保存且 `ruleReview.pilot` 可用的规则提交 `{draftRevision,ruleReviewDigest,period,scope}`。试点月份为 `2026-10` 或 `2026-11`，门店范围为华东、华北或华南，国内预算为 `BU01`，海外预算为 `OVS0102`、`OVS0103`、`OVS0105` 或 `OVS0107`。该旧接口只供单独核对，不能取得发布凭证。返回 `{mode,period,scope,rows,ruleReviewDigest}`，两路不一致或缺数据返回 `422 TRIAL_MISMATCH` |
| `GET /{resource}/{code}/versions`、`GET /{resource}/{code}/versions/{version}` | 返回版本列表或指定快照，含发布状态、时间、发布人、说明、来源版本和经授权可见的引用 |
| `GET /{resource}/{code}/versions/compare` | 查询 `left`、`right`（版本号或 `draft`），返回结构化差异 |
| `GET /scenes/{code}/versions/{version}/conclusion` | 返回该版本的结论样式 `{exists,matched?,generatedAt?,conclusion?:{title,sections,styledText?,unverified?}}`，供分析主题的单元概览展示。优先使用发布时保存的预览结论；早期版本没有保存时返回当前操作人最近一次预览，`matched` 说明它是否为该版本据以发布的预览。当前操作人的数据授权与生成时不一致时返回 `exists:false` |
| `GET /{scenes,topics}/{code}/versions/{version}/switch` | 返回当前及目标版本、`draftRevision`、`draftChanged` 和跟随影响 `affected` |
| `POST /{scenes,topics}/{code}/versions/{version}/switch` | `{expectedCurrentVersion,expectedDraftRevision}`。事务内备份已有草稿、切换发布指针并重置草稿 |
| `GET /{scenes,topics}/{code}/draft-backups`、`GET /{scenes,topics}/{code}/draft-backups/{id}` | 返回草稿备份列表或单份备份 |
| `GET /release-state` | 返回工作区发布变更修订号 |
| `POST /{resource}/{code}/versions/{version}/restore` | `{draftRevision,apply}`。预检或将历史版本恢复为新草稿 |
| `POST /{resource}/{code}/versions/{version}/retire` | `{reason}`。存在当前发布指针或仍可用的下游引用时返回 `DEPENDENCY_CONFLICT` |
| `GET /versions` | 跨资源版本列表，支持按 `objectType`（`scene`、`ruleConfiguration`、`topic`）、`code`、`status`、`publishedBy` 与时间范围筛选 |
| `GET /call-logs` | 按 `requestId`、`serviceCode`、`callerId`、`errorCode` 和时间区间筛选外部结论调用日志 |
| `GET /audit-logs` | 按 `requestId`、对象、操作者、操作和时间区间筛选审计记录 |

管理端的 `GET /api/v1/admin/catalog/versions` 返回当前用户可见的发布记录。新版本保存发版人的用户 ID（`publishedBy`）、登录账号（`publishedByAccount`）和当时的显示名称（`publishedByName`，可为空）。主题自动产生的服务版本沿用该次主题发布的发版人。旧记录优先读取版本上的用户 ID，缺失时可由该版本的发布幂等记录确认唯一操作者。平台管理的「版本」页优先显示姓名，其次显示账号、用户 ID。若管理员的本地账号后来迁入 IAM，旧记录只确认用户 ID 时，另以 `publisherCurrentBinding` 标明当前绑定。没有可核对的操作者时显示「历史记录未留存」。

新草稿的 `draftRevision` 从 1 开始。未发布对象的 `currentVersion` 和首次发布的 `expectedCurrentVersion` 均为 `null`。发布版本从 1 开始递增，版本状态为 `current`、`historical` 或 `retired`。草稿可保存结构正确且获准编辑的未完成配置并返回诊断。预览和发布使用各自的完整校验。查看和比较按当前权限返回配置；当调用者无权完整读取或维护待整体写入的配置时，响应不提供相应编辑能力，写入返回 `403 FORBIDDEN`。服务端拒绝把脱敏省略项当作删除。

场景与规则或数据服务配置可包含 `parameterConstraints`。例如工单区间按 `[{"left":"startDate","operator":"lt","right":"endDateExclusive"}]` 声明。校验随当前草稿或绑定的发布版本运行，预览及外部请求仍传 `params`。[开发文档](development-guide.md)

发布幂等键以租户、操作者、资源类型、编码和操作为作用域。服务端复查当前权限和关联真实数据准入，再检查该键是否已成功提交。请求字段语义相同则返回原发布结果，否则返回 `409 IDEMPOTENCY_CONFLICT`。未成功发布的请求可修正后使用新键，原请求的网络重试沿用原键。首次执行在同一事务内比较草稿修订、预期发布指针、当前准入和依赖可用性，写入快照、指针、幂等结果及审计。发布失败保持原指针和历史。[真实数据准入](#真实数据准入) · [开发文档](development-guide.md)

例如，工单明细已保存的 `draftRevision` 为 `8`，当前发布版本为 `4`。租户管理员发起以下请求，重复提交应得到同一版本 `5`。普通用户提交时返回 `403 FORBIDDEN`。

```http
POST /api/v1/admin/tenants/tenant_support_a/scenes/ticket_list/publish
Content-Type: application/json
Idempotency-Key: 9b0d9dc4-e3b9-4b41-96c0-16f95f9eaab0
X-CSRF-Token: <session-token>

{"draftRevision":8,"expectedCurrentVersion":4,"changeNote":"将 P2 纳入紧急工单"}
```

若有其他发布已把当前指针更新为版本 `5`，使用新幂等键提交同一旧前置条件时返回 `409`。

```json
{"requestId":"req-publish-02","error":{"code":"VERSION_CONFLICT","message":"当前发布版本已更新","field":"/expectedCurrentVersion","details":{"currentVersion":5}}}
```

### 资产管理与统一参数

| 路径 | 请求与结果 |
| --- | --- |
| `GET /parameter-assets` | 租户成员读取参数目录。每项包含 `parameterId`、`code`、`name`、`description`、`type` 和可选 `shape` |
| `POST /parameter-assets` | 租户管理员提交 `{code,name,description,type,shape?}`。类型支持 `string`、`date`、`timestamp`、`integer`、`decimal`、`boolean`。入参形态支持 `scalar`、`list`、`range`，默认单值 |
| `PUT /parameter-assets/{parameterId}` | 租户管理员修改 `{name,description,code?,type?,shape?}`。`parameterId` 永不变更，引用不受影响；编码改动沿用创建时的格式校验并在租户内保持唯一，冲突返回 `PARAMETER_CODE_CONFLICT`。`type` 和 `shape` 同步校验，把类型改成不支持区间的值时须同时取消 `range`。编码是主题的调用入参名，改动后调用方需使用新编码，已发布版本不会自动更新 |
| `DELETE /parameter-assets/{parameterId}` | 租户管理员删除参数，返回 `{parameterId}`。被分析单元统一参数绑定、主题检索参数或分析单元规则发布版本引用时返回 `409 DEPENDENCY_CONFLICT`，`details.dependents` 列出 `kind`、`code` 和分析单元的 `versions`。解析分析单元配置采用容错策略：本版本无法识别的配置退回原文扫描参数标识，因此新版本平台保存的引用同样能拦截删除 |

### 分析单元检索与配置

`GET /scenes` 的 `q` 在名称及获准读取的业务描述中匹配关键词。配置嵌入服务时，业务描述另参与 pgvector 语义检索。嵌入服务或向量检索不可用时沿用关键词匹配。多个 `tag` 取精确匹配的交集，例如 `?q=工单&tag=售后&tag=日报`。可与 `code`、`name`、`status` 同时使用，列表只展示当前权限可见的对象和内容。部署使用 `RULEHUB_EMBEDDING_URL` 指定完整嵌入接口地址，使用 `RULEHUB_EMBEDDING_MODEL` 指定模型，按需配置 `RULEHUB_EMBEDDING_API_KEY`。

| 配置字段 | 含义 |
| --- | --- |
| `analysisMarkdown` | 设计思路的 Markdown 文本，最多 256 KiB。管理台支持编辑或导入 UTF-8 的 `.md`、`.markdown`、`.txt` 文件，保存时随 `config` 提交文本。留空时，效果预览、单元结论和发布脚本使用后台默认的经营情况分析思路（经营概况、结构与分布、趋势与变化、异常与风险、结论与建议）；填写后只使用作者的设计思路。设计思路用于设计结论（回答什么、按什么思路展开、写哪些内容、怎样排版）；它点名的指标在润色时整理为 `ruleOptimization.metrics`（`basis` 为 `rule`、`field` 或 `missing`，`field` 的指标与规则一起进入算子链路），筛选、口径、计算与排序以规则为准。它不是要原样输出的内容：结论由 Agent 依据查数结果自行撰写，板块数量、标题与版式也由 Agent 按分析结果组织，与设计原文高度重合的结论会被拒收。仅当设计明确声明展示标题（如 `## 展示标题` 下列出标题、`## 输出标题：经营概况` 或 `展示标题：经营概况`）时，结论需包含这些板块并保持顺序 |
| `localParameters[]` | 单元版本内共用的固定筛选值。每项含 `localParameterId`、`name`、`type` 与非空有序数组 `values`。标识和名称分别在本单元内唯一。类型支持 `string`、`integer`、`decimal`、`boolean`、`date`、`timestamp`，小数使用十进制字符串。数据集通过标识引用，重命名保留绑定。调用请求的 `params` 仅接受原有的对外参数 |
| `datasets[]` | 按顺序记录数据集。每项包含场景内唯一的 `datasetId`、可选的 `name`、`sourceId`、`tableId`、可选的 `filter` 和可选的 `apiInputFilters`。`name` 是数据集别名，最多 40 个字符且不留首尾空白，用于管理台和响应中的展示；留空时回退到结果表名称。别名不要求唯一，各项标识与作用范围只按 `datasetId` 识别。结果表须属于指定数据源，并校验当前授权 |
| `datasets[].uniqueKey` | 可选，唯一键字段标识数组，合起来只对应一行，须为该数据集的业务字段且不重复。编排前用完整数据核实，有重复时返回 400 并指出 `/config/datasets/{i}/uniqueKey`。留空时平台依次采用数据库主键、全部维度字段。修改后须重新编排才能发布 |
| `datasets[].apiInputParams[]` | 仅用于接口数据源的数据集，声明数据源固定查询参数中可由调用方控制的位置。每项含 `input`（可控参数，只声明位置本身，不贡献取值；同一数据集内只配置一组，可与 `apiInputFilters` 共用）、`parameterIds[]`（统一参数，按配置顺序，不可重复）与可选的 `defaults`（按参数标识记录本数据集的默认值）。该位置按数据源的 `queryInputFormats` 发送，默认用英文逗号分隔，成员顺序为「入参过滤录入的取值」在前、「统一参数取值」在后：过滤值提供该页面的固定成员，调用方传入的统一参数依次接在其后。例如过滤值 `A03032`、`R0198` 与统一参数 `bu=BU09263` 下发为 `paramCollection=A03032,R0198,BU09263`。调用方未传统一参数时只下发过滤值；两者均无取值时保留数据源默认值。同一成员不重复下发。`defaults` 让本数据集在调用方未传该参数时下发指定取值，优先级为「调用方取值 > 数据集默认值 > 参数自身的默认值」，取值按参数类型校验，区间与清单形态保持其结构；留空表示该参数仍完全由调用方或参数默认值决定。同一参数在多个数据集上可设置不同默认值，便于共用一个统一参数而各数据集取不同口径。结构化统一参数值（区间、嵌套文档）保持原值不拼接。数据库数据源的数据集填写此项返回配置错误 |
| `datasets[].apiInputFilters[]` | 仅用于接口数据源的数据集，在读取上游前固定下发查询入参。每项含 `input`（数据源固定查询参数中的可绑定位置，同一数据集内唯一）与 `values[]`。`values` 每项仅指定一种来源。`fixed` 为无首尾空白的固定值，`parameterId` 引用全局参数，`localParameterId` 引用本单元的局部参数并按顺序展开取值。同一入参的多个取值按顺序合并，并按数据源的 `queryInputFormats` 发送。引用全局参数时使用当前请求中的取值，未传入时跳过该项。同一位置同时接收过滤值和统一参数值时，过滤值在前、统一参数值在后，默认用英文逗号分隔。历史直接绑定的结构化区间保持其对象形态。数据库数据源的数据集填写此项返回配置错误，请改用 `filter` |
| `unifiedParameterBindings[]` | 引用 `parameterId`，用 `bindings:[{datasetId,fieldId,operator,valueSource?,transform,valueMap?}]` 配置各数据集的筛选。字段关联决定适用范围。新增数据集或删除其最后一条关联时，该参数自动不适用于该数据集，无需填写排除清单。所有数据集均无关联时，单元仍可保存和发布，主题自动推导时跳过该参数。历史 `excludedDatasetIds` 继续兼容，同一数据集同时被排除和绑定会返回校验错误。历史单表配置用空字符串表示数据集 |
| `agentLogicRules[]`、`agentStyleRules[]` | 供规则服务发布的文本规则。每项含 `ruleId`、`name`、`type`、`weight`、`enabled`、`instruction`，可选绑定列表 `datasetIds`、排除列表 `excludedDatasetIds`、`before`、`after`。旧 `datasetId` 在绑定列表为空时仍作为单项绑定。无绑定时默认适用全部数据集，排除优先 |

存在 `datasets` 时以其为准。省略该字段的旧配置沿用 `dataScope`。数据集的 `filter` 可用 `all` 和 `any` 递归分组。叶子使用 `fieldId` 与 `operator`，并按运算符选择常量 `value`、同一数据集内的同类型字段 `rightFieldId`、旧有参数绑定的 `parameter` 或单元内的 `localParameterId`。局部参数须与字段类型相同。`in` 和 `notIn` 使用整组取值，标量比较要求恰好一个取值。`isNull` 省略比较值，`in` 传同类型常量数组。管理台的「数据范围」可维护数据集和筛选条件，旧配置中的 `parameterBindings` 和 `parameterConstraints` 可继续由已有调用使用。

日期、时间戳、数字和布尔值关联使用原值 `valueSource: "raw"`，管理台以 `transform: "auto"` 交给系统按目标字段转换。数值文本按十进制转换。布尔值接受 JSON 布尔值、数字 `1` 与 `0`，以及文本 `"true"`、`"false"`、`"1"`、`"0"`。当布尔值匹配数值标志时，真和假分别转换为 `1` 和 `0`。日期可匹配原生日期、时间戳、`YYYYMMDD` 数值及存作文本的日期。日期按 `Asia/Shanghai` 的自然日换算为时间戳边界。文本时间戳可自动识别带偏移的 RFC 3339、常见本地日期时间、10 位 Unix 秒和 13 位 Unix 毫秒。不带偏移的日期时间按 `Asia/Shanghai` 解释。数据库无时区日期时间列按上海本地钟面值比较，存储时刻的列按同一时刻比较。

文本日期格式通过当前授权范围内最多 64 个非空去重值识别。支持紧凑日期、年月日和日月年的常用分隔样式、月日年、中文年月日、英文月份、两位年份、ISO 年内日序以及常见日期时间文本。日期对日期时间文本按字段中保存的日历日期比较。已声明的日期参数无法识别格式，或样本中的日期格式混用、日月顺序有歧义时，返回 `CONFIGURATION_UNAVAILABLE`。无效调用值得到 `INVALID_PARAMETERS`。

文本参数关联文本字段时，单值和清单可使用原值，或用 `valueSource: "valueMap"`、`transform: "identity"` 与 `valueMap: [{from,to}]` 按值映射。`to` 为结果表中的字段值，`from` 是该行填写的调用文本。同一个 `from` 可关联多个 `to`。留空行按字段原值匹配，包括同一个调用值同时匹配映射行和留空行的情况。未填任何映射也可发布。新发布版本记录 `fallbackToRaw: true`，历史发布版本继续按原配置执行。

文本参数关联文本字段时，可直接选择 `in`（属于清单）或 `notIn`（不属于清单）。任一关联启用多选后，该参数在当前发布主题中使用 `shape: "list"`，可传 JSON 数组或逗号分隔文本。同一参数的等于关联匹配清单中的任意一项，不等于关联排除清单中的每一项。保留单值比较的参数仍把包含逗号的文本当作一个值。共享的多选参数应传数组或为含逗号的清单项添加 CSV 双引号。

`weight` 是 0 至 100 的整数。管理台按逻辑、样式分别展示优先顺序，读取旧配置时按权重降序排列，同权重保持原顺序。用户编辑或复用一组规则后，该组以显示顺序保存，各项使用相同的兼容值 50。逻辑规则类型支持 `number_format`、`trend`、`actual_vs_plan`、`unit`、`description`、`comparison`、`aggregation`、`anomaly`、`other`。样式规则支持 `font`、`color`、`layout`、`typography`、`chart`、`highlight`、`other`。管理台编辑规则指令时保留配置中已有的样例。数值条件的发布校验会执行规则中已有的 `testCases`。

### 分析主题配置与附件

| 配置字段 | 含义 |
| --- | --- |
| `name`、`description` | 名称和描述 |
| `designMarkdown` | 可选的设计思路，最多 256 KiB 的 UTF-8 Markdown。留空时，主题结论按后台默认的经营情况综合分析思路合成；填写后只使用作者的设计思路。设计思路是给 Agent 的综合分析指引，不是要原样输出的内容：主题结论由 Agent 依据各单元结论与证据自行撰写，板块数量、标题与版式也由 Agent 组织，与设计原文高度重合的结论会被拒收。仅当设计明确声明展示标题（如 `## 展示标题` 下列出标题、`## 输出标题：经营概况` 或 `展示标题：经营概况`）时，主题结论需包含这些板块并保持顺序 |
| `designAttachments[]` | 可选的附件列表，每项包含服务端分配的 `attachmentId`、文件名 `name` 和字节数 `size` |
| `sections[]` | 有序单元引用，每项包含 `sectionCode`、`title`、`sceneCode` 和 `sceneVersion`。草稿中的 `sceneVersion: 0` 表示最新发布，正整数表示指定版本。草稿预览和发布按单元编码自动解析当前已发布规则，规则所绑定的单元版本不匹配时拒绝执行。发布快照固定实际单元版本和只读的 `boundRule: {code,version}`，无已发布规则时省略后者。预览及发布均保留数组顺序 可选 `when: {parameter,op,values}` 是执行条件：检索参数 `parameter` 的取值属于（`op: "in"`，默认）或不属于（`op: "not_in"`）`values` 时才执行；参数省略时按该单元取数实际使用的默认值判断，次序为：各数据集绑定共同声明的默认值、单元链路封存的默认值、参数库默认值；都没有时视为不属于任何取值。未命中的单元不取数、不撰写，也不进入主题结论、数据与图形卡片，预览与上线一致。全部未命中时返回 422 `NO_APPLICABLE_SECTION`，`sectionCode` 指定了未命中的章节时返回 422 `SECTION_NOT_APPLICABLE`。设置了执行条件的主题不冻结输出计划。 |
| `searchParameters[]` | 发布快照记录解析后的检索参数及绑定。已有手工参数继续使用原配置，字段包含 `name`、`description`、`type`、`required` 和 `bindings`。日期可指定 `inputFormat`，默认 `YYYYMMDD` |
| `unifiedSearchParameters[]` | 兼容已有的显式参数选择 `{parameterId,required,inputFormat?}`。统一参数以资产 ID 关联所引用单元版本的绑定，以资产编码作为请求键。显式选中的参数在所有引用单元均无绑定时，主题校验返回错误 |
| `outputs` | 已停用，仅为读取历史草稿保留。输出类型在发布 Release 时选择 |

检索字段映射包含 `sectionCode`、`datasetId`、`fieldId`、`operator` 和 `transform`。一个参数可以映射多个数据集。条件与对应数据集的既有范围条件合并。日期支持按 `YYYYMMDD`、`YYYY-MM-DD` 或 `YYYY/MM/DD` 接收，映射时可使用这三种格式匹配文本字段，或用 `dateAsInteger` 匹配整数、`identity` 匹配日期、`dayTimestamp` 按自然日匹配时间戳。`dayTimestamp` 默认使用 `Asia/Shanghai`，历史版本显式保存的时区继续用于计算边界。统一文本参数在文本字段上支持等于、不等于、属于清单和不属于清单。

主题的 `inputFormat` 指定调用方的日期格式，单元的 `transform` 指定目标字段需要的格式。例如调用方按 `YYYYMMDD` 发送 `"20261129"`，文本目标选择 `YYYY-MM-DD`，筛选值为 `"2026-11-29"`。统一整数参数也接受整数文本，统一小数参数也接受普通十进制 JSON 数字，服务端精确保留其数值。已登记的 PostgreSQL、Oracle、MySQL 和 StarRocks 结果表将支持的转换后条件和组织范围一并绑定到数据库查询。HTTP API 来源以及数据库中无法保持同一比较语义的条件由规则引擎处理。

| 统一参数形态 | `params` 中的值 | 分析单元字段绑定 |
| --- | --- | --- |
| 单值（默认） | 文本、数值、日期、时间戳或布尔值。单值文本中的逗号原样保留 | 沿用字段类型支持的比较方式。原值绑定传 `null` 时，`eq` 筛选数据库空值，`neq` 筛选非空值 |
| 清单 `list` | JSON 数组如 `["EAST","WEST"]`，或逗号分隔文本 `"EAST, WEST"`。包含逗号的项可用 JSON 数组或 CSV 双引号 | `in` 或 `notIn`。逐项应用配置的类型转换或值映射。原值绑定支持 JSON 数组中的 `null` |
| 区间 `range` | 对象如 `{"min":"20261101","max":"20261201","exclusiveMax":true}`。`min` 和 `max` 至少传一项，默认含端点 | `between`。支持数值、日期和时间戳。日期可绑定到约定格式的文本日期列 |

清单允许 1 至 500 项，数组可明确表达空字符串，CSV 空项和空数组返回 `INVALID_PARAMETERS`。区间可使用 `exclusiveMin` 和 `exclusiveMax` 排除对应端点。省略选填的统一参数时，数据读取与加工使用同一个默认值：依次取数据集绑定的默认值、参数库默认值；被算子引用的参数取该链路发布时封存的参数库默认值。没有任何默认值时，该参数不产生筛选条件。必填参数即使有默认值也须传入，否则返回 `INVALID_PARAMETERS`。布尔参数还接受 `0`、`1` 及其文本形式。时间戳默认格式 `RFC3339` 接受带偏移的 RFC 3339 和常见本地日期时间，也可指定 `epochSeconds` 或 `epochMilliseconds`。同一格式也用于清单项和区间边界。对外参数契约返回非默认 `shape` 和适用的 `inputFormat`。

新主题的预览和发布从引用的单元版本自动匹配检索参数。自动匹配的统一参数默认为选填，单元原有参数沿用其必填设置和默认值。每个对外编码只声明一次。主题管理的服务按已发布主题版本的契约执行，上游跟随版本变更时须通过映射兼容校验。独立发布的历史服务沿用自身的参数声明。

自动匹配包含数据集 `apiInputParams[].parameterIds` 和 `apiInputFilters[].values[].parameterId` 引用的参数。调用方在 `params` 中分别按编码传值，例如 `{"params":{"year":2026,"subject":"销售费用"}}`。同一可控参数按配置顺序拼接已传值，区间值在拼接时表示为 JSON 对象文本。参数定义中的 `name` 是调用编码，`label` 是统一参数的业务名称，`description` 是业务说明。管理台和分享页列出选填参数，OpenAPI 请求体使用同一份定义。旧发布版本漏列的数据集参数按该版本引用的单元补全。

由主题管理的输出使用主题编码作为服务编码，输出与主题版本使用相同编号。调用方仍需订阅输出类型及相应字段权限。默认读取当前发布版本启用的输出，获授权的历史版本可通过 `?serviceVersion=N` 读取。已有独立服务的契约及授权沿用原配置。

租户管理员可用 `GET /topics/{topicCode}/api-document` 读取当前发布版本生成的 `document` 和 `sharePath`。文档按可用的已发布服务生成，包含接口路径、参数和公开返回字段。`POST` 生成或返回现有的分享链接，`DELETE` 撤销链接。分享页位于 `/topic-api-docs/{tenantId}/{topicCode}#<share-token>`，使用片段中的令牌访问 `GET /api/v1/topic-api-docs/{tenantId}/{topicCode}`。持有链接可读取最新发布文档，业务接口仍要求调用方令牌。

管理台将导入的文件正文写入 `designMarkdown`，随草稿提交 JSON。保存的附件仍可按权限读取，API 调用方可使用以下上传契约。

有新附件时，`POST /topics` 和 `PUT /topics/{topicCode}/draft` 接受 `multipart/form-data`。文本字段 `payload` 提交原接口的 JSON 对象。新增文件分别使用名为 `files` 的文件字段。服务端在保存草稿时一并写入文件，并在响应的 `config.designAttachments` 中返回新附件的元数据。每个文件最大 10 MiB，每份配置最多 10 个附件。没有新增文件时可继续发送 JSON。

保留附件时向 `config.designAttachments` 提交当前草稿中的对应条目，移除附件时省略该条目。发布快照保留发布时的附件引用。`GET /topics/{topicCode}/attachments/{attachmentId}` 下载文件。当前登录成员须有权读取该主题，并能查看引用该附件的草稿或发布版本配置。

### 规则润色与效果预览

| 路径 | 请求与结果 |
| --- | --- |
| `POST /scenes/{code}/rule-optimization`、`POST /scenes/{sceneCode}/rule-optimization` | 提交 `{draftRevision,drafts:{logic,style},refresh?,suggestion?}`，支持普通 JSON 与 `Accept: application/x-ndjson`。由 DeerFlow 规则润色技能（`rule-polish`，经 `POST /internal/v1/mcp/rule-polish` 的 `get_polish_context` / `submit_polished_rules`）执行，技能只读取规则草稿、数据集名称、登记字段字典（含少量样例取值，不含原始业务行或凭据）与参数。每张卡片带类别 `category`：数据加工阶段的 `calculation` 计算规则、`filter` 过滤规则、`display` 展示规则，以及结论输出阶段的 `render` 样式渲染规则（样式卡片只能是 `display` 或 `render`）。`render` 卡片必须带 `renders: [{datasetId?, description?, conditions?: [{field,op,value}], match?, target: "row"|"field", field?, color?: "red"|"orange"|"yellow"|"green"|"blue"|"gray", bold?, badge?}]`，按顺序取第一条命中规则，字段须在字段字典中。`refresh` 为真且已有保存的润色结果时，技能上下文另含 `previous`（已生成的 `summary`、`logicCards`、`styleCards`、`conflicts`）与可选的 `suggestion`（用户修改建议，不超过 4000 字，超出返回 400），技能以已生成规则为基线按建议增强；润色结果的 `suggestion` 字段保存尚未采纳的建议，新结果不带该字段。润色不生成算子链。返回 `summary`、`logicCards`、`styleCards`、`changes`、`conflicts`、`fieldNotes`、`advice`、`datasetMentions` 与 `draftFingerprint`；`datasetMentions: [{text, datasetIds?, status: "mapped"\|"unclear"\|"confirmed", note?, inDesign?, ruleIds?}]` 列出设计思路与草稿中同实际名称不一致的数据集写法，`unclear` 须由用户确认，确认后随 `ruleOptimization` 保存为 `confirmed`，重新润色时保留；智能体不可用时返回 `{fallback:{mode:"original-drafts",message},drafts}`。通过校验的结果自动写入当日 Redis 缓存（`X-RuleHub-Cache: HIT|MISS|BYPASS`）。若发布时当前润色仍存在未解决的 `conflicts`，`POST .../publish` 返回 `422 RULE_OPTIMIZATION_CONFLICTS`。 结果的 `flows` 是按数据集整理的加工步骤（`name`、`kind`、`grain`、`datasets`、`steps`），`flowSkips` 说明规则在某个数据集上用不到的原因。流式响应中 `data.stage` 为 `partial` 的帧携带 `polish`：四类规则、已完成数据集的 `flows` 与 `progress`（`done`、`failed`、`current`、`total`）。 |
| `POST /scenes/{code}/rule-conclusion-preview`、`POST /scenes/{sceneCode}/rule-conclusion-preview` | 提交 `{draftRevision,drafts,optimization?,useDrafts?}`，支持普通 JSON 与 `Accept: application/x-ndjson` 实时活动流。Go 校验当前编辑权限与数据集授权后签发短时 `Scoped Execution Token`，调度 DeerFlow 智能体（`skill: "rule-configuration"`）通过 `/internal/v1/mcp/rule-config` 按需读取上下文、执行确定性聚合并提交校验通过的单元结论。返回 `{unitConclusion,datasets,charts?,chartNotes?,conclusionError?,conclusionCode?}`，`charts` 由加工结果生成，结构与对外图形卡片接口相同；其中 `unitConclusion` 采用统一的结构化结论报告形态（`{method?,title,sections,evidence?,styledText?}`），`datasets[]` 返回各数据集状态与统计（`{id,name,status,rows?,error?,errorStatus?,requestId?}`）。原 `rule-application-preview`、`execution-plan`、`published-rule-preview` 与 `output-skills` 接口均已移除。。响应的 `processingDesign` 与链路 `flow.design` 结构相同，为本次编排的输出、用途与 YAML |
| `POST /topics/effect-preview`、`POST /topics/{topicCode}/effect-preview` | 草稿预览提交 `{config,draftRevision?,params?,useDrafts?}`，版本预览提交 `{version,params?}`；可选 `type` 为 `data` 或 `chart` 时不生成结论，返回 `{generatedAt,result}`，`result` 与对外数据、图形卡片接口的结构相同（数据不分页，每个集合至多 5000 行、合计至多 20000 行，由页面分页展示），草稿未开放该类型也可预览；支持普通 JSON 与 `Accept: application/x-ndjson`。Go 签发短时 `Scoped Execution Token` 调度 DeerFlow 智能体（`skill: "analysis-topic"`），经 `/internal/v1/mcp/analysis-topic` 并发调度各单元结论（不使用结论缓存，每次请求实时生成），再综合生成主题结论。返回 `{preview?,notices,unitConclusions,topicConclusion?}`，其中 `unitConclusions[]` 包含 `{sectionCode,unit,status ("complete"|"partial"|"missing"|"failed"),notes,conclusion}`。 |
| `GET`、`DELETE …/rule-optimization/run`、`…/rule-conclusion-preview/run`、`/topics/{topicCode}/effect-preview/run` | 带 `Accept: application/x-ndjson` 的润色、编排与主题预览在服务端独立执行，连接断开不影响任务。`GET` 为本账号接回进行中或尚未取回结果的任务，从头重放进度后继续推送，没有任务时返回 `{active:false}`；接回前重新核对对象编辑权限。`DELETE`（须带 CSRF）停止任务，原连接收到 `RUN_STOPPED`。相同内容重复提交会接上原任务，内容改变则以 `RUN_SUPERSEDED` 结束旧任务；每个账号最多同时进行 5 个，超出返回 `429 TOO_MANY_RUNS`。任务保存在进程内存，结果未取回时保留 1 小时，服务重启后不保留 |
| `POST /scenes/preview`、`POST /scenes/{sceneCode}/preview` | 分析单元确定性样本预览。提交 `{draftRevision?,version?,config?,params,limit?,datasetId?,sourceRows?}`，直接由 Go 连接器按当前授权、固定筛选与参数读取样本行（默认上限 100），不经过 LLM 或 Pi Agent。 |
| `POST /topics/preview`、`POST /topics/{topicCode}/preview` | 分析主题确定性样本预览。提交 `{draftRevision?,version?,config?,params,limit?,sectionCode?}`，按章节顺序直接由 Go 连接器返回各授权分析单元的样本行。 |

结构化结论对象（分析单元 `unitConclusion` 与分析主题 `topicConclusion` 共用同一结构）。`sections[].heading` 可能为空字符串，表示该板块没有标题，展示时只输出正文：

```json
{
  "title": "工单运营结论",
  "sections": [
    { "heading": "总体概况", "layout": "paragraphs", "items": ["本周东区有效工单共 3 笔，其中 P1 紧急工单 1 笔。"] },
    { "heading": "明细汇总", "layout": "table", "columns": ["工单号", "优先级"], "rows": [["T100", "P1"]] }
  ],
  "evidence": [
    { "id": "ev_1", "dataset": "ticket_list", "row": 1, "data": { "ticketId": "T100", "priority": "P1" } }
  ],
  "styledText": {
    "/sections/0/items/0": [{ "text": "本周东区有效工单共 3 笔，其中 " }, { "text": "P1 紧急工单 1 笔", "tone": "warning" }, { "text": "。" }]
  }
}
```

`styledText` 的键为指向报告正文的 JSON Pointer（例如 `/sections/0/items/0` 或 `/sections/1/rows/0/1`），`tone` 支持 `emphasis`、`info`、`warning`、`critical`、`met`（达标）和 `below`（未达标）。

## 内部双域 MCP 与 DeerFlow 智能体接口

### 1. DeerFlow 智能体服务（`agent/`）

该契约在迁移前由 pi 服务实现，迁移后原样保留：请求头 `X-RuleHub-Pi-Budget-Ms`、`X-RuleHub-Pi-Feedback` 与对外错误码 `PI_*` 的名称不变。

- `GET /healthz`：健康检查，返回 `{"status":"ok",...}`。
- `POST /internal/v1/agent/run`：统一推理入口，要求 `Authorization: Bearer <RULEHUB_AGENT_TOKEN>`。

MCP 技能的请求体：

```json
{
  "skill": "rule-configuration",
  "mcpUrl": "http://rulehub:8080/internal/v1/mcp/rule-config",
  "executionToken": "<short-lived-scoped-token>",
  "task": {
    "title": "安全库存复核",
    "mode": "preview",
    "notes": []
  }
}
```

- MCP 技能为 `"rule-configuration"`、`"analysis-topic"`、`"recompute"`、`"arbitration"`，智能体从 `RULEHUB_AGENT_SKILLS_DIR`（镜像内为 `/app/rulehub-skills`，内容即仓库 `skills/`）读取对应 `SKILL.md`。同一轮的多个工具调用按顺序逐个执行。
- 结构化技能 `"dataset-draft"` 的请求体为 `{"skill":"dataset-draft","input":{...}}`，只返回 JSON；其他技能名返回 `400 {"error":"invalid_input","reason":"skill_not_migrated"}`。
- 响应协商：
  - `Accept: application/json`：直接返回经 `submit_*` 工具验收通过的规范化结论 JSON（`{method?,title,sections,evidence?,styledText?}`）。
  - `Accept: application/x-ndjson`：逐行推送实时活动帧：
    - 活动帧的可选字段 `step` 为业务步骤：`read`、`process`、`check`、`analyze`、`write`、`submit`、`revise`、`review`、`test`。页面据此显示阶段进度，没有该字段时沿用上一步骤。
    - 过程事件：`{"type":"data","data":{"stage":"planning|executing|validating|repairing|reviewing|retrying","message":"...","modelAttempt":1}}`。管理端任务流另含 `timestamp`，流式日志（带 `modelAttempt`）还含 `startedAt`，即它在当前步骤首次出现的时间，页面据此计算各阶段耗时
    - 完成事件：`{"type":"complete","data":{...canonical conclusion...}}`
    - 错误事件：`{"type":"error","status":502,"error":"model_run_failed","reason":"timeout|turn_limit|stalled|model_stopped|incomplete|validation_limit"}`
  - `Accept: text/event-stream`（对外结论接口专用）：智能体输出单行 `data:` JSON 事件：`message`（HTML 增量）、结束时的 `message_end`（含 `conclusion` 结构化结论，供 Go 记录执行）与失败时的 `error {code,message}`。Go 只把 `message` 原样转发给调用方（不清洗、不合并），`message_end` 不对外输出，`error` 转为一条含错误提示的 `message`。首个事件发出前失败时以普通 JSON 错误响应，Go 可透明重试一次；事件一旦转发即不再重试。
- 统一错误码：`unauthorized`、`invalid_input`、`model_not_configured`、`model_provider_rejected`、`model_output_invalid`、`model_run_failed`。

### 2. Go 双域 MCP Server（JSON-RPC 2.0 over HTTP）

Go 在 `RULEHUB_INTERNAL_URL`（Compose 为 `http://rulehub:8080`，宿主机默认为 `http://127.0.0.1:<port>`）暴露两个标准 MCP 端点，均要求 `Authorization: Bearer <executionToken>`，支持 `initialize`、`notifications/initialized`、`tools/list` 和 `tools/call`。每次 `tools/call` 返回 `{ content: [{ type: "text", text: "<json>" }], structuredContent: <obj>, isError?: boolean }`：

| MCP 端点 | 工具名 | 职责与输入/输出契约 |
| --- | --- | --- |
| `POST /internal/v1/mcp/rule-config` | `get_unit_context` | 返回单元 `title`、`designMarkdown`、`polishedRules`（`summary`、`logicCards` 与 `styleCards`（每项带 `id`：`L1…`/`S1…`；逻辑卡片另带 `assertions` 与 `assertionSource: polish|agent|none`）、`fieldNotes`）、各授权数据集元数据（`id`、`datasetId`、`name`、`rowCount`、`partial`、`columns`、有界 `sampleRows`）及本次生效的单元参数 `parameters: [{ code, name, description?, value, source: "input"\|"default" }]`（单元 `unifiedParameterBindings` 绑定的参数；调用方传值优先，否则取参数默认值）。润色时核对过数据集写法的，另带 `datasetMentions: [{text, datasets}]`，说明原文写法指哪些数据集；待确认的不返回。返回内容超过 48 KiB 时分层返回并附 `contextPaging`：先把设计思路截为开头 2400 字（附 `designOutline` 与 `designPaging`），仍超出则把 `polishedRules` 换成规则索引（编号、标题、适用数据集、断言数量），再超出则省略 `sampleRows`；其余内容经 `get_unit_context_part` 读取。加工完成后另附 `results: [{ name, columns, grain, usedBy, results: [{ id, dataset, rowCount, rows, overall? }] }]`、`resultsNotice` 与 `unmet: [{ basis, reason }]`；内容过多的结果不附行，由 `query_dataset` 读取。分批撰写与成稿阶段另带 `stage`，成稿阶段另带 `groupFindings`、`processedDatasets` 与 `missingGroups` |
| `POST /internal/v1/mcp/rule-config` | `get_unit_context_part` | `{ part: "design"\|"logicCards"\|"styleCards"\|"fieldNotes", ids?, offset?, limit? }`。`design` 按字符偏移返回至多 8000 字（在换行处断开）及 `nextOffset`/`done`；规则与字段提示按 `ids`（至多 16 个）或 `offset`/`limit`（默认 8、至多 16）返回完整条目，单次结果约束在 40 KiB 内，未读完时返回 `nextOffset` |
| `POST /internal/v1/mcp/rule-config` | `get_group_findings` | 仅分批撰写的成稿阶段提供，`group` 为批次。`{ group, offset? }` 返回该批提交的 `{ group, rules, title, sections, references: [{ dataset, row }], verification: { status, failures } }`；板块超出 40 KiB 时分批返回并附 `nextOffset` |
| `POST /internal/v1/mcp/rule-config` | `compute` | 接收 `{ items: [{ label, expr }] }`，以有理数精确计算派生数字（`+ - * / ( )`、`round`、`abs`、`pct`、`growth`，`{c1}` 引用之前结果，`{param:编码}` 引用本次参数值）；表达式中的数字须来自本次加工结果集、查询结果、计算结果或参数值，否则返回 `{ error }`。返回 `{ results: [{ id, label, value }], hint }` |
| `POST /internal/v1/mcp/rule-config` | `query_dataset` | 在 Go 内对授权数据集或加工结果集（`p1…`）执行确定性筛选（`filters` 同加工步骤的条件，支持 `{ expr }` 与 `{param:编码}`）、分组（`groupBy`）、指标聚合（`count`/`sum`/`avg`/`min`/`max`/`count_distinct`）、排序（`orderBy`）、分页（`limit`/`offset`）或采样，明细行带 1-based `_row` 行号 |
| `POST /internal/v1/mcp/recompute` 与 `/internal/v1/mcp/arbitration` | 已停用 | 返回 404。平台保留历史审计字段，不再执行内嵌 SQL |
| `POST /internal/v1/mcp/claim-check` | `get_claim_task`、`query_dataset`、`submit_claims` | 比较用语核对。智能体把用语写成 `rank`、`count`、`compare` 声明（无法核对时 `skip`），真假由平台计算；首次算得不成立时退回一次，请其确认对应关系 |
| `POST /internal/v1/mcp/conclusion-revision` | `get_revision_task`、`query_dataset`、`compute`、`submit_revision` | 结论修正。只能修改任务列出的文字，提交后重新核对数字、单位、趋势与样式 |
| `POST /internal/v1/mcp/processing-plan` | `get_unit_context`、`get_unit_context_part`、`query_dataset`、`search_operators`、`request_operator` | 设计加工所需的上下文。`datasetClasses` 按字段、唯一键与适用规则归类数据集（`k1…`），`chartRequests` 列出设计思路中写明的图形要求，`savedPlan` 为已保存或沿用的设计。`query_dataset` 的 `dataset` 可填步骤名称或「名称@d2」 |
| `POST /internal/v1/mcp/processing-plan` | `declare_assertions` | 接收 `{ ruleRef, assertions: [{ kind: "rows_match"\|"rows_exclude"\|"covers"\|"total", datasetId?, description, conditions?, match?, resultField?, sourceField?, metric?, divideBy? }] }`（`divideBy`：total 求和的单位换算除数，如元→万元为 10000；未填时若结果字段名或说明写明「万/千/百万/千万/亿」，核对时按该单位换算后再比较）；仅限没有润色断言的逻辑规则，且须在该规则被任何加工步骤实现之前声明，否则返回 `{ error }`（`isError: true`） |
| `POST /internal/v1/mcp/processing-plan` | `run_processing_plan` | 接收 `{ recipes?, outputs?, unmet?, waivers?, remove?, context? }`，平台在独立状态中从头执行全部设计并核验。`recipes[]` 为 `{ name, input?, datasets?, steps, vars? }`，同名即取代；`outputs[]` 为 `{ from, grain, fields, usedBy: [{ type: "chart"\|"conclusion", intent?, card?, focus?, basis? }] }`，再次提交时整份取代；`unmet[]` 为 `{ basis, reason }`。`steps[]` 每项 `{ op: "filter"\|"derive"\|"aggregate"\|"sort"\|"select"\|"limit"\|"join", ruleRef?, note?, ... }`（`filter`: `conditions`、`match`；`derive`: `field` + `expr` 或 `cases`/`default`；`aggregate`: `groupBy`、`metrics`；`sort`: `orderBy`；`select`: `fields`；`limit`: `count`；`join`: `with`、`on: [{ left, right? }]`、`fields?`、`prefix?`、`how?: "left"\|"inner"`，对方每个键至多一行）。条件（`conditions`、`cases[].when`）为 `{ field, op, value }` 或 `{ expr }`（比较 `> >= < <= == !=` 与 `and/or/not`）；表达式另支持 `min`、`max`、`range_min`、`range_max`、`if`；条件值、表达式中的 `{param:编码}`（日期参数另有 `.year/.month/.day`）在执行前替换为本次参数值。关联带入字段的行在 `_joinedSrc` 中记录对方源数据集行号，结果集摘要附 `rowJoinedSources`/`joinedNames`，证据行附 `joinedSources`。返回 `{ status: "passed"\|"failed", results, recipes, notice, failures?, missing?, outputIssues?, warnings?, stalled? }`；步骤有误时返回 `{ status: "failed", errors, missing? }`（`isError: true`） |
| `POST /internal/v1/mcp/processing-plan` | `submit_processing_plan` | `{ notes? }`。最近一次执行通过后提交，平台采用其全部结果。不撰写结论 |
| `POST /internal/v1/mcp/chain-recompute` | `get_unit_context`、`get_unit_context_part`、`query_dataset`、`run_processing_plan`（不含 `outputs` 与 `unmet`）、`submit_recompute` | 编排单元时的独立重算。只提供作者的规则草稿与数据，不含润色结果、断言与设计思路；平台比较两条链的结果 |
| `POST /internal/v1/mcp/rule-config` | `submit_unit_conclusion` | 接收结构化单元结论，执行规则覆盖、加工、表述和数字台账检查，返回接受状态及待修复项。历史独立重算和数值仲裁不再参与新请求 |
| `POST /internal/v1/mcp/analysis-topic` | `get_topic_context` | 返回主题 `title`、`topicDesign` 与有序单元列表 `[{ id, sectionCode, title, design }]`。深度分析另返回 `datasets: [{ id ("d1"…), unit ("u1"…), name, rowCount, partial, columns, sampleRows }]`，即各单元经规则加工后的数据集合；上下文超过 64 KiB 时省略 `sampleRows` |
| `POST /internal/v1/mcp/analysis-topic` | `query_dataset`、`compute` | 仅深度分析提供，参数与规则配置域相同，按编号查询 `datasets` 并精确换算；不提供加工工具 |
| `POST /internal/v1/mcp/analysis-topic` | `get_unit_conclusions` | 并发调度 DeerFlow 智能体（`rule-configuration`）实时生成各单元结论，返回 `[{ id, sectionCode, unit, status ("complete"|"partial"|"missing"|"failed"), notes, design, conclusion }]`，不暴露原始明细行。结果超过 64 KiB 时改为每单元摘要（`conclusion` 换成 `conclusionSummary: { title, headings, evidence, sizeBytes }`，设计思路截至 300 字）并附 `contextPaging` |
| `POST /internal/v1/mcp/analysis-topic` | `get_unit_conclusion_detail` | `{ ids: ["u1", …] }`（1–6 个，须先调用 `get_unit_conclusions`）。返回 `{ units: [完整单元条目], remaining?, unknown? }`；结果超过 48 KiB 时只返回前几个单元，其余编号列入 `remaining` |
| `POST /internal/v1/mcp/analysis-topic` | `submit_topic_conclusion` | 接收 `{ title, sections, references?: [string], tones? }`。深度分析逐个核对数字：须取自单元结论、`datasets`、查询或 `compute` 结果，否则退回，至多 2 次，之后标记未通过并由平台改用单元结论。其他方面不做业务校验（不要求先调用 `get_unit_conclusions`，不校验设计板块对齐、照抄、内部字段名或引用 ID），无效引用直接忽略，仅做结构规范化。返回 `{ accepted: true, conclusion }`；仅当没有任何可输出板块时返回 `{ accepted: false, errors, feedback }`（`isError: true`） |

## 对外结论服务接口与 Agent 主题订阅

对外服务开放「**结论**」「**数据**」「**图形卡片**」三个独立接口，并采用**长期有效账号密码换票**机制（移除 30/90 天自动过期）。管理员在「数据服务 → 服务授权」按发行版签发长期凭据（`expiresAt: null`，持续有效直至管理员手动撤销），支持随时重置密码或撤销以立即作废所有已签发票据。

### 管理端凭据签发、密码重置与撤销

- `POST /api/v1/admin/api-keys`：提交 `{ name, username?, topics }`（`username` 可选，满足 `[A-Za-z0-9._-]{3,64}`，留空时自动生成如 `ak_<random>`；`outputTypes` 仅接受 `["conclusions"]`，省略时默认 `["conclusions"]`，表示授权该主题的对外服务，数据与图形卡片接口随所授权的发行版开放；`versions` 为授权的发行版号数组，调用未授权的发行版返回 403，未指定版本时使用生效中的发行版，它未授权时使用已授权中最新的一个；创建时省略 `versions` 表示跟随生效中的发行版，编辑时省略表示保留原有授权）。返回 `{ keyId, name, username, password, prefix, topics, bindings, createdAt, expiresAt: null, tokenEndpoint: "/api/v1/auth/token" }`，密码仅展示一次、库内仅存加盐强哈希。

```json
{
  "name": "库存结论助手",
  "username": "inventory_agent",
  "topics": [
    {"code": "inventory", "scope": "tenant_local_a", "outputTypes": ["conclusions"], "versions": [1, 2]}
  ]
}
```

- `POST /api/v1/admin/api-keys/{keyId}/reset-password`：轮换密码并递增 `token_version`，立即作废该账号此前换取的全部票据，返回新 `{ keyId, username, password }`（仅展示一次）。
- `DELETE /api/v1/admin/api-keys/{keyId}`：撤销凭据、递增 `token_version` 并清理自动创建的机器调用方，立即作废所有已签发票据并拒绝后续换票。

### 两步认证：换票与对外结论接口清单

#### 第一步：账号密码换票（`POST /api/v1/auth/token`）

公开外部接口（无需管理端会话或 CSRF，内置防爆破限流）：

```json
{
  "username": "inventory_agent",
  "password": "<long-lived-password>"
}
```

成功返回 `200 OK`：

```json
{
  "accessToken": "rht_<signed-encrypted-ticket>",
  "tokenType": "Bearer",
  "expiresIn": 3600,
  "expiresAt": "2026-12-07T22:30:00Z"
}
```

#### 第二步：持票据访问结论接口

所有 `/api/v1/topics/*` 请求携带 `Authorization: Bearer <accessToken>`（亦兼容 `X-API-Key: <accessToken>`；直接传入原始密码或非票据凭据将返回 `401` 并提示先调用 `/api/v1/auth/token` 换票）。查询参数 `serviceVersion` 为正整数（省略或传 `latest` 使用当前发布版本）。

| 操作 | 方法与路径 | 说明 |
| --- | --- | --- |
| 发现授权主题与版本 | `GET /api/v1/topics` | 返回 `{items:[{topicCode,name,outputs:{conclusions:<version>,data?:<version>,charts?:<version>}}]}`，只列出发行版开放的接口 |
| 读取 OpenAPI 契约 | `GET /api/v1/topics/{topicCode}/openapi.json` | 可选 `?serviceVersion=N`，声明该发行版开放的接口与参数 Schema |
| 读取参数定义 | `GET /api/v1/topics/{topicCode}/conclusions/parameters` | 返回该版本声明的检索参数名称、类型、形态（`scalar`/`list`/`range`）、格式与约束。三个接口的参数相同，`/data/parameters`、`/charts/parameters` 返回同样内容 |
| 同步（SSE）/ 异步查询结论 | `POST /api/v1/topics/{topicCode}/conclusions` | 请求体 `{params,sectionCode?,datasetId?}`。流开始前鉴权/限流/参数校验失败仍返回标准 JSON 错误（401/403/404/400/409/429）。默认同步调用返回 HTTP `200`、`Content-Type: text/event-stream; charset=utf-8`、`Cache-Control: no-cache`、`X-Accel-Buffering: no`，**仅输出结论本身**（不返回 `evidence`、`datasets`、`skills`、`sourceRowCount`、`serviceVersion`、`topicCode`、`topicVersion`、`queriedAt` 等内部或原始数据字段）；附请求头 `Prefer: respond-async`（可选 `Idempotency-Key`）返回 `202` JSON 与任务 `Location` |
| 查询异步任务状态 | `GET /api/v1/topics/{topicCode}/jobs/{jobId}` | 返回任务状态 `queued`、`running`、`succeeded` 或 `failed`，成功后附 `executionId` |
| 查询数据 / 翻页 | `POST /api/v1/topics/{topicCode}/data`、`GET /api/v1/topics/{topicCode}/data/{executionId}` | 见「数据接口与分页」。同样支持 `Prefer: respond-async` |
| 查询图形卡片 | `POST /api/v1/topics/{topicCode}/charts` | 见「图形卡片接口」。同样支持 `Prefer: respond-async` |
| 重取已完成结果 | `GET /api/v1/topics/{topicCode}/executions/{executionId}` | 按当前凭据、订阅与表级数据权限复核后返回。结论默认返回 JSON `{"title":"...","sections":[...]}`，携带 `Accept: text/event-stream` 时以相同 SSE 事件流输出；数据按查询参数 `resultId`、`page`、`pageSize` 返回一页；图形卡片返回图形卡片 JSON（归档保留 24 小时） |

#### SSE 结论事件格式（`text/event-stream`）

流中**只有一种事件** `message`，每个事件是单行 `data:` JSON：`{"event":"message","answer":"HTML 增量"}`，不使用 SSE 的 `event:` 行（`EventSource` 的 `onmessage` 即可收到）。

- **推送方式**：按到达顺序拼接全部 `answer` 即得完整结论 HTML，调用方不应假定 `message` 的条数与大小。结论由智能体综合多个单元的主题（`executionMode: "deep"`），须先通过数字与表述核对，核对通过后才一次推送；其余情况下，模型每输出一小段文字即推送一条。
- **结束**：最后一条 `message` 补齐闭合标签，随后服务端正常关闭连接，连接关闭即表示结束。
- **不推送进度**：前置数据准备与模块分析期间不推送事件，只发送 SSE 注释心跳 `: keep-alive\n\n`（不是事件，可忽略）防止代理超时。
- **运行时错误**：流开始后如发生错误，以一条 `message` 推送错误提示（如 `<p>分析结果暂未生成，请稍后重试。</p>`）后关闭连接；流开始前的校验错误仍返回标准 JSON 错误。
- **模型重新生成**：若模型在撰写中途重新提交结论，平台暂停逐字推送，待新结论完成后只补发尚未送出的部分；若新结论与已送出内容不连续，则补发完整结论（此时已拼接的内容会包含旧草稿，概率很低）。

`answer` 的 HTML 结构固定为：`<h3>` 标题；每个板块一个 `<section>`，内含 `<h4>` 板块标题，以及 `<p>` 段落、`<ul><li>` 要点或 `<table><thead><tr><th>…</th></tr></thead><tbody><tr><td>…</td></tr></tbody></table>` 表格；正文换行转为 `<br>`。标签在对应文字开始时打开、切换到下一字段时闭合，拼接过程中尾部可能有尚未闭合的标签（浏览器可直接容错渲染）。正文中模型书写的行内 HTML（`<span class="badge critical">` 等）未经清洗，调用方渲染前须自行按白名单处理。完整事件示例：

```text
: keep-alive

data: {"event":"message","answer":"<h3>库存风险"}

data: {"event":"message","answer":"结论"}

data: {"event":"message","answer":"</h3><section><h4>总体概况"}

data: {"event":"message","answer":"</h4><p>本周东区有效工单共 3 笔，"}

data: {"event":"message","answer":"其中 P1 紧急工单 1 笔。"}

data: {"event":"message","answer":"</p></section>"}
```

命令行两步调用示例（先换票，再流式查询；多值列表参数使用逗号分隔 `a,b,c`）：

```sh
ACCESS_TOKEN=$(curl -fsS -X POST "$RULEHUB_URL/api/v1/auth/token" \
  -H "Content-Type: application/json" \
  -d "{\"username\":\"$RULEHUB_USERNAME\",\"password\":\"$RULEHUB_PASSWORD\"}" \
  | python3 -c 'import json,sys; print(json.load(sys.stdin)["accessToken"])')

curl -N -X POST "$RULEHUB_URL/api/v1/topics/inventory/conclusions" \
  -H "Authorization: Bearer $ACCESS_TOKEN" \
  -H "Accept: text/event-stream" \
  -H "Content-Type: application/json" \
  -d '{"params":{"categories":"冰箱,空调,洗衣机"}}'
```

- **鉴权与错误**：流开始前票据缺失、无效、被密码重置/撤销作废或已过期返回 `401`（`UNAUTHENTICATED` / `INVALID_TICKET` / `TICKET_EXPIRED`，提示重新调用 `POST /api/v1/auth/token` 换票）；调用方停用、订阅撤销或表级权限不足返回 `403 FORBIDDEN`；参数缺失、类型或约束不符返回 `400 INVALID_PARAMETERS`；触达配额返回 `429`；已移除的 `/rules`、`/api/v1/rule-services/*`、`/api/v1/data-services/*` 均返回 `404`。
- **结论成品**：发行版的结论按「Release + 参数 + 数据授权」保存为成品。发布 Release 后由后台按默认参数和近 7 天用过的参数生成。请求体的 `refresh`（与 `params` 同级）默认 `true`：每次调用都按最新数据重新撰写并更新成品，加工结果没有变化时也不沿用旧结论，通常需要几分钟，数据源不可用时直接报错；只适用于 `/conclusions`，在数据与图形卡片接口显式传 `true` 返回 400。传 `"refresh": false` 时才使用成品：一小时内核对过数据的成品直接返回，不读取数据源，也不调用模型，响应头 `X-RuleHub-Data-Verified-At` 给出最近一次核对数据的时间（UTC）。超过一小时时先重放算子链路，加工结果没有变化就沿用成品，有变化才重新撰写；近 24 小时用过的成品由后台提前核对。同一主题的后台生成与核对任务同时只有一个，结束后才登记下一个；调用方提交的请求不受此限制。数据源暂时不可用时，使用 24 小时内核对过的成品，并在末尾附「数据时间」一节。后台核对不受 `refresh` 默认值影响，数据没有变化时仍沿用成品。每次调用都重新核对凭据、订阅与数据授权。旧配置中的 `dailyCacheEnabled` 字段会被忽略。
- **缺少接口入参**：接口数据源拒绝请求、且绑定了参数的入参本次没有取值时，返回 `422 PARAMETERS_INCOMPLETE` 并写明应传入的参数，不再转述为 `409`。
- **数字核对**：平台在交付前核对每个数字的出处，并核对它是否用在正确的对象上：数量与占比须对应同一总数，对象的占比按完整数据重新计算，表格行与单一对象的句子不得使用其他对象的数字，「各占」与「合计占」须相符。不符时退回智能体修正，多次仍有可证明的错误时改为展示各单元结论。只读取了部分数据的数据集不参与归属核对；没有写出数量或占比的文字描述（如「其余各 1 个」）不在核对范围内。同时按月度数据逐月核对「1—6 月逐月走高」「7—9 月连续回落」这类区间趋势，规则写明以元为单位时核对结论没有改用万元或亿元（预览与发行版一致）。「最高」「次低」「唯一」「三个区域超预算」「均高于」等比较用语由 `claim-check` 技能写成可计算的声明，平台按数据算出真假，不成立的交 `conclusion-revision` 技能只修改出错的文字，改后全部重新核对。复核有总时限，未完成时照常交付；原因推测、重要性判断等无法计算的说法不作核对。「先升后降再回升」这类整段走势按月份逐段核对，反向波动超过全程振幅的 10% 即视为不符。把变化归于促销、冲量、需求、竞争、库存等因素时，须有对应的数据字段、取值或规则文字，否则改写为数据支持的变化或待核查的可能因素。「完全由某对象造成」须没有其他对象同方向变化，「某几个月为高位区间」须区间外没有更高的月份。

### 数据接口与分页

结论、数据、图形卡片是三个独立的接口，不再通过请求体 `type` 选择；向 `/conclusions` 传 `type: "data"` 或 `"chart"` 返回 `400 INVALID_PARAMETERS`。开放哪些接口在发布 Release 时选择，结论始终开放；调用未开放的接口返回 `409 OUTPUT_TYPE_UNAVAILABLE`，旧版转换来的 Release 只有结论。数据与图形卡片取自各单元经规则加工后的数据集合，不调用模型，以普通 JSON 返回，失败时返回标准错误状态码。

`POST /api/v1/topics/{topicCode}/data` 的请求体为 `{params,sectionCode?,datasetId?,resultId?,page?,pageSize?}`。`page` 从 1 开始，`pageSize` 默认 100、最多 1000；不传 `resultId` 时每个数据集合各返回这一页，传入时只返回该集合。

```json
{
  "requestId": "req-…", "executionId": "run_…", "expiresAt": "2026-12-19T08:00:00Z",
  "serviceVersion": 3, "topicVersion": 5, "title": "库存分析",
  "datasets": [{
    "resultId": "stock.1", "sectionCode": "stock", "sectionTitle": "库存", "name": "超龄库存明细",
    "columns": [{"field": "sku", "name": "型号", "type": "string"}, {"field": "qty", "name": "数量", "type": "decimal"}],
    "rows": [{"sku": "A-01", "qty": "12"}],
    "total": 2360, "page": 1, "pageSize": 100, "totalPages": 24
  }]
}
```

- **翻页**：`GET /api/v1/topics/{topicCode}/data/{executionId}?resultId=stock.1&page=2&pageSize=100`。首次请求把完整的加工结果保存 24 小时，翻页直接读取，不重新查数和加工，因此各页来自同一份数据，不会重复或遗漏。每页读取都会复核凭据、订阅与数据授权。重新 `POST` 会按最新数据再次加工并产生新的 `executionId`。
- **行数**：`total` 为完整行数，不截取。单个明细集合最多 50000 行，超过时加工失败并返回错误，不交付部分数据。页码超过 `totalPages` 时 `rows` 为空。
- **字段**：`rows` 以 `columns[].field` 为键，数值以字符串传输以保持精度。`resultId` 在同一 Release 内固定。`intermediate` 为真表示中间结果，后续步骤还会使用。设计思路点名的数据集合排在前面。
- **错误**：`page`、`pageSize` 超出范围返回 `400 INVALID_PARAMETERS`；`resultId` 不存在返回 `404 RESULT_NOT_FOUND`；执行编号不存在、已到期或不是数据结果返回 `404`。

### 图形卡片接口

`POST /api/v1/topics/{topicCode}/charts` 的请求体为 `{params,sectionCode?,datasetId?}`，返回 `{requestId,executionId,expiresAt,serviceVersion,topicVersion,title,charts:[{sectionCode,sectionTitle,dataset,title,cardType,kind,categoryName,groupName?,categories,series,note?,truncated?,mergedDatasets?,html}],notes?}`。`charts` 可含多张图，每张图各有一张卡片。

- **嵌入卡片**：`charts[].html` 是完整的 HTML 卡片，含标题、指标选择、图形、数据表与内联样式，不含脚本，也不引用外部资源。可写入页面元素的 `innerHTML`，或作为 `iframe` 的 `srcdoc`；全部展示或只取其中几张均可。卡片宽度跟随容器，可用 `--rh-surface`、`--rh-line`、`--rh-text`、`--rh-heading`、`--rh-muted`、`--rh-subtle`、`--rh-color-1` 至 `--rh-color-8` 调整配色。指标切换依赖 CSS `:has()`，需要 Chrome 105、Safari 15.4 或 Firefox 121 以上；下游若过滤 HTML，须保留 `style`、`input`、`svg` 与 `style` 属性，或改用 `iframe`。
- **自行绘图**：`series[]` 为 `{field,name,group?,unit?,kind,axis,panel,selected,data}`，`data` 与 `categories` 一一对应。`kind` 为 `bar` 或 `line`，`axis` 为 `left` 或 `right`；`panel` 相同的指标共用绘图区，0 为主图；`selected` 表示默认显示。有 `groupName` 时为分组对比：同一指标在每个分组各有一项，`group` 是分组取值，每个指标占一个 `panel`。
- **卡片类型**：`cardType` 为 `column` 柱状图、`bar` 条形图、`line` 折线图、`combo` 组合图、`pie` 饼图、`waterfall` 瀑布图或 `stat` 指标卡。默认按数据选择：三期以上的时间用折线图，数值与比率并存用组合图，占比合计为 100% 的少量类目用饼图，变动分解用瀑布图，单个对象用指标卡，其余为柱状图，类目较多或名称较长时为条形图。
- **输出计划**：预览主题的结论或图形时，智能体按设计思路规划各卡片的类型与默认指标，「看各月走势」这类没有写出图形名称的要求也能对应；发布时随 Release 冻结，正式请求不调用模型，同一 Release 的选择不变。发布前没有预览过、规划失败或旧版 Release 按下条的文字识别选择。
- **指定类型**：在分析单元或分析主题的设计思路中写明，如「各品牌的实际、同比、完成率用组合图」「费用类型用饼图」「不要使用饼图」。写明类目或指标的只作用于对应卡片，点名的指标默认显示；「所有卡片使用条形图」作用于全部。主题的要求优先于单元。数据不适合时按数据另选，并在卡片的 `note` 中说明；找不到对应数据时在 `notes` 中说明。
- **外观**：柱与横条为胶囊形，折线为平滑曲线，饼图为圆角环形。曲线经过每个数据点，相邻两点之间不超出它们的取值，缺失值处断开。渐变依赖 CSS `color-mix()`，不支持的浏览器显示纯色。
- **画法**：只绘制最终结果，规则只看数据结构，与业务领域无关。同一组对象的全部指标放在一张图中，最多 8 个，由阅读者勾选。单行结果列出各指标的数值，其余逐行绘制或只给出记录数。`notes` 说明本次没有数据的结果。
- **多个维度**：由两个以上维度区分的结果改为分组对比。时间满三期时每个对象一条折线，否则以取值最少的维度分组；分组最多 8 个，超出时取主指标最高的 8 个并在 `note` 中说明。组合过于稀疏（如城市与其下属门店）时仍逐行绘制。时间由字段类型、名称或取值格式（如 `2026-11`、`2026Q3`、`11月`）识别，按先后排列。
- **明细**：按取值较少的维度汇总发生额与发生量，并附记录数；比率、平均值、库存等时点值，以及关联后重复出现的属性不相加。没有可相加的数值时统计记录数。
- **标题与合并**：一份数据只有一张图时以数据名称作标题，同一章节内标题不重复。同一章节中类目与数值相同的卡片（如汇总与其排序）合并，并入的数据名称列在 `mergedDatasets`。
- **单位**：取登记的单位；没有登记时，只在同一单元其他结果含有相同数据、各行数值都满足相加减关系，或金额与另一列相除等于表中比率时推出。仍缺单位的金额类指标在 `notes` 中列出。
- **中文名称**：依次取数据集登记的业务名称、来源数据库的字段注释、常用业务词汇。都没有时保留原字段名，并在 `notes` 中提示。

### 单元与数据集接口

数据集、分析单元与分析主题都可以单独发布发行版，不必先组成主题。三类对象的地址、授权与发行版互不影响，编码可以相同。

| 对象 | 地址 | 可开放的内容 | 发行版锁定 |
| --- | --- | --- | --- |
| 数据集 | `/api/v1/datasets/{datasetCode}` | 数据 | 数据集修订、上游数据集、公开字段、可筛选字段与接口入参 |
| 分析单元 | `/api/v1/units/{unitCode}` | 结论、数据、图形卡片 | 单元、链路、数据集与算子 |
| 分析主题 | `/api/v1/topics/{topicCode}` | 结论、数据、图形卡片 | 主题与其全部单元、链路、数据集与算子 |

**分析单元**：请求与响应同主题接口，不必传 `sectionCode`；响应中的 `topicCode`、`topicVersion` 改为 `unitCode`、`unitVersion`。

**数据集**：`POST /api/v1/datasets/{datasetCode}/data` 的请求体为 `{params,page?,pageSize?,resultId?}`，`resultId` 固定为 `data`。返回 `{requestId,executionId,expiresAt,serviceVersion,datasetVersion,title,datasets:[…]}`，`datasets` 只有一项，结构与分页规则同「数据接口与分页」。`params` 中可用的名称由 `GET …/data/parameters` 给出：

- 数据集自身的参数（`source: "parameter"`）与接口入参（`source: "input"`）。标为必填的须传入，省略其余参数时使用数据集的默认值。
- 可筛选字段（`source: "field"`）。单个值为等于，数组为任一匹配（最多 1000 个），`{min,max,exclusiveMin,exclusiveMax}` 为区间。整数与小数可以传数值，也可以传响应中的字符串。

```json
{"params": {"region": ["华东", "华南"], "stat_date": {"min": "2026-01-01", "max": "2026-02-01", "exclusiveMax": true}}, "page": 1, "pageSize": 100}
```

未列出的参数返回 `400 INVALID_PARAMETERS`，包括没有公开的字段。只返回公开字段。一次调用最多匹配 100000 行或 64 MB，超出返回 `422 RESULT_TOO_LARGE`，不会返回截断的数据。结果保存 24 小时，用 `GET …/data/{executionId}?page=2` 翻页时不重新查数。

**管理接口**：`GET|POST /scenes/{code}/releases`、`/datasets/{code}/releases` 与主题的发行版接口一致，`/{n}/activate`、`/deactivate` 与 `api-document` 亦同。数据集的待发布内容多出 `candidate.dataset.fields[]`（`id,field,name,type,public,filterable,canFilter`）与 `parameters[]`，发布时以 `dataset: {publicFieldIds,filterFieldIds}` 代替 `outputTypes`；至少公开一个字段，筛选字段必须同时公开。签发 API Key 时，`topics[]` 的每一项可用 `kind`（`topic`、`unit`、`dataset`，默认 `topic`）指明类型。

已开放或已授权给有效 API Key 的数据集修订不能删除，返回 `409 DEPENDENCY_CONFLICT`。

### 对外 MCP

`POST /api/v1/mcp` 是平台内置的 MCP 端点，采用无会话的 Streamable HTTP，不需要在调用方安装程序。可用对象、发行版、数据范围与限流规则同 HTTP 接口，由管理员指定的一份 API Key 决定。

**认证**：只接受 Haier token，写作 `Authorization: Bearer <Haier token>` 或 `Access-Token: <Haier token>`。平台以 `GET /api/oauth/account/info` 向海尔 IAM 核对并取得账号，核对结果沿用 2 分钟。换票账号密码与访问票据不能用于 MCP，HTTP 接口的换票方式不变。

**授权**：所有 Haier 账号共用一份 API Key 授权。管理员在「服务授权 → MCP 接入」中指定，同时只有一份生效；任何持有有效 token 的员工都能读取其中的全部对象。调用日志的方法为 `MCP`，`callerAccount` 为调用人的 Haier 账号。每分钟调用次数与并发数按这份 API Key 合计，由 `RULEHUB_AGENT_REQUESTS_PER_MINUTE`（默认 120）与 `RULEHUB_AGENT_MAX_CONCURRENT`（默认 4）调整。

| 状态 | 错误码 | 含义 |
| --- | --- | --- |
| 401 | `HAIER_TOKEN_REQUIRED`、`HAIER_TOKEN_INVALID` | 没有携带 token，或 token 无效、已过期 |
| 403 | `MCP_NOT_ENABLED` | 管理员还没有指定共用授权 |
| 503 | `HAIER_IAM_UNAVAILABLE` | 没有配置海尔 IAM，或暂时无法核对 |

管理接口：`GET /api-keys/{keyId}/mcp` 返回接入信息与可用对象，`GET /api-keys/{keyId}/mcp/{kind}/{code}` 返回一个对象的说明书，`POST` 设为共用授权，`DELETE` 停止使用。

```json
{"mcpServers": {"rule-hub": {"type": "http", "url": "https://<平台地址>/api/v1/mcp", "headers": {"Authorization": "Bearer <Haier token>"}}}}
```

| 工具 | 说明 |
| --- | --- |
| `list_objects` | 可用的数据集、分析单元与分析主题，以及各自开放的 `output` |
| `get_manual` | `objects[]` 指定一个或多个对象，返回各对象自己的使用说明书：参数与填写方式、调用示例、返回字段、章节 |
| `query_objects` | `calls[]` 每项为 `{id?,kind,code,output,params,…}`，一次最多 10 项，`params` 只作用于所在的一项 |
| `get_results` | 以 `jobId` 取回后台任务的结果，或以 `executionId`、`resultId`、`page` 翻页 |

每个对象的说明书各是一个资源 `rulehub://manual/{kind}/{code}`，内容按授权的发行版生成，没有各对象共用的说明书。`initialize` 的 `instructions` 含简要用法与可用对象。

```json
{"calls": [
  {"id": "华东订单", "kind": "dataset", "code": "orders", "output": "data", "params": {"region": ["华东"]}, "pageSize": 50},
  {"id": "一月库存", "kind": "unit", "code": "stock", "output": "charts", "params": {"month": "2026-01"}},
  {"id": "经营结论", "kind": "topic", "code": "operation", "output": "conclusions", "params": {"year": 2026}}
]}
```

- 返回 `{results:[{id,kind,code,output,status,…}],summary}`，顺序与提交一致。`status` 为 `succeeded`（`result` 同 HTTP 接口的 JSON）、`running`（`jobId`）或 `failed`（`error` 与改正方法 `hint`）。一项失败不影响其他项，全部失败时 `isError` 为真。
- 结论始终在后台执行，`waitSeconds`（0–50，默认 40）内没有完成就返回 `running`。数据与图形卡片直接返回，设置 `async: true` 时也改为后台执行。
- 图形卡片默认不含 `html`，需要时设置 `includeHtml: true`。
- 每一项计一次调用。未知字段与未声明的参数一律拒绝。

### Python SDK 与只读 MCP 适配器

仓库 `sdk/rulehub.py` 仅依赖 Python 3.9+ 标准库，传入长期 `username`/`password` 后自动调用 `POST /api/v1/auth/token` 换票并缓存，临近过期或收到 `401` 时自动重新换票重试（也支持直接传入已换取的 `access_token`），自动消费 `text/event-stream` SSE 响应并拼接为结论 HTML `{"answer": "..."}`：

```python
import os
from rulehub import RuleHub, RuleHubError

client = RuleHub(
    os.environ["RULEHUB_URL"],
    username=os.environ["RULEHUB_USERNAME"],
    password=os.environ["RULEHUB_PASSWORD"],
)
topic = client.topic("inventory")
try:
    contract = topic.openapi("conclusions")
    definitions = topic.parameters("conclusions")
    # 消费 SSE 流并拼接为 {"answer": "<h3>…</h3><section>…</section>"}
    conclusion = topic.conclusions(params={"categories": "冰箱,空调"})
    # 获取结论 HTML 片段，按序拼接即可
    for fragment in topic.stream_answer(params={"categories": "冰箱,空调"}):
        print(fragment, end="", flush=True)
except RuleHubError as exc:
    print(exc.status, exc.code, exc.request_id)
```

数据与图形卡片是独立的方法：

```python
page = topic.data(params={"categories": "冰箱"}, page_size=200)           # 每个数据集合的第一页
more = topic.data_page(page["executionId"], result_id="stock.1", page=2, page_size=200)
for row in topic.iter_rows({"categories": "冰箱"}, "stock.1"):            # 自动翻页读完一个集合
    print(row)
charts = topic.charts(params={"categories": "冰箱"})["charts"]
```

对于耗时结论查询，可使用 `topic.query("conclusions", params={}, respond_async=True, idempotency_key="...")`（返回 `202` 任务），再通过 `topic.job(job["jobId"])` 轮询状态并用 `topic.execution(execution_id)` 取回纯净结论 `{"title", "sections"}`。

支持 HTTP 的 MCP 客户端请直接使用「对外 MCP」。只支持 stdio 的客户端可用 `sdk/mcp_server.py`，它只包含分析主题。该适配器通过 stdio 提供只读结论 MCP 工具（需 Python 3.10+ 与 `pip install -r sdk/requirements-mcp.txt`），启动时注入环境变量 `RULEHUB_URL`、`RULEHUB_USERNAME` 和 `RULEHUB_PASSWORD`（或 `RULEHUB_ACCESS_TOKEN`），单次响应（含 SSE 流字节）上限 256 KiB：

| 工具名 | 说明 |
| --- | --- |
| `discover_topics` | 列出获授权的分析主题及各接口的服务版本号 |
| `get_contract` | 按 `output`（`conclusions`、`data`、`charts`）与 `service_version` 获取 OpenAPI 3.1 契约 |
| `query_output` | 按 `output`（`conclusions`、`data`、`charts`）、`service_version` 与 `params`（可选 `section_code`/`dataset_id`，数据另有 `page_size`）返回结论 HTML、数据第一页或图形卡片 |
| `get_data_page` | 按 `execution_id`、`result_id` 与 `page` 读取已保存数据结果的其他页 |
| `get_execution` | 按 `topic_code` 与 `execution_id` 重取已完成执行的纯净结论 |

运行 `python3 -m unittest discover -s sdk` 可执行 SDK 客户端与工具契约回归（已安装 `requirements-mcp.txt` 时自动执行完整 stdio MCP 协议回归）。

### 通用规则的算子编辑

接口仅接受候选列出的指标序号、逻辑字段与受限参数，字段编号和指标顺序以当前候选为准。`operators.metrics` 按输出顺序列出名称、步骤、输入和路径。下列均为 `edit` 字段的值。

| 操作 | 请求示例 |
|---|---|
| 从首个指标另开预警分支 | `{"metric":0,"fork":"降幅预警","step":{"op":"having","compare":"lt","value":"-10"}}` |
| 在第二个指标按原值升序排名 | `{"metric":1,"step":{"op":"rank","order":"asc"}}` |
| 保留第五名并列的结果 | `{"metric":1,"step":{"op":"limit","n":5,"ties":true}}` |
| 在汇总之前排除退货，影响该输入数据集的全部分支 | `{"metric":0,"side":0,"shared":true,"filter":{"field":"status","op":"ne","value":"退货"}}` |

`side` 默认左输入 0，右输入为 1。`shared` 仅用于明细条件，不可同时新增分支。每次只改一个步骤。比较符支持 `lt/lte/gt/gte/eq/ne`。数值用十进制字符串。`threshold` 还需提供 `notice`，可指定 `tone` 为 `warning/positive/muted`。排序、排名与连续编号分别为 `sort/rank/rowNumber`，均要求 `order` 为 `asc/desc`。排序后才可取前 1 至 500 项。月度窗口 `lag/lead` 需传 1 至 120 个月的 `n`，不跳过缺失月份。`distinct` 按键、月份及精确值去重。每个指标最多追加 16 步，每份候选最多调整 24 次。

接口分月参数必须来自已绑定的输入。对缺失月份、未授权字段、游标错误、不完整记录、超限及双路不一致停止交付。明细不落库，正式执行按当前权限重新取数。指标按未舍入值判断，展示值最后格式化。

### 配置整条算子链

通用候选的 `operators.library` 列出可用内置算子和本人已发布且可用的版本。每项的 `name` 是算子名称，`description` 说明功能，`parameters` 说明参数，`application` 是可插入配置的调用样式。另有 `method` 和 `stage` 供分组。两个独立编制角色使用同一清单。核对 `operators.metrics[i].expression` 可查看第 i 个指标实际执行的完整链，`inputs` 提供逻辑数据集和字段的编号、名称。

向 `/rule-adjust` 提交原候选摘要和以下 `edit`。变更只作用于选中的指标，可附 `fork` 另建分支。不可同时指定单步修改。

```json
{"metric":0,"chain":"datasource(\"销售\").filter(\"field\",\"華東\").group(\"城市\").sum(\"金额\")"}
```

- `chain` 由服务端直接解析，须重新核对、试算和确认。
- 数据集和字段优先匹配逻辑编号，其次匹配唯一名称。明细等值条件可写成 `.filter("field","華東")`，其他比较如 `.filter("金额","gte","100")`。多个条件同时生效。分组后可调用 `.sum("金额")` 等聚合。链尾为 `.group("城市")` 时自动补 `.count()` 并按整数条数显示。
- 跨源比值可写成 `datasource("销售").sum("金额").ratio(datasource("预算").sum("目标"))`。结果算子按顺序接在后面，例如 `.rank("desc").limit(5,true)` 或 `.use("delta_days",1)`。仅可选择当前授权范围内的精确版本，禁止执行任意代码。
- 每条链最多 16 KiB、80 次调用。每侧最多 12 个条件、6 个分组字段。每个指标最多 16 个结果步骤。无效链不替换原候选。

### 服务参数与上游 API 入参

1. 在参数库建立业务参数，在规则链或数据加工中展开「引用参数与 API 入参」。`GET /studio`、候选的 `operators` 分别返回 `parameters` 字典和按输入数据集编号分组的 `apiInputs`。选择参数后，在链中选中待替换的值和引号，点击「插入参数引用」。在对应的 `datasource` 后插入 API 入参。
2. 例如，订单接口的查询模板已包含 `year` 和 `filters=[{"name":"area","value":""}]`。下列链把年份和区域码交给上游，在本地按金额过滤，再对城市求和、排名和截取。`minAmount`、`topN` 不会发给订单接口。

```text
datasource("订单")
  .input("year",param("year",2026))
  .input("/filters/0/value",param("region"),{"华东":"E","华南":"S"})
  .filter("金额","gte",param("minAmount"))
  .group("城市").sum("金额").rank("desc").limit(param("topN",5))
```

3. 完整试算时传入 `params`，检查返回的 `bindings` 中的来源、方法、路径与默认状态。发布后从 `GET /api/v1/topics/{topicCode}/conclusions/parameters` 查询可用参数，从 `GET /api/v1/topics/{topicCode}/openapi.json` 获取调用契约。向 `POST /api/v1/topics/{topicCode}/conclusions` 提交 JSON。

```json
{"params":{"year":2025,"region":"华东","minAmount":"100.50","topN":3}}
```

4. 自动契约合并各章节、算子和上游加工流程使用的同一参数。手动选择时须包含所有必填引用。省略值时优先取该引用的默认值，再取发布时封存的参数库默认值。显式 `null`、错误类型、未知参数、未映射的码值或无效范围会被拒绝。有效的 `0` 和 `false` 保留原值。整数截取和窗口偏移的上下界随服务参数返回。多个位置共用时取范围交集。

| 配置 | 行为 |
|---|---|
| `.input("year",2026)` | 设置本分支固定入参。只能填写已开放的查询位置，支持字符串、数字和布尔值。 |
| `.input("month",param("day"),"YYYYMM")` | 对日期或时间戳使用 `YYYY-MM-DD`、`YYYYMMDD`、`YYYY/MM/DD`、`YYYY-MM`、`YYYYMM`、`YYYY`。 |
| `.input("cities",param("cities"))` | 清单去重排序，顶层查询键重复，嵌套 JSON 保留数组。第三个参数为 `"csv"` 时拼成一项，拒绝含逗号、换行或空值的成员。区间保留结构，仅支持原样传给上游。 |
| `.in("城市",param("cities"))` | 清单最多 500 项。支持 `notIn`。单值还可用于 `filter`、`between`、`notBetween`、`like` 和 `notLike`。 |
| `.scale(param("factor"))` | `coalesce`、`caseWhen`、`having` 和 `threshold` 支持相应的比较值或数值位置。 |
| `.rank("desc").limit(param("topN",5))` | 结果截取 1 至 500，结果偏移 0 至 500，`lag` 和 `lead` 为 1 至 120 个月。明细 `limitRows` 和 `offset` 按明细上限校验。 |
| `.use("sales_warning",1,{"threshold":param("warningAmount")})` | 在加工工作区用 `.threshold("gt",param("threshold"),"偏高")` 定义后缀，按形参名试算，通过后注册。引用时绑定全部同类型实参，默认值写在调用处。 |

`.input` 必须紧跟来源或该来源的前一个 `.input`。名称为顶层键或已开放的 JSON Pointer。不能覆盖已经绑定的入参、固定过滤、分页、游标和认证配置。分支分别绑定，翻页和重试沿用该分支的参数。参数不能指定 URL、请求头、数据集、字段、表达式、算子名或版本。旧版无参数链仍沿用原有契约。

### 编辑结果步骤与引用已发布算子

从目标指标的上一步接收精确数值 `value`，按顺序处理。默认追加到末尾。指定 `edit.at` 可在从零开始的位置插入，`{"metric":0,"remove":1}` 可移除第二步。顺序不合法的修改会被拒绝。公式 `{"op":"compute","expression":"max(0, value - 10)"}` 支持十进制数、括号、四则运算、`abs`、`min` 和 `max`。公式改变数值后清除上一步的提示和排名。月度指标可以追加 `{"op":"latest"}`。

1. 引用同单位的已发布算子：`edit` 提交 `{"metric":0,"use":{"code":"delta_days","version":1}}`，版本来自 `operators.catalog`。禁止在请求中内联自定义实现。新算子在「自订算子」或「组合算子」中编写、试算并发布。
2. 在当前有编辑权的规则上，向 `POST /scenes/{code}/rule-retire` 提交同一编制输入及 `retire: {code,version}` 可停用本人目录中的版本。若同时提交候选摘要，返回刷新目录的候选。已发布规则保留批准的定义，不会自动换版。

## 数据集目录和加工工作区

以下路径相对于 `/api/v1/admin/records/{scope}`，使用原有管理会话及写请求 CSRF 校验。来源加载接口 `/sources/{sourceId}/datasets` 保留物理对象与字段同步语义，接口登记会自动补建基础定义。数据库基础定义和其他业务定义按需提交。

| 方法和路径 | 输入与结果 |
|---|---|
| `GET /datasets` | 按权限列出定义、版本、上游、引用、负责人及可用状态。接口数据集的 `queryInputs` 列出可试算的业务入参路径。`previewParameters` 按业务编码列出过滤和加工参数的类型、形状与必填性。`GET /result-tables` 同时返回兼容旧单元的绑定。新选择使用带 `assetKind` 且 `current=true` 的项。 |
| `GET /datasets/draft?parent={tableId}` | 根据已登记来源或已有修订生成名称、编码、分类、标签、业务说明和可用字段建议。只读取结构及表列注释，不读取业务记录或保存定义。过滤集继承上游的字段名称、单位和说明。直取（`kind=base`）草稿由 DeerFlow 智能体服务（`agent`，技能 `dataset-draft`）补齐名称、分类、标签、说明及字段名称、单位和说明，结果状态见 `assist.status`：`completed` 已补齐，`partial` 有空白项，`failed` 补齐报错、`unavailable` 未配置智能体，此时这些项留空由人工补全，不退回规则推断。接口草稿额外返回只读的 `queryInputs`，提交 `spec` 时移除此项与 `assist`。 |
| `POST /datasets` | `{spec,previous?}`。基础定义 `kind=base` 以物理表、视图或接口的 `tableId` 为 `parent`。过滤定义 `kind=filtered` 以已有业务修订为 `parent`。新建时可同时省略名称和编码，服务端按保存时的目录生成业务定义并处理重名，字段采用用户确认的 `fields`。显式指定名称和编码的既有调用仍有效。指定 `previous` 为同编码最新表标识可新增修订。直取（`kind=base`）与来源对象一一对应：同一 `parent` 已有其他编码的直取定义时返回 409 `DATASET_EXISTS`，调整须在原数据集上新增修订，或以它为上游建立定制（`kind=filtered`）定义；预览不受此限制。成功返回 201 和独立的 `table.tableId`。 |
| `POST /datasets/preview` | 提交 `spec` 预览未保存定义，或提交 `id` 读取指定修订。数据库数据集可选 `fieldValues`，接口数据集可选 `apiInputs`。两者均可追加 `filters` 过滤返回结果，`params` 按已声明的过滤或加工参数编码覆盖本次默认值。统计匹配记录的行数、重复行和空值，最多返回 60 行。 |
| `POST /datasets/sql-draft` | 解析 SQL 数据集。请求体 `{sourceId,text,parameters:[{name,label?,type,shape?,default?,parameterId?}]}`，返回 `{code,name,category,tags,parameters,fields:[{id,name,description,unit,columnName,type}],error?}`。只识别输出列，不保存定义。字段的 `name`、`unit` 与 `description` 优先取自来源列的数据库注释：直接取列，或对列使用 `SUM`、`MAX`、`MIN` 时沿用注释，列名已是中文、属于其他计算结果或来源不唯一时保留列名。同名统一参数自动关联并以 `matched` 标记。语句未通过检查返回 400（`/sql/text`）；数据库拒绝执行时返回 200、`error` 与空 `fields`，便于先修正参数类型。仅数据源负责人可用，不支持接口数据源 |
| `DELETE /datasets/{tableId}` | 检查场景历史、派生数据集和流程。还有引用返回 409。 |
| `GET /studio` | 返回已授权的最新数据集及字段、各输入修订的 `datasetParameters`、可选算子、个人草稿、已注册版本和最近执行记录。 |
| `POST /studio/check`、`/studio/test` | `{spec,revision?,params?,mode?}`。检查返回规范化链和当前链实际使用的 `previewParameters`。试算返回 `run`、`trace` 及最多 100 行。检查 `run.error` 判断数据与首项预期，运行历史只存配置和统计。`mode=step` 的局部试算不能用于发布。 |
| `POST /studio/save`、`/studio/publish` | `{spec,revision,proof?,params?,refreshParents?}`。新草稿修订填 0。发布须在 30 分钟内传回同一账号、定义、输入修订、授权以及参数的成功试算编号 `proof=run.id`，只可使用一次。切换到最新上游需明确指定 `refreshParents=true` 并重新核验。 |
| `GET /studio/scripts` | 当前账号的自订算子：`{items:[{code,versions,draft?}],categories,template,modules}`，定义含 `name`、`description`、`category`、`parameters`、`output`、`script` 与由平台生成的链路写法 `example` |
| `POST /studio/script-test` | `{definition,test:{rows,params}}`，在隔离环境执行一次。脚本报错也返回 200，`ok=false` 并给出 `message` 与 `error.line`；通过时返回输出、字段变化 `changes`、编排 Agent 读到的 `agentCard` 与 30 分钟内有效的 `proof` |
| `POST /studio/script-save`、`/studio/script-publish`、`/studio/script-remove` | 保存草稿、发布新版本（需当前内容的 `proof`）、删除草稿，均提交 `{definition,test,revision}` |
| `GET /studio/script-composites` | 当前账号的组合算子：`{items:[{code,versions,draft?}],categories,operators}`。`operators` 是可以作为步骤的已发布自订算子版本（不含脚本）。定义以 `flow` 代替 `script`，并含封存的 `operators` |
| `POST /studio/script-design` | `{requirement,definition,test,history,keepRows,composite?}`，由 DeerFlow `operator-authoring` 技能编写或在 `definition` 的基础上继续修改，并自行测试；`composite=true` 或 `definition` 含 `flow` 时由 `operator-composition` 技能组合。`Accept: application/x-ndjson` 时逐条推送工作日志。只返回建议与改动说明 `summary`，不保存。`history` 为之前各轮的 `{requirement,reply}`；`keepRows=true` 时沿用传入的测试数据。仅向模型提供测试数据的字段名称与类型 |
| `POST /studio/remove`、`/studio/retire` | 删除草稿提交 `{spec,revision}`。停用算子提交 `{"ref":{"code":"sales_top","version":1}}`。已封存的加工输出与规则保留原实现。 |

基础定义中的 `fields` 使用来源字段标识和业务名称，例如 `[{"id":"region","name":"区域"}]`。字段说明和单位可选。`inputs` 仅限接口声明的查询参数。过滤定义中的 `filter` 复用条件树，支持 `all` 与 `any`。固定值直接填 `value`；与同一数据集内另一同类型字段比较时填 `rightFieldId`。文本字段也可用 `gt`/`gte`/`lt`/`lte`，按字符逐位比较（适合定长编码、年月），不下推到数据库，读取后统一过滤。`in`/`notIn` 的 `value` 为同类型数组，按任一值精确匹配；`contains`/`notContains` 的 `value` 可为单个关键词或关键词数组，包含任一即“包含”，“不包含”要求全部不出现。多值运算符只接受固定值。参数只能使用统一参数：`valueSource=shared`、`parameter` 填资产标识。局部参数属于分析单元，数据集过滤提交 `valueSource=local` 会被拒绝；已有旧定义中的局部参数仍可读取。预览以参数业务编码传值。未声明的参数、失效的来源、越权或超出预算的请求均会被拒绝。

SQL 数据集使用 `kind=sql`，`spec.sql` 为 `{sourceId,text,parameters}`，`parent` 由服务端设置。语句只能是一条 `SELECT` 查询，未限定的表名取自数据源所连接的库或 Schema；写作 `库名.表名` 可读取同一实例中的其他业务库或 Schema，以数据源账号的数据库权限为准，系统库与系统 Schema 一律拒绝。语句以 `:名称` 声明参数，取值按类型绑定，不拼接到语句中；`shape=list` 的参数用于 `IN (:名称)`。写作 `[[AND 条件]]` 的条件可选：其中任一参数没有取值也没有默认值，或传入空文本、空清单时，整段条件去掉；只出现在可选条件中的参数由服务端标记 `optional=true`，无须设置 `default`。过滤参数在 `spec.sql.filters` 中单独定义，形如 `[{name,operator,columns}]`，`columns` 为输出列名，`operator` 可取 `eq`、`ne`、`ge`、`le`、`in`、`any`、`contains`；`contains` 相当于 `LIKE '%取值%'`，可填写多个字段，任一字段包含即命中。过滤参数在执行时套在语句外层，不改写 `text`，取值定义仍在 `parameters` 中，没有取值也没有默认值时不筛选。解析请求同样接受 `filters`。`HAS_ANY(字段, :名称)` 用于一格保存多个值的字段，按逗号、顿号、分号、竖线或 JSON 数组拆分后以完整值比对，命中任一取值即返回。填写 `parameterId` 的参数关联统一参数，由分析主题接口传入取值；未关联的参数只在内部使用，必须有 `default`。`fields` 可只保留部分输出列。修订时不能与其他类型互相转换。执行失败返回 422。

`PATCH .../datasets/{tableId}` 就地修改业务资料，可提交 `name`、`category`、`tags`、`description` 中的任意几项，省略的项不变，不产生新修订：同一编码的全部修订一起更新，改名时下级定制数据集的取数逻辑文本同步更新。名称须为 1 至 40 个字符，且不能与其他数据集重名；加工结果的名称由加工流程决定，不能在此修改。字段、来源、对外参数和过滤条件会改变数据，通过 `POST .../datasets` 携带 `previous` 保存为新修订，除编码外均可调整。算子中的 `datasource(...)` 可填数据集编码或名称，编码优先。新建定制数据集时可同时提交 `name`、`category`、`tags`、`description`，留空的项沿用服务端建议，编码始终由服务端分配。

`externalExcluded` 列出从“对外参数”中移除的字段标识，可省略。对外参数是数据集对外提供的参数清单，只作展示，不参与预览过滤：数据表默认为全部已选字段，只能移除已选字段；接口数据集固定为全部接口入参，提交非空的 `externalExcluded` 会被拒绝。管理台预览不再提交 `fieldValues` 或 `apiInputs`，只按 `filters` 追加比较条件，接口仍保留这两个字段以兼容调用方。

试算按来源选择参数。数据库数据集的 `fieldValues` 可从当前集所有可读且可用的数据字段中选择，按字段标识精确匹配。接口数据集的 `apiInputs` 按 `queryInputs` 的路径传给上游，例如 `{"/region":"华东"}`。可以选择业务查询参数的叶子位置或显式配置格式的文档位置，不包含认证、分页和固定请求体。未填项沿用已有默认值。试算值不会写入定义。

两类数据集均可按返回字段追加最多 32 个临时比较条件，例如 `filters:[{"fieldId":"amount","operator":"gt","value":"0"}]`。多个条件须同时满足。整数与布尔值使用原生类型，小数使用精确字符串，日期使用 `YYYY-MM-DD`，时间戳使用 RFC3339。先执行数据集原有的授权、过滤和加工，再按 `fieldValues` 和 `filters` 筛选全部输出，最后进行统计和采样。过滤条件尚未设置默认值时，可先用 `params` 试算，保存前仍需补齐默认值。

加工定义示例

```json
{
  "spec": {
    "code": "city_sales",
    "name": "城市销售额",
    "chain": "datasource(\"sales\").filter(\"region\",\"华东\").group(\"city\").sum(\"amount\").sort(\"desc\")",
    "precision": 2,
    "unit": "元"
  }
}
```

将示例中的编码和字段替换为授权目录中的值，发布后成为加工数据集。早期以数值结果步骤封装的算子（`.use("编号",版本)`）只供已发布的规则继续执行，不再提供创建与列表。

组合算子定义示例

```json
{
  "definition": {
    "code": "customer_rank", "name": "客户应收排名", "category": "order",
    "description": "按客户汇总净应收并取前几名", "output": "每个客户一行，新增净应收合计，从高到低",
    "parameters": [
      {"name": "客户", "type": "field"}, {"name": "应收金额", "type": "field"}, {"name": "优惠金额", "type": "field"},
      {"name": "前几名", "type": "number", "default": 10}
    ],
    "flow": [
      {"op": "derive", "field": "净应收", "expr": "{input:应收金额} - {input:优惠金额}"},
      {"op": "aggregate", "groupBy": ["{input:客户}"], "metrics": [{"op": "sum", "field": "净应收", "alias": "净应收合计"}]},
      {"op": "sort", "orderBy": [{"field": "净应收合计", "direction": "desc"}]},
      {"op": "limit", "count": "{input:前几名}"}
    ]
  },
  "test": {"rows": [{"客户名称": "甲", "应收": 100, "优惠": 10}], "params": {"客户": "客户名称", "应收金额": "应收", "优惠金额": "优惠"}}
}
```

- `flow` 为 2 至 8 步，结构与分析单元的加工步骤相同，可用 `filter`、`derive`、`aggregate`、`sort`、`select`、`limit`、`window`、`compare_period`、`pivot` 与 `custom`（已发布的自订算子，含 `operator`、`version`、`args`）。不支持关联其他数据集，也不能嵌套组合算子。
- `{input:名称}` 引用统一入参，可用于字段、比较值、数字、算子参数与表达式，类型须相符；每个入参至少使用一次。输入数据的字段必须通过 `field` 类型的入参传入，步骤中直接写出输入字段时测试不通过。
- `script-test` 另返回 `steps`（每一步的行数、字段、新增与移除的字段、至多 20 行），未通过时 `step` 为出错的步骤序号。
- 发布时封存所用自订算子的完整定义。`custom` 步骤调用组合算子的方式与自订算子相同，执行记录的 `detail.steps` 列出内部各步。

规则润色只把逻辑与样式草稿整理为计算、过滤、展示、样式渲染四类卡片（`logicCards`、`styleCards` 的 `category`），并附断言与表述核对，不生成算子链。需要作者处理的事项写在 `advice`（至多 20 条）：`{level,target,title,issue,action,example?,sourceRuleIds?,datasetIds?}`，`level` 为 `required`、`recommended` 或 `confirm`，`target` 为 `logic`、`style`、`design`、`datasets` 或 `parameters`；没有写明问题或改法的条目会被去掉。`fieldNotes` 另有可选的 `action` 与 `example`。旧版的 `validationNotes` 仍可读取，不再生成。算子链在发布时由润色后的规则独立编制两路，试算比对一致后冻结。旧版润色保存的 `operatorChains`、`chainNote` 仍可读取，但不再参与编制。只筛选、排序或截取而不汇总的规则编制为明细输出：结果按行列交付（最多 1000 行，注明完整行数），试算时两路逐行核对，发布对话框展示前 20 行。发布后的明细表按样式渲染规则逐行套用安全行内样式；全部润色为样式渲染规则的规则（覆盖矩阵 `rendered: true`）不需要算子链覆盖。

### 多列运算、关联与窗口

在 `spec.chain` 中串接授权算子。加工支持单独读取、过滤、输出多列，也能继续聚合成指标。规则链需要最后一个数值指标。`GET /studio` 返回的 `operators` 增加 `stage=relation` 类别，包含方法、名称、说明、参数和可插入的 `application`。已发布的自定义版本继续限定为结果步骤。

```text
datasource("销售").where("金额 IS NOT NULL").group("城市").aggregate("sum(金额) AS 总额","count(*) AS 笔数").having("笔数 >= 2").window("排序","dense_rank()","","总额 DESC").orderBy("排序 ASC","城市 ASC")
```

- `POST /studio/test` 的多列结果读取 `table.columns[]` 和 `table.rows[][]`。每列有 `id`、`name`、`type`，单元格依列序排列。十进制用字符串，空值为 JSON null。`run.count` 是总行数，试算只展示前 100 行。`spec.expected` 比较首行首列。空输出、断言未通过和步骤调试均不能发布。已发布的多列数据集按列序使用 `col1`、`col2` 等编号并保留业务别名，后续链可直接引用。
- `select`、`derive`、`where`、`joinOn`、`having`、`qualify` 使用受限表达式。文本用单引号，含空格或与关键字同名的字段用双引号，链的外层参数按 JSON 转义。支持精确四则、余数、CASE、CAST、COALESCE、NULLIF、GREATEST、LEAST、ROUND、TRUNC、ABS、POWER、SQRT、TRIM、SUBSTR、REPLACE、CONCAT、SPLIT_PART、LIKE、日期提取、`date_add('month',1,日期)`、`datediff(结束,开始)`、`date_trunc('quarter',日期)` 和 `json_value(文本,'$.明细.0.金额')` 等。时间戳按绝对时刻排序，日历函数保留原时区。
- 多指标使用 `.group("地区","部门").aggregate("sum(金额) FILTER (WHERE 已付) AS 已付额","count(distinct 客户) AS 客户数","percentile_cont(金额,0.9) AS P90")`。`.rollup("地区,部门","sum(金额) AS 总额")` 等多层分组直接指定键。条件聚合和窗口先起别名，后续节点按别名筛选。
- `.join(datasource("预算").select("地区","目标"),"地区","地区","left","r_")` 按键匹配，`.joinOn(datasource("预算"),"地区 = r_地区 AND 金额 >= r_目标")` 支持复合条件。右表默认前缀为 `r_`，右侧别名冲突时用字段编号。`.with("全部").where("金额 > 0").except("全部")` 展示命名输入作用域。集合按列位置对齐。查询中任何一个输入不完整都不能用于核验。
- `.window("近三笔均值","avg(金额)","客户","日期,订单号","ROWS BETWEEN 2 PRECEDING AND CURRENT ROW")` 追加列并保持原行序。分区和排序可留空，默认窗口包含当前并列组。`.qualify("排序 <= 3")` 过滤窗口结果。仅在需要改变交付顺序时追加 `orderBy`。`.offset(0).limitRows(20)` 在所有接口页完成后生效。
- 上述步骤在 Go 内处理，API 无须支持 SQL。`.unionRows` 等明细集合与指标的 `.union` 分开选择。原有 `.rank` 并列后跳号，新增 `.denseRank` 连续排名。完整清单、限制及示例见[附录 C](rule-sql-compilation-refactor.md#附錄-c-唯讀-sql-功能對照與-api-驗收)。

### 大规模 API 分页及完整性

自动登记使用来源的 `options.pagination` 和 `options.cursorParameter`。手工登记在 `api` 下声明同名字段。页面将来源配置带入表单，保存后按登记版本读取。已登记的游标和单页配置可以继续使用。

```json
{
  "recordsPath": "data.items",
  "options": {
    "resultPath": "orders",
    "cursorParameter": "afterId",
    "pagination": {
      "mode": "keyset",
      "sizeKey": "limit",
      "size": 2000,
      "key": "id",
      "total": "data.total",
      "snapshot": "data.version",
      "strict": true
    }
  }
}
```

| 模式 | 取数位置和结束条件 |
|---|---|
| 未提供 | 两个游标字段都留空时按单页读取，已配置的游标继续生效 |
| `cursor` | 从 `nextCursorPath` 取字符串或数值游标，通过 `cursorParameter` 传回。末页返回 null 或空串。重复、缺失、无效类型都失败 |
| `page` | 查询参数从 1 开始按页递增。需要每页笔数及总数 |
| `offset` | 从 0 开始，按本次实际读取笔数递增。需要每页笔数及总数 |
| `keyset` | 首次不传位置，之后传回最后一条的 `key` 值。需要升序唯一键、每页笔数及总数 |

- `sizeKey` 和 `size` 成对提供，范围 1～50,000 笔。每次响应最多 16 MiB。大响应请减小页大小，或在上游提供分页或可授权的时间分片。总数为组织过滤前的本次查询记录数，分月单独核对，不能使用页数替代。
- `key` 是记录中的单个字段名，数值按普通十进制比较，字符串按字典序比较。要求类型稳定且跨页严格递增。无唯一键约束时，合法的重复记录全部保留。
- `strict=true` 要求分页提供 `total`，同时提供有固定版本语义的 `snapshot` 响应路径，或确认范围封闭且不可变的 `immutable=true` 及升序唯一键。分月读取时同一端点的快照也必须一致。版本是上游对快照的保证。该配置无法为多个独立来源生成共同时间点。
- 数据集只会交付完整计算。分页不连续、快照或总数改变、授权所需字段缺失、类型冲突、超时、暂存或工作配额耗尽时，中止并丢弃计算。只有尚未消费的幂等 GET 页面允许按原位置重试。重新执行会从首个分片开始。
- `GET /studio` 的算子包含 `execution`。其中 `strategy` 描述处理方式，`global`、`ordered`、`key` 和 `spill` 分别说明是否依赖完整分组或输入、顺序、键及是否需要可回读暂存。自订版本继承封存步骤的要求。实际处理仍以编译和权限校验为准。

### 后台完整试算

| 管理接口 | 输入及返回 |
|---|---|
| `POST /studio/start` | 与 `/studio/test` 相同的 `spec`、参数及修订。接受后返回 HTTP 202，包含 `job` 和 `status` |
| `POST /studio/status` | 请求 `{"job":"任务编号"}`。返回 `status`、`pages`、`rows`、`bytes`、`peakTempBytes`、`millis`。成功时 `result` 与同步试算结构相同 |
| `POST /studio/cancel` | 同一会话提交 `job`。等待 `cancelling` 转为 `cancelled`，已提交的成功结果不会被撤销 |

状态还有 `running`、`succeeded`、`failed`。后台试算最多 30 分钟。仅发起会话可查询或取消，读取前、提交前和获取结果时复核授权及依赖。成功后使用 `result.run.id` 作为发布凭证。失败或取消没有可发布的结果。原始参数及试算样本只在当前进程短时保留，结束 5 分钟后释放。重启或失去会话后重新试算。执行记录继续按原策略保留 200 条统计，不保存明细。该任务与对外服务已有的持久化 Agent 作业相互独立。

`run.stats` 包含来源行数和投影字节数、API 页数与累计响应字节数、缓冲段及加密暂存峰值。试算展示前 100 行，目录展示前 60 行，两者同时限制样本约 4 MiB，至少保留首项。指标最终交付仍限 500 个对象，多列加工发布保留定义，下游会重新读取全部授权结果。
