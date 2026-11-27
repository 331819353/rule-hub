# 规则管理平台对外接口契约

本契约定义首期对外调用。示例中的规则服务为 `ticket_rules`，数据服务为 `ticket_data`，分析主题为 `ticket_ops`。服务标识、场景标识和主题标识由管理端发布配置确定。

## 通用约定

- 路径以 `/api/v1` 开头。调用者通过 `Authorization: Bearer <access_token>` 提供服务访问令牌。POST 请求使用 `application/json`。
- 接口从已认证的服务调用身份确定租户，在该租户内解析服务、场景、主题及版本。同一编码可以用于不同租户。请求参数用于业务数据过滤，游标只能在原租户和原调用身份下继续使用。[租户与用户管理](tenant-and-user-management.md#数据会话与服务隔离)
- 每个接口均可通过查询参数 `serviceVersion` 指定获授权且仍可用的服务发布版本。初始请求缺省时使用当前版本，持游标翻页时缺省则沿用游标绑定的版本。
- 成功返回 HTTP `200`，JSON 包含 `requestId` 及 `serviceVersion`。调用方可用请求 ID 查询日志。
- 公开业务日期使用 `YYYY-MM-DD`。含时区的时间值用带偏移的字符串表示。参数类型由服务声明，错误类型、未知参数和显式 `null` 均返回校验错误。

## 检索可访问的场景

`GET /api/v1/rule-services/{serviceCode}/scenes`

| 查询参数 | 含义 |
| --- | --- |
| `sceneCode` | 按场景编码精确匹配，可选 |
| `name` | 按场景名称包含匹配，可选 |
| `tag` | 按标签精确匹配，可选 |
| `limit` | 每页记录数，默认 20，范围 1 至 100 |
| `cursor` | 可选，上一页返回的游标 |

同时传入多个检索条件时取交集。结果按场景编码升序排列。翻页沿用原检索条件和页大小。`nextCursor` 为 `null` 表示结果已读尽。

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

## 读取场景规则

`POST /api/v1/rule-services/{serviceCode}/scenes/{sceneCode}/rules`

发送 `{}` 即可读取场景展示配置、可公开的已启用逻辑和样式规则，以及该场景支持的参数声明。发送 `params` 对象时，服务额外按场景绑定校验并规范化参数，返回 `appliedParams`。传入空对象时仍执行必填和默认值校验。该接口基于发布配置解析参数适用性，主题查数接口负责实际的数据查询。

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

## 按分析主题查询数据

`POST /api/v1/data-services/{serviceCode}/topics/{topicCode}/query`

| 请求字段 | 含义 |
| --- | --- |
| `params` | 按数据服务契约传入业务过滤参数。工单示例要求提交 `region`、`startDate` 和 `endDateExclusive`，分别表示地区、包含的起始日和排除的结束日 |
| `page.limit` | 初次查询时每个章节的最大返回行数，默认 50，范围 1 至 200 |
| `page.sectionCode` | 可选，指定单个章节。提供 `cursor` 时必填 |
| `page.cursor` | 可选，指定章节的下一页游标。同一游标沿用原页大小 |

初次请求可省略 `page`，服务按主题顺序返回所有章节，每个章节各有一页。指定 `sectionCode` 可单独读取一个章节。每行包含公开字段 `data` 和样式 `style`，无匹配时样式为 `{}`。样式可包含 `row`，或按公开字段名组织的 `cells`。空结果的章节返回 `rows: []`。存在待处理候选行时可能出现带游标的空页，页面是否结束以 `nextCursor` 是否为 `null` 为准。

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

下次请求携带等价的业务参数和目标章节的游标。此示例只读取 `details` 的下一页。分页期间各次查询的数据时点可能不同，`queriedAt` 记录该次请求开始查询的时间。

```json
{
  "params": {"region": "east", "startDate": "2026-11-01", "endDateExclusive": "2026-11-08"},
  "page": {"sectionCode": "details", "cursor": "opaque-list-page-2"}
}
```

## 错误处理

| HTTP 状态 | `error.code` | 含义 |
| --- | --- | --- |
| `400` | `INVALID_PARAMETERS` | 缺少必填项，参数类型、范围或格式不合规，存在未知字段，或日期区间无效 |
| `400` | `INVALID_CURSOR` | 游标格式无效或完整性校验失败 |
| `401` | `UNAUTHENTICATED` | 令牌缺失、无效或过期 |
| `403` | `FORBIDDEN` | 调用身份已停用、所属租户已冻结，或当前调用方缺少服务或数据授权 |
| `404` | `RESOURCE_NOT_FOUND` | 服务、目标或指定版本在该租户的服务范围内不可用，包括服务停用或版本下线 |
| `409` | `CONFIGURATION_UNAVAILABLE` | 发布配置依赖的源表停用、字段变更或数据映射失效 |
| `409` | `CURSOR_MISMATCH` | 游标与租户、调用身份、参数、章节、指定版本或页大小不符 |
| `410` | `CURSOR_EXPIRED` | 游标已过期或绑定版本已退出保留期，应重新发起首屏查询 |
| `429` | `RATE_LIMITED` | 超出服务调用限额 |
| `503` | `SOURCE_UNAVAILABLE` | 数据源连接失败或暂时不可用 |
| `504` | `SOURCE_TIMEOUT` | 数据查询超时 |

一个请求中的任一章节执行失败时，服务返回该次请求的错误。业务参数错误可在 `error.field` 标明字段路径，章节错误可在 `error.sectionCode` 标明受影响章节。缺少 `region` 的响应示例见下方。

```json
{
  "requestId": "req-data-02",
  "error": {"code": "INVALID_PARAMETERS", "message": "缺少必填参数 region", "field": "params.region"}
}
```
