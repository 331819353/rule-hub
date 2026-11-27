# 规则管理平台

业务人员登记数据源、维护场景及规则，预览后发布。规则服务公开获准的场景配置，数据服务按主题章节返回应用规则后的结果。管理端使用 React，业务后端使用 Go，平台数据保存于 PostgreSQL，AI 助手由独立 Pi Agent 运行。

## 项目文档

| 文档 | 内容 |
| --- | --- |
| [需求文档](docs/product-requirements.md) | 业务目标、R1–R11、首期范围、已确认决策及待决事项 |
| [产品设计文档](docs/product-design.md) | 管理台、租户和权限、编辑预览、版本发布及助手交互 |
| [项目架构文档](docs/project-architecture.md) | 技术栈、系统边界、状态归属、数据执行及故障范围 |
| [技术开发文档](docs/development-guide.md) | 实现顺序、数据模型、统一结果表连接器、规则和并发语义 |
| [接口文档](docs/api-contract.md) | 管理端、对外服务、助手事件及内部工具接口 |
| [测试文档](docs/test-plan.md) | 工单样本、连接器验收矩阵、R1–R11 用例及证据要求 |
| [部署文档](docs/deployment-guide.md) | 单机容器拓扑、环境配置、迁移、发布及恢复 |

## 本地工单闭环

本地管理台支持从预置结果表编排场景和主题，保存草稿、预览和发布。合成正式租户可发布规则服务和数据服务，并签发调用令牌。个人临时租户使用独立的工单样例范围，可以预览和内部发布。

数据源页管理数据库和 API 连接。租户管理员可在列表查看启用状态和最近测试结果，并按权限启用、停用、测试、编辑或删除来源。数据库类型支持 PostgreSQL、MySQL、StarRocks 和 Oracle。Oracle 的数据库字段填写服务名，可另填 Schema。改名可沿用已保存密码，更改数据库连接参数时须重新输入密码。

API 连接填写 Base URL，并选择「无鉴权」「令牌 / API Key（请求头）」或「海尔 IAM（用户授权）」。请求头模式手动填写凭据。Bearer 令牌使用 `Authorization` 请求头和 `Bearer` 前缀，API Key 可使用 `X-API-Key` 请求头并留空前缀。三种模式均可配置记录路径和公共请求头，例如 `{"Accept":"application/json"}`。

「海尔 IAM（用户授权）」由用户在独立标签页完成授权。平台在当前浏览器会话中暂存令牌，并用海尔账号信息接口验证该用户。数据源表单只需填写此接口的 Base URL，记录路径留空。平台退出或令牌过期后需重新授权。

可选的测试路径相对于 Base URL，留空时直接向 Base URL 发送 GET 请求。测试检查 HTTP 2xx，填写记录路径时还会检查对应值是否为 JSON 数组，例如 `data.records`，根数组填 `$`。

### 从已保存连接到场景发布

1. 在数据源保存本地 PostgreSQL 的只读连接并测试。Compose 中的 `rulehub_ticket_details` 和 `rulehub_ticket_daily` 可以用来验证。
2. 打开结果表登记页 `/workspaces/{tenantId}/result-tables`，选择该连接及数据库表，确认字段和组织范围。平台从数据库读取主键或非空唯一键。
3. 在结果表详情为当前成员配置可计算、可返回的字段。按组织登记的表还要选择授权组织。
4. 在规则场景的「数据范围」添加数据集并选择该结果表，配置筛选条件和规则，再试跑、保存和发布。应用效果每次预览一个数据集，并复查当前授权。

本地实现通过已保存连接使用只读事务，每次查询最多读取 10,000 行授权范围内的数据。原有工单结果表也可继续选择。真实环境连接及结果表准入按联调节点确认。

规则场景新建时由平台生成编码。分析思路支持直接编辑 Markdown，也可导入最多 256 KiB 的 UTF-8 `.md`、`.markdown` 或 `.txt` 文件。每个场景可添加多个数据集，分别配置结果表及筛选条件。逻辑规则与样式规则可填写指令和处理前后示例，并在规则服务中选择要公开的规则。

规则场景列表支持名称与业务描述搜索，并可同时按多个标签精确筛选。部署配置 `RULEHUB_EMBEDDING_URL`（完整的 OpenAI 兼容嵌入接口地址）、`RULEHUB_EMBEDDING_MODEL` 及按需提供的 `RULEHUB_EMBEDDING_API_KEY` 后，会通过 PostgreSQL pgvector 补充业务描述的语义匹配。未配置或语义检索暂不可用时，仍可使用关键词和标签筛选。

数据库测试默认允许回环地址。其他数据库测试目标由 `RULEHUB_DATABASE_TARGETS` 以逗号分隔的 `host:port` 列出，使用数据库 TLS 验证。API 测试目标由 `RULEHUB_ALLOWED_API_ORIGINS` 以逗号分隔的源地址列出，例如 `https://api.example.com,http://127.0.0.1:9000`，仅回环允许 HTTP。数据库密码、API 令牌和公共请求头在平台库中加密保存。密钥默认保存在本机用户配置目录，也可通过 `RULEHUB_CONNECTION_KEY_FILE` 指定。

在项目根目录启动依赖，并构建管理台和 Go 服务。

```sh
docker compose up -d --wait
npm ci --prefix frontend
npm run build --prefix frontend
```

以下连接串对应 Compose 中的本地开发账号。Go 仅监听回环地址。

```sh
export RULEHUB_LOCAL_MODE=1
export RULEHUB_DATABASE_URL='postgres://rulehub:rulehub-local@127.0.0.1:55432/rulehub?sslmode=disable'
export RULEHUB_TICKET_DETAILS_URL='postgres://ticket_details_reader:ticket-details-local@127.0.0.1:55432/rulehub_ticket_details?sslmode=disable'
export RULEHUB_TICKET_DAILY_URL='postgres://ticket_daily_reader:ticket-daily-local@127.0.0.1:55432/rulehub_ticket_daily?sslmode=disable'
go run ./cmd/rulehub
```

打开[本地管理台](http://127.0.0.1:8080)，登录后从数据源进入工单场景。另开一个终端可运行以下检查。冒烟脚本每次创建带独立后缀的合成工单配置。

海尔 IAM 联调需配置 `HAIER_IAM_HOST`、`HAIER_IAM_CLIENT_ID`，并通过 `HAIER_IAM_CLIENT_SECRET_FILE` 指定仅本机用户可读的密钥文件，或由部署环境注入 `HAIER_IAM_CLIENT_SECRET`。`HAIER_IAM_REDIRECT_URI` 必须与 IAM 应用登记一致，路径为 `/idp/callback`，默认使用当前本机端口。`HAIER_IAM_ACCOUNT_PATH` 默认使用账号响应 `data` 下的 `userName`。未配置时仍可保存海尔 IAM 数据源。

```sh
go test ./...
python3 scripts/smoke.py
```

场景、主题、服务、调用方支持管理生命周期。删除场景、主题或服务前会检查仍有引用的对象。成员页面可邀请本地测试账号，并维护对象及结果表权限。平台管理页面提供租户生命周期、补设管理员和账号启停。日志页面可按请求 ID 查找调用或审计记录。

本地运行使用 PostgreSQL 工单样例和本地登录替身。配置页的 AI 助手以固定工单规则验证建议、试跑和应用到表单。对应真实来源、企业 IAM、内网模型的接入信息与上线指标，按[需求文档列出的确认节点](docs/product-requirements.md#待决事项)核对。
