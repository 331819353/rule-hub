# 接口文档

本文约定管理端、外部规则与数据服务、AI 助手及内部 Pi Agent 的接口。首期范围及目标环境仍需确认的决策见产品需求。[待决事项](product-requirements.md#待决事项)

[管理端接口](#管理端接口) · [真实数据准入](#真实数据准入) · [场景与主题授权](#场景与主题授权) · [对外服务接口](#对外服务接口) · [页面助手接口](#页面助手) · [Pi 服务配置](deployment-guide.md#规则与分析任务使用的-pi-agent-服务)

## 当前登录和主题 API

管理台通过 `GET /api/v1/admin/auth/login` 发起海尔 IAM 登录。IAM 回调到 `/idp/callback` 后，服务端校验一次性登录状态，换取 access token，并向 IAM 的账号接口核实工号后创建会话。登录状态绑定到本次登录的浏览器 Cookie。管理会话有效期为 12 小时，有效管理请求每隔至少 30 分钟可续期一次，沿用原会话和 CSRF 令牌。管理员在平台管理的 **API Key** 页面按发布的分析主题发放密钥，明文只在创建时展示。管理 API 沿用同源会话和 CSRF 校验。

外部请求携带 `X-API-Key: <API_KEY>`，并在路径中指定分析主题编码。

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| GET | `/api/v1/topics/{topicCode}/rules` | 列出可访问的规则单元 |
| POST | `/api/v1/topics/{topicCode}/rules/{sceneCode}` | 获取单元规则 |
| GET | `/api/v1/topics/{topicCode}/data/parameters` | 查看数据接口参数 |
| POST | `/api/v1/topics/{topicCode}/data` | 获取数据 |
| GET | `/api/v1/topics/{topicCode}/conclusions/parameters` | 查看结论接口参数 |
| POST | `/api/v1/topics/{topicCode}/conclusions` | 获取结论 |

每个主题的「接口文档」按当前发布版本生成可用接口、参数和返回字段，支持分享链接。管理员可以在每把 Key 中分页查询可归属到该 Key 的成功和失败调用。记录包含时间、主题编码、接口、HTTP 状态、错误码、耗时和请求 ID。旧服务路径用于兼容已发放的访问令牌，新接入使用上述主题路径。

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
| React 管理台 | `/api/v1/admin`。租户业务使用 `/api/v1/admin/tenants/{tenantId}` | 同源会话与 CSRF。JSON 成功为 `{requestId,data}`，创建返回 `201`，读取及其他操作返回 `200`。OIDC 重定向与助手流使用专门约定 |
| 外部服务调用方 | `/api/v1/rule-services`、`/api/v1/conclusion-services` | `Authorization: Bearer <access_token>`，访问令牌由平台签发。成功返回 `200`，业务字段平铺并携带 `requestId` 和 `serviceVersion` |
| Go 与 Pi Agent | `/internal/v1/assistant` | 服务网络内的服务身份认证，按请求使用 JSON 或 SSE |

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

`{resource}` 取 `scenes`、`rule-configurations`、`topics`、`rule-services` 或 `data-services`。规则配置使用独立的草稿修订、发布编号及当前版本。`config.analysisUnitVersion` 指定分析单元版本。设置 `config.analysisUnitFollowCurrent:true` 时，在读取或执行时解析为分析单元当前发布版本，配置视图的 `analysisUnitVersion` 显示实际版本。首次保存规则草稿使用 `PUT /rule-configurations/{code}/draft` 和 `draftRevision:0`。分析主题用 `sections` 维护顺序。章节中 `ruleConfiguration:true` 表示 `sceneCode` 和 `sceneVersion` 指向规则配置，另设 `followCurrent:true` 可动态引用该规则配置的当前发布版本。未显式开启跟随的已有引用沿用原绑定。

| 方法与路径 | 请求或结果 |
| --- | --- |
| `GET /{resource}` | 支持按 `code`、`name` 和 `status` 筛选。分析单元另支持文本检索 `q` 和可重复的精确标签 `tag`。每项包含编码、名称、状态、`draftRevision`、`currentVersion` 及可用操作 |
| `POST /{resource}` | `{code,config}`。创建时建立草稿并返回资源详情。创建分析单元或分析主题时可省略 `code`，由平台生成。普通用户同事务取得新对象的 `edit` |
| `GET /{resource}/{code}` | 返回 `{code,draftRevision,currentVersion,config,issues,capabilities}`，可附经授权可见的依赖与引用概况 |
| `DELETE /{resource}/{code}` | 租户管理员删除场景、主题或服务。仍有草稿或发布版本引用时返回 `409 DEPENDENCY_CONFLICT`。已删除对象不出现在管理列表，原编码保留以防版本引用指向其他对象 |
| `PUT /{resource}/{code}/draft` | `{draftRevision,config}`。比较后整体保存，返回新 `draftRevision` 和配置诊断 |
| `POST /{resource}/{code}/validate` | `{draftRevision,config?}`。对保存草稿或当前编辑内容执行发布前配置校验，成功返回 `{issues,dependencies}`，规则配置另返回 `executionPlan.datasets`。存在配置或编译阻塞时返回 `422` 和诊断 |
| `POST /{resource}/{code}/publish` | `{draftRevision,expectedCurrentVersion,changeNote?}`，须带 `Idempotency-Key`。`changeNote` 为可选的版本变更说明。成功返回新版本及更新后的 `currentVersion`，规则配置另返回本次记录的 `capabilityGaps`。自动跟随的下游版本若在目标版本下需要修复或重新发布，响应另带 `notices:[{kind,code,name,version,warning}]`；下游引用从不阻断发布 |
| `GET /{resource}/{code}/versions`、`GET /{resource}/{code}/versions/{version}` | 返回版本列表或指定快照。含发布状态、时间、发布人、说明、来源版本和经授权可见的引用 |
| `GET /{resource}/{code}/versions/compare` | 查询 `left`、`right`，各可取正整数版本号或 `draft`，草稿比较响应带对应 `draftRevision`。返回结构化增删改、顺序变化和引用影响 |
| `GET /{scenes,rule-configurations,topics}/{code}/versions/{version}/switch` | 返回当前及目标版本、`draftRevision`、`draftChanged` 和跟随影响 `affected`。`affected[].warning` 说明该下游版本在切换后需要修复或重新发布；下游引用从不阻断切换，`blocked` 只反映目标版本自身的问题 |
| `POST /{scenes,rule-configurations,topics}/{code}/versions/{version}/switch` | `{expectedCurrentVersion,expectedDraftRevision}`。事务内校验引用、备份已有草稿改动、更新发布指针并从目标版本重置本对象草稿。返回 `{resource,affected,draftBackedUp,notices?}`。跟随引用随当前版本生效，下游草稿独立。版本或草稿冲突返回 409；下游引用不兼容只会出现在 `notices` 中，不阻断切换 |
| `GET /{scenes,rule-configurations,topics}/{code}/draft-backups`、`GET /{scenes,rule-configurations,topics}/{code}/draft-backups/{id}` | 有编辑权限时返回草稿备份列表或单份备份，单份附原配置 |
| `GET /release-state` | 返回工作区发布变更修订号，用于刷新页面显示的实际引用版本 |
| `POST /{resource}/{code}/versions/{version}/restore` | `{draftRevision,apply}`。`apply=false` 读取恢复候选和诊断，现有草稿保留。`apply=true` 时按原修订比较后写入恢复草稿，记录 `restoredFromVersion`，失效依赖可在草稿中修复 |
| `POST /{resource}/{code}/versions/{version}/retire` | `{reason}`。存在当前发布指针或仍可用的下游引用时返回 `DEPENDENCY_CONFLICT`。先发布替代版本或停用相关下游入口 |
| `GET /versions` | 跨资源版本列表。支持 `objectType`（`scene`、`topic`、`ruleService`、`dataService`）、`code`、`status`、`publishedBy` 和发布时间区间筛选 |
| `POST /{rule-services,data-services}/{serviceCode}/{disable,enable}` | 按当前状态启停服务，发布快照及指针继续保留。重新启用前校验当前发布版本和依赖 |
| `GET /call-logs` | 按 `requestId`、`serviceType`、`serviceCode`、`callerId`、`errorCode` 和时间区间筛选，返回版本、章节、耗时、行数、状态和错误码 |
| `GET /audit-logs` | 按 `requestId`、对象、操作者、操作和时间区间筛选，查询登记、发布、恢复、下线、授权、租户及成员变更记录 |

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
| `analysisMarkdown` | 设计思路的 Markdown 文本，最多 256 KiB。管理台支持编辑或导入 UTF-8 的 `.md`、`.markdown`、`.txt` 文件，保存时随 `config` 提交文本。留空时，效果预览、单元结论和发布脚本使用后台默认的经营情况分析思路（经营概况、结构与分布、趋势与变化、异常与风险、结论与建议）；填写后只使用作者的设计思路 |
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
| `designMarkdown` | 可选的设计思路，最多 256 KiB 的 UTF-8 Markdown。留空时，主题结论按后台默认的经营情况综合分析思路合成；填写后只使用作者的设计思路 |
| `designAttachments[]` | 可选的附件列表，每项包含服务端分配的 `attachmentId`、文件名 `name` 和字节数 `size` |
| `sections[]` | 有序单元引用，每项包含 `sectionCode`、`title`、`sceneCode` 和 `sceneVersion`。草稿中的 `sceneVersion: 0` 表示最新发布，正整数表示指定版本。草稿预览解析最新发布，发布快照记录解析后的实际版本。预览及发布均保留数组顺序 |
| `searchParameters[]` | 发布快照记录解析后的检索参数及绑定。已有手工参数继续使用原配置，字段包含 `name`、`description`、`type`、`required` 和 `bindings`。日期可指定 `inputFormat`，默认 `YYYYMMDD` |
| `unifiedSearchParameters[]` | 兼容已有的显式参数选择 `{parameterId,required,inputFormat?}`。统一参数以资产 ID 关联所引用单元版本的绑定，以资产编码作为请求键。显式选中的参数在所有引用单元均无绑定时，主题校验返回错误 |
| `outputs` | `rules` 和 `conclusions` 分别启用规则和结论输出。规则范围根据已发布校验包的脚本依赖生成。结论使用各单元校验包要求的字段；若某单元的校验包读取的字段在分析单元当前版本中已缺失或改了类型（例如规则配置跟随分析单元、单元随后删改了字段），发布与校验返回 409 `RULE_PACKAGE_SCHEMA_CHANGED`，`details.sectionCode` 指出单元，消息列出数据集与字段，重新发布该单元的规则配置后即可发布主题。已有显式 `ruleSections` 继续使用其规则公开范围 |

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

### 应用效果预览

通用分组规则支持「统计全表的金额合计」、分别声明多个分组层级，或在复合分组末尾写「含各级小计和总计」。多层结果的 `grouping_level` 列列出该层使用的维度别名，总计为空清单。统计支持记录数、`COUNT(x)`、`COUNT_DISTINCT(x)`、`SUM`、`AVG`、`MIN`、`MAX`、`MEDIAN`、`WEIGHTED_AVG(value, weight)`。非空及去重计数忽略空值，无匹配时返回零。加权平均使用值和权重都非空的记录，权重和为零时返回 `null`。组筛选如「只保留 amount_sum 超过 10 万的组」在全量聚合后生效。显式「跨数据集按种类分组，统计金额合计」在数据阶段分别加工各集，保留已筛选的分组操作数。结论阶段基于本次所选且字段兼容的数据集重新汇总，证据中的 `sourceDatasetIds` 列出参与来源。单独请求一个数据集时只读取该集。

通用分组规则在预览和已发布服务中使用同一份 `group-aggregates-v1` 计划。例如「按種類分組，統計各個分組的所有指標情況」按类别每组输出一条记录，含组内记录数及各可见数值指标的合计。可以指定多个分组键，或明确写出「按地区分组，统计金额平均值、金额最大值」。聚合跳过空的指标值，空分组键单独成组，只有空值的指标返回 `null`。合计及其他数值聚合以十进制字符串返回，不能整除的循环小数平均值四舍五入到六位小数。

草稿只写「所有指标」时，按可见数值列执行默认汇总。历史润色卡片已有的统计绑定仍可用于加工。显式写在草稿中的聚合方式优先。草稿效果预览在本次取样范围内分组，`sampleKind` 为 `grouped`，`groupResult` 含来源行数、参与分组的行数和分组数。已发布数据服务先合并所有授权数据页的分组再返回 `records[].data`，结论服务在 `conclusions[].evidence` 返回同一组指标。

规则效果预览仍接受历史润色卡片中按字段推断且符合来源草稿约束的适用范围。润色结果与提交的草稿或数据集范围不匹配时，接口返回 HTTP 400，`error.field` 为 `/optimization`，`error.details.reason` 为 `STALE_RULE_OPTIMIZATION`。管理台保留已保存的结果，并提示重新润色后再预览。尚无润色结果时，请求带 `useDrafts: true` 且不带 `optimization`，按草稿原文预览和生成单元结论。有润色结果时按润色后的规则执行；`conflicts` 只是意见，冲突涉及但没有对应润色卡片的草稿按原文补入执行。规则配置的预览响应提供结论、统计摘要和状态，分析单元的源数据预览继续返回授权行。

新建规则配置页另使用两个场景级接口，均需要当前场景编辑权限及有效的草稿修订。

| 路径 | 请求与结果 |
| --- | --- |
| `POST /rule-configurations/{code}/rule-optimization`、`POST /scenes/{sceneCode}/rule-optimization` | 提交 `{draftRevision,drafts:{logic,style}}`。优先返回仍适用的已保存润色结果，其次使用当天缓存。显式提交 `refresh: true` 会生成新的候选。Pi 整理逻辑和样式草稿，使用数据集显示名称标明各条规则的适用范围。平台另附各数据集的字段字典：编辑人有权读取和使用的已登记字段的业务名称、原名、类型及登记枚举值（每字段最多 30 个），没有枚举时附接口登记时记录的样本取值 `sampleValues`（非完整取值），API 数据集再附每次请求固定发送的接口输入及其参数名称。字典只来自登记元数据，不查询来源、不调用接口、不含数据行和字段标识；未登记、已停用或无授权的数据集标为不可核对，按草稿原文润色。平台从草稿继承卡片的绑定和排除设置。本接口交付 `summary`、`logicCards`、`styleCards`、优化记录、待确认的冲突和草稿指纹，可选的 `fieldNotes:[{sourceRuleIds,datasetIds?,message}]` 列出找不到字段依据的用词、缺少字段支撑的口径或已由接口输入满足的条件。`fieldNotes`、`validationNotes` 与 `conflicts` 都是意见，可不采纳，不阻断保存、预览和发布；预览和发布按润色后的规则执行。管理台在「规则润色」卡片上由作者点击「生成润色」或「重新润色」触发本接口，保存草稿不再自动润色。旧编辑器传入的 `prepareData` 仍可解析，取数由效果预览请求执行。 |
| `POST /rule-configurations/{code}/rule-application-preview`、`POST /scenes/{sceneCode}/rule-application-preview` | 提交 `{draftRevision,drafts,optimization,datasetId?}`，或在没有润色结果时传 `sampleOnly:true`。润色结果须对应当前草稿，并通过该数据集的冲突检查。需要确定统计字段时，Pi 根据该集授权列、分析单元设计和润色后的规则解析业务词。每个数据集从授权范围中取最多 50 条样本。数据和结论共用本次响应。逐行规则返回 `sampleKind:"processed"`、加工后的 `sample` 和 `rowResult`（取样、保留、剔除条数及逐行判定依据）。仅取得来源样本时标记为 `source`。 |
| `GET /scenes/{sceneCode}/published-rule-preview?version=N` | 读取该版本已保存的效果卡片，返回 `{cards:[{name,card}]}`。`card` 为空表示当前数据授权范围没有对应卡片。接口只读取已保存结果。 |
| `POST /rule-configurations/{code}/published-rule-preview`、`POST /scenes/{sceneCode}/published-rule-preview` | 提交 `{version,datasetId?}`。在规则配置页打开「版本」，进入指定版本详情可比较差异、查看或补存该版的预览卡片。已有 `?tab=versions` 链接会打开同一版本列表。补存需编辑权限和相应数据授权，已保存的卡片直接返回。响应包含效果正文和样本统计。 |
| `POST /topics/effect-preview`、`POST /topics/{topicCode}/effect-preview` | 草稿预览提交 `{config,draftRevision?,params?}`，已有主题需带草稿修订。已有主题也可提交 `{version,params?}` 预览尚未下线的发布版本，使用该版本的设计思路及绑定的单元快照。草稿预览可加 `useDrafts:true`，各单元改用规则配置最新保存的草稿及其分析单元最新草稿（设计思路、数据集与过滤），不读写主题结果缓存，也不改变主题绑定的版本。规则配置的润色与效果预览始终使用分析单元最新保存的草稿，发布规则时仍按所选的单元版本。按主题单元顺序读取授权范围内每个数据集的全部匹配数据（与结论服务相同的本地扫描上限 10000 行），只应用数据范围、过滤与主题参数，不做规则加工；每个单元的原始行、设计思路和作者原文的规则交给分析代理，由代理用工具查数后写出单元结论（`method` 为 `unit-analysis`，证据指向原始行），再综合为主题结论。返回 `{preview,notices,unitConclusions,topicConclusion?,otherPreview?}`。同一主题同时包含验证数据和其他数据时，其他结果放在 `otherPreview`。编辑主题及读取单元的权限在渲染前后复查。 |

规则润色时，Agent 可按校验建议修订，也可确认当前结果。响应的可选字符串数组 `validationNotes` 记录交付时仍有的建议，在编辑器的「校验建议」中查看。缺少卡片的已启用草稿沿用原文和适用范围。同一条草稿可对应多个处理步骤。`conflicts` 记录需要业务确认的问题，仅作意见：预览和发布仍按润色后的规则执行，冲突涉及而没有润色卡片的草稿按原文执行。保存草稿时，与当前草稿不匹配的过期润色结果会被移除，不再拒绝保存。发布规则配置只要求至少一条已启用且填写了内容的逻辑规则或样式规则，否则返回 HTTP 422 `INVALID_CONFIGURATION`；是否润色、是否采纳润色或是否做过效果预览都不影响发布。

规则编辑器通过 `POST /rule-configurations/{code}/rule-conclusion-preview` 或 `POST /scenes/{code}/rule-conclusion-preview` 提交 `{draftRevision,drafts,optimization}`，返回 `{unitConclusion}`。服务端按数据范围、过滤与参数读取每个数据集的受限样本（不做规则加工），把原始行、设计思路和作者原文的逻辑与样式规则交给分析代理；代理以 `describe_dataset`、`read_rows`、`query`、`compute` 工具在全部样本行上查数，结论中的数值须来自工具结果，设计思路中无法回答的部分列入「未能分析的部分」，最后复核权限。此时结论的 `method` 为 `unit-analysis`，`evidence[]` 指向原始样本行。缺少润色规则或仅有来源样本时，不能生成综合结论。无符合规则的发现时为 `null`，无法完成加工时可附 `fallback`。

规则配置编辑器在用户点击「开始预览」后才请求数据集和综合结论。收起预览或切换草稿时取消尚未完成的请求。数据集预览、综合结论和版本补存预览支持 `Accept: application/x-ndjson`，使用与规则润色一致的进度格式，随实际执行推送数据集加工、缓存复用和 Pi Agent 的工作日志。完成后可在本次预览内展开回看。规则配置的草稿预览只加工各数据集，不再为每个数据集单独撰写结论；结论由综合结论接口依据所有数据集的加工结果统一生成。数据集预览响应的 `preview` 因此为 `null`，管理台只展示各数据集的样本、保留和分组数。普通 JSON 请求仍直接返回最终结果。

加工数据集有独立的每日 Redis 缓存，按租户、身份、版本或草稿、字段与组织权限、有效查询参数和源配置隔离。草稿样本、主题样本和服务全量各用自己的缓存。数据和结论服务可复用同一份全量产物。UTC+8 午夜到期，源读取或加工失败不写入。在实际检查中间缓存的响应中，`X-RuleHub-Dataset-Cache` 可取 `HIT`、`MISS`、`MIXED`、`BYPASS`。主题最终输出缓存仍使用 `X-RuleHub-Cache`。

规则润色接口自动使用每日 Redis 缓存。缓存按编辑人、规则配置和权限隔离，比对完整的逻辑与样式草稿、已配置的适用范围、数据集显示名称和字段字典。润色期间数据集名称或字段字典发生变化时返回 409 `VERSION_CONFLICT`。相同内容跨草稿修订可复用到当天 23:59:59（UTC+8）。通过校验的结果及其建议一并写入 Redis，原草稿回退不会写入。响应头 `X-RuleHub-Cache` 为 `HIT` 表示复用结果，`MISS` 表示未找到，`BYPASS` 表示缓存读取不可用。分析主题的结论与数据缓存开关独立控制主题结果。

规则润色请求可发送 `Accept: application/x-ndjson`。缓存命中时推送一条 `cached` 记录，随后在 `complete.data` 返回润色结果。需要调用 Pi 时，平台读取本次规则和适用范围配置后推送 `requested` 记录。后续记录是 Pi Agent 的实际工作日志：模型的思考与说明、正在编写的工具内容、制定的计划、调用的工具及参数摘要、工具返回、候选校验反馈、修正、复核结论和重试原因，例如 `{"type":"data","data":{"stage":"planning","message":"思考：先按种类分组，再统计各组金额……","timestamp":"2026-12-04T01:00:00Z","modelAttempt":3}}`。每条 `message` 不超过 2048 字节，过长时截断。`timestamp` 为平台观察到事件的时间。相邻且 `modelAttempt` 相同的记录是同一条流式日志的更新，至多每秒刷新一次，结束时替换为完整内容的开头部分。其余记录按接收顺序追加，同一阶段可出现多条。Pi 阶段沿用 `planning`、`executing`、`validating`、`repairing`、`reviewing` 和 `retrying`。最终 `complete.data` 含通过平台校验的结果或原草稿回退，流内错误带有 `type:"error"`、`status`、`requestId` 和 `error`。普通 JSON 请求及开始推送前的错误沿用原有响应格式。

主题管理页可发送 `Accept: application/x-ndjson` 跟踪结论生成。响应每行一个 JSON 对象。首个 `data` 事件包含 `{type:"data",data:{preview,notices}}`，其中包含各单元已加工的数据进度。成功后 `complete` 事件的 `data` 包含完整的预览结果。流开始后发生终止错误时，返回 `{type:"error",status,requestId,error}`，客户端清除本次预览数据。首个事件之前的错误和未发出数据事件的请求沿用普通 JSON 响应。

规则润色和效果预览会在当前请求时限内自动重试可恢复的处理问题。规则润色可返回 `{fallback:{mode:"original-drafts",message},drafts}`，表示原稿已保留且仍待核查。此时请求规则预览时可提交 `sampleOnly: true` 查看授权样本。预览可返回 `fallback.mode: "sample-only"` ，表示可查看授权样本。这些预览结果不会保存成已经应用规则的效果卡片。

效果预览允许省略 `params` 或只提交需要调整的参数。省略的参数沿用分析单元已配置的默认值，其余参数对应的条件按缺省规则处理。数据库结果超过预览读取上限时在已读取的授权数据内取样。此行为适用于主题效果预览，对外服务沿用发布时的参数契约。

规则润色和生成预览均为试跑。润色结果和执行条目在用户显式保存时写入草稿。规则配置生成的效果正文会按配置和数据授权范围保存，发布时归入对应版本。原始样本只在请求和页面状态中保留。主题整体效果按主题当前设计思路和选定的单元版本生成。

| 方法与路径 | 请求 |
| --- | --- |
| `POST /scenes/{sceneCode}/preview` | `{draftRevision,config?,params,limit?,datasetId?}` 或 `{version,params,limit?,datasetId?}`。`config` 省略时读取已保存草稿，提交时用当前表单整体校验并执行 |
| `POST /scenes/preview` | 场景尚未保存时使用 `{config,params,limit?,datasetId?}`。需要创建场景及使用数据范围的权限 |
| `POST /topics/{topicCode}/preview` | 同分析单元预览的版本选择方式，另可传 `sectionCode` 只预览指定单元。使用每个单元明确引用的发布版本 |
| `POST /topics/preview` | 分析主题尚未保存时使用 `{config,params,limit?,sectionCode?}` |

分析单元详情在新建、草稿和发布版本预览请求中传入 `sourceRows: true`，按数据集固定筛选、参数和当前组织及字段授权返回源表物理列与数据行，跳过派生列、展示列配置及行级规则。省略此字段的调用继续返回按结构化规则处理的结果。

场景预览每次选择一个数据集。`datasetId` 省略时，新配置使用 `datasets` 的第一项，旧配置沿用 `dataScope`。传入 `datasetId` 时，响应的 `source.datasetId` 标明所选数据集。旧版主题 `/preview` 接口可通过 `sectionCode` 指定单元。

`params` 使用参数对象，空对象仍校验必填参数。场景按自身的参数绑定声明校验，主题按所引用的场景版本合并声明并检查同名冲突。`limit` 为每章样本上限，范围 1 至 100，默认 100。已有场景或主题的预览需要当前对象 `edit` 或租户管理员对应的配置管理权限，未创建对象的预览需要创建权限。预览逐次检查有效数据准入与数据授权。主题逐章检查引用场景的 `scene.read`，任一请求章节失败时整次预览返回错误，使用 `error.details.sectionCode` 定位。结果按配置顺序返回，未保存表单和预览结果不写入草稿。[场景与主题授权](#场景与主题授权)

场景预览返回 `source`、`queriedAt`、`sampleLimit`、`scanLimited`、`truncated`、`appliedParams`、`columns` 和 `rows`。`source` 为已保存草稿 `{draftRevision}`、已有对象的未保存表单 `{draftRevision,unsaved:true}`、未创建对象的表单 `{unsaved:true}` 或发布快照 `{version}`。提交旧基础草稿修订返回 `409 DRAFT_CONFLICT`。`hits` 按实际命中顺序及当前权限返回，`kind` 为 `logic` 或 `style`。主题将共有查询字段放在顶层，每章含 `sectionCode`、`title`、`sceneCode`、`sceneVersion` 和该章的列、样本及扫描状态。达到扫描预算时 `scanLimited=true`，尚有候选行时 `truncated=true`。无匹配数据时返回 `rows: []`。页面以请求序号丢弃迟到响应。

下例为工单 `T100` 的预览行节选。`field` 是前端展示别名，`fieldId` 用于表单定位。

```json
{
  "columns":[{"fieldId":"derived_urgency","field":"urgency","label":"紧急程度","type":"string"}],
  "rows":[{"data":{"urgency":"high"},"style":{"cells":{"urgency":{"highlight":"warning"}}},"hits":[
    {"ruleId":"logic_urgency","name":"识别紧急工单","kind":"logic"},
    {"ruleId":"style_urgency","name":"高亮紧急程度","kind":"style"}
  ]}]
}
```

## 对外服务接口

对外提供规则和结论。原主题 `/data` 和 `/data/parameters` 路由及 `/api/v1/data-services/` 下的旧数据服务已停用，历史配置和发布记录可用于管理审计。


Go 按平台访问令牌的 SHA-256 摘要查找令牌及其 `callerId` 和所属租户。令牌缺失、无效、过期或已撤销时返回 `401 UNAUTHENTICATED`。令牌有效时复查当前调用方、租户、服务和版本授权，再检查当前真实数据准入与调用方表级数据授权。调用方已停用、租户已冻结或授权不足时返回 `403 FORBIDDEN`。实际执行涉及真实数据时，临时租户的 `details.reason` 为 `FORMAL_TENANT_REQUIRED`，正式租户的数据集未准入或批准已撤回时为 `DATA_ADMISSION_REQUIRED`。公共错误省略准入目录和记录的内部标识。[真实数据准入](#真实数据准入)

`serviceVersion` 为正整数，显式传入时选择获授权且仍可用的服务版本。首屏省略时使用当前发布指针，续页省略时使用游标绑定的版本。公开规则和字段使用别名，源端映射由 Go 解析。[开发文档](development-guide.md)

### 检索可访问的场景

`GET /api/v1/rule-services/{serviceCode}/scenes`

| 查询参数 | 含义 |
| --- | --- |
| `sceneCode` | 按场景编码精确匹配，可选 |
| `name` | 按场景名称包含匹配，可选 |
| `tag` | 按标签精确匹配，可选 |
| `limit` | 每页记录数，默认 20，范围 1 至 100 |
| `cursor` | 可选，上一页返回的游标 |

检索仅返回该服务版本内仍可用且当前调用方获准访问的场景。多个条件取交集，按场景编码升序排列。续页携带 `cursor`，可省略原检索条件和 `limit`，由游标还原。重传时须与绑定值相同。`nextCursor` 为 `null` 表示读取完毕。

请求示例

```http
GET /api/v1/rule-services/ticket_rules/scenes?sceneCode=ticket_list
```

```json
{
  "requestId": "req-list-01",
  "serviceVersion": 3,
  "items": [
    {"sceneCode": "ticket_list", "sceneVersion": 4, "name": "工单明细", "tags": ["工单"]}
  ],
  "nextCursor": null
}
```

### 读取场景规则

`POST /api/v1/rule-services/{serviceCode}/scenes/{sceneCode}/rules`

发送 `{}` 可读取场景展示配置、可公开的已启用规则以及适用于该场景的参数声明。提交 `params` 对象时补默认值、校验必填项和约束，按当前场景绑定规范化后返回 `appliedParams`。`{"params":{}}` 同样执行校验。其他场景专用的参数视为未知。规则读取只验证参数及绑定，实际查数由数据服务执行。

规则服务的绑定可指定 `sceneVersion`，也可设置 `followCurrent: true`。返回的 `sceneVersion` 是本次解析的实际版本。具备脚本和依赖授权时，响应包含 `rulePackage`，其字段为 `{contract,ruleVersion,scripts}`。每份脚本含 `datasetId`、运行时需传入的 `inputDatasetId`、日月粒度 `grain`、JavaScript 函数表达式 `source`、源文件 `sha256`、对应的 `ruleIds`、`inputColumns`、数据集计划 `plan` 及其 `planSha256`。包由发布流程生成并按规则配置版本固化。调用方必须获准读取脚本依赖的规则和字段才能下载该脚本。

`dataset-plans-v1` 的每份脚本携带数据集计划 `plan`。平台可编译的规则直接执行；其余规则由 Pi 在发布时编写加工脚本，以 `agent-analysis-v1` 记录并在无外部访问的 JavaScript 运行时中按批重放。使用已停用的 `oracle-budget-v1` 预算模板发布的版本不再执行，调用时返回 409 `RULE_PACKAGE_REPUBLISH_REQUIRED`，重新发布后即走通用流程。

请求可通过 `datasetId` 指定分析单元的数据集。省略时，展示列和结构化规则按默认数据集解析。场景配置了数据集时，响应的 `datasets` 列出当前调用方获准访问的 `datasetId` 和 `name`。发布版本的 `publicRuleIds` 可指定文本规则，接口将符合当前数据授权且已启用的规则分别返回在 `agentLogicRules` 和 `agentStyleRules` 中。两组各按 `weight` 从高到低排列，同权重沿用发布配置中的顺序。指定 `datasetId` 时只返回在该数据集生效的规则。文本规则要求调用方获准访问其实际生效的全部数据集，响应省略调用方无权访问的数据集标识。`analysisMarkdown` 在调用方可访问全部数据集且实际返回至少一条已公开的文本规则时提供。

请求示例

```json
{
  "params": {"region": "east", "startDate": "2026-11-01", "endDateExclusive": "2026-11-08"}
}
```

```json
{
  "requestId": "req-rules-01",
  "serviceVersion": 3,
  "sceneCode": "ticket_list",
  "sceneVersion": 4,
  "parameters": [
    {"name": "region", "type": "string", "required": true, "enum": ["east", "west"]},
    {"name": "startDate", "type": "date", "required": true},
    {"name": "endDateExclusive", "type": "date", "required": true}
  ],
  "appliedParams": {"region": "east", "startDate": "2026-11-01", "endDateExclusive": "2026-11-08"},
  "columns": [
    {"field": "ticketId", "label": "工单号", "type": "string"},
    {"field": "priority", "label": "优先级", "type": "string"},
    {"field": "urgency", "label": "紧急程度", "type": "string"}
  ],
  "derivedFields": [{"field": "urgency", "type": "string", "default": "normal"}],
  "logicRules": [
    {
      "ruleId": "logic_urgency",
      "name": "识别紧急工单",
      "order": 1,
      "condition": {"field": "priority", "operator": "eq", "value": "P1"},
      "action": {"type": "setField", "field": "urgency", "value": "high"}
    }
  ],
  "styleRules": [
    {
      "ruleId": "style_urgency",
      "name": "高亮紧急程度",
      "order": 1,
      "condition": {"field": "urgency", "operator": "eq", "value": "high"},
      "action": {"type": "setCellStyle", "field": "urgency", "style": {"highlight": "warning"}}
    }
  ]
}
```

`columns` 按展示顺序排列，可包含 `format`。规则分别按各自的 `order` 升序排列，字段用公开别名表示。条件可用 `all` 或 `any` 数组嵌套表达，叶子运算符首期支持 `eq`、`gt`、`gte`、`lt`、`lte`、`in` 和 `isNull`。`in` 的值为类型一致的数组，`isNull` 省略值。已公开规则的条件或动作涉及的字段、派生字段声明和样式属性均须通过发布校验。

| `action.type` | 其他属性 | 行为 |
| --- | --- | --- |
| `dropRow` | 无 | 移除当前行 |
| `setField` | `field`、`value` | 设置派生字段，值的类型与字段声明一致 |
| `classify` | `field`、`value` | 将已声明的分类字段设置为允许的类别字符串 |
| `appendTag` | `field`、`value` | 将标签字符串追加到已声明的标签列表，重复项只保留一次 |
| `setRowStyle` | `style` | 设置当前行的样式 |
| `setCellStyle` | `field`、`style` | 设置指定列的单元格样式 |

首期样式对象支持 `highlight`，可选值为 `info`、`warning` 和 `critical`。样式随数据返回供调用方渲染。

### 查询分析结论

| 输出 | 路径 | 返回 |
| --- | --- | --- |
| 分析结论 | `POST /api/v1/conclusion-services/{serviceCode}/topics/{topicCode}/conclusions` | 各单元读取调用方有权且服务公开字段范围内的原始数据（只应用数据范围、过滤与参数，每个数据集最多 10000 行，不运行发布的加工脚本），由分析代理按单元设计和作者原文的逻辑与样式规则用工具查数并生成单元结论（`method` 为 `unit-analysis`，证据指向原始行），再按主题设计综合为 `topicConclusion`。数据输出仍按发布脚本加工。逐行规则返回各行的证据和判定 |

发送 `{params,sectionCode?}`。结论服务使用发布版本的校验包和 `conclusionSkill`。服务可以指定主题版本或跟随当前发布版本。每个校验章节声明 `datasets:[{datasetId,publicFieldIds}]`，公开脚本所需的输入字段。两类 Skill 都读取实际解析到的主题设计思路，以及各节所引用分析单元发布版本的设计思路。主题设计确定整体问题和重点，单元设计补充本节的指标、维度和展示要求。数据 Skill 据此组织加工记录的展示顺序。结论服务先按各单元设计生成单元结论，再以主题设计和这些单元结论为依据综合主题结论；无数据或生成失败的单元在主题结论中作为限制说明，不阻断其他单元。

成功响应包含 `outputType`、`skills`、`serviceVersion`、`topicVersion`、`complete`、`sourceRowCount`、`queriedAt` 和 `sections`。章节包含实际 `ruleVersion` 和 `analysisUnitVersion`。逐行规则返回 `planSha256`，预算模板返回 `scriptSha256`。服务分批处理获准组织中满足查询条件的全部记录，跨章节和数据集累计来源行数。原生规则或文本规则剔除的行计入来源行数。只有读完来源并完成规则校验和权限复核才返回 `complete: true`。源端返回错误、读数超时或权限失效时整次查询失败。无匹配记录时返回空结果及 `verification: "no_data"`。

逐行结果按登记的稳定键排列。加工脚本按批处理，在整个数据集上累计后产出结果。一次请求返回完整 JSON，大量逐行证据需要相应的传输与结果存储空间。同步和异步请求使用相同的完整校验规则。多个数据集分别读取其查询时可见的数据。

有主题设计和可核验证据时，效果预览与结论服务可返回 `topicConclusion:{title,sections,evidence}`。板块包含 `heading`、`layout`，使用 `paragraphs` / `bullets` 时返回 `items`，使用 `table` 时返回 `columns` 和 `rows`。`evidence` 仅包含报告引用的单元证据。若主题合成暂时失败，结论服务以 `topicConclusionStatus: "unavailable"` 标明状态，并保留已有单元结论。使用加工数据集的主题先为每个单元依其设计、规则和加工结果生成单元结论，再由 Pi 依据主题设计思路和各单元结论合成主题结论（`method: "unit-conclusions"`），不再直接读取全部加工行。`evidence` 为主题结论所引用的单元证据。效果预览另返回 `unitConclusions[]`（`sectionCode`、`unit`、`status`、`notes`、`conclusion`），`status` 为 `complete`、`partial`、`missing` 或 `failed`。个别单元没有数据或结论未生成时，主题结论照常生成并说明相应限制；Oracle 预算模板的主题仍要求全部数据集完整。规则配置和分析主题的效果预览展示结论及其样式。分析单元的效果预览继续展示授权样本。

样式规则要求配色时，结论正文可附样式片段。主题结论可附 `styledText`，其键为指向报告正文的 JSON Pointer，例如 `/sections/0/items/0` 或 `/sections/0/rows/2/1`，值为同形片段数组。片段文本按顺序拼接即原文。`tone` 取 `emphasis`、`info`、`warning`、`critical`、`met`（达标，绿）或 `below`（未达标，红），由样式规则决定。调用方可直接读取正文字符串。

可恢复的规则处理问题由平台在当前请求时限内自动重试。结论服务可用 `fallback.mode: "verified-summary"` 表示已返回核对后的单元摘要。数据服务可用 `fallback.mode: "default-layout"` 表示已按默认顺序返回核对后的数据。`complete` 仍表示来源记录的计算和校验覆盖范围。

主题管理的结论和数据服务支持 `GET /api/v1/{serviceKind}/{topicCode}/topics/{topicCode}/parameters` 读取该版本的参数名称、描述、类型、是否必填及日期格式。规则服务在 `GET /api/v1/rule-services/{topicCode}/scenes` 返回同样的参数定义，规则详情以列表返回的主题单元标识调用，并在 `searchBindings` 返回已授权的数据集映射。

历史明细查询契约仅供历史记录参考。

### 历史数据服务契约（已停用）

`POST /api/v1/data-services/{serviceCode}/topics/{topicCode}/query`

明细数据服务可在配置中设置 `useTopicParameters:true`。发布时选取每个章节的公开字段，请求参数沿用关联主题的已发布检索契约。调用方可以用同一路径下的 `GET /parameters` 读取 `shape`、`type` 和 `inputFormat`。每个章节从默认数据集返回授权明细，支持按章节续页。

| 请求字段 | 含义 |
| --- | --- |
| `params` | 按数据服务契约传入业务过滤参数。工单示例要求提交 `region`、`startDate` 和 `endDateExclusive`，分别表示地区、包含的起始日和排除的结束日 |
| `page.limit` | 初次查询时每个章节的最大返回行数，默认 50，范围 1 至 200 |
| `page.sectionCode` | 可选，指定单个章节。提供 `cursor` 时必填 |
| `page.cursor` | 可选，指定章节的下一页游标。同一游标沿用原页大小 |

数据服务发布契约为每个参数提供 `name`、`type`、`required`，以及配置了的 `default`、`enum`、`min`、`max`。可选的 `sectionCodes` 指定适用章节，省略表示适用该发布版本的全部章节。例如 `{"name":"priority","type":"string","required":false,"enum":["P1","P2"],"sectionCodes":["details"]}` 只会在 `details` 应用。指定单章节查询时仍按服务级声明校验全部请求参数，然后向目标章节应用适用参数。工单基线中的地区和两个日期参数适用于两章。

初次请求可省略 `page`，服务按主题顺序返回所有章节，每章各一页。指定 `sectionCode` 单独查一章，首屏指定未知章节返回 `404 RESOURCE_NOT_FOUND`。提供 `page.cursor` 而缺少 `sectionCode` 时返回 `400 INVALID_PARAMETERS`。每行含公开字段 `data` 以及 `style`，后者可含 `row` 或按公开字段名组织的 `cells`，无样式时为 `{}`。无结果的章节返回 `rows: []`。存在待处理候选行时可返回带游标的空页，以 `nextCursor: null` 确认读取结束。

请求示例

```json
{
  "params": {"region": "east", "startDate": "2026-11-01", "endDateExclusive": "2026-11-08"},
  "page": {"limit": 2}
}
```

```json
{
  "requestId": "req-data-01",
  "serviceVersion": 2,
  "topicCode": "ticket_ops",
  "topicVersion": 5,
  "queriedAt": "2026-11-26T16:00:00+08:00",
  "sections": [
    {
      "sectionCode": "details",
      "title": "工单明细",
      "sceneCode": "ticket_list",
      "sceneVersion": 4,
      "columns": [
        {"field": "ticketId", "label": "工单号", "type": "string"},
        {"field": "priority", "label": "优先级", "type": "string"},
        {"field": "urgency", "label": "紧急程度", "type": "string"}
      ],
      "rows": [
        {"data": {"ticketId": "T100", "priority": "P1", "urgency": "high"}, "style": {"cells": {"urgency": {"highlight": "warning"}}}},
        {"data": {"ticketId": "T101", "priority": "P2", "urgency": "normal"}, "style": {}}
      ],
      "nextCursor": "opaque-list-page-2"
    },
    {
      "sectionCode": "daily",
      "title": "每日工单量",
      "sceneCode": "ticket_daily",
      "sceneVersion": 2,
      "columns": [
        {"field": "statDate", "label": "统计日期", "type": "date"},
        {"field": "ticketCount", "label": "工单量", "type": "integer"}
      ],
      "rows": [
        {"data": {"statDate": "2026-11-01", "ticketCount": 1}, "style": {}},
        {"data": {"statDate": "2026-11-03", "ticketCount": 2}, "style": {}}
      ],
      "nextCursor": null
    }
  ]
}
```

下次请求带上目标章节的游标，并重传业务参数，补默认值后应与原请求等价。续页 `page.limit` 可省略，显式传递时须与原页大小相同。此示例只读取 `details` 的下一页。分页期间各次查询的数据时点可能不同，`queriedAt` 记录该次请求开始查询的时间。

```json
{
  "params": {"region": "east", "startDate": "2026-11-01", "endDateExclusive": "2026-11-08"},
  "page": {"sectionCode": "details", "cursor": "opaque-list-page-2"}
}
```

按工单验收基线，下页只含 `details` 的 `T106`，该章的 `nextCursor` 为 `null`。[测试文档](test-plan.md)

### 游标和错误

检索游标绑定租户、`callerId`、服务版本、检索条件、页大小和最后一个场景编码。查数游标绑定租户、`callerId`、服务及主题版本、章节、规范化参数、页大小和最后处理的候选行排序键。同一 `callerId` 的有效新令牌可按当前权限续页。旧令牌撤销后用该令牌续页返回 `401 UNAUTHENTICATED`。通过认证和服务级授权的其他调用方提交原游标时返回 `409 CURSOR_MISMATCH`。两类游标均带有效期，客户端按原值传递。Go 使用保密且防篡改的游标或服务端句柄保护内部排序键、有效参数及作用域。[开发文档](development-guide.md)

续页先认证身份，检查租户、调用身份状态及当前服务级授权，再验游标完整性、作用域和显式指定的版本。仍可解析绑定版本时按该版本复查当前可用性、真实数据准入及表级授权。授权通过后检查有效期及检索条件或业务参数、章节和页大小。服务停用或版本下线返回 `404 RESOURCE_NOT_FOUND`，数据准入撤回或访问撤权返回 `403 FORBIDDEN`。绑定版本退出保留期返回 `410 CURSOR_EXPIRED`。仍可用且获准的游标沿用原绑定版本。[待决事项](product-requirements.md#待决事项)

一个请求中的任一章节执行失败时，服务返回该次请求的错误。业务参数错误可在 `error.field` 标明字段路径，章节错误可在 `error.sectionCode` 标明受影响章节。缺少 `region` 的响应示例见下方。

```json
{
  "requestId": "req-data-02",
  "error": {"code": "INVALID_PARAMETERS", "message": "缺少必填参数 region", "field": "params.region"}
}
```

## 页面助手

项目问答使用 `kind: "project"`、空 `resourceCode` 和无 `draftRevision` 的上下文；已保存对象的上下文以服务端配置和当前账号权限为依据。助手接口不保存表单。数据源凭据、物理连接、业务样本不进入本功能。

| 操作 | 请求和返回 |
| --- | --- |
| 打开对象页面 | `POST /api/v1/admin/records/{scope}/assistant/contexts`，传 `pageInstanceId`、`page:{kind,mode,resourceCode}` 和 `draftRevision`。返回 `contextId`、页名、可问项目和只读能力 `explain`。 |
| 回答页面问题 | `POST …/contexts/{contextId}/runs`，请求为 `{"prompt":"当前配置包含哪些内容？"}`。SSE 事件顺序为 `started`、`text` 和 `done`。文本事件含 `source`、`delta` 和上下文标识。 |

客户端可向 `POST …/assistant/events` 提交当前工作区助手事件，沿用会话、CSRF 与幂等机制。`task` 为 `at_` 加 32 位小写十六进制，`tool`、`phase` 与可选 `fields` 均为枚举。只读复验可报告样本行数 `rows`、限制标记 `limited`。不传字段值、样本或对话原文。授权人员可通过审计接口按任务标识 `object` 查询；`assistant.client.*` 表示客户端报告，不能用作已保存或已发布的证据。

上下文绑定租户、会话、用户和打开的对象，有效期 30 分钟。每次回答都检查资源、配置及当前修订的读取权限。版本、数据集、规则数量和主题输出等说明从当前服务端状态生成。快捷问题可直接答复。开放问题可由 Pi 根据页面事实与项目文档回答。会话请求可携带当前页面候选 `tools`（`source`、`binding`、`sections`、`fill`、`rule`、`preview`、`repair`）和可选的上一问 `previousQuestion`、最近四轮本页问答 `history`；返回的 `text.intent` 是本轮候选之一或 `ask`，仅用于会话分流，不是执行授权。客户端在当前上下文中补问、核对目录、确认差异，不接受模型指定的任意接口或动作。`fill:true` 请求可携带名称和描述建议（`text.proposal`）。在主题编辑或新建编辑器上下文（`project/create`）中，`topicPlan:true` 请求由 Pi 从问题摘录最多八个不重复的名称或编码；此标志与 `fill:true` 互斥。`text.unitHints` 仅提供检索词，不授予版本访问权。无匹配或模型不可用时可为空。前端只在本地授权目录中解析引用，明确确认后追加到未保存的表单。

## Agent 主题订阅

管理员在「平台管理 → API Key」按主题选择已发布的规则、数据和结论输出。新签发的凭据默认有效 30 天，可在 90 天内指定到期时间。新建专用服务账号时，仅复制该主题使用的结果表在签发时的所有者数据授权。管理员可在「资产管理 → 结果表 → 数据授权」按服务账号调整组织范围、可计算字段和可返回字段。绑定已有账号时，凭据的输出范围与账号实时订阅取交集。同一账号可签发多把凭据进行轮换。停用账号、收回订阅或撤销凭据会影响下一次调用与执行结果重取。

`POST /api/v1/admin/api-keys` 接受如下签发结构。省略 `callerId` 创建独立账号，省略 `outputTypes` 订阅签发时已发布的输出。旧凭据维持原有效期和主题所有者数据权限，可在列表中识别并分批换发。

```json
{
  "name": "库存助手",
  "topics": [
    {"code": "inventory", "scope": "tenant_local_a", "outputTypes": ["conclusions"], "callerId": "caller_example"}
  ]
}
```

| Agent 操作 | 请求 |
| --- | --- |
| 发现凭据可以使用的主题和各输出版本 | `GET /api/v1/topics` |
| 获取授权输出的 OpenAPI 3.1 定义 | `GET /api/v1/topics/{topicCode}/openapi.json` |
| 获取数据或结论的参数定义 | `GET /api/v1/topics/{topicCode}/{data或conclusions}/parameters` |
| 列举规则、获取规则定义 | `GET …/rules`、`POST …/rules/{sceneCode}` |
| 查询数据或结论 | `POST …/data`、`POST …/conclusions` |
| 查询异步任务状态 | `GET …/jobs/{jobId}` |
| 重新取得已完成的调用结果 | `GET …/executions/{executionId}` |

所有请求接受 `X-API-Key` 或 Bearer 凭据。省略 `serviceVersion` 或传入 `latest` 读取当前版本。首次发现服务后，可用各输出的版本号调用对应的参数、规则、数据和结论接口。历史服务版本保留至显式退役。默认专用账号的读取起点为签发时的版本，指定版本的账号订阅还须满足自身的版本范围。关闭输出、冻结空间、退役依赖或撤回相应授权可立即中止读取。规则列表和明细查询续页沿用原游标、原参数与分页范围，游标有效一小时。明细的 `page.datasetId`、加工数据和结论的 `sectionCode` 与 `datasetId` 可指定读取范围。源数据取查询时可见的记录。

仓库中的 `sdk/rulehub.py` 使用 Python 标准库。将模块所在目录加入 Python 导入路径，从环境变量读取凭据。

```python
import os
from rulehub import RuleHub, RuleHubError

client = RuleHub(os.environ["RULEHUB_URL"], os.environ["RULEHUB_API_KEY"])
topic = client.topic("inventory")
try:
    definitions = topic.parameters("conclusions")
    response = topic.query("conclusions", params={})
    saved = topic.execution(response["executionId"])
except RuleHubError as exc:
    print(exc.status, exc.code, exc.request_id)
```

对于耗时的结论查询，请求头 `Prefer: respond-async` 将返回 HTTP 202 和任务状态的 `Location`。SDK 的 `topic.query("conclusions", params={}, respond_async=True)` 返回任务，重试同一次提交时可复用 `idempotency_key`。使用 `topic.job(job["jobId"])` 读取状态。状态为 `queued`、`running`、`succeeded` 或 `failed`。成功后用 `executionId` 重取结果。

执行回执的 `releaseEvidence.inputSha256` 标识此次调用的主题、服务、操作、实际执行版本和请求参数。同一版本和相同参数的同步、异步调用得到相同摘要。`sourceDataPolicy: queryTime` 表示执行读取当时的业务数据。`sourceDataPolicy: dailyCache` 表示复用了当天的结果，`queriedAt` 保留原查询时间。每次成功调用均有独立的执行 ID，按该 ID 重取可获得当时保存的结果。

主题配置的布尔值 `dailyCacheEnabled` 默认关闭。开启后，主题效果预览、样本、结论、处理后数据和明细页各自复用同一业务日内的成功结果。缓存按实际单元和规则版本、主题配置、归一化检索值、输出范围和当前调用身份与权限匹配，在 `Asia/Shanghai` 次日 00:00 到期。响应头 `X-RuleHub-Cache` 可为 `HIT`、`MISS` 或 `BYPASS`（缓存读取不可用），关闭时省略。命中的效果预览另返回原查询时间 `cachedAt`。查询失败、效果预览输入不完整及降级结果均不写入缓存。

### 规则发布与逐行判定

在规则配置的资源路径提交 `POST …/rule-configurations/{code}/execution-plan`，请求体为 `{"config": 当前规则配置}`。服务端从已绑定的分析单元加载数据集和字段，逐项返回 `datasets[].contract`、字段映射、执行步骤及通过的样例。调用方也可以通过 `POST …/rule-configurations/{code}/validate` 校验指定修订的已保存草稿，响应的 `executionPlan.datasets` 与草稿预检采用相同编译和授权检查。两个预检仅读取配置和元数据。明确引用的字段无法匹配或内建规则的验收样例失败时，返回 HTTP 422，并标明出错的数据集和规则位置。在规则配置页面点击「发布版本」会打开确认弹窗。用户可填写变更说明。确认后，页面调用一次 `POST …/rule-configurations/{code}/publish`，请求体携带指定修订、预期版本和变更说明，请求头携带幂等键。服务端完成配置、授权、编译和样例校验，Pi 编写的加工脚本须通过业务样例和授权样本试跑，全部通过后写入新版本。响应中 `version` 表示本次发布的版本，`currentVersion` 表示当前发布指针。

`row-decisions-v1` 支持以可见数值列的字段标识、别名或显示名比较定值，六种关系为小于、小于等于、大于、大于等于、等于和不等于。例如「当 可售天数 小于 7 时，标记为 库存风险」和「当 净收入 小于 0 时，剔除该行」。按权重从高到低执行，同权重保留草稿顺序。匹配剔除条件的记录从输出移除。其余记录对每个执行到的条件返回 `match`、`no_match` 或 `unknown`；空值为 `unknown` 并带有 `missing_value`。数值比较保持十进制精度。每条数值规则自动校验阈值上下、等值和空值，也可通过 `agentLogicRules[].testCases` 添加业务样例，例如 `{"input":"6.99","expected":"match"}`。单数据集自由文本超出内建执行能力时使用下述脚本契约。停用的规则不参与编译。业务侧的配置错误仍返回 HTTP 422，例如引用不存在的字段、验收样例与预期不一致，或提出缺少可核验条件的归因要求。

排序支持组合字段、每个字段独立的方向、自定义序列和结果数量限制。例如「按实际值降序，再按区域升序，只取前 10 条」「按状态自定义顺序 [高、中、低] 排序」。服务对全部匹配记录排序，等值保持源顺序，空值在升序和降序中都排在末尾。时间戳按实际时间比较。自定义序列中的值排在前面，未列出的非空值按自然顺序排列。一条指令含无效排序键时，整条排序指令进入执行提示。分组结果可以明确按 `row_count`、`amount_avg`、`amount_sum` 等结果列排序。`resultRowCount` 表示实际返回条数，`droppedRowCount` 计入规则剔除的行，取前 N 条独立计数。

命名公式支持四则运算、括号、十进制常数、字段别名或显示名。例如「销售额 = 单价 * 数量」及「比率 = 销售额 / 预算」。空操作数或零分母产生 `null`。按规则权重及草稿顺序声明依赖公式。`SHARE(value, partition...)` 返回当前值除以分区非空值合计的十进制比例。`MOVING_AVG(value, N, order, partition...)` 在每个分区按指定字段升序，取当前及前面共 N 行中的非空值计算均值。这两种窗口函数都在逐行筛选之后、展示排序及 Top N 之前执行。参与跨数据集合计时，逐行窗口按来源计算。若要在合并后的组间计算，请写「分组后 占比 = SHARE(amount_sum)」。多个汇总层级可写 `SHARE(amount_sum, grouping_level)` 计算同一层级内的占比。循环小数在写入计算结果列时四舍五入到六位小数。

预算类数据集不再使用专用模板。「统计前剔除负收入的退货记录，再按渠道汇总。」这类规则由 Pi 根据该数据集的字段编写加工脚本，「达标用绿色，未达标用红色」这类样式规则由结论阶段按样式要求展示。

分析单元已启用的原生条件—动作规则与派生字段也可独立发布。逐行契约将其冻结在 `plan.structured` 中，先执行原生逻辑和样式，再执行文本阈值步骤。对外服务重新核验计划所依赖的物理字段授权，并按公开列投影返回派生值、样式及命中规则。

**Agent 数据集脚本。** 每个数据集都先按授权投影检查字段与样本结构，再由 Pi 根据分析单元设计和本集适用的逻辑、样式规则编写脚本。简单筛选、排序、分组和仅保留原字段的投影也需要脚本。普通数据集预检返回 `datasets[].contract = "agent-analysis-v1"`。预算类数据集同样走此流程。平台原生编译器只作加速：阈值、公式、分组、组筛选等文字规则无法绑定到字段时（例如接口字段以文本传数值，或业务词不对应单一列），先尝试由 Pi 解析业务词，仍不成功则把该规则记为能力缺口交给 Pi 脚本实现，不再阻断预检、预览或发布。用户提供的业务样例未通过、结构化规则配置无效时仍返回错误。发布固定逐集验证过的脚本；已停用的 `oracle-budget-v1` 版本须重新发布。它可调用 `inspect_data` 排查字段类型、缺失值与数值文本，根据试跑反馈调整计划和脚本。新版本保存可分块的函数、虚构输入与独立预期输出、SHA-256 和试跑卡。发布前验证空输入、业务样例和不同分块边界的结果一致性。逐笔规则明确要求每笔一条时，同时校验样本与全量输出笔数。筛选规则可声明每笔至多一条。校验失败会把实际行数与预期粒度反馈给 Pi。

新脚本按 `({rows,state,offset,done}) => ({state,records})` 运行。整数、十进制数按字符串传递。普通块可输出已确定的逐行记录，完整排名、汇总或排序在最后一次 `done:true` 时输出。HTTP API 按登记游标取数，暂时性连接故障或 429、部分 5xx 等可重试当前页。数据库分批读取。扩展脚本从同一份授权输入重新播放，在分块失败时二分定位。一次请求可让 Pi 修正脚本，再从头执行并核对原发布用例。成功结果的 `processing` 给出 `batches`、`splits`、`repairs`、`effectiveScriptSha256`，`scriptSha256` 保留发布版本摘要。单次分块传输、沙箱资源、1 MiB 累计状态和查询期限仍有上限。不可修复的数据或契约错误会终止加工。旧版同步函数沿用整集执行和原有证据契约。

数据接口在 `records[].data` 返回各数据集的加工记录。结论接口可在 `sections[].unitConclusion` 和 `topicConclusion` 返回综合报告。单元数据不完整时，`sections[].unitConclusionStatus` 标明 `partial`、`missing` 或 `failed`。某个数据集因数据源或接口不可达、超时、登记与配置不符、发布脚本不可用或加工失败而无法读取时，结论接口跳过该数据集，在 `sections[].failedDatasets:[{datasetId,name,code,message}]` 说明原因，响应的 `complete` 为 `false` 且不写入当天缓存；其余单元和主题结论照常生成，主题结论注明相应限制。全部数据集都无法读取时返回第一个数据集的错误。取消请求、权限不足、参数无效和平台故障仍使整个请求失败。接口数据集分页读取时，若第一页之后的某页失败（上游非成功状态、连接中断或单页超时，且整体时限未用尽），结论接口保留已读完的各页继续加工，在 `sections[].partialDatasets:[{datasetId,name,pagesRead,rowCount,code,message}]` 说明读到第几页、已读多少条记录及失败原因，单元状态为 `partial`，单元备注和主题结论注明结论仅基于已读部分；响应的 `complete` 为 `false` 且不写入当天缓存，部分读取的加工结果也不写入数据集缓存。第一页失败、响应格式错误、游标异常或记录与登记结构不符仍按数据集失败处理。数据接口和规则接口不跳过数据集，也不接受部分读取。主题效果预览同样跳过失败的数据集，在 `unitConclusions[].failedDatasets` 和单元备注中说明。单元结论只硬性要求有标题、至少一条引用且每条引用指向实际存在的加工行；板块版式、表格行列、文字长度、样式路径和重复引用不合格时由平台规整（略过无内容板块、按表头补齐或截断行、截短过长文字、去除无效样式和重复引用），不再使结论失败。通用报告的 `method` 为 `processed-datasets`，`evidence[]` 中的 `sectionCode`、`datasetId`、`row` 和 `data` 定位所引用的加工行。大报告按各数据集独立行号分块扫描，再综合所有累计状态出结论。预算类数据集与 API、数据库数据集使用同一流程，可共同参与综合报告。

租户管理员通过 `GET /api/v1/admin/tenants/{tenant}/capability-gaps` 读取已登记的能力缺口，返回 `{items,kinds,total,capabilities}`。`items` 每项含 `kind`、`message`、`objectKind`、`objectCode`、`ruleId`、`field`、`instruction`、`datasetId`、`firstSeen`、`lastSeen` 和 `occurrences`。相同缺口在同一对象上重复出现时累加 `occurrences` 并更新 `lastSeen`。`capabilities` 列出平台内置的能力清单及各自的 `status`。

已发布的旧版逐行判定契约在数据中包含 `records[].data` 和 `records[].decisions`。结论包含 `conclusions[].evidence` 和 `conclusions[].decisions`。命中结构化样式时，结论可附 `style.row.highlight` 或按公开字段别名组织的 `style.cells[别名].highlight`，取值为 `info`、`warning` 或 `critical`。两类输出引用同一 `planSha256`。证据包含规则所用字段及已公开的可见排序键。每个判定给出规则标识、实际值、条件、阈值及命中标签。请求 `{"params":{},"sectionCode":"stock","datasetId":"mysql"}` 可仅读取一个数据集。省略两项时读取服务声明的完整范围。选择单个数据集时仍复核它的完整授权和全部匹配记录。

### 通过 MCP 使用主题服务

`sdk/mcp_server.py` 通过标准输入输出提供只读工具。用 Python 3.10 或以上的独立环境执行 `python -m pip install -r sdk/requirements-mcp.txt`。在 MCP 客户端中，将 `command` 设为环境的 Python 解释器绝对路径，`args` 设为包含 `sdk/mcp_server.py` 绝对路径的数组。通过该进程的环境设置 `RULEHUB_URL` 和 `RULEHUB_API_KEY`。凭据由适配器持有，工具参数无需传入凭据。

`discover_topics` 返回可访问主题和输出版本。用版本号调用 `get_contract`、`list_rules`、`read_rule` 和 `query_output`。`get_execution` 重取已经完成的执行。每次工具调用最多读取 256 KiB 的 HTTP 结果，超限请缩小范围或减少明细分页条数。协议回归可在同一 Python 环境运行 `python sdk/test_mcp.py`。[官方 MCP Python SDK](https://github.com/modelcontextprotocol/python-sdk)
