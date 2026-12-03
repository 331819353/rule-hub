# 规则管理平台

业务人员登记数据源、维护分析单元及规则，预览后发布。规则服务公开获准的分析单元配置，数据服务按分析主题中的单元顺序返回应用规则后的结果。管理端使用 React，业务后端使用 Go，平台数据保存于 PostgreSQL，AI 助手由独立 Pi Agent 运行。

## 用 Docker Compose 启动

安装 Docker 和 Compose 后，在仓库根目录运行以下命令。Compose 构建管理台、Go 服务和 Pi Agent，启动 PostgreSQL 和 Redis，并等待服务就绪。

```sh
docker compose up --build -d --wait
```

打开[本地管理台](http://127.0.0.1:8080)，或运行 `curl -fsS http://127.0.0.1:8080/healthz` 检查平台库连接。按需将 `.env.example` 复制为 `.env` 并填写配置。默认使用海尔 IAM 登录，调用模型的任务需要配置可从容器访问的模型服务。海尔 IAM 配置、合成样例登录和多实例端口见[本地 Compose 部署](docs/deployment-guide.md#本地-compose-部署)。

已有宿主机实例时，使用独立的 Compose 项目和备用端口启动，以保留原实例的数据和连接加密密钥。[多实例启动示例](docs/deployment-guide.md#本地-compose-部署)

## Agent 接入

在「规则配置」编写数值阈值规则，或在「分析单元 → 数据范围」配置首个数据集的结构化条件、动作与派生字段。「规则润色」展示整理后的规则和需要确认的冲突。在「效果预览」切换「数据」和「结论」可查看同一批样本的处理结果与分析结论。保存草稿后，点「发布版本」打开确认弹窗，可填写本次变更说明，也可留空。确认发布后，系统校验规则，预算规则还会用 Oracle 独立复算。校验通过后生成新版本，失败时弹窗显示具体异常。主题可以发布规则、数据和结论三种输出。

平台管理员在「API Key」为服务账号签发指定输出范围的凭据。Agent 可发现授权主题、读取 OpenAPI、固定版本查询或异步提交长任务。Python SDK 和可选的 MCP stdio 适配器在 [sdk](sdk) 中。[调用契约](docs/api-contract.md)

## 工作区助手：排查页面异常

在顶部智能助手中输入“这个页面为什么报错？”即可诊断当前工作区页面的可见接口错误。多个错误可按编号、错误码或请求 ID 选择。助手只读取状态码、错误码、字段路径和请求 ID，不读取连接凭据、字段值或原始响应正文，也不把这些诊断资料发送给模型。

对于标记为只读的列表、详情或分析单元预览，遇到 502、503、504 时可回复“确认”重新请求一次；保存、发布以及权限错误不会自动重试。若校验错误对应当前表单中的明确字段，可确认后直接定位到该输入项，由用户核对并修改。错误消失或页面切换后，旧请求不能重放。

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

本地管理台支持从预置结果表配置分析单元，再组合为分析主题。两者均可保存草稿、预览和发布。合成正式租户可发布规则服务和数据服务，并签发调用令牌。个人临时租户使用独立的工单样例范围，可以预览和内部发布。

数据源页管理数据库和 API 连接。租户管理员可在列表查看启用状态和最近测试结果，并按权限启用、停用、测试、编辑或删除来源。数据库类型支持 PostgreSQL、MySQL、StarRocks 和 Oracle。Oracle 的数据库字段填写服务名，可另填 Schema。改名可沿用已保存密码，更改数据库连接参数时须重新输入密码。

API 连接填写 Base URL，并选择「无鉴权」「令牌 / API Key（请求头）」或「海尔 IAM（用户授权）」。请求头模式手动填写凭据。Bearer 令牌使用 `Authorization` 请求头和 `Bearer` 前缀，API Key 可使用 `X-API-Key` 请求头并留空前缀。三种模式均可配置记录路径和公共请求头，例如 `{"Accept":"application/json"}`。

「海尔 IAM（用户授权）」由用户在独立标签页完成授权。平台在当前浏览器会话中暂存令牌，并用海尔账号信息接口验证该用户。数据源表单只需填写此接口的 Base URL，记录路径留空。平台退出或令牌过期后需重新授权。

普通 GET 接口可以直接粘贴带查询参数的完整 URL，也可以把问号后的内容填入「固定查询参数」。参数加密保存，连接测试、结果读取和分页都会使用。如果响应为 `{"rows":[...]}`，记录路径填 `$.rows`。可选的测试路径相对于 Base URL，留空时直接向 Base URL 发送 GET 请求。测试检查 HTTP 2xx，填写记录路径时还会检查对应值是否为 JSON 数组，例如 `data.records`，根数组填 `$`。

固定查询参数默认都可以关联统一参数，保存时无需逐个勾选。例如可直接关联 URL 参数 `year`。如果 `paramCollection` 是 `[{"name":"region","value":"华东"}]`，可关联 `paramCollection › 第 1 项 › value` 单独传入地区。分页游标与接口标识参数（如 `page`、`cursor`、`jspCode`）由平台保留，不出现在可绑定清单中。保存后，在分析单元的「统一参数」中选择参数和数据集，点「关联 API 入参」并选择字段。查询传值会应用到上游的每一页，省略可选参数或未映射时使用固定默认值。

接口数据源的数据集在分析单元中只提供「关联 API 入参」一种取数范围设置，不再显示筛选条件。平台在请求上游前写入参数值，不会对返回记录再做本地筛选，因此筛选条件对这类数据集无效，保存或提交都会被拒绝。需要缩小范围时，请改用接口的固定查询参数并在「统一参数」中关联。数据库数据源的数据集不受此限制，可同时使用筛选条件和字段关联。

### 规则能力与待补充清单

逻辑规则支持数值阈值（如「当 可售天数 小于 7 时，标记为 库存风险」）和单字段排序（如「按实际值从小到大排序」「按实际值降序排列」）。排序只改变记录与结论的输出顺序，不改变数值和判定结果。

对于平台暂时还无法编译或复算的表述，发布不再被拦截。该规则保留在配置中，其余规则照常参与执行，本次发布仍写入新版本。规则未生效时页面照常给出数据和结论，效果预览顶部逐条说明哪条规则未生效及原因，不会因为一条规则没跑而变成空表。平台把这类请求登记为能力缺口，租户管理员可通过 `GET /api/v1/admin/tenants/{tenantId}/capability-gaps` 统一查看，每项含缺口类型、原始指令、所属对象、规则位置以及首次和最近出现时间。补充新能力后，等待该能力的规则会直接生效。引用不存在的字段、验收样例不符这类业务配置错误仍会在校验和发布时返回 422。

规则里的字段可以写业务说法。平台会把「实际值」「目标」「完成率」这类描述对应到结果表的真实列（如 `nlSj`、`nlMb`、`nlWcl`）；当同时存在年累计、月度、当日多个期间时，默认取年累计，并在提示里写明选中了哪一列。需要其它期间时直接写「按当日实际排序」或写明列别名即可。

### 从已保存连接到分析单元发布

1. 使用预置的工单结果表，或在「数据源」填写数据库或 API 的连接信息并测试。
2. 连接测试通过后，平台自动为 API 连接生成结果表：调用一次接口，识别返回数据的位置、字段类型和稳定排序键后完成登记，无需手填字段或排序键，保存新连接时也会自动生成。测试响应里的 `generatedTableId` 指明新建的结果表。数据库连接在结果表登记页从目录选择表和稳定键。
3. 在结果表详情为当前成员配置可计算、可返回的字段。按组织登记的表还要选择授权组织。
4. 在分析单元的「数据范围」添加数据集并选择该结果表，配置筛选条件和规则，再试跑、保存和发布。应用效果每次预览一个数据集，并复查当前授权。

结果读取支持 PostgreSQL、Oracle、MySQL、StarRocks 和 HTTP API。规则加工数据与结论服务分批处理全部匹配记录，数据库可下推的授权和筛选条件在源端执行。HTTP API 通过已批准的 GET 端点读取 JSON 记录并跟随游标，按登记字段和组织权限校验。明细数据服务可选择「沿用主题检索参数，提供明细查询」，供调用方使用单值、清单、区间、时间戳和空值条件。[接口约定](docs/api-contract.md#结果表和-api-结果登记)

分析单元新建时由平台生成编码。设计思路支持直接编辑 Markdown，也可导入最多 256 KiB 的 UTF-8 `.md`、`.markdown` 或 `.txt` 文件。每个分析单元可添加多个数据集，分别配置结果表及筛选条件。在「规则配置」分别编写逻辑规则与样式规则，并通过列表顺序调整各组的优先级。规则服务可以选择要公开的规则。

分析单元列表支持名称与业务描述搜索，并可同时按多个标签精确筛选。部署配置 `RULEHUB_EMBEDDING_URL`（完整的 OpenAI 兼容嵌入接口地址）、`RULEHUB_EMBEDDING_MODEL` 及按需提供的 `RULEHUB_EMBEDDING_API_KEY` 后，会通过 PostgreSQL pgvector 补充业务描述的语义匹配。未配置或语义检索暂不可用时，仍可使用关键词和标签筛选。

分析主题包含名称、描述与 Markdown 设计思路。可像分析单元一样将 UTF-8 Markdown 或文本文件的正文直接导入编辑框。在「单元配置」内点击「添加单元」引用已发布的分析单元，并拖动调整顺序。「效果预览」打开时用默认参数和固定条件取样，修改参数后自动更新结果。在「对外输出」勾选要随主题发布的「规则」「结论」「数据」。

租户管理员可在主题的「接口文档」查看当前已发布接口的请求参数、请求示例、返回字段及数据集，并生成或撤销分享链接。链接可直接打开文档，实际接口调用使用已获订阅授权的调用方令牌。

数据库连接测试、结果表登记、读取和发布校验都使用数据源中填写的主机和端口。远程 PostgreSQL、MySQL 和 StarRocks 连接校验服务器证书和主机名。Oracle 可按监听器选择 TCP 或 TCPS。默认对远程地址使用 TCPS，对回环地址使用 TCP。TCPS 会校验证书和主机名。普通 API 数据源使用填写的 HTTPS Base URL，本地模式也可连接回环 HTTP 服务。添加业务地址后可直接测试，无需逐个修改部署配置。数据库密码、API 令牌和公共请求头在平台库中加密保存。密钥默认保存在本机用户配置目录，也可通过 `RULEHUB_CONNECTION_KEY_FILE` 指定。

### 在宿主机运行和测试

在项目根目录仅启动容器中的数据依赖，并在宿主机构建管理台。

```sh
docker compose up -d --wait postgres redis
npm ci --prefix frontend
npm run build --prefix frontend
```

以下连接串对应 Compose 中的本地开发账号。Go 默认仅监听回环地址。

```sh
export RULEHUB_LOCAL_MODE=1
export RULEHUB_DATABASE_URL='postgres://rulehub:rulehub-local@127.0.0.1:55432/rulehub?sslmode=disable'
export RULEHUB_TICKET_DETAILS_URL='postgres://ticket_details_reader:ticket-details-local@127.0.0.1:55432/rulehub_ticket_details?sslmode=disable'
export RULEHUB_TICKET_DAILY_URL='postgres://ticket_daily_reader:ticket-daily-local@127.0.0.1:55432/rulehub_ticket_daily?sslmode=disable'
go run ./cmd/rulehub
```

打开[本地管理台](http://127.0.0.1:8080)，登录后可使用预置的工单结果表配置分析单元。

宿主机运行时可通过 `HAIER_IAM_CLIENT_SECRET_FILE` 指定仅当前用户可读的海尔 IAM 密钥文件，或注入 `HAIER_IAM_CLIENT_SECRET`。其余登录参数见[本地 Compose 部署](docs/deployment-guide.md#本地-compose-部署)。运行工单冒烟时，使用 `go run -tags rulehub_testlogin ./cmd/rulehub` 启动仅含合成数据的隔离实例，并省略海尔 IAM 配置。冒烟脚本每次创建带独立后缀的合成工单配置。

```sh
go test ./...
python3 scripts/smoke.py
```

使用 Go、Python 3 和本地 Docker 可运行五源端到端回归。

```sh
python3 scripts/smoke_five_sources.py
```

脚本启动四种数据库和一个分页 HTTP 测试服务，在独立实例内发布同一个五章节主题，通过同一个调用方验证参数、权限与续页。容器使用固定镜像版本并在退出时自动清理。覆盖范围见[五源端到端回归](docs/test-plan.md#五源端到端回归)。

统一参数的前端回归使用 Playwright、临时 Rule Hub 和 PostgreSQL。安装前端依赖及 Chromium 后，从仓库根目录运行。

```sh
npm ci --prefix frontend
npm exec --prefix frontend -- playwright install chromium
npm run test:e2e --prefix frontend
```

测试通过页面配置并发布同一个分析单元，再调用发布版本。覆盖日期、时间戳、文本原值与按值映射、数字和布尔等价输入。[前端回归说明](docs/test-plan.md#统一参数前端发布回归)

分析单元、分析主题、服务和调用方支持生命周期管理。删除分析单元、分析主题或服务前会检查仍有引用的对象。「平台管理」按当前工作区权限显示调用方、版本、成员和日志。成员页可邀请本地测试账号并维护权限，日志页可按请求 ID 查找调用或审计记录。平台管理员还可在「租户与账号」管理租户生命周期、补设管理员和启停账号。

规则配置和分析主题通过各自的 Pi Agent 生成效果预览。[Pi Agent 配置](docs/deployment-guide.md#规则与分析任务使用的-pi-agent-服务)

## 本地 Oracle 经营分析样例

使用新的平台 PostgreSQL 数据库启动，并省略 `RULEHUB_TICKET_DETAILS_URL` 和 `RULEHUB_TICKET_DAILY_URL`，首次登录会创建空白的本地项目。Oracle 数据库可通过回环连接登记结果表。连接表单的「数据库」填写 Oracle 服务名，使用与登录账号不同的只读业务模式时填写 Schema。

在 Oracle PDB 中设置结果表所属的 `CURRENT_SCHEMA` 后运行 [样例 SQL](scripts/oracle-operations.sql)。脚本生成 2026-09-01 至 2026-11-28 的合成数据。每张表以 `ORGANIZATION_ID` 作为组织范围字段，样值为 `EAST`、`SOUTH`、`NORTH`、`WEST`。

| 结果表 | 粒度与用途 |
| --- | --- |
| `OP_SALES_DETAIL_WIDE` | 日 × 组织 × 渠道 × 品类，包含订单数、退货、收入、成本、毛利和预算差额 |
| `OP_DAILY_KPI_WIDE` | 日 × 组织 × 渠道，适合查看每日趋势 |
| `OP_MONTHLY_TARGET_WIDE` | 月 × 组织 × 渠道，含覆盖天数和截至日期，适合比较预算达成率 |

从「数据源」测试并保存只读 Oracle 连接，再登记结果表和给当前成员授权。可用 `ATTAINMENT_PCT < 90` 测试筛选，或用 `BUDGET_GAP < 0` 测试警示规则。预算与实际使用相同的覆盖日期，月度毛利率和达成率由汇总金额重算。
