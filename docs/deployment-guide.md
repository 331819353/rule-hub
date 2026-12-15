# 部署文档

本文说明 Rule Hub 的本地容器编排、环境变量配置、单机容器生产拓扑、发布检查及备份恢复流程。系统组件边界见[项目架构文档](project-architecture.md)，验收回归见[测试文档](test-plan.md)。

## 本地 Compose 部署

在仓库根目录使用 Podman 和支持 `--wait` 的 Compose 提供程序。macOS 上先运行 `podman machine list`。若虚拟磁盘位于外接盘，先确认磁盘已挂载，再按需运行 `podman machine start`。

```sh
podman image ls
podman compose config --services
podman compose up --build -d --wait
podman compose ps
curl -fsS http://127.0.0.1:8080/healthz
```

- 仅启动 `rulehub`（Go 与 React 静态资源）、`pi`（内置 `skills/`）和 `postgres`（PostgreSQL 与 pgvector）。初次启动使用新卷，初始化平台库和表结构，不导入业务数据或连接其他数据库。
- 宿主机仅在回环地址发布管理台与 API（默认 `8080`）和 PostgreSQL（默认 `55432`）。上面的健康检查端口应与 `RULEHUB_HTTP_PORT` 一致，返回 `{"status":"ready"}` 表示平台库就绪。
- Pi 仅在容器内网监听 `http://pi:8091`，通过 `RULEHUB_INTERNAL_URL=http://rulehub:8080` 回调 Go。规则润色直接请求模型，部署不依赖 Redis。
- 复用本机镜像时，可在 `compose.override.yaml` 中为两个应用的 `build.args.NODE_IMAGE` 指定同一个完整镜像名，为 `rulehub` 设置 `build.args.GO_IMAGE`。PostgreSQL 的镜像主版本须与数据卷一致。

### 环境变量与配置矩阵

将仓库根目录 `.env.example` 复制为 `.env`（已被 Git 忽略）并按需填写：

| 用途 | 环境变量 | 说明 |
| --- | --- | --- |
| 管理台 IAM 登录 | `HAIER_IAM_HOST`、`HAIER_IAM_CLIENT_ID`、`HAIER_IAM_CLIENT_SECRET`（或 `HAIER_IAM_CLIENT_SECRET_FILE`） | `HAIER_IAM_REDIRECT_URI` 默认 `http://127.0.0.1:<端口>/idp/callback`；`HAIER_IAM_ADMIN_ACCOUNT` 用于指定首位平台管理员 |
| 全局 Pi Agent 推理模型 | `RULEHUB_PI_MODEL_URL`、`RULEHUB_PI_MODEL`、`RULEHUB_PI_MODEL_API_KEY`（或 `RULEHUB_PI_MODEL_API_KEY_FILE`） | OpenAI 兼容对话接口地址、模型名与密钥（支持以 `/v1` 结尾或不带 `/v1` 的地址，如 `https://api.deepseek.com`）。同时传给 `pi` 和 `rulehub` |
| 固定 LLM 规则润色模型（可选） | `RULEHUB_POLISH_MODEL_URL`、`RULEHUB_POLISH_MODEL`、`RULEHUB_POLISH_MODEL_API_KEY`（或 `RULEHUB_POLISH_MODEL_API_KEY_FILE`） | 由 Go 内置 `rule_polisher` 使用（固定 `temperature=0`、严格 JSON 输出）。**未配置时自动回退复用 `RULEHUB_PI_MODEL_*`**，支持独立专模与零配置启动 |
| Go ↔ Pi 内部通信与鉴权 | `RULEHUB_PI_URL`、`RULEHUB_INTERNAL_URL`、`RULEHUB_PI_TOKEN`（或 `RULEHUB_PI_TOKEN_FILE`） | Compose 自动生成持久化共享令牌。`RULEHUB_INTERNAL_URL` 告诉 Go 应传给 Pi 的 MCP 端点基地址（Compose 为 `http://rulehub:8080`，本地宿主机默认为 `http://127.0.0.1:<port>`） |
| Pi Skills 路径与监听 | `RULEHUB_PI_SKILLS_DIR`、`RULEHUB_PI_HOST`、`RULEHUB_PI_PORT` | Compose 镜像内置 `skills/` 并设 `RULEHUB_PI_SKILLS_DIR=/app/skills`；宿主机默认解析仓库根 `skills/` 并监听 `127.0.0.1:8091` |
| 语义检索（可选） | `RULEHUB_EMBEDDING_URL`、`RULEHUB_EMBEDDING_MODEL`、`RULEHUB_EMBEDDING_API_KEY` | 启用后通过 pgvector 补充分析单元业务描述语义搜索 |
| Pi 单轮输出上限（可选） | `RULEHUB_PI_MODEL_MAX_TOKENS` | 模型单轮可输出的 token 数（含推理内容），1024–131072，默认 32768；推理模型在长规则集下需足够额度才能完整写出修正后的结论 |
| Pi 上下文窗口（可选） | `RULEHUB_PI_MODEL_CONTEXT_WINDOW` | 模型上下文窗口 token 数，16384–1048576，默认 131072；每轮输出上限会被压到「窗口 − 已有输入」以内，设得比模型实际窗口小会使长运行后期每轮只能输出极少内容。Pi 也以它计算上下文预算：对话超出约窗口的 90%（扣除输出预留与系统提示）时省略较早的工具结果，因此设得比实际窗口大会使省略来得太晚、更依赖服务商报错后的重发 |
| 推理成本统计（可选） | `RULEHUB_PI_USD_PER_MILLION` | JSON 对象（`input`、`output`、`cacheRead`、`cacheWrite` 单价），用于 `pi_agent_run` 日志估算费用 |

