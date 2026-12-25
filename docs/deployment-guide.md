# 部署文档

## 当前本机部署边界

Go 服务使用 `RULEHUB_DB_SCHEMA` 指定的项目 Schema 下的 `rulehub_compilation_candidates` 和 `rulehub_plan_calls` 保存限时候选与角色用量。已有历史版本保持原样。HTTP API 连接器默认可见。后端在验证、保存、测试和取数前检查 `RULEHUB_HTTP_API_BASES`。仅可加入明确授权的完整基址，多个基址以逗号分隔，不含查询串或凭据。

MySQL 的共享容器证书没有主机名。在项目 `.env` 中配置 `RULEHUB_MYSQL_CERT_SHA256` 供 Go 核对，外部证书更换后同步更新指纹并重新部署应用。StarRocks 在本机专用网络中使用既有 MySQL 协议端口，不启用 TLS。编制和可选主题模式复用 Go 规则润色模型设置。可用 `RULEHUB_PLAN_USD_PER_MILLION` 配置 JSON 格式的 `input`、`output` 单价。未配置时记录令牌、调用次数和延迟，无法启用金额上限。

业务数据源默认只接受原有的 `mock-*` 实例。使用其他实例时，在 `.env` 中为每种来源同时设置三项：`RULEHUB_MYSQL_HOST`、`_USER`、`_DATABASE`，`RULEHUB_STARROCKS_HOST`、`_USER`、`_DATABASE`，或 `RULEHUB_ORACLE_HOST`、`_USER`、`_SCHEMA`。端口固定为 3306、9030 和 1521，Oracle 服务名固定为 `FREEPDB1`。登记的主机、账号和业务空间须与配置完全相符，缺项或指向系统库、系统 Schema 时配置不生效。`RULEHUB_REDIS_DB` 填写项目分配到的逻辑库编号，范围为 0 至 255。

本文说明 Rule Hub 的本地容器编排、环境变量配置、单机容器生产拓扑、发布检查及备份恢复流程。系统组件边界见[项目架构文档](project-architecture.md)，验收回归见[测试文档](test-plan.md)。

## 本地 Docker Compose 部署

本机使用 OrbStack 的 Docker Engine，磁盘位于 `/Volumes/SBHui`，先确认已挂载再启动 OrbStack。`scripts/rulehub-compose` 优先使用 OrbStack 提供的 Docker CLI，其他环境使用 PATH 中的 Docker CLI。脚本沿用当前 Docker 上下文，不切换全局设置。

保留已有的 `.env` 和 `compose.override.yaml`。在新工作目录接入同一实例时，可参考 [.env.example](../.env.example)，将 [compose.override.example.yaml](../compose.override.example.yaml) 复制为 `compose.override.yaml`。设置 `COMPOSE_PROJECT_NAME=rule-hub`、`RULEHUB_DATA_NETWORK=mock-data`、`RULEHUB_HTTP_PORT=18080`、`RULEHUB_DB_SCHEMA=rulehub` 和下方的连接参数。将 `RULEHUB_CREDENTIALS_ENV` 设为现有凭据文件的绝对路径。本机覆盖配置从该文件读取 `MOCK_PGVECTOR_PASSWORD` 与 `MOCK_REDIS_PASSWORD`，从安全环境读取 `RULEHUB_DEEPSEEK_KEY`，以只读 secret 交给应用。已有 HTTP API 的旧宿主机域名通过 Docker 的 `host-gateway` 解析，新增连接使用 `host.docker.internal` 并单独授权。

部署前确认当前 Docker 引擎已有 `mock-data` 网络和两个原应用卷，并且 `db-postgresql`、`db-redis` 两台机器正在运行。若缺少原卷，应先核对上下文和迁移状态，避免用新密钥覆盖现有连接。PostgreSQL 须为 17 或以上，目标库已包含项目 Schema。连接池核对数据库、用户、版本和实际生效的 Schema，校验失败即停止。`public.vector` 扩展可选：没有时分析单元与算子只按关键词检索，由运维安装后重启应用即可恢复向量检索。

