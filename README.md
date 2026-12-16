# 业务分析管理平台

业务人员在管理台选择授权数据集，配置分析单元和规则，编排主题后通过结论接口交付结果。管理台由 React 实现，Go 服务负责权限、版本、数据读取和计算，Pi 负责现有分析链路中的模型调用。

## 规则编制与主题执行

- [改造计划和本机验证记录](docs/rule-sql-compilation-refactor.md)覆盖配置、试算、发布、对外调用和版本回切。
- 业务人员在发布前先核对公式、范围和例外，再核对实际授权数据的试算结果。两路独立提案不可互看。Go 负责生成只读语句、核验覆盖和计算结果，服务器只冻结通过验证的版本。
- 直接组装与固定模板无需运行时模型。智慧综合最多一次，深度分析用两路独立筛选，重要分歧才允许一次复核。所有版本共用结论接口，原有历史版本保留。
- HTTP API 连接器可在「新增数据源」选择。当前未授权外部端点，连接测试、保存和取数均受后端限制。现有业务数据库为共用 Oracle、MySQL、StarRocks。

## 用 Podman Compose 启动

Compose 只管理 `rulehub` 和 `pi`。PostgreSQL 和 Redis 由外部独立运行。连接参数在项目根目录的 `.env` 配置，参见 [.env.example](.env.example)。本机使用已有的 `mock-data` 网络、PostgreSQL 17 的 `mock_data` 数据库和 Redis 7.4 的 DB 0。通过安全环境提供 `RULEHUB_DB_PASSWORD` 和 `RULEHUB_REDIS_PASSWORD`，Compose 将其挂载为只读 secret。本机在 `.env` 通过 `RULEHUB_CREDENTIALS_ENV` 指向已有凭据文件，网络和外部凭据名称映射保留在本机覆盖文件中。

保留原有启动流程。Rule Hub 在 `RULEHUB_DB_SCHEMA` 指定的项目 Schema 内自动建表、建索引并执行升级。本机设为 `rulehub`。外部数据库须已提供该 Schema 和 `public.vector` 扩展。先确认外接盘 SBHui、Podman 和外部服务可用。

```sh
podman image ls
scripts/rulehub-compose config --services
scripts/rulehub-compose build pi rulehub
scripts/rulehub-compose up -d --no-deps --no-build --wait pi rulehub
curl -fsS http://127.0.0.1:18080/healthz
```

本机管理台使用 [18080 端口](http://127.0.0.1:18080)，其他部署以 `RULEHUB_HTTP_PORT` 为准，默认 8080。保留既有连接密钥、Pi 令牌及停用的专属 PostgreSQL 卷。不要清理旧容器或重新创建数据库。详见[部署说明](docs/deployment-guide.md)。

## 配置、发布与 Agent 接入

1. 在资产管理中登记共用 Oracle、MySQL 或 StarRocks 连接，选择授权数据集，定义分析单元及参数。
2. 在规则配置中设置全局、专属及排除规则。保存后选择「发布版本」和「编制计算方案」，核对计算方式后试算，确认结果再发布。调整草稿、授权或来源后重新核对。
3. 在分析主题中组合已发布规则，选择模式和预算，核对章节版本及输出。纯分析单元在新模式下仅按授权范围统计记录数。已编制预览固定使用发布版本。需要业务指标时选择对应的规则配置。
4. **外部调用与 SDK**：平台管理员在「API Key」按已发布分析主题签发**长期有效**的换票凭据（`username` + `password`，支持随时在线编辑名称与增删授权主题而无需重置密码，获授主题即自动放行关联底层数据集；也支持随时重置密码或撤销）。外部业务方先调用 `POST /api/v1/auth/token` 换取短时票据（`accessToken: "rht_..."`，默认 3600 秒有效），携带 `Authorization: Bearer <accessToken>` 发现授权主题、读取结论 OpenAPI 契约、调用 `POST /api/v1/topics/{topicCode}/conclusions` 通过 **SSE（`text/event-stream`）** 仅接收纯净结论事件，或通过 `Prefer: respond-async` 异步提交长任务并按 `executionId` 取回纯净结论（`{"title","sections"}`）。Python SDK 和只读 MCP stdio 适配器位于 [sdk](sdk)。[调用契约](docs/api-contract.md)

## 项目文档

| 文档 | 内容 |
| --- | --- |
| [需求文档](docs/product-requirements.md) | 业务目标、R1–R11、首期范围、已确认决策及待决事项 |
| [产品设计文档](docs/product-design.md) | 管理台、租户与权限、分析单元/规则配置/分析主题编辑预览及版本管理 |
| [项目架构文档](docs/project-architecture.md) | 系统能力底座、双域 Skills/MCP/Service、全局统一 Pi Agent 及故障边界 |
| [技术开发文档](docs/development-guide.md) | 数据模型、统一结果表连接器、固定 LLM 润色、MCP 工具与并发发布语义 |
| [接口文档](docs/api-contract.md) | 管理端、对外结论服务、内部 MCP JSON-RPC 与统一 Pi Agent 接口契约 |
| [测试文档](docs/test-plan.md) | 工单样本、连接器验收矩阵、回归脚本与验收口径 |
| [部署文档](docs/deployment-guide.md) | 单机容器拓扑、环境变量（含润色模型回退与内部地址）、迁移及恢复 |

## 试点验收

下列命令只用于本机测试登录和指定的共享实例。先确认 `mock-oracle` 在现有网络中可用。初始化脚本只处理 `MOCK_APP.RULEHUB_V3_*` 专属表，核对归属与行数，不清理既有业务数据。首次登记试点连接前通过安全环境注入 `RULEHUB_ORACLE_PASSWORD`、`RULEHUB_MYSQL_PASSWORD` 和 `RULEHUB_STARROCKS_PASSWORD`。首次验收会登记试点连接和两个本机测试版本，不签发对外访问凭据。可选的交付验收会临时签发并撤销仅限本机验收主题的凭据。

```sh
scripts/check-rulehub
python3 -B scripts/seed_rulehub_pilots.py --apply
python3 -B scripts/smoke_rulehub_review.py
python3 -B scripts/smoke_compiled.py --count 20
python3 -B scripts/seed_rulehub_metrics.py --apply
python3 -B scripts/smoke_cross_source.py
python3 -B scripts/verify_rulehub_switch.py

# 已有三组本机验收版本时可直接从这里复跑，无须加载种子数据
python3 -B scripts/smoke_five_sources.py
python3 -B scripts/smoke_parameter_editor.py
# 下列两项调用现有模型，退出时清理本次创建的验收对象
python3 -B scripts/smoke_rule_plans.py
python3 -B scripts/smoke_rule_polish_save.py
RULEHUB_E2E_BROWSER_CHANNEL=chrome RULEHUB_E2E_BASE_URL=http://127.0.0.1:18080 npm run test:e2e --prefix frontend
```

验收范围、复跑前提和暂未迁移的用例见[测试说明](docs/test-plan.md)。更改试点规则、筛选或参数后，固定试算模板自动退出，通用口径核对继续生效。
