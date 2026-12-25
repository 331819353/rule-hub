# 业务分析管理平台

业务人员在管理台选择授权数据集，配置分析单元和规则，编排主题后通过结论接口交付结果。管理台由 React 实现，Go 服务负责权限、版本、数据读取和计算，Pi 负责现有分析链路中的模型调用。

## 规则编制与主题执行

- 数据中心的完整改造计划和验收清单见[附录 B](docs/rule-sql-compilation-refactor.md#附錄-b-數據中心整合改造計畫)。数据库按需加载表或视图并建立基础数据集。普通 HTTP API 识别记录后会自动建立基础数据集，可从来源详情直接查看。两类来源都可以继续建立过滤数据集。需要分组、计算或排名时，用「数据加工」试算并发布加工结果。
- [附录 C 的 SQL 功能对照与 API 验收](docs/rule-sql-compilation-refactor.md#附錄-c-唯讀-sql-功能對照與-api-驗收)列出 74 个内置方法的覆盖范围和边界。使用[多列运算、关联与窗口](docs/api-contract.md#多列运算关联与窗口)处理跨页数据，可在「可视化编排」试算并发布。
- [附录 D 的大规模取数和执行计划](docs/rule-sql-compilation-refactor.md#附錄-d-大型-api-分頁與流式計算改造計畫)说明分页、完整性和资源限制。大查询可在「数据加工」选择「后台试算」，查看进度并取消。实际配置见[分页契约](docs/api-contract.md#大规模-api-分页及完整性)。
- [附录 E 的服务参数和上游 API 传参](docs/rule-sql-compilation-refactor.md#附錄-e-服務參數算子鏈與上游-api)新增 `.input`，当前共 75 个内置方法。在数据源后使用 `.input("year",param("year",2026))` 传给上游，在排序后使用 `.limit(param("topN",5))` 控制返回项数。[参数配置与调用示例](docs/api-contract.md#服务参数与上游-api-入参)
- [改造计划和本机验证记录](docs/rule-sql-compilation-refactor.md)覆盖配置、试算、发布、对外调用和版本回切。
- 业务人员在发布前先核对公式、范围和例外，再核对实际授权数据的试算结果。两路独立提案不可互看。Go 负责生成只读语句、核验覆盖和计算结果，服务器只冻结通过验证的版本。
- 在通用方案中点「编辑算子链」，可直接输入 `datasource("销售").filter("field","華東").group("城市").sum("金额")`。将示例名称换成已授权的字段。算子清单列出名称、功能、参数和调用样式，也可填入要求让 Agent 选择并串接。自定义算子试算通过后可以注册，引用时固定版本。[整条链的写法](docs/api-contract.md#配置整条算子链)
- 分析主题统一采用深度分析：智能体按主题设计思路编排结论，材料是每个分析单元的结论与各单元经规则加工后的数据集合，数字逐个核对，未通过时改为展示各单元结论。已发布的旧版本保留发布时的生成方式，重新发布后采用新方式。所有版本共用结论接口。
- 在「新增数据源」选择 HTTP API 和请求方式 GET 或 POST。先用「验证 Base URL」检查基址是否可达，再用「测试连接」验证鉴权、查询参数、POST 请求体和记录路径。同一响应含多组记录时，在详情点「添加记录路径」。每个可控入参可选择文本（默认用英文逗号分隔）、数组、JSON 或顶层重复参数。可在数据源列表搜索「HTTP 示例」查看四种已配置的本机接口。[本机示例](docs/api-contract.md#本机-http-api-示例) · [接口配置与同步](docs/api-contract.md#数据源连接配置)

## 用 Docker Compose 启动

在仓库根目录运行 `scripts/rulehub-compose`。它调用 Docker Compose，读取项目 `.env` 和 `RULEHUB_CREDENTIALS_ENV` 指定的外部凭据文件。本机使用 OrbStack，启动引擎前先确认外接盘 SBHui 已挂载。命令行若存在同名兼容工具，以下第一行让当前终端优先使用 OrbStack 的 Docker CLI。

```sh
if [ -x "$HOME/.orbstack/bin/docker" ]; then export PATH="$HOME/.orbstack/bin:$PATH"; fi
docker image ls
docker context show
docker ps --filter network=mock-data
scripts/rulehub-compose config --services
scripts/rulehub-compose build datafusion scripts agent rulehub
scripts/rulehub-compose up -d --no-deps --no-build --wait datafusion scripts agent rulehub
curl -fsS http://127.0.0.1:18080/healthz
```

Compose 管理 `rulehub`、[算子计算服务 `datafusion`](docs/datafusion-migration.md)、智能体 `agent` 和无网络的脚本执行器 `scripts`。平台库使用 OrbStack 机器 `db-postgresql`（`192.168.139.229:5432`）的 `p_rulehub__local`，Redis 使用 `db-redis`（`192.168.139.90:6379`）分配给 `rulehub:local` 的逻辑库，编号以 `.env` 为准。保留原有连接密钥及智能体状态卷。已有配置无需覆盖。新工作目录请参阅[部署说明](docs/deployment-guide.md)及[配置样例](.env.example)。

本机管理台使用 [18080 端口](http://127.0.0.1:18080)，其他部署以 `RULEHUB_HTTP_PORT` 为准，默认 8080。

## 配置、发布与 Agent 接入

1. 在「数据源管理」检查共享连接，加载数据库表或核对接口自动生成的基础数据集。在「数据集目录」建立业务字段、筛选条件和修订。分析单元按修订选用数据集。
2. 在规则配置中设置全局、专属及排除规则。保存后可生成润色，查看润色后的计算、过滤、展示规则（数据加工）与样式渲染规则（结论输出），润色不生成算子链。选择「发布版本」和「编制计算方案」，核对计算方式后试算，确认结果再发布。调整草稿、授权或来源后重新核对。
3. 在分析主题中添加一个或多个分析单元，选择模式和预算，核对章节版本及输出。只有当前版本已绑定并发布规则配置的单元可供添加。每个单元至多绑定一个规则配置，预览与发布会自动应用该规则。旧主题已保存的无规则单元仍按授权范围统计记录数。
4. **外部调用与 SDK**：平台管理员在「数据服务 → 服务授权」按已发布分析主题签发**长期有效**的换票凭据（`username` + `password`，支持随时在线编辑名称与增删授权主题而无需重置密码，获授主题即自动放行关联底层数据集；也支持随时重置密码或撤销）。外部业务方先调用 `POST /api/v1/auth/token` 换取短时票据（`accessToken: "rht_..."`，默认 3600 秒有效），携带 `Authorization: Bearer <accessToken>` 发现授权主题、读取结论 OpenAPI 契约、调用 `POST /api/v1/topics/{topicCode}/conclusions` 通过 **SSE（`text/event-stream`）** 仅接收纯净结论事件，或通过 `Prefer: respond-async` 异步提交长任务并按 `executionId` 取回纯净结论（`{"title","sections"}`）。Python SDK 和只读 MCP stdio 适配器位于 [sdk](sdk)。[调用契约](docs/api-contract.md)

## 项目文档

| 文档 | 内容 |
| --- | --- |
| [需求文档](docs/product-requirements.md) | 业务目标、R1–R11、首期范围、已确认决策及待决事项 |
| [产品设计文档](docs/product-design.md) | 管理台、租户与权限、分析单元/规则配置/分析主题编辑预览及版本管理 |
| [项目架构文档](docs/project-architecture.md) | 系统能力底座、双域 Skills/MCP/Service、DeerFlow 智能体服务及故障边界 |
| [技术开发文档](docs/development-guide.md) | 数据模型、统一结果表连接器、固定 LLM 润色、MCP 工具与并发发布语义 |
| [接口文档](docs/api-contract.md) | 管理端、对外结论服务、内部 MCP JSON-RPC 与 DeerFlow 智能体接口契约 |
| [测试文档](docs/test-plan.md) | 工单样本、连接器验收矩阵、回归脚本与验收口径 |
| [部署文档](docs/deployment-guide.md) | 单机容器拓扑、环境变量（含润色模型回退与内部地址）、迁移及恢复 |

## 试点验收

下列命令只用于本机测试登录和指定的共享实例。先用 `~/.config/local-mock-db/project` 建立项目库与 Schema，并按[部署文档](docs/deployment-guide.md#当前本机部署边界)设置业务实例目标。初始化脚本只处理指定项目空间中的 `RULEHUB_V3_*` 专属表，核对归属与行数，不清理既有业务数据。首次登记试点连接前通过安全环境注入 `RULEHUB_ORACLE_PASSWORD`、`RULEHUB_MYSQL_PASSWORD` 和 `RULEHUB_STARROCKS_PASSWORD`。首次验收会登记试点连接和两个本机测试版本，不签发对外访问凭据。可选的交付验收会临时签发并撤销仅限本机验收主题的凭据。

```sh
scripts/check-rulehub
python3 -B scripts/seed_rulehub_pilots.py --apply --schema P_RULEHUB__TEST
python3 -B scripts/smoke_rulehub_review.py
python3 -B scripts/smoke_compiled.py --count 20
python3 -B scripts/seed_rulehub_metrics.py --apply --database p_rulehub__test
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