```sh
if [ -x "$HOME/.orbstack/bin/docker" ]; then export PATH="$HOME/.orbstack/bin:$PATH"; fi
docker image ls
docker context show
docker network inspect mock-data --format '{{.Name}}'
docker inspect --format '{{.Name}} {{.State.Health.Status}}' mock-redis
docker volume inspect --format '{{.Name}}' rule-hub_rulehub-key rule-hub_agent-state
scripts/rulehub-compose config --services
scripts/rulehub-compose build scripts agent rulehub
scripts/rulehub-compose up --no-deps --no-build -d --wait scripts agent rulehub
scripts/rulehub-compose ps
curl -fsS http://127.0.0.1:18080/healthz
```

- Docker Compose 只管理 `rulehub`、`agent`（DeerFlow 智能体服务）和 `scripts`（无网络的脚本执行器）。只更新管理台或 Go 时，将构建与启动目标缩小为 `rulehub`。本机使用端口 18080，其他配置请按 `RULEHUB_HTTP_PORT` 调整。
- 项目 `.env` 配置 `RULEHUB_DB_{HOST,PORT,NAME,USER}`、`RULEHUB_DB_SCHEMA` 和 `RULEHUB_REDIS_{HOST,PORT,DB,USER}`。本机实例使用 `192.168.139.229:5432` 的 `p_rulehub__local`，以及 `192.168.139.90:6379` 中由 `project redis rulehub local` 分配的逻辑库。环境代号取 `local`，与应用固定的缓存键前缀 `rulehub:local:` 一致。容器和宿主机使用相同地址，密码从共享连接文件读取。
- 未使用本机覆盖配置时，部署环境提供 `RULEHUB_DB_PASSWORD`、`RULEHUB_REDIS_PASSWORD`，以 Compose secret 挂载给 Go。也可以在 `.env` 用 `RULEHUB_CREDENTIALS_ENV` 指定外部 env 文件的路径。默认编排仅使用应用网络。本机通过独立的 `compose.override.yaml` 接入既有网络，将外部凭据名映射为对应 secret，保持共享文件原样。不要将密码、带密码的 URL 或共用配置文件写入项目、镜像或前端。旧的 `RULEHUB_DATABASE_URL` 已停用。
- 外部提供已有数据库、项目 Schema、扩展和项目内的建表权限。Go 在启动时按原来的[迁移脚本](../internal/platform/migration.sql)自动建表、建索引、升级已有结构并初始化缺少的游标密钥。修改 Schema 配置只会改变访问位置，不会复制或迁移原 Schema 的内容。业务数据源的连接和授权配置仍各自独立。
- 智能体服务仅在容器内网监听 `http://agent:8092`，自身的表放在共享 PostgreSQL 的 `rulehub_agent` Schema（`RULEHUB_AGENT_POSTGRES_SCHEMA`），不使用 SQLite。本机应用的 Redis 使用分配到的逻辑库和 `rulehub:local:` 前缀，次日零点过期。缓存不可用时直接读取和计算，正式主题结论每次重新取数。嵌入式数据库重算保持 `off`。
- `datafusion` 是可选的执行服务，默认不启动，也不出现在服务列表中。只有把 `RULEHUB_DATAFUSION`（明细链）或 `RULEHUB_DATAFUSION_PROCESS`（加工步骤）设为 `dual` 或 `on` 时才需要，构建与启动命令加上 `--profile datafusion`。说明与回滚见[接入方案](datafusion-migration.md)。
- 核对服务列表中只有上述三个应用。共享数据库独立运行，应用更新不管理数据库的镜像、容器、端口或数据卷。保留已停用的专属数据库卷，避免清卷或清理孤立容器。
- 已有试点时运行 `python3 -B scripts/smoke_five_sources.py`。脚本核对平台库、Redis、三种业务连接、各数据集样本及样本缓存命中。单独的 `/healthz` 不能证明 Redis 已命中。