仅在隔离的合成样例测试实例中，可启用测试登录构建并省略海尔 IAM 配置：

```sh
RULEHUB_ENABLE_TEST_LOGIN=1 podman compose up --build -d --wait
```

多实例并存时指定独立项目名和空闲端口（保留原实例的数据卷与连接加密密钥）：

```sh
RULEHUB_HTTP_PORT=18080 RULEHUB_POSTGRES_PORT=55433 \
  podman compose -p rule-hub-compose up --build -d --wait
```

使用 `podman compose stop` 暂停服务，使用 `podman compose up -d --wait` 恢复运行（带 `-p` 时保持一致）。PostgreSQL 数据、连接加密密钥与自动生成的 Pi 令牌保存在命名卷中，重建容器后继续沿用。

## 全局统一 Pi Agent 服务

构建和启动命令（使用仓库锁定的 Node 依赖）：

```sh
npm ci --prefix assistant
npm run build --prefix assistant
npm start --prefix assistant
```

- 仅暴露两个内部 HTTP 端点：`GET /healthz`（返回 `{"status":"ok",...}`）与 `POST /internal/v1/agent/run`（要求 `Authorization: Bearer <RULEHUB_PI_TOKEN>`）。
- 每次调用传入 `{ skill: "rule-configuration" | "analysis-topic", mcpUrl, executionToken, task }`，支持 `application/json` 和 `Accept: application/x-ndjson` 实时活动流。
- Pi Agent 根据 `skill` 加载对应的 `skills/<skill>/SKILL.md`，通过内置 MCP HTTP JSON-RPC 2.0 客户端以 `Authorization: Bearer <executionToken>` 访问 Go 的 `/internal/v1/mcp/rule-config` 或 `/internal/v1/mcp/analysis-topic`，完成 `initialize`、`tools/list` 和按需 `tools/call`，并在 `submit_*` 工具校验通过后返回规范化结论 JSON。
- `pi_agent_run` 结构化日志记录 `skill`、终态、模型轮次、MCP 工具调用次数、校验重试次数、token 用量与耗时，以及因上下文预算省略的工具结果数 `prunedResults` 与上下文超限后的重发次数 `overflowRetries`（终态 `context_overflow` 表示省略后仍超限），可按请求 ID 关联 Go 侧审计与错误日志。Go 侧 `unit group stage failed` / `unit merge stage failed; delivering joined group findings` 警告标识大型单元的分组或汇总阶段失败。

## 环境与单机容器拓扑

| 环境 | 依赖与隔离 |
| --- | --- |
| 本地开发 | Podman Compose 启动 PostgreSQL（pgvector）、Go（含前端静态资源）与全局统一 Pi Agent。新实例从空白项目开始 |
| 联调与验收 | 独立平台库、凭据与服务账号，逐一验证数据库/HTTP 源、企业 IAM、固定润色模型、全局 Pi 推理模型与表级权限边界 |
| 生产 | 单机容器拓扑：反向代理终止 HTTPS 并转发管理台与对外结论 API；Go、Pi 和 PostgreSQL 位于容器私网 |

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

1. **准备依赖**：初始化平台 PostgreSQL（含 pgvector），配置 IAM、已批准业务数据源以及模型端点（`RULEHUB_PI_MODEL_*` 及可选独立 `RULEHUB_POLISH_MODEL_*`）。
2. **应用迁移与备份**：先备份平台库并记录当前构建标识，由单一迁移入口执行向后兼容的数据库迁移。
3. **启动与健康检查**：启动 Go 和 Pi，检查 Go `/healthz` 返回 `ready`、Pi `/healthz` 返回 `ok`，确认 `RULEHUB_INTERNAL_URL` 可由 Pi 容器正常访问 Go MCP 端点。
4. **端到端验证**：验证 IAM 登录、结果表登记与样本预览、固定 LLM 规则润色与无脚本确定性发布、规则配置单元结论预览、分析主题最终结论预览，以及仅结论对外 API（发现、OpenAPI、参数、同步/异步查询与撤权）。
5. **限流与异步作业**：外部结论接口与后台任务共享 PostgreSQL 配额。默认每个 Key 每分钟 120 次、并发 4 次（可通过 `RULEHUB_AGENT_REQUESTS_PER_MINUTE` 和 `RULEHUB_AGENT_MAX_CONCURRENT` 调整）。单元结论的数字对账由 `RULEHUB_NUMBER_CHECK` 控制：`enforce`（默认，退回修正至多 2 次后标记为未完全验证）、`audit`（只记录无法溯源的数字）或 `off`。单元结论的独立重算由 `RULEHUB_RECOMPUTE` 控制：`enforce`（默认）在提交闸门内另起一个 Pi 会话（技能 `recompute`，MCP 端点 `/internal/v1/mcp/recompute`），只依据规则与原始数据用 SQL 重算结论数字，存在差异时退回修正至多 2 次后标记为未通过；`audit` 只记录；`off` 关闭。每个单元至多 2 次重算运行，每次不超过 150 秒且为主 Agent 修正预留 45 秒，时间不足时跳过并在结果中说明，因此开启后单元结论耗时会增加。异步作业与执行结果保留 24 小时，过期自动清理；重取结果时实时复查凭据与表级权限。

## 观察、回退与恢复

- 按请求 ID 关联管理端、对外结论接口、Go MCP 工具执行与 `pi_agent_run` 日志；日志脱敏凭据、连接密码、业务参数原值及原始明细行。
- 应用异常时可基于兼容迁移回切上一镜像版本；业务配置回滚使用管理台版本历史恢复与重新发布流程。
- 平台库定期异地备份并演练恢复，同时妥善保管连接加密密钥（`RULEHUB_CONNECTION_KEY_FILE` 或持久化卷）。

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
