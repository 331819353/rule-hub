# 接口文档

本文约定 Rule Hub 的管理端、对外结论服务、双域内部 MCP Server（JSON-RPC 2.0 over HTTP）以及全局统一 Pi Agent 的接口契约。架构全景见[项目架构](project-architecture.md)，部署配置见[部署文档](deployment-guide.md)。

[管理端接口](#管理端接口) · [真实数据准入](#真实数据准入) · [场景与主题授权](#场景与主题授权) · [规则润色与效果预览](#规则润色与效果预览) · [内部双域 MCP 与全局统一 Pi Agent 接口](#内部双域-mcp-与全局统一-pi-agent-接口) · [对外结论服务接口与 Agent 主题订阅](#对外结论服务接口与-agent-主题订阅)

## 当前登录和主题 API

管理台通过 `GET /api/v1/admin/auth/login` 发起海尔 IAM 登录。IAM 回调到 `/idp/callback` 后，服务端校验一次性登录状态，换取 access token，并向 IAM 的账号接口核实工号后创建会话。管理会话有效期为 12 小时，有效管理请求每隔至少 30 分钟可续期一次，沿用原会话和 CSRF 令牌。管理员在平台管理的 **API Key** 页面按已发布的分析主题签发**长期有效**的换票账号与密码（`username` + `password`，无 30/90 天自动过期，密码仅在创建或重置时展示一次）。

外部调用采用「**长期账号密码换票 + 短时 Bearer 票据**」两步认证：先调用 `POST /api/v1/auth/token` 换取短时票据 `rht_...`，再携带 `Authorization: Bearer <accessToken>`（同时兼容 `X-API-Key: <accessToken>`）访问对外结论接口：

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| POST | `/api/v1/auth/token` | 提交长期 `username` 与 `password` 换取短时票据（`accessToken`、`tokenType: "Bearer"`、`expiresIn`、`expiresAt`） |
| GET | `/api/v1/topics` | 发现当前凭据获授权的分析主题及结论服务版本 |
| GET | `/api/v1/topics/{topicCode}/openapi.json` | 获取主题结论接口的 OpenAPI 3.1 契约 |
| GET | `/api/v1/topics/{topicCode}/conclusions/parameters` | 获取结论接口参数定义 |
| POST | `/api/v1/topics/{topicCode}/conclusions` | 默认以 **SSE（`text/event-stream`）** 逐 token 流式输出结论 HTML（只推送 `{"event":"message","answer":...}`，连接关闭即结束）；传 `Prefer: respond-async` 异步提交返回 `202` |
| GET | `/api/v1/topics/{topicCode}/jobs/{jobId}` | 查询异步结论任务状态 |
| GET | `/api/v1/topics/{topicCode}/executions/{executionId}` | 按执行 ID 重取已完成纯净结论（`{"title","sections"}`，传 `Accept: text/event-stream` 时返回相同 SSE 流；实时复查凭据与表级权限） |

> 原对外规则服务（`/api/v1/topics/{code}/rules*`、`/api/v1/rule-services/*`）、加工数据服务（`/api/v1/topics/{code}/data*`、`/api/v1/data-services/*`）以及工作区排错助手（`/api/v1/admin/.../assistant/*`）均已下线。每个主题的「接口文档」按当前发布版本生成结论接口参数、示例与分享链接。

## 本地多参数订单示例

本地模式提供 `GET /api/v1/examples/orders`，返回六笔合成订单中的匹配记录。下面的查询会得到 `O-101` 和 `O-105`。

```http
GET /api/v1/examples/orders?category=a,b,c&region=east,west&status=open&minAmount=120
```

| 可选参数 | 输入方式 | 用途与取值示例 |
| --- | --- | --- |
| `id` | 单值 | 精确匹配订单号，如 `O-101` |
| `minAmount` | 单值 | 金额大于或等于给定的十进制数，如 `120` 或 `120.50` |
| `category` | 多值 | 类别可选 `a`、`b`、`c` |
| `region` | 多值 | 地区可选 `east`、`west` |
| `status` | 多值 | 状态可选 `open`、`closed` |

单值参数只接受一个值。多值参数接受一个值、英文逗号分隔的清单或重复的同名参数，每个参数合计最多 500 项。同一清单匹配任一值，多个参数须同时满足。省略或留空的参数跳过筛选。单值参数重复或含逗号、清单中有空项（如 `a,,c`）、参数名未知或金额格式错误时返回 HTTP 400，`error.field` 指出参数名。

成功响应包含 `requestId`、匹配数 `total` 和订单数组 `rows`。例如 `?id=O-101&category=a,b` 返回一笔订单，该行含 `id`、`category`、`region`、`status` 和 `amount`。没有匹配时数组为空。

在本地 Compose 管理台登记 API 数据源时，Base URL 可填 `http://127.0.0.1:8080/api/v1/examples/orders`，固定查询参数可填 `category=a,b,c&region=east,west&status=open,closed&id=&minAmount=0`，鉴权选「无鉴权」，记录路径填 `$.rows`。从宿主机访问时使用 Compose 映射的 HTTP 端口。

## 通用约定

| 调用方 | 路径前缀 | 认证与成功响应 |
| --- | --- | --- |
| React 管理台 | `/api/v1/admin`（租户/工作区业务使用 `/api/v1/admin/records/{scope}` 或 `/api/v1/admin/tenants/{tenantId}`） | 同源会话与 CSRF。JSON 成功为 `{requestId,data}`，创建返回 `201`，读取及其他操作返回 `200`；流式润色与结论预览支持 `Accept: application/x-ndjson` |
| 外部结论调用方 | `/api/v1/auth/token`、`/api/v1/topics` | 先以长期 `username` + `password` 调 `POST /api/v1/auth/token` 换取短时票据 `rht_...`，再带 `Authorization: Bearer <accessToken>` 访问 `/api/v1/topics`。流式结论默认返回 `200 text/event-stream`（只推送 `message` 增量），仅输出结论正文；异步提交返回 `202` JSON；流开始前校验错误返回标准 JSON 错误 |
| Go ↔ 全局统一 Pi Agent | Pi：`POST /internal/v1/agent/run`<br>Go MCP：`POST /internal/v1/mcp/rule-config`、`POST /internal/v1/mcp/analysis-topic` | Go 调 Pi 使用 `Authorization: Bearer <RULEHUB_PI_TOKEN>`（JSON 或 NDJSON）；Pi 调 Go MCP 使用任务级短时 `Authorization: Bearer <executionToken>`（JSON-RPC 2.0 over HTTP） |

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
| `502`、`503` | `SOURCE_REJECTED`、`SOURCE_RATE_LIMITED` | 上游接口拒绝本次请求参数（其他 4xx），或上游限流（429）且重试后仍未成功 |

读取接口结果时，上游的非成功状态按类别说明，消息中附 HTTP 状态码：401、403 为访问凭证被拒，404 为接口地址不存在，均返回 `SOURCE_UNAVAILABLE`；408 返回 `SOURCE_TIMEOUT`；429 返回 `SOURCE_RATE_LIMITED`；其他 4xx 返回 `SOURCE_REJECTED`，提示核对分析单元的接口输入固定值和参数取值；5xx 返回 `SOURCE_UNAVAILABLE` 并说明是上游服务端出错。408、429 和 5xx 在交付行之前已按 `Retry-After` 重试。在主题预览和结论服务中，这些错误只影响对应数据集，按单数据集失败降级。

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
| API | `connectorType` 为 `api`，配置 `baseUrl` 与 `authType`。按需填 `queryParams`（URL 查询串）、`recordsPath`、`headers`（字符串映射，例如 `{"Accept":"application/json"}`）和 `options.testPath` |

Oracle 新建或临时测试时省略 `oracleProtocol`，默认对远程地址使用 TCPS，对回环地址使用 TCP。编辑时省略该字段会保留已保存的选择，提交空字符串可恢复默认。TCPS 校验服务器证书和主机名。Oracle 监听器可以把会话重定向到其他实例，SCAN 地址即依靠该机制分发到 RAC 节点；平台允许此类重定向，但目标须落在配置地址的同一网段（私有地址只可重定向到私有地址，回环只可重定向到回环），且仅限报文中的全局单播地址，不接受链路本地或未指定地址，单次连接最多跟随 4 跳，端口必须与配置一致。连接失败时平台按原因区分类别：监听端口不可达、TLS 握手失败、凭据被拒、服务名不可用，分别给出对应提示。

| 鉴权类型 | `authType` | 凭据配置 |
| --- | --- | --- |
| 无鉴权 | `none` | 省略 `authHeader`、`authPrefix` 和 `token` |
| 令牌 / API Key（请求头） | `standard` | 手动提交 `token`，可设置 `authHeader` 与 `authPrefix`。请求头默认为 `Authorization`，有值的前缀与令牌以一个空格连接 |
| 海尔 IAM（用户授权） | `haier_iam` | 使用当前登录用户授权。目标接口凭据由部署环境接入的 IAM 提供，省略 `authHeader`、`authPrefix` 和 `token` |

请求头模式发送 Bearer 令牌时，设置 `authHeader` 为 `Authorization`，`authPrefix` 为 `Bearer`。通过 `X-API-Key` 发送 API Key 时，设置 `authHeader` 为 `X-API-Key`，`authPrefix` 为空字符串。

普通 API 可以在 `baseUrl` 中提交完整 GET URL，或在 `queryParams` 中单独提交问号后的查询串，如 `region=east&tag=a&tag=b`。同一次请求选一种写法。参数使用 URL 表单编码，字面加号写作 `%2B`，值中的 `&` 写作 `%26`，支持重复键和空值。编码后上限为 16 KiB。平台把查询参数和连接地址分开保存。

普通 API 的固定查询参数默认都可以由统一参数控制，不需要保存时逐个勾选。每个位置是从 URL 参数名开始的 JSON Pointer，例如 `["/year","/paramCollection/0/value"]`，数组下标从 0 开始，键名中的 `~` 和 `/` 分别写为 `~0` 和 `~1`。固定值可留空，例如 `year=`。单值 JSON 对象或数组可选择已有的子项，重复键可选择整个参数。同一数据集的同一位置可配置一组统一参数，并可同时配置入参过滤。

结果表的 `queryInputs` 列出该数据源全部固定查询参数和可寻址的 JSON 子项，包括 `page`、`size`、`cursor`、`jspCode` 等名称。已有连接保存的 `queryInputs` 声明继续兼容。候选范围随固定查询参数更新。同一分析单元内，各数据集按自己的 `datasetId` 独立配置，可重复使用相同的入参和参数资产。

实际登记了游标分页的结果表，第一页使用映射值或连接默认值，后续页使用上游返回的游标。其他入参在续页时保持本次查询的取值。

拥有数据源管理权限的用户可以调用 `GET /sources/{sourceId}/query-parameters` 读取普通 API 的固定查询参数。返回的 `data` 为 `{"parameters":{"year":null,"paramCollection":[{"name":null,"value":null}]},"queryParams":"year=2026&jspCode=bcb4"}`。`parameters` 保留字段结构，对象保留字段名，数组保留元素位置，所有标量都返回 `null`；`queryParams` 是保存的原始查询串，供编辑表单回填。固定查询参数属于请求参数而非密钥，会出现在上游请求日志中，因此以明文返回；令牌、密码和公共请求头仍不回显。

在分析单元的 `unifiedParameterBindings[].bindings` 中填 `{"datasetId":"sales","apiInput":"/paramCollection/0/value"}`。调用方按统一参数编码传值，例如 `{"params":{"region":"华北"}}`。该值在读取上游结果前写入指定位置，每个数据集独立解析其绑定。省略可选参数时保留保存的值。顶层清单使用重复键，嵌套清单使用 JSON 数组，区间使用含 `min` 或 `max` 的 JSON 对象。数值和布尔值按统一参数类型发送，日期使用 `YYYY-MM-DD`，时间戳使用 UTC 的 RFC 3339 格式。显式传入 `null` 时，顶层发送文本 `null`，嵌套位置写入 JSON 空值。

接口数据源的数据集以 `connectorType` 为 `api` 标识，只接受 `apiInput` 形式的统一参数关联、`datasets[].apiInputFilters` 入参过滤和 `datasets[].apiInputParams` 可控参数绑定。平台在读取上游前赋值，不会对返回记录再做本地筛选，因此这类数据集不支持筛选条件：分析单元的 `datasets[].filter`、旧版 `dataScope.fixedFilter` 以及字段关联均返回配置错误。数据库数据源的数据集可以同时使用筛选条件和字段关联。

API 测试向 Base URL 或其下的测试路径发出 GET，并要求返回 HTTP 2xx。填写 `recordsPath` 时同时要求对应值为 JSON 数组，响应大小上限为 1 MiB。普通 API 使用连接配置中的 HTTPS 地址，本地模式也支持回环 HTTP 地址。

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
| `POST /sources/{sourceId}/test` | 接口连接测试通过后自动生成结果表，响应中的 `generatedTableId` 为新建登记；生成失败时 `generateMessage` 说明原因且不影响测试结果本身。生成成功时 `generateNotes[]` 列出未登记的字段及原因、展开登记的嵌套字段，以及建议填写业务名称的少值文本字段。已有登记时不重复生成 |
| `POST /result-table-registrations/auto` | 只需 `sourceId`，可选 `name`、`organizationColumn`、`organizationIds`、`isolated`。平台读取真实响应后自动推断记录路径、字段类型、来源声明的可空性（不构成约束）和稳定排序键并完成登记。记录路径按常见包装（`$.rows`、`$.data.list` 等）依次尝试；排序键优先取标识类、无空值且每行唯一的字段，再取其他每行唯一的字段（含可空字段，空值参与唯一性判断），单字段不唯一时自动组合，若仍无唯一组合则退化并在 `sortKeyReason` 说明。以带引号文本返回的数值、`YYYY-MM-DD` 日期和带分隔符的时间戳按内容推断为数值、日期和时间戳，字段名表明是编码、带前导零或超过 15 位的数字保持文本。对象字段展开一层，登记为 `customer.region` 这样的点分字段，别名转为 `customerRegion`；若响应本身已有同名点分键，以原键为准。数组和更深层的对象不登记，响应的 `discoveryNotes[]` 和 `GET …/discover` 的 `excludedFields[]` 说明原因。取值不超过 20 个且平均每个至少出现两次的文本字段记录样本取值 `sampleValues`，只供规则润色参考，不作为字段枚举，也不限制取值。默认按租户独占登记 |
| `POST /result-table-registrations` | 提交 `sourceId` 和 `name`。数据库使用 `schema`、`table`。HTTP API 使用 `api` 对象。可通过 `fields` 选取公开和可筛选的来源字段并指定别名。共享结果须提供 `organizationColumn` 和 `organizationIds`，租户独占结果用 `isolated:true` |
| `GET /result-table-registrations`、`GET /result-table-registrations/{tableId}` | 查询登记、字段、排序键、`metadataRevision`、可授予的组织范围，以及接口登记时记录的 `sampleValues`（按字段标识） |
| `PATCH /result-table-registrations/{tableId}` | 修正接口结果表的字段类型，提交 `{metadataRevision,fields:[{fieldId,type}]}`，`type` 取 `string`、`integer`、`decimal`、`boolean`、`date` 或 `timestamp`。平台先按新类型读取一次完整的接口结果，所有授权记录都能读取才保存，否则返回 422 并指出第几条记录的哪个字段无法按该类型读取。保存后 `metadataRevision` 加一，改了类型的字段清除登记枚举，改为非文本的字段清除样本取值。`metadataRevision` 不是当前值时返回 409 `VERSION_CONFLICT`。组织字段须保持文本，数据库结果表的类型由数据库定义，不能修改。响应的 `affectedSceneCodes` 列出引用该结果表的分析单元，其中使用改动字段的已发布规则须重新发布，否则对应数据集返回 `RULE_PACKAGE_SCHEMA_CHANGED` |
| `POST /result-table-registrations/{tableId}/reinfer` | 按当前接口响应对已登记的接口结果表重新执行自动推断。提交 `{metadataRevision}` 时只读取接口，返回建议 `{metadataRevision,changes:[{kind,columnName,fieldId?,alias,from?,to}],sampleValues?,missingColumns?,skippedColumns?,notes?}`：`kind` 为 `type` 表示已登记字段的类型变更，为 `added` 表示登记中缺少的接口字段（如展开一层的嵌套字段）。提交 `{metadataRevision,apply:true,columns?}` 时保存所选字段的变更（省略 `columns` 表示全部），并刷新文本字段的样本取值。保存前按新类型读取一次完整接口结果，与完整数据不符的类型自动撤回（新增字段改为文本）并在 `revertedChanges` 中说明，最多校验 5 轮。字段标识、别名、可空性和排序键不变，接口不再返回的已登记字段只在 `missingColumns` 中提示、不会移除；组织字段保持文本。保存后 `metadataRevision` 加一，响应附 `appliedChanges` 与 `affectedSceneCodes`。数据库结果表返回 422，`metadataRevision` 不是当前值时返回 409 `VERSION_CONFLICT` |
| `GET /result-table-registrations/{tableId}/grants` | 列出成员及调用方的数据授权 |
| `PUT /result-table-registrations/{tableId}/grants/{member,caller}/{subjectId}`、相同路径的 `DELETE` | 写入或撤回组织、可计算字段和可返回字段的授权 |
| `GET /result-tables` | 返回当前成员已获授权且连接启用的结果表，供场景选择 |
| `GET /result-tables/{tableId}/values?fieldId=…` | 返回当前成员授权组织范围内最多 50 个非空的不同字段值。字段须同时具有可用和读取权限 |
| `DELETE /result-table-registrations/{tableId}` | 删除未被场景草稿或版本引用的登记，并移除关联授权 |

统一参数的按值映射通过 `GET /result-tables/{tableId}/values?fieldId=…&limit=100&offset=0` 读取结果表的实际去重值。管理台自动沿 `nextOffset` 读到末页并逐行显示。分页响应为 `{values,nextOffset?}`，`limit` 为 1 到 100，末页省略 `nextOffset`。字段须同时具有可用和读取权限，取值按当前组织授权读取，并包括实际出现的 `null` 和空字符串。超出安全整数范围的值以文本返回，供识别源数据。

登记、发布和查数校验字段类型及稳定键。数据库查数会将可安全执行的转换和组织授权绑定到 SQL。API 读取获准来源，平台按登记字段类型、当前组织权限和同一套筛选规则处理响应。

HTTP API 发起 GET 请求，使用已保存的免鉴权或请求头鉴权连接。`api.path` 相对来源 Base URL，留空读取 Base URL。固定查询参数随每页请求发送。分页游标与固定参数同名时，首个请求使用配置值，后续请求用上游返回的游标替换该键。`api.recordsPath` 继承来源的记录路径，根数组用 `$`。字段定义是 `api.columns:[{columnName,type,nullable}]`，字段名对应每条记录的顶层键。类型支持 `string`、`integer`、`decimal`、`boolean`、`date` 和 `timestamp`。日期使用 `YYYY-MM-DD`。时间戳可使用带偏移的 RFC 3339 或常见的本地日期时间，无偏移时按 `Asia/Shanghai` 解释。小数可以使用 JSON 数字或十进制字符串。字段值一律允许为空：记录缺省该键或返回 `null` 时一律读作空值，`nullable` 仅作记录、不限制读取。`api.sortKeyColumnNames` 按顺序指定唯一标识记录的键字段，键字段允许为空，空键值排在所有值之后；组织字段为空或非文本的记录不属于任何获准范围，直接跳过。

游标分页配置 `api.nextCursorPath` 和 `api.cursorParameter`，平台把返回的字符串或数值游标作为查询参数读取下一页。末页返回 `null` 或空字符串。游标缺失、重复、字段类型不符或排序键重复时返回配置错误。登记、发布契约校验以及完整加工查询一直读到末页，单页响应上限为 16 MiB，整个读取受超时约束。接口读取的超时按业务聚合耗时设定：连接测试和结果登记的 HTTP 请求等待 60 秒，登记校验与预览读取等待 90 秒；TCP/TLS 建连单独限制为 5 秒，因此不可达主机仍然快速失败。连接测试超时的响应会在 `message` 中给出实际等待时长。其他使用交互式读取的 API 明细和预览保留每次 100 页、50,000 条来源记录和总计 16 MiB 的预算。统计、规则以及调用方参数的筛选在平台完成。[数据源接入与联调](product-requirements.md#待决事项)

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

主题章节选择器仅列出当前成员有 `scene.read` 权限的已发布场景及其可选版本。主题写入时校验新增或变更引用，预览时逐章复查当前 `scene.read` 及对应数据授权。具有主题权限但已失去某章场景读取权限时，预览返回 `403 FORBIDDEN`，以该主题的 `sectionCode` 定位，响应省略受限场景配置。外部规则和数据服务使用独立的服务版本授权、数据准入及调用方表级数据授权。[应用效果预览](#应用效果预览) · [对外服务接口](#对外服务接口)

### 草稿、发布与版本

规则编辑器按分析单元中的 `datasetId` 和顺序列出数据集，同一结果表的多次引用各自保留别名和筛选条件。新建规则时，尚未发布的单元修订可作为草稿引用。设置 `config.analysisUnitUseDraft: true` 并将 `analysisUnitVersion` 设为 0 可保存这个选择，重新打开时会读取最新的分析单元草稿。

发布引用草稿的规则时，服务端核验分析单元当前草稿修订的发布记录。未发布时返回 `422 INVALID_CONFIGURATION`，`details.reason` 为 `ANALYSIS_UNIT_DRAFT_UNPUBLISHED`，并给出单元编码及草稿修订。校验通过后，`/validate` 的 `dependencies` 给出具体单元版本。确认发布可传 `expectedAnalysisUnitVersion` 复核该版本，版本变更时返回 `409 VERSION_CONFLICT`。规则发布快照固定引用通过校验的版本，规则草稿仍可继续引用单元草稿。

`{resource}` 取 `scenes`、`rule-configurations` 或 `topics`。规则配置使用独立的草稿修订、发布编号及当前版本。`config.analysisUnitVersion` 指定分析单元版本；设置 `config.analysisUnitFollowCurrent:true` 时解析为分析单元当前发布版本。首次保存规则草稿使用 `PUT /rule-configurations/{code}/draft` 和 `draftRevision:0`。分析主题用 `sections` 维护顺序，章节中 `ruleConfiguration:true` 表示指向规则配置，另设 `followCurrent:true` 可跟随其当前发布版本。

| 方法与路径 | 请求或结果 |
| --- | --- |
| `GET /{resource}` | 支持按 `code`、`name` 和 `status` 筛选。分析单元另支持文本检索 `q` 和可重复的精确标签 `tag`。每项包含编码、名称、状态、`draftRevision`、`currentVersion` 及可用操作 |
| `POST /{resource}` | `{code?,config}`。创建时建立草稿并返回资源详情。普通用户同事务取得新对象的 `edit` |
| `GET /{resource}/{code}` | 返回 `{code,draftRevision,currentVersion,config,issues,capabilities}`，可附经授权可见的依赖与引用概况 |
| `DELETE /{resource}/{code}` | 租户管理员删除分析单元或分析主题。仍有草稿或发布版本引用时返回 `409 DEPENDENCY_CONFLICT` |
| `PUT /{resource}/{code}/draft` | `{draftRevision,config}`。乐观锁校验后整体保存，返回新 `draftRevision` 和配置诊断 |
| `POST /{resource}/{code}/validate` | `{draftRevision,config?}`。执行发布前确定性配置校验，成功返回 `{issues,dependencies}`；存在阻塞问题时返回 `422` 与诊断 |
| `POST /{resource}/{code}/publish` | `{draftRevision,expectedCurrentVersion,changeNote?}`，须带 `Idempotency-Key`。规则配置确定性校验分析单元绑定、数据集范围与规则结构并冻结单元快照与润色规则快照（不再编译或试跑 JS 脚本）；若当前润色存在未解决的 `conflicts` 返回 `422 RULE_OPTIMIZATION_CONFLICTS`。下游跟随版本不阻断发布，仅在 `notices` 中提示 |
| `GET /{resource}/{code}/versions`、`GET /{resource}/{code}/versions/{version}` | 返回版本列表或指定快照，含发布状态、时间、发布人、说明、来源版本和经授权可见的引用 |
| `GET /{resource}/{code}/versions/compare` | 查询 `left`、`right`（版本号或 `draft`），返回结构化差异 |
| `GET /{scenes,rule-configurations,topics}/{code}/versions/{version}/switch` | 返回当前及目标版本、`draftRevision`、`draftChanged` 和跟随影响 `affected` |
| `POST /{scenes,rule-configurations,topics}/{code}/versions/{version}/switch` | `{expectedCurrentVersion,expectedDraftRevision}`。事务内备份已有草稿、切换发布指针并重置草稿 |
| `GET /{scenes,rule-configurations,topics}/{code}/draft-backups`、`GET /{scenes,rule-configurations,topics}/{code}/draft-backups/{id}` | 返回草稿备份列表或单份备份 |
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
| `DELETE /parameter-assets/{parameterId}` | 租户管理员删除参数，返回 `{parameterId}`。被分析单元统一参数绑定、主题检索参数或规则配置发布版本引用时返回 `409 DEPENDENCY_CONFLICT`，`details.dependents` 列出 `kind`、`code` 和规则配置的 `versions`。解析分析单元配置采用容错策略：本版本无法识别的配置退回原文扫描参数标识，因此新版本平台保存的引用同样能拦截删除 |

### 分析单元检索与配置

`GET /scenes` 的 `q` 在名称及获准读取的业务描述中匹配关键词。配置嵌入服务时，业务描述另参与 pgvector 语义检索。嵌入服务或向量检索不可用时沿用关键词匹配。多个 `tag` 取精确匹配的交集，例如 `?q=工单&tag=售后&tag=日报`。可与 `code`、`name`、`status` 同时使用，列表只展示当前权限可见的对象和内容。部署使用 `RULEHUB_EMBEDDING_URL` 指定完整嵌入接口地址，使用 `RULEHUB_EMBEDDING_MODEL` 指定模型，按需配置 `RULEHUB_EMBEDDING_API_KEY`。

| 配置字段 | 含义 |
| --- | --- |
| `analysisMarkdown` | 设计思路的 Markdown 文本，最多 256 KiB。管理台支持编辑或导入 UTF-8 的 `.md`、`.markdown`、`.txt` 文件，保存时随 `config` 提交文本。留空时，效果预览、单元结论和发布脚本使用后台默认的经营情况分析思路（经营概况、结构与分布、趋势与变化、异常与风险、结论与建议）；填写后只使用作者的设计思路。设计思路是给 Agent 的分析指引（分析什么、看哪些指标、按什么口径与阈值判断），不是要原样输出的内容：结论由 Agent 依据查数结果自行撰写，板块数量、标题与版式也由 Agent 按分析结果组织，与设计原文高度重合的结论会被拒收。仅当设计明确声明展示标题（如 `## 展示标题` 下列出标题、`## 输出标题：经营概况` 或 `展示标题：经营概况`）时，结论需包含这些板块并保持顺序 |
| `localParameters[]` | 单元版本内共用的固定筛选值。每项含 `localParameterId`、`name`、`type` 与非空有序数组 `values`。标识和名称分别在本单元内唯一。类型支持 `string`、`integer`、`decimal`、`boolean`、`date`、`timestamp`，小数使用十进制字符串。数据集通过标识引用，重命名保留绑定。调用请求的 `params` 仅接受原有的对外参数 |
| `datasets[]` | 按顺序记录数据集。每项包含场景内唯一的 `datasetId`、可选的 `name`、`sourceId`、`tableId`、可选的 `filter` 和可选的 `apiInputFilters`。`name` 是数据集别名，最多 40 个字符且不留首尾空白，用于管理台和响应中的展示；留空时回退到结果表名称。别名不要求唯一，各项标识与作用范围只按 `datasetId` 识别。结果表须属于指定数据源，并校验当前授权 |
| `datasets[].apiInputParams[]` | 仅用于接口数据源的数据集，声明数据源固定查询参数中可由调用方控制的位置。每项含 `input`（可控参数，只声明位置本身，不贡献取值；同一数据集内只配置一组，可与 `apiInputFilters` 共用）、`parameterIds[]`（统一参数，按配置顺序，不可重复）与可选的 `defaults`（按参数标识记录本数据集的默认值）。该位置最终下发一个英文逗号分隔的字符串，成员顺序为「入参过滤录入的取值」在前、「统一参数取值」在后：过滤值提供该页面的固定成员，调用方传入的统一参数依次接在其后。例如过滤值 `A03032`、`R0198` 与统一参数 `bu=BU09263` 下发为 `paramCollection=A03032,R0198,BU09263`。调用方未传统一参数时只下发过滤值；两者均无取值时保留数据源默认值。同一成员不重复下发。`defaults` 让本数据集在调用方未传该参数时下发指定取值，优先级为「调用方取值 > 数据集默认值 > 参数自身的默认值」，取值按参数类型校验，区间与清单形态保持其结构；留空表示该参数仍完全由调用方或参数默认值决定。同一参数在多个数据集上可设置不同默认值，便于共用一个统一参数而各数据集取不同口径。结构化统一参数值（区间、嵌套文档）保持原值不拼接。数据库数据源的数据集填写此项返回配置错误 |
| `datasets[].apiInputFilters[]` | 仅用于接口数据源的数据集，在读取上游前固定下发查询入参。每项含 `input`（数据源固定查询参数中的可绑定位置，同一数据集内唯一）与 `values[]`。`values` 每项仅指定一种来源。`fixed` 为无首尾空白的固定值，`parameterId` 引用全局参数，`localParameterId` 引用本单元的局部参数并按顺序展开取值。同一入参的多个取值按顺序合并，单个取值按原值发送，多个取值以数组发送，即上游的多值过滤。引用全局参数时使用当前请求中的取值，未传入时跳过该项。同一位置同时接收过滤值和统一参数值时，过滤值在前、统一参数值在后，拼成一个英文逗号分隔的值下发。顶层多值使用重复查询键，嵌套多值使用 JSON 数组。历史直接绑定的结构化区间保持其对象形态。数据库数据源的数据集填写此项返回配置错误，请改用 `filter` |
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
| `sections[]` | 有序单元引用，每项包含 `sectionCode`、`title`、`sceneCode` 和 `sceneVersion`。草稿中的 `sceneVersion: 0` 表示最新发布，正整数表示指定版本。草稿预览解析最新发布，发布快照记录解析后的实际版本。预览及发布均保留数组顺序 |
| `searchParameters[]` | 发布快照记录解析后的检索参数及绑定。已有手工参数继续使用原配置，字段包含 `name`、`description`、`type`、`required` 和 `bindings`。日期可指定 `inputFormat`，默认 `YYYYMMDD` |
| `unifiedSearchParameters[]` | 兼容已有的显式参数选择 `{parameterId,required,inputFormat?}`。统一参数以资产 ID 关联所引用单元版本的绑定，以资产编码作为请求键。显式选中的参数在所有引用单元均无绑定时，主题校验返回错误 |
| `outputs` | 仅支持 `{ "conclusions": true | false }`（新保存与发布仅允许启用结论输出；历史库内已存 `rules` / `data` 字段静默兼容反序列化，不再开放对外调用） |

检索字段映射包含 `sectionCode`、`datasetId`、`fieldId`、`operator` 和 `transform`。一个参数可以映射多个数据集。条件与对应数据集的既有范围条件合并。日期支持按 `YYYYMMDD`、`YYYY-MM-DD` 或 `YYYY/MM/DD` 接收，映射时可使用这三种格式匹配文本字段，或用 `dateAsInteger` 匹配整数、`identity` 匹配日期、`dayTimestamp` 按自然日匹配时间戳。`dayTimestamp` 默认使用 `Asia/Shanghai`，历史版本显式保存的时区继续用于计算边界。统一文本参数在文本字段上支持等于、不等于、属于清单和不属于清单。

主题的 `inputFormat` 指定调用方的日期格式，单元的 `transform` 指定目标字段需要的格式。例如调用方按 `YYYYMMDD` 发送 `"20261129"`，文本目标选择 `YYYY-MM-DD`，筛选值为 `"2026-11-29"`。统一整数参数也接受整数文本，统一小数参数也接受普通十进制 JSON 数字，服务端精确保留其数值。已登记的 PostgreSQL、Oracle、MySQL 和 StarRocks 结果表将支持的转换后条件和组织范围一并绑定到数据库查询。HTTP API 来源以及数据库中无法保持同一比较语义的条件由规则引擎处理。

| 统一参数形态 | `params` 中的值 | 分析单元字段绑定 |
| --- | --- | --- |
| 单值（默认） | 文本、数值、日期、时间戳或布尔值。单值文本中的逗号原样保留 | 沿用字段类型支持的比较方式。原值绑定传 `null` 时，`eq` 筛选数据库空值，`neq` 筛选非空值 |
| 清单 `list` | JSON 数组如 `["EAST","WEST"]`，或逗号分隔文本 `"EAST, WEST"`。包含逗号的项可用 JSON 数组或 CSV 双引号 | `in` 或 `notIn`。逐项应用配置的类型转换或值映射。原值绑定支持 JSON 数组中的 `null` |
| 区间 `range` | 对象如 `{"min":"20261101","max":"20261201","exclusiveMax":true}`。`min` 和 `max` 至少传一项，默认含端点 | `between`。支持数值、日期和时间戳。日期可绑定到约定格式的文本日期列 |

清单允许 1 至 500 项，数组可明确表达空字符串，CSV 空项和空数组返回 `INVALID_PARAMETERS`。区间可使用 `exclusiveMin` 和 `exclusiveMax` 排除对应端点。省略可选参数时，该参数不产生筛选条件。布尔参数还接受 `0`、`1` 及其文本形式。时间戳默认格式 `RFC3339` 接受带偏移的 RFC 3339 和常见本地日期时间，也可指定 `epochSeconds` 或 `epochMilliseconds`。同一格式也用于清单项和区间边界。对外参数契约返回非默认 `shape` 和适用的 `inputFormat`。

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
| `POST /rule-configurations/{code}/rule-optimization`、`POST /scenes/{sceneCode}/rule-optimization` | 提交 `{draftRevision,drafts:{logic,style},refresh?}`，支持普通 JSON 与 `Accept: application/x-ndjson`。由 Go 内置固定 LLM 润色能力（`internal/platform/rule_polisher.go`，`temperature=0`、严格 JSON Schema 输出）直接调用 OpenAI 兼容接口执行（支持 `RULEHUB_POLISH_MODEL_*`，未配置时自动回退至 `RULEHUB_PI_MODEL_*`），不经过 Pi Agent。请求仅附各数据集登记字段字典（不含原始业务行或凭据）。返回 `summary`、`logicCards`、`styleCards`、`changes`、`conflicts`、`fieldNotes`、`validationNotes` 与 `draftFingerprint`；模型不可用时返回 `{fallback:{mode:"original-drafts",message},drafts}`。通过校验的结果自动写入当日 Redis 缓存（`X-RuleHub-Cache: HIT|MISS|BYPASS`）。若发布时当前润色仍存在未解决的 `conflicts`，`POST .../publish` 返回 `422 RULE_OPTIMIZATION_CONFLICTS`。 |
| `POST /rule-configurations/{code}/rule-conclusion-preview`、`POST /scenes/{sceneCode}/rule-conclusion-preview` | 提交 `{draftRevision,drafts,optimization?,useDrafts?}`，支持普通 JSON 与 `Accept: application/x-ndjson` 实时活动流。Go 校验当前编辑权限与数据集授权后签发短时 `Scoped Execution Token`，调度全局统一 Pi Agent（`skill: "rule-configuration"`）通过 `/internal/v1/mcp/rule-config` 按需读取上下文、执行确定性聚合并提交校验通过的单元结论。返回 `{unitConclusion,datasets,conclusionError?,conclusionCode?}`，其中 `unitConclusion` 采用统一的结构化结论报告形态（`{method?,title,sections,evidence?,styledText?}`），`datasets[]` 返回各数据集状态与统计（`{id,name,status,rows?,error?,errorStatus?,requestId?}`）。原 `rule-application-preview`、`execution-plan`、`published-rule-preview` 与 `output-skills` 接口均已移除。 |
| `POST /topics/effect-preview`、`POST /topics/{topicCode}/effect-preview` | 草稿预览提交 `{config,draftRevision?,params?,useDrafts?}`，版本预览提交 `{version,params?}`；支持普通 JSON 与 `Accept: application/x-ndjson`。Go 签发短时 `Scoped Execution Token` 调度全局统一 Pi Agent（`skill: "analysis-topic"`），经 `/internal/v1/mcp/analysis-topic` 并发调度各单元结论（不使用结论缓存，每次请求实时生成），再综合生成主题结论。返回 `{preview?,notices,unitConclusions,topicConclusion?}`，其中 `unitConclusions[]` 包含 `{sectionCode,unit,status ("complete"|"partial"|"missing"|"failed"),notes,conclusion}`。 |
| `POST /scenes/preview`、`POST /scenes/{sceneCode}/preview` | 分析单元确定性样本预览。提交 `{draftRevision?,version?,config?,params,limit?,datasetId?,sourceRows?}`，直接由 Go 连接器按当前授权、固定筛选与参数读取样本行（默认上限 100），不经过 LLM 或 Pi Agent。 |
| `POST /topics/preview`、`POST /topics/{topicCode}/preview` | 分析主题确定性样本预览。提交 `{draftRevision?,version?,config?,params,limit?,sectionCode?}`，按章节顺序直接由 Go 连接器返回各授权分析单元的样本行。 |

结构化结论对象（规则配置 `unitConclusion` 与分析主题 `topicConclusion` 共用同一结构）：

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

## 内部双域 MCP 与全局统一 Pi Agent 接口

### 1. 全局统一 Pi Agent（`assistant/`）

- `GET /healthz`：健康检查，返回 `{"status":"ok",...}`。
- `POST /internal/v1/agent/run`：统一推理入口，要求 `Authorization: Bearer <RULEHUB_PI_TOKEN>`。

请求体：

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

- `skill` 仅接受 `"rule-configuration"` 或 `"analysis-topic"`，Pi Agent 从 `RULEHUB_PI_SKILLS_DIR`（默认仓库根 `skills/`，Docker 内为 `/app/skills`）读取对应 `SKILL.md`。
- 响应协商：
  - `Accept: application/json`：直接返回经 `submit_*` 工具验收通过的规范化结论 JSON（`{method?,title,sections,evidence?,styledText?}`）。
  - `Accept: application/x-ndjson`：逐行推送实时活动帧：
    - 过程事件：`{"type":"data","data":{"stage":"planning|executing|validating|repairing|reviewing|retrying","message":"...","modelAttempt":1}}`
    - 完成事件：`{"type":"complete","data":{...canonical conclusion...}}`
    - 错误事件：`{"type":"error","status":502,"error":"model_run_failed","reason":"timeout|turn_limit|model_stopped|incomplete|validation_limit"}`
  - `Accept: text/event-stream`（对外结论接口专用）：Pi 输出单行 `data:` JSON 事件：`message`（HTML 增量）、结束时的 `message_end`（含 `conclusion` 结构化结论，供 Go 记录执行）与失败时的 `error {code,message}`。Go 只把 `message` 原样转发给调用方（不清洗、不合并），`message_end` 不对外输出，`error` 转为一条含错误提示的 `message`。首个事件发出前失败时以普通 JSON 错误响应，Go 可透明重试一次；事件一旦转发即不再重试。
- 统一错误码：`unauthorized`、`invalid_input`、`model_not_configured`、`model_provider_rejected`、`model_output_invalid`、`model_run_failed`。

### 2. Go 双域 MCP Server（JSON-RPC 2.0 over HTTP）

Go 在 `RULEHUB_INTERNAL_URL`（Compose 为 `http://rulehub:8080`，宿主机默认为 `http://127.0.0.1:<port>`）暴露两个标准 MCP 端点，均要求 `Authorization: Bearer <executionToken>`，支持 `initialize`、`notifications/initialized`、`tools/list` 和 `tools/call`。每次 `tools/call` 返回 `{ content: [{ type: "text", text: "<json>" }], structuredContent: <obj>, isError?: boolean }`：

| MCP 端点 | 工具名 | 职责与输入/输出契约 |
| --- | --- | --- |
| `POST /internal/v1/mcp/rule-config` | `get_unit_context` | 返回单元 `title`、`designMarkdown`、`polishedRules`（`summary`、`logicCards` 与 `styleCards`（每项带 `id`：`L1…`/`S1…`；逻辑卡片另带 `assertions` 与 `assertionSource: polish|agent|none`）、`fieldNotes`）、各授权数据集元数据（`id`、`datasetId`、`name`、`rowCount`、`partial`、`columns`、有界 `sampleRows`）及本次生效的单元参数 `parameters: [{ code, name, description?, value, source: "input"\|"default" }]`（单元 `unifiedParameterBindings` 绑定的参数；调用方传值优先，否则取参数默认值）。返回内容超过 48 KiB 时分层返回并附 `contextPaging`：先把设计思路截为开头 2400 字（附 `designOutline` 与 `designPaging`），仍超出则把 `polishedRules` 换成规则索引（编号、标题、适用数据集、断言数量），再超出则省略 `sampleRows`；其余内容经 `get_unit_context_part` 读取。分组子任务与汇总阶段另带 `stage`；汇总阶段另带 `groupFindings`、`processedDatasets` 与 `missingGroups` |
| `POST /internal/v1/mcp/rule-config` | `get_unit_context_part` | `{ part: "design"\|"logicCards"\|"styleCards"\|"fieldNotes", ids?, offset?, limit? }`。`design` 按字符偏移返回至多 8000 字（在换行处断开）及 `nextOffset`/`done`；规则与字段提示按 `ids`（至多 16 个）或 `offset`/`limit`（默认 8、至多 16）返回完整条目，单次结果约束在 40 KiB 内，未读完时返回 `nextOffset`。分组子任务中 `logicCards` 只含本组规则，`styleCards` 不可读 |
| `POST /internal/v1/mcp/rule-config` | `get_group_findings` | 仅汇总阶段提供。`{ group, offset? }` 返回该分组提交的 `{ group, rules, title, sections, references: [{ dataset, row }], verification: { status, failures } }`；板块超出 40 KiB 时分批返回并附 `nextOffset` |
| `POST /internal/v1/mcp/rule-config` | `process_dataset` | 接收 `{ dataset, name?, replaces?, steps, limit? }`，`dataset` 为 `d1…` 或 `p1…`，`replaces` 指明被本结果集修正替换的结果集；`steps[]` 每项 `{ op: "filter"\|"derive"\|"aggregate"\|"sort"\|"select"\|"limit"\|"join", ruleRef?, note?, ... }`（`filter`: `conditions`、`match`；`derive`: `field` + `expr` 或 `cases`/`default`；`aggregate`: `groupBy`、`metrics`；`sort`: `orderBy`；`select`: `fields`；`limit`: `count`；`join`: `with`、`on: [{ left, right? }]`、`fields?`、`prefix?`、`how?: "left"\|"inner"`，对方每个键至多一行）。条件（`conditions`、`cases[].when`）为 `{ field, op, value }` 或 `{ expr }`（比较 `> >= < <= == !=` 与 `and/or/not`）；表达式另支持 `min`、`max`、`range_min`、`range_max`、`if`；条件值、表达式中的 `{param:编码}`（日期参数另有 `.year/.month/.day`）在执行前替换为本次参数值。关联带入字段的行在 `_joinedSrc` 中记录对方源数据集行号，结果集摘要附 `rowJoinedSources`/`joinedNames`，证据行附 `joinedSources`。在 Go 内确定性执行并保存为加工结果集 `p1…`，返回 `{ dataset, name, input, source, rowCount, columns, steps: [{ index, op, ruleRef, inputRows, outputRows, detail }], rows: [{ _row, _src, _srcCount, ... }] }`；参数或字段错误时返回 `{ error }`（`isError: true`） |
| `POST /internal/v1/mcp/rule-config` | `declare_assertions` | 接收 `{ ruleRef, assertions: [{ kind: "rows_match"\|"rows_exclude"\|"covers"\|"total", datasetId?, description, conditions?, match?, resultField?, sourceField?, metric? }] }`；仅限没有润色断言的逻辑规则，且须在该规则被任何加工步骤实现之前声明，否则返回 `{ error }`（`isError: true`） |
| `POST /internal/v1/mcp/rule-config` | `verify_processing` | 接收 `{ waivers?: [{ ruleRef, datasetId?, reason }], context?: { 名称: 取值 } }`（`context` 为表述断言所需的上下文，亦可随提交传入），确定性核验未被替换的加工结果集：规则实现或豁免、`ruleRef` 有效性与规则断言（在原始数据行上求值）。返回 `{ status: "passed"\|"warnings"\|"failed", failures, warnings, rules, hint }` |
| `POST /internal/v1/mcp/rule-config` | `compute` | 接收 `{ items: [{ label, expr }] }`，以有理数精确计算派生数字（`+ - * / ( )`、`round`、`abs`、`pct`、`growth`，`{c1}` 引用之前结果，`{param:编码}` 引用本次参数值）；表达式中的数字须来自本次加工结果集、查询结果、计算结果或参数值，否则返回 `{ error }`。返回 `{ results: [{ id, label, value }], hint }` |
| `POST /internal/v1/mcp/rule-config` | `query_dataset` | 在 Go 内对授权数据集或加工结果集（`p1…`）执行确定性筛选（`filters` 同 `process_dataset` 条件，支持 `{ expr }` 与 `{param:编码}`）、分组（`groupBy`）、指标聚合（`count`/`sum`/`avg`/`min`/`max`/`count_distinct`）、排序（`orderBy`）、分页（`limit`/`offset`）或采样，明细行带 1-based `_row` 行号 |
| `POST /internal/v1/mcp/recompute` | `get_recompute_context` / `run_sql` / `submit_recomputation` | 独立重算会话专用（技能 `recompute`，由单元结论提交闸门发起，短时 Scoped Token 鉴权）。`get_recompute_context` 返回标题、设计思路、逻辑规则原文、参数、原始数据集表结构与样例行、待重算编号（`{ id, location, text }`，`text` 中数字遮盖为 `【R…】`）；`run_sql` 接收 `{ sql, limit? }`，在原始数据的只读 SQLite 副本上执行一条 `SELECT`/`WITH` 并返回 `{ columns, rows, rowCount, truncated }`；单元结论 `recompute.claims[]` 可带 `reusedFrom`（沿用改写前同一位置编号的重算结果）。`record_recomputation` 与 `submit_recomputation` 接收 `{ results: [{ claim, sql?, column?, note?, threshold?, unresolved? }] }`：前者分批保存（同一编号后提交的覆盖先提交的，返回 `recorded`、`errors`、`remaining`），后者附上最后一批并在每个编号都有结果后接受，平台执行 SQL（须恰好 1 行，结果列不能只是常量）取值，`threshold` 须为设计思路或规则中写明的数字，校验失败返回 `{ accepted: false, errors, feedback }` |
| `POST /internal/v1/mcp/arbitration` | `get_arbitration_context` / `run_sql` / `submit_verdicts` | 争议仲裁会话专用（技能 `arbitration`，由重算闸门在主 Agent 提出 `recomputeDisputes` 时发起，短时 Scoped Token 鉴权）。`get_arbitration_context` 返回标题、设计思路、逻辑规则、参数、原始数据集表结构与 `cases[]`（`{ id, location, text, conclusionValue, conclusionReason, recomputeValue, recomputeSql, recomputeNote? }`）；`run_sql` 同重算域；`submit_verdicts` 接收 `{ verdicts: [{ claim, side: conclusion\|recompute\|undetermined, reason, sql?, column? }] }`，每个编号恰好一条，`side=conclusion` 须附上取值与结论数字一致的 SQL，`side=recompute` 附 SQL 时须得出重算值，校验失败返回 `{ accepted: false, errors, feedback }` |
| `POST /internal/v1/mcp/rule-config` | `submit_unit_conclusion` | 接收 `{ title, sections, references?: [{ dataset, row }], tones?, context? }`（`dataset` 可为 `d1…` 或 `p1…`，引用加工行时证据附 `sourceDataset`/`sourceRows`/`sourceRowCount`）。提交时先执行与 `verify_processing` 相同的加工核验，未通过时返回 `{ accepted: false, errors, feedback }`（`isError: true`），同一次执行至多退回 2 次，之后交付并将核验状态记为 `unverified`；同一闸门还执行润色生成的表述断言（`statements`：按数据为每个对象判定互斥组中应命中的分支，核对对象表述的固定文案、数值（按展示精度，可换算万/亿）、正负号、红色标注、禁用词，以及 `order` 顺序与 `presence` 对象范围；`{ctx:名称}` 取自 `context`，缺失时退回并提示应提供的上下文），结果写入 `verification.rules[].statements[]`（含 `object`）；随后按 `RULEHUB_NUMBER_CHECK` 对账结论数字，`enforce` 模式下存在无法溯源的数字时同样返回 `{ accepted: false, errors, feedback }`（列出数字及上下文），至多 2 次；随后按 `RULEHUB_RECOMPUTE` 执行独立重算（另一个 Agent 只依据规则与原始数据用 SQL 重算被遮盖的结论数字），`enforce` 模式下存在差异时返回 `{ accepted: false, errors, feedback }`（列出编号 `R…`、位置、重算值与 SQL），至多 2 次；对核对后仍确认正确的数字，可在提交参数 `recomputeDisputes: [{ claim, reason }]` 中说明理由，由仲裁会话裁定：结论方正确记为 `upheld` 交付，重算方正确则退回修正且不能再争议，无法判定标记为有争议后交付；除加工核验、数字对账与独立重算外不做业务校验（不校验设计板块对齐、照抄设计思路、内部字段名、引用有效性），仅做结构规范化：无效引用直接忽略。返回 `{ accepted: true, conclusion }`；仅当没有任何可输出板块时返回 `{ accepted: false, errors, feedback }`（`isError: true`） |
| `POST /internal/v1/mcp/analysis-topic` | `get_topic_context` | 返回主题 `title`、`topicDesign` 与有序单元列表 `[{ id, sectionCode, title, design }]` |
| `POST /internal/v1/mcp/analysis-topic` | `get_unit_conclusions` | 并发调度全局 Pi Agent（`rule-configuration`）实时生成各单元结论，返回 `[{ id, sectionCode, unit, status ("complete"|"partial"|"missing"|"failed"), notes, design, conclusion }]`，不暴露原始明细行。结果超过 64 KiB 时改为每单元摘要（`conclusion` 换成 `conclusionSummary: { title, headings, evidence, sizeBytes }`，设计思路截至 300 字）并附 `contextPaging` |
| `POST /internal/v1/mcp/analysis-topic` | `get_unit_conclusion_detail` | `{ ids: ["u1", …] }`（1–6 个，须先调用 `get_unit_conclusions`）。返回 `{ units: [完整单元条目], remaining?, unknown? }`；结果超过 48 KiB 时只返回前几个单元，其余编号列入 `remaining` |
| `POST /internal/v1/mcp/analysis-topic` | `submit_topic_conclusion` | 接收 `{ title, sections, references?: [string], tones? }`，不做业务校验（不要求先调用 `get_unit_conclusions`，不校验设计板块对齐、照抄、内部字段名或引用 ID），无效引用直接忽略，仅做结构规范化。返回 `{ accepted: true, conclusion }`；仅当没有任何可输出板块时返回 `{ accepted: false, errors, feedback }`（`isError: true`） |

## 对外结论服务接口与 Agent 主题订阅

对外服务仅开放「**结论**」输出，并采用**长期有效账号密码换票**机制（移除 30/90 天自动过期）。管理员在「平台管理 → API Key」按已发布分析主题签发长期凭据（`expiresAt: null`，持续有效直至管理员手动撤销），支持随时重置密码或撤销以立即作废所有已签发票据。

### 管理端凭据签发、密码重置与撤销

- `POST /api/v1/admin/api-keys`：提交 `{ name, username?, topics }`（`username` 可选，满足 `[A-Za-z0-9._-]{3,64}`，留空时自动生成如 `ak_<random>`；`outputTypes` 仅接受 `["conclusions"]`，省略时默认 `["conclusions"]`）。返回 `{ keyId, name, username, password, prefix, topics, bindings, createdAt, expiresAt: null, tokenEndpoint: "/api/v1/auth/token" }`，密码仅展示一次、库内仅存加盐强哈希。

```json
{
  "name": "库存结论助手",
  "username": "inventory_agent",
  "topics": [
    {"code": "inventory", "scope": "tenant_local_a", "outputTypes": ["conclusions"], "callerId": "caller_example"}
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
| 发现授权主题与版本 | `GET /api/v1/topics` | 返回 `{items:[{topicCode,name,outputs:{conclusions:<version>}}]}` |
| 读取结论 OpenAPI 契约 | `GET /api/v1/topics/{topicCode}/openapi.json` | 可选 `?serviceVersion=N`，仅声明 `/conclusions` 相关路径与参数 Schema |
| 读取结论参数定义 | `GET /api/v1/topics/{topicCode}/conclusions/parameters` | 返回该版本声明的检索参数名称、类型、形态（`scalar`/`list`/`range`）、格式与约束 |
| 同步（SSE）/ 异步查询结论 | `POST /api/v1/topics/{topicCode}/conclusions` | 请求体 `{params,sectionCode?,datasetId?}`。流开始前鉴权/限流/参数校验失败仍返回标准 JSON 错误（401/403/404/400/409/429）。默认同步调用返回 HTTP `200`、`Content-Type: text/event-stream; charset=utf-8`、`Cache-Control: no-cache`、`X-Accel-Buffering: no`，**仅输出结论本身**（不返回 `evidence`、`datasets`、`skills`、`sourceRowCount`、`serviceVersion`、`topicCode`、`topicVersion`、`queriedAt` 等内部或原始数据字段）；附请求头 `Prefer: respond-async`（可选 `Idempotency-Key`）返回 `202` JSON 与任务 `Location` |
| 查询异步任务状态 | `GET /api/v1/topics/{topicCode}/jobs/{jobId}` | 返回任务状态 `queued`、`running`、`succeeded` 或 `failed`，成功后附 `executionId` |
| 重取已完成结论 | `GET /api/v1/topics/{topicCode}/executions/{executionId}` | 按当前凭据、订阅与表级数据权限复核后，默认返回纯净结论 JSON `{"title":"...","sections":[...]}`；携带 `Accept: text/event-stream` 时以相同 SSE 事件流输出（归档保留 24 小时） |

#### SSE 结论事件格式（`text/event-stream`）

流中**只有一种事件** `message`，每个事件是单行 `data:` JSON：`{"event":"message","answer":"HTML 增量"}`，不使用 SSE 的 `event:` 行（`EventSource` 的 `onmessage` 即可收到）。

- **逐 token 推送**：进入结论撰写后，模型每输出一小段文字（通常 1–3 个字）即推送一条 `message`，平台立即转发、不合并。按到达顺序拼接全部 `answer` 即得完整结论 HTML。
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

- **鉴权与错误**：流开始前票据缺失、无效、被密码重置/撤销作废或已过期返回 `401`（`UNAUTHENTICATED` / `INVALID_TICKET` / `TICKET_EXPIRED`，提示重新调用 `POST /api/v1/auth/token` 换票）；调用方停用、订阅撤销或表级权限不足返回 `403 FORBIDDEN`；参数缺失、类型或约束不符返回 `400 INVALID_PARAMETERS`；触达配额返回 `429`；已移除的 `/rules`、`/data`、`/api/v1/rule-services/*`、`/api/v1/data-services/*` 均返回 `404`。
- **结论实时生成**：主题结论不做缓存，每次调用都按当前版本、参数与数据权限实时查询并生成；旧配置中的 `dailyCacheEnabled` 字段会被忽略。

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
    # 逐 token 获取结论 HTML 片段，按序拼接即可
    for fragment in topic.stream_answer(params={"categories": "冰箱,空调"}):
        print(fragment, end="", flush=True)
except RuleHubError as exc:
    print(exc.status, exc.code, exc.request_id)
```

对于耗时结论查询，可使用 `topic.query("conclusions", params={}, respond_async=True, idempotency_key="...")`（返回 `202` 任务），再通过 `topic.job(job["jobId"])` 轮询状态并用 `topic.execution(execution_id)` 取回纯净结论 `{"title", "sections"}`。

`sdk/mcp_server.py` 通过 stdio 提供只读结论 MCP 工具（需 Python 3.10+ 与 `pip install -r sdk/requirements-mcp.txt`），启动时注入环境变量 `RULEHUB_URL`、`RULEHUB_USERNAME` 和 `RULEHUB_PASSWORD`（或 `RULEHUB_ACCESS_TOKEN`），单次响应（含 SSE 流字节）上限 256 KiB：

| 工具名 | 说明 |
| --- | --- |
| `discover_topics` | 列出获授权的分析主题及结论服务版本号 |
| `get_contract` | 按 `output="conclusions"` 与 `service_version` 获取 OpenAPI 3.1 契约 |
| `query_output` | 按 `output="conclusions"`、`service_version` 与 `params`（可选 `section_code`/`dataset_id`）消费 SSE 并返回纯净结论 `{"title","sections"}` |
| `get_execution` | 按 `topic_code` 与 `execution_id` 重取已完成执行的纯净结论 |

运行 `python3 -m unittest discover -s sdk` 可执行 SDK 客户端与工具契约回归（已安装 `requirements-mcp.txt` 时自动执行完整 stdio MCP 协议回归）。