### 环境变量与配置矩阵

将仓库根目录 `.env.example` 复制为 `.env`（已被 Git 忽略）并按需填写：

| 用途 | 环境变量 | 说明 |
| --- | --- | --- |
| 平台项目 Schema | `RULEHUB_DB_SCHEMA` | 必填，本机为 `rulehub`。允许 1–63 个英文字母、数字或下划线，首字符不能为数字。保留大小写，禁止 `public`、`information_schema` 和 `pg_` 前缀。日常连接搜索顺序为项目 Schema、`public` |
| 管理台 IAM 登录与对外 MCP 认证 | `HAIER_IAM_HOST`、`HAIER_IAM_CLIENT_ID`、`HAIER_IAM_CLIENT_SECRET`（或 `HAIER_IAM_CLIENT_SECRET_FILE`） | `HAIER_IAM_REDIRECT_URI` 默认 `http://127.0.0.1:<端口>/idp/callback`；`HAIER_IAM_ADMIN_ACCOUNT` 用于指定首位平台管理员。未配置时对外 MCP 返回 503 |
| 共用推理模型网关 | `RULEHUB_PI_MODEL_URL`、`RULEHUB_PI_MODEL`、`RULEHUB_PI_MODEL_API_KEY`（或 `RULEHUB_PI_MODEL_API_KEY_FILE`） | OpenAI 兼容对话接口地址、模型名与密钥（支持以 `/v1` 结尾或不带 `/v1` 的地址，如 `https://api.deepseek.com`）。变量名沿用迁移前的命名。同时传给 `agent` 和 `rulehub` |
| 智能体专用模型（可选） | `RULEHUB_AGENT_MODEL_URL`、`RULEHUB_AGENT_MODEL`、`RULEHUB_AGENT_MODEL_API_KEY`（或 `_FILE`） | 未设置时逐项回退到上一行的 `RULEHUB_PI_MODEL_*`。单轮输出上限 32768、上下文窗口 131072 写在 `agent/config.yaml` |
| 模型思考开关（可选） | `RULEHUB_PI_MODEL_THINKING`，智能体可用 `RULEHUB_AGENT_MODEL_THINKING` 单独指定 | `selective`（默认）智能体只在规划与纠错的轮次思考，其余轮次及 Go 固定模型不思考；`off` 全部关闭，已有 `.env` 写了 `off` 时须改为 `selective` 才会区分；`auto` 不带开关，沿用网关默认行为。网关不认识开关时自动去掉。日志出现 `hidden reasoning` 警告时，说明网关仍在思考，须在网关侧关闭 |
| 固定 LLM 编制模型（可选） | `RULEHUB_POLISH_MODEL_URL`、`RULEHUB_POLISH_MODEL`、`RULEHUB_POLISH_MODEL_API_KEY`（或 `RULEHUB_POLISH_MODEL_API_KEY_FILE`） | 由 Go 内置 `rule_polisher` 使用（固定 `temperature=0`），用于规则编制与旧版主题计划；规则润色与断言的独立复核由 DeerFlow 的 `rule-polish`、`rule-review` 技能完成，使用智能体的模型。**未配置时自动回退复用 `RULEHUB_PI_MODEL_*`**，支持独立专模与零配置启动 |
| Go ↔ 智能体内部通信与鉴权 | `RULEHUB_AGENT_URL`、`RULEHUB_INTERNAL_URL`、`RULEHUB_AGENT_TOKEN`（或 `RULEHUB_AGENT_TOKEN_FILE`） | Compose 自动生成持久化共享令牌（`agent-state` 卷）。`RULEHUB_AGENT_URL` 置空即停用智能体：直取补齐交人工，分析结论报告服务未启用。`RULEHUB_INTERNAL_URL` 告诉 Go 应传给智能体的 MCP 端点基地址（Compose 为 `http://rulehub:8080`，本地宿主机默认为 `http://127.0.0.1:<port>`） |
| 智能体技能与监听 | `RULEHUB_AGENT_SKILLS_DIR`、`RULEHUB_AGENT_HOST`、`RULEHUB_AGENT_PORT` | 镜像内置仓库 `skills/` 于 `/app/rulehub-skills`（不在 DeerFlow 自身的技能扫描路径内），默认监听 8092 |
| 语义检索（可选） | `RULEHUB_EMBEDDING_URL`、`RULEHUB_EMBEDDING_MODEL`、`RULEHUB_EMBEDDING_API_KEY` | 启用后通过 pgvector 补充分析单元业务描述语义搜索 |
| 算子向量检索（可选） | `RULEHUB_OPERATOR_EMBEDDING_MODEL`，以及 `RULEHUB_OPERATOR_EMBEDDING_URL`、`RULEHUB_OPERATOR_EMBEDDING_API_KEY`（或 `_FILE`） | 填写模型名称即启用，本机使用 `Qwen3-Embedding-4B`；地址与密钥留空时沿用 `RULEHUB_PI_MODEL_*` 的网关。发布算子时在后台计算向量并存入 `rulehub_operator_embeddings`，编排时只计算查询向量。未配置、超时或失败时只用关键词。更换模型后向量会在下次编排时重新计算 |

