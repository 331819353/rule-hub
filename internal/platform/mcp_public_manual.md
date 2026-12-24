# Rule Hub MCP 使用说明书

通过本服务可以调用已授权的三类对象：

| 类别 `kind` | 对象 | 可用的 `output` |
| --- | --- | --- |
| `dataset` | 数据集 | `data` 数据 |
| `unit` | 分析单元 | `data` 加工后的数据、`charts` 图形卡片、`conclusions` 结论 |
| `topic` | 分析主题（由多个单元组成） | `data`、`charts`、`conclusions` |

发行版可能只开放其中几种，以 `list_objects` 返回的 `outputs` 为准。所有工具只读，不会修改平台中的内容。

## 认证

每次请求携带 Haier token：`Authorization: Bearer <Haier token>`，也可以使用请求头 `Access-Token`。平台向海尔 IAM 核对账号，并在调用记录中保存。返回 401 表示 token 无效或已过期，重新获取后更新客户端配置即可。

## 使用步骤

1. `list_objects`：查看当前授权可用的对象。
2. `describe_objects`：查看要调用的对象有哪些参数。各对象的参数互不相同。
3. `query_objects`：一次提交一个或多个调用，每一项填写自己的 `params`。
4. `get_results`：取回仍在处理的结论，或翻页读取数据。

## 多个对象分别传参

`query_objects` 的 `calls` 每一项都是独立的调用：

- `params` 只作用于所在的一项，不会带到其他对象。需要相同条件时，在每一项中分别填写，名称以各对象自己的参数为准。
- 同一对象可以出现多次，用不同参数作比较。用 `id` 区分各项，返回时原样带回。
- 一次最多 {{maxCalls}} 项。结果按提交顺序返回，某一项失败不影响其他项，只需改正并重新提交失败的那一项。

{{example}}

## 参数格式

| 参数类型 | 写法 |
| --- | --- |
| 文字、数值、布尔 | `"华东"`、`100`、`true`。小数可写成字符串以保持精度 |
| 日期 | 按 `inputFormat`，一般为 `"2026-01-31"` |
| `shape: list` 清单 | `["华东", "华南"]` |
| `shape: range` 区间 | `{"min": "2026-01-01", "max": "2026-01-31"}` |
| `shape: filter` 筛选 | 单个值为等于，数组为任一匹配，`{"min", "max", "exclusiveMin", "exclusiveMax"}` 为区间，后两项为 `true` 时不含端点 |

- `required` 为 `true` 的参数必须填写。其余参数省略时使用默认值，不要传 `null`。
- 没有列出的参数会被拒绝。
- 分析主题的参数带有 `sectionCodes` 时，只作用于这些章节。用 `sectionCode` 可以只调用一个章节。

## 返回内容

每一项有自己的 `status`：

- `succeeded`：内容在 `result` 中。
- `running`：仍在处理。用返回的 `jobId` 调用 `get_results`，不要重新提交。
- `failed`：`error` 说明原因，`hint` 说明怎样改正。向管理员反馈时附上 `requestId`。

各种 `output` 的 `result`：

- `data`：`datasets[]` 是数据集合，含列定义 `columns`、本页 `rows` 与总行数 `total`。数值以字符串返回以保持精度，计算前先转换。
- `charts`：`charts[]` 是图形卡片，含标题、类目 `categories` 与系列 `series`。需要嵌入网页时设置 `includeHtml: true`。
- `conclusions`：`title` 与 `sections` 是已核对的结论。引用时保留原有的数字与单位，不要自行改写或推算。

## 翻页

每页默认 {{pageSize}} 行，最多 {{maxPageSize}} 行。`totalPages` 大于 1 时，用结果中的 `executionId` 和 `resultId` 读取其他页：

```json
{"items": [{"kind": "dataset", "code": "对象编码", "executionId": "run_…", "resultId": "data", "page": 2}]}
```

翻页读取的是同一份已保存的数据，保存 24 小时。重新调用 `query_objects` 会读取最新数据。

## 耗时较长的调用

- 结论需要撰写与核对，可能要几分钟，始终在后台执行。`query_objects` 默认等待 {{wait}} 秒，`waitSeconds` 可设为 0 到 {{maxWait}}。
- 数据与图形卡片默认直接返回。数据量大或曾经超时的对象，对该项设置 `async: true`。

## 常见错误

| 错误码 | 原因与处理 |
| --- | --- |
| `INVALID_PARAMETERS` | 参数名称、类型或格式不对，或缺少必填参数。用 `describe_objects` 核对 |
| `FORBIDDEN` | 没有该对象的授权，请管理员在 MCP 使用的 API Key 中增加 |
| `OUTPUT_TYPE_UNAVAILABLE` | 发行版没有开放这种 `output` |
| `RESULT_TOO_LARGE` | 匹配的数据过多，增加筛选参数。平台不会返回截断的数据 |
| `RATE_LIMITED`、`CONCURRENCY_LIMITED`、`QUEUE_LIMITED` | 调用过于频繁或同时进行的过多，稍后再试，一次少提交几项 |

## 当前授权可用的对象

{{objects}}