测试登录构建仅限本机合成样例验收，正式环境使用 IAM。暂停应用时指定 `scripts/rulehub-compose stop rulehub agent scripts`，恢复使用上面的定向启动命令。

## DeerFlow 智能体服务

智能体服务位于 `agent/`：Python + FastAPI，底座为固定版本的 DeerFlow（上游 `bytedance/deer-flow`，版本记在 `agent/deerflow/VENDOR.md`，不要直接修改该目录）。镜像用 `agent/Dockerfile` 构建，测试随镜像打包：

```sh
scripts/rulehub-compose build agent
docker run --rm --network none -w /app --entrypoint python rule-hub-agent -m agent_tests.test_contract
docker run --rm --network none -w /app --entrypoint python rule-hub-agent -m agent_tests.test_mcp_run
```

- 仅暴露两个内部 HTTP 端点：`GET /healthz`（返回 `{"status":"ok"}`）与 `POST /internal/v1/agent/run`（要求 `Authorization: Bearer <RULEHUB_AGENT_TOKEN>`）。
- 结构化技能 `dataset-draft` 的请求体为 `{skill, input}`，直接返回 JSON。MCP 技能 `rule-configuration`、`analysis-topic`、`recompute`、`arbitration` 的请求体为 `{skill, mcpUrl, executionToken, task}`，按 `Accept` 返回 JSON、`application/x-ndjson` 实时活动流或 `text/event-stream` 结论流。
- MCP 技能按 `skill` 读取 `skills/<skill>/SKILL.md`，以 `Authorization: Bearer <executionToken>` 访问 Go 的 MCP 端点（`initialize`、`tools/list`、按需 `tools/call`）。同一轮的多个工具调用按顺序逐个执行，`submit_*` 校验通过即交付。
- 备用模型（可选）：在 `agent/config.yaml` 的 `models` 中另加一项，并把名称填入默认模型的 `fallbacks`，重新构建 `agent` 后生效。默认模型重试后仍不可用时自动切换，只影响当次运行；默认不配置。
- `deerflow_agent_run` 结构化日志记录 `skill`、终态（`completed`、`turn_limit`、`stalled`、`timeout`、`validation_limit`、`context_overflow` 等）、轮次、工具调用、提交与退回次数、token 用量、耗时，以及上下文预算省略的工具结果数 `prunedResults` 与超长重发次数 `overflowRetries`，可按请求 ID 关联 Go 侧日志。 `tokens` 另含 `cached`（命中网关前缀缓存的输入）与 `reasoning`（输出中的隐藏思考），`writtenChars` 按工具累计参数字数。`output` 很大而 `writtenChars` 很小时，时间花在思考上。终态 `cancelled` 表示平台已不需要结果，不是超时。

## 环境与单机容器拓扑

| 环境 | 依赖与隔离 |
| --- | --- |
| 本地开发 | Docker Compose 启动 Go、DeerFlow 智能体和脚本执行器，连接共享 PostgreSQL 的 `rulehub` Schema 与共享 Redis 的 DB 0 |
| 联调与验收 | 共用同一批已批准实例，使用专属表和验收版本，逐一验证业务数据库、企业 IAM、固定润色模型、智能体推理模型与表级权限边界 |
| 生产 | 反向代理终止 HTTPS 并转发管理台与对外结论 API。Go 与智能体服务位于私网，平台使用既有获准的共享服务 |

- 反向代理须开启 `proxy_buffering off` 并配置合理的 `proxy_read_timeout`（例如 `150s`），确保对外结论 SSE（`text/event-stream`）及管理台 NDJSON 活动流不被缓冲截断。
- 若使用子路径部署（如 `/rulehub/`），前端构建设 `RULEHUB_BASE=/rulehub/`，Go 设 `RULEHUB_PUBLIC_ORIGIN=https://rules.example.org/rulehub` 与 `RULEHUB_TRUSTED_PROXIES`，并同步更新 `HAIER_IAM_REDIRECT_URI`。

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_set_header Host $http_host;
    proxy_http_version 1.1;
    proxy_buffering off;
    proxy_read_timeout 150s;
}
```

## 生产发布流程与限流配额

1. **准备依赖**：核对共享 PostgreSQL 的项目 Schema 和 pgvector，配置 IAM、已批准业务数据源以及模型端点（`RULEHUB_PI_MODEL_*` 及可选独立 `RULEHUB_POLISH_MODEL_*`）。
2. **应用迁移与备份**　外部运维人员先备份平台数据。核对项目 `.env` 的连接目标和 `RULEHUB_DB_SCHEMA`，应用启动时沿用原有的事务迁移流程。
3. **启动与健康检查**：启动 Go 和智能体服务，检查 Go `/healthz` 返回 `ready`、智能体 `/healthz` 返回 `ok`，确认 `RULEHUB_INTERNAL_URL` 可由智能体容器正常访问 Go MCP 端点。
4. **端到端验证**：验证 IAM 登录、结果表登记与样本预览、DeerFlow 规则润色与无脚本确定性发布、规则配置单元结论预览、分析主题最终结论预览，以及仅结论对外 API（发现、OpenAPI、参数、同步/异步查询与撤权）。
5. **限流与异步作业**：外部结论接口与后台任务共享 PostgreSQL 配额。默认每个 Key 每分钟 120 次、并发 4 次（可通过 `RULEHUB_AGENT_REQUESTS_PER_MINUTE` 和 `RULEHUB_AGENT_MAX_CONCURRENT` 调整）。单元结论的数字对账由 `RULEHUB_NUMBER_CHECK` 控制：`enforce`（默认，退回修正至多 2 次后标记为未完全验证）、`audit`（只记录无法溯源的数字）或 `off`。旧版独立重算已停用，`RULEHUB_RECOMPUTE` 只接受 `off` 或未设置。异步作业与执行结果保留 24 小时，过期自动清理；重取结果时实时复查凭据与表级权限。

## 观察、回退与恢复

- 按请求 ID 关联管理端、对外结论接口、Go MCP 工具执行与 `deerflow_agent_run` 日志；日志脱敏凭据、连接密码、业务参数原值及原始明细行。
- 应用异常时可基于兼容迁移回切上一镜像版本；业务配置回滚使用管理台版本历史恢复与重新发布流程。
- 外部运维人员定期备份平台数据并演练恢复，同时妥善保管连接加密密钥（`RULEHUB_CONNECTION_KEY_FILE` 或持久化卷）。

### 已发布结论输出的新鲜度检查

在 macOS 或 Linux（Python 3.9+）上注入 `RULEHUB_URL`、`RULEHUB_USERNAME` 和 `RULEHUB_PASSWORD`（或已换取的 `RULEHUB_ACCESS_TOKEN`），使用 `scripts/check_freshness.py` 检查指定版本结论输出中的授权业务水位时间（仅支持 `output: "conclusions"`）。SSE 流只推送结论 HTML，因此脚本通过 `sdk/rulehub.py` 自动换票后以 `Prefer: respond-async` 异步提交，每 2 秒轮询任务状态，成功后按 `executionId` 取回结构化结论 `{"title","sections"}`：

```json
{
  "topicCode": "device_status",
  "serviceVersion": 3,
  "output": "conclusions",
  "sectionCode": "devices",
  "datasetId": "inventory",
  "params": {},
  "watermarkPath": "/sections/0/rows/*/1",
  "aggregation": "oldest",
  "maxAgeSeconds": 3600,
  "timeoutSeconds": 600
}
```

```sh
python3 scripts/check_freshness.py freshness.json
```

- `watermarkPath` 从取回的结论根对象（`{"title","sections"}`）开始，支持 JSON Pointer 转义、数组下标与 `*`，水位须为带 `Z` 或明确 UTC 偏移的 RFC 3339 时间戳。
- `timeoutSeconds`（可选，1–3600，默认 600）限制提交、轮询与取回的总时长；单次 HTTP 请求另有 20 秒超时。
- 退出码：`0` 新鲜、`1` 过期、`2` 未知（缺失/非法/未来时间）、`3` 查询失败（鉴权失败 `http_error`、任务失败 `job_failed`、响应结构不符 `unexpected_response`、超时 `timeout`、响应超过 1 MiB `response_too_large`）、`4` 配置或凭据无效。离线回归运行 `python3 -m unittest scripts/test_check_freshness.py`。

## 本机 HTTP API 示例

四个示例使用当前 Rule Hub 的本机测试登录构建、现有应用端口及共享 PostgreSQL 17。正式构建不开放示例路由。每个地址单独授权，保留其他已批准项目，不放行整个回环服务。项目 `.env` 中这四项的配置如下。

```dotenv
RULEHUB_HTTP_API_BASES=http://127.0.0.1:8080/api/v1/local-demo/stores,http://127.0.0.1:8080/api/v1/local-demo/orders,http://127.0.0.1:8080/api/v1/local-demo/store-sales,http://127.0.0.1:8080/api/v1/local-demo/product-ranking
```

仅在已获授权的本机示例环境执行下列命令。先确认 SBHui 已挂载、`mock-redis` 健康、远端 PostgreSQL 可连接，现有项目使用 `dev` 的 `rulehub` Schema。脚本会检查实例身份，种子表只补缺失的主键。应用启动不自动导入或登记示例。

```sh
docker image ls
~/.config/local-mock-db/sql pgvector < scripts/seed_http_examples.sql
scripts/rulehub-compose build rulehub
scripts/rulehub-compose up -d --no-deps --no-build --wait rulehub
curl -fsS http://127.0.0.1:18080/healthz
python3 -B scripts/register_http_examples.py --apply
```

脚本使用本机管理员会话创建缺失连接，不覆盖已有连接。商品排行使用随机生成的独立密钥，原文由连接凭据加密保管，校验摘要写入 `rulehub_local_settings` 的 `http_demo_ranking_sha256`。去掉 `--apply` 可复查已保存连接、字段及各页总行数。[接口契约](api-contract.md#本机-http-api-示例)

## 更新时的等待

停止 `rulehub` 时先等进行中的智能体任务（预览、润色、编写算子、主题结论等）结束，最长约 220 秒，期间其他请求照常处理，新的智能体任务返回 `503 SERVICE_UPDATING`。没有任务时立即停止。`compose.yaml` 的 `stop_grace_period` 须长于等待上限。需要同时更新 `agent` 时，先更新 `rulehub`，或确认没有进行中的任务。
