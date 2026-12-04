# 部署文档

本文说明首期环境、构建交付、上线检查和恢复过程。组件边界见[项目架构文档](project-architecture.md)，样本与验收见[测试文档](test-plan.md)。真实环境资源、配置和目标值按[需求文档的待决事项](product-requirements.md#待决事项)确认。

## 本地 Compose 部署

在仓库根目录运行以下命令。Compose 构建包含 Go 和 React 静态文件的 `rulehub` 镜像以及 `pi` 镜像，并启动 PostgreSQL 和 Redis。PostgreSQL 首次初始化时载入合成工单数据，Go 启动时应用平台库迁移。

```sh
docker compose up --build -d --wait
curl -fsS http://127.0.0.1:8080/healthz
```

默认通过 `http://127.0.0.1:8080` 访问管理台，`/healthz` 返回 `{"status":"ready"}` 表示平台库可访问。主机侧的 PostgreSQL 和 Redis 端口默认分别为 `55432` 和 `56379`。Pi 在 Compose 网络内供 Go 调用。`docker compose ps` 可查看服务状态，`docker compose logs rulehub pi` 可查看应用日志。

规则润色自动使用当天的缓存，分析主题可单独启用当天的结论与数据缓存。Compose 默认连接 `redis://redis:6379/0`，Go 在宿主机单独运行时默认连接 `redis://127.0.0.1:56379/0`。可用 `RULEHUB_REDIS_URL` 指定实际 Redis 地址和数据库。连接按需建立，Redis 暂时不可用时规则润色继续调用 Pi，主题查询直接读业务源。

可从 shell 设置以下变量，或将仓库根目录的 `.env.example` 复制为被 Git 忽略的 `.env` 并填写所需值。IAM 与模型端点须可从相应容器访问。

| 用途 | 配置 |
| --- | --- |
| 管理台登录 | 设置 `HAIER_IAM_HOST`、`HAIER_IAM_CLIENT_ID` 和 `HAIER_IAM_CLIENT_SECRET`。`HAIER_IAM_REDIRECT_URI` 默认使用 `http://127.0.0.1:<管理台端口>/idp/callback`，须与 IAM 应用登记地址一致。`HAIER_IAM_ACCOUNT_PATH` 默认取账号响应 `data.userName`。如需指定首位平台管理员，在该账号首次登录前设置 `HAIER_IAM_ADMIN_ACCOUNT`。 |
| Pi Agent 模型 | 将 OpenAI 兼容 API 的基础地址填入 `RULEHUB_PI_MODEL_URL`，模型标识填入 `RULEHUB_PI_MODEL`，按服务要求设置 `RULEHUB_PI_MODEL_API_KEY`。两项模型配置均留空时，Pi 以无模型模式启动，完成模型配置后可执行依赖模型的任务。 |
| Go 与 Pi 的内部身份 | Compose 默认生成并保存随机服务令牌。可设置 `RULEHUB_PI_TOKEN`，让 Go 和 Pi 共用指定值。 |
| 语义检索 | 设置 `RULEHUB_EMBEDDING_URL`（完整嵌入接口地址）和 `RULEHUB_EMBEDDING_MODEL`，按需设置 `RULEHUB_EMBEDDING_API_KEY`。 |
| 业务源目标 | 在「数据源」填写数据库主机及端口或 API 的 HTTPS Base URL。Go 服务须能解析并访问业务地址，使用 TLS 时须信任上游服务器证书。Oracle 可按监听器选择 TCP 或 TCPS，默认远程使用 TCPS、回环使用 TCP。本地模式也支持回环 HTTP 地址。 |

仅在使用合成数据的隔离实例中，可启用测试构建并省略海尔 IAM 配置。该构建允许用样例身份登录，规则服务调用也可省略通常必需的 `topicCode` 参数。启动后可打开[样例登录地址](http://127.0.0.1:8080/api/v1/admin/auth/login?account=primary)。

```sh
RULEHUB_ENABLE_TEST_LOGIN=1 docker compose up --build -d --wait
```

保留现有 `launchctl` 实例并使用另一套数据库时，运行一个独立的 Compose 项目并为三个主机端口指定空闲值。用下面的示例配置时，管理台端口和默认 IAM 回调端口均为 `18080`。同一浏览器按主机名共享 Cookie，如需同时登录两个实例，可使用不同的浏览器配置文件。

```sh
RULEHUB_HTTP_PORT=18080 RULEHUB_POSTGRES_PORT=55433 RULEHUB_REDIS_PORT=56380 \
  docker compose -p rule-hub-compose up --build -d --wait
```

使用 `docker compose down` 停止默认 Compose 项目，指定过项目名时使用相同的 `-p` 参数。PostgreSQL 数据、连接加密密钥和自动生成的 Pi 令牌各自保存在命名卷中，重建容器后继续使用。迁移或备份已有连接时，数据库和原连接加密密钥应一并保留。宿主机开发可用 `docker compose up -d --wait postgres redis` 启动数据依赖。[宿主机运行和测试](../README.md#在宿主机运行和测试)

## 环境与网络

| 环境 | 依赖与隔离 |
| --- | --- |
| 本地开发 | 默认 Compose 启动带 pgvector 的 PostgreSQL、Redis 和可重置的工单样例。集成测试可用独立平台库和 IAM 替身，账号进入共享内容空间 |
| 联调与验收 | 使用独立平台库、凭据和服务账号。登记获准的业务源，分别验证数据库、HTTP、企业 IAM 和模型端点，以及按组织和字段收窄后的结果 |
| 生产 | 首个环境按单机容器部署。管理端和外部 API 经过反向代理，平台库、缓存、Go↔Pi 内部接口在容器私网。企业 IAM、内网模型和业务源使用获准的企业网络连接 |

入口使用 HTTPS，为 React 与 Go 提供同源访问，并允许 IAM 授权回调。外部 API 的认证头转发给 Go，由 Go 读取平台库完成令牌校验。Go 使用服务令牌调用内部 Pi 接口。入口对助手事件流及时转发，代理超时须与整轮任务预算协调。Go 按数据源配置连接业务数据库和结果 API，并按部署配置连接 IAM、凭据服务和企业内网嵌入服务。Pi 在配置的模型端点处理获准的任务输入。API 连接器使用已登记的上游目标、只读范围与 TLS 策略，由环境出站规则约束。业务源恢复由数据提供方负责，平台发布与迁移使用独立平台库。

### 生产环境单机容器拓扑

- 在单机上部署入口代理、React 静态构建、Go、Pi 和平台 PostgreSQL。沿用仓库 Compose 时，其启动顺序也检查 Redis 就绪。Go 使用 PostgreSQL 保存限流配额、异步任务和执行结果，页面助手的短时上下文保存在 Go 进程中。业务源、企业 IAM 和模型服务按环境接入。
- 对外监听由入口代理负责，内部容器通过私网服务名互访。为平台数据库挂载持久卷，镜像替换与数据卷生命周期分别管理。迁移、备份和恢复用独立任务入口运行，备份保存到主机之外的已授权位置。
- 主机、平台库、代理和应用的资源配额按压力测试确定。以整机恢复演练验证启动顺序、持久数据、授权与版本回读，并计量实际恢复时间。

## 配置与构建交付

| 配置组 | 交付时需要核对 |
| --- | --- |
| 路由和身份 | 站点来源、企业 IAM、回调地址和安全会话。验证首位平台管理员引导、账号停用及最后一名有效管理员保护 |
| 外部访问令牌 | 新 API Key 默认有效 30 天、最长 90 天。按 Agent 和环境选择独立服务账号、发布版本及输出，核对组织和字段范围、撤销审计及认证头脱敏 |
| 平台库 | 迁移身份、应用身份、扩展兼容性、连接及 TLS。备份并验证内容、版本、权限、会话、配额、作业和执行记录。默认编排另检查 Redis 服务健康 |
| 业务数据库和 API | 登记获准的只读目标、连接账号、组织列和稳定键。验证固定 API 路径、字段和分页映射。核对部署网络策略及服务账号的表级范围 |
| AI 运行 | Go↔Pi 服务地址和身份、企业内网模型和嵌入服务的地址及访问授权、嵌入维度、批准字段、模型及工具超时 |
| 生产运行策略 | 版本及审计保留、游标有效期、并发和限流、监控告警、备份周期、恢复目标和交通切换方式 |

### 规则与分析任务使用的 Pi Agent 服务

构建服务使用仓库锁定的 Node 依赖。启动前把同一随机服务令牌 `RULEHUB_PI_TOKEN` 注入 Go 和 Pi 进程。也可让两者通过 `RULEHUB_PI_TOKEN_FILE` 读取同一个权限为 `0600` 的文件。

```sh
npm ci --prefix assistant
npm run build --prefix assistant
npm start --prefix assistant
```

| 进程 | 环境变量 |
| --- | --- |
| Go | `RULEHUB_PI_URL` 指向 Pi 服务，例如本地的 `http://127.0.0.1:8091`。 |
| Pi | `RULEHUB_PI_MODEL_URL` 为获准的 OpenAI 兼容模型 API 基础地址，例如以 `/v1` 结尾的地址。用 `RULEHUB_PI_MODEL` 指定模型标识。模型密钥可用 `RULEHUB_PI_MODEL_API_KEY` 注入，或通过 `RULEHUB_PI_MODEL_API_KEY_FILE` 读取权限为 `0600` 的文件。 |
| Pi | 本地默认监听 `127.0.0.1:8091`。容器间通信可用 `RULEHUB_PI_HOST` 和 `RULEHUB_PI_PORT` 调整私网监听地址。 |

Pi 只接收授权请求所需的规则草稿或数据样本。Go 校验卡片来源、数据集范围和预览样本行号，并在返回前复查当前权限与草稿修订。

同一 Pi 服务中，规则预览、主题预览、规则发布及对外服务输出分别交给独立的 Agent。Go 根据已验证的租户、身份、数据权限和业务对象派生会话标识。已发布的预览和服务使用对应版本的会话。新主题按编辑器实例隔离。Pi 只在同一 Agent、会话和操作内保留标准化校验提示，进程内最多保留 256 条，单条有效期为 30 分钟。每次运行重新使用当前授权输入，子任务拥有各自的工作记录。

规则润色、规则脚本生成和数据布局由 Pi 分轮规划、执行和复核。生成多个数据集的发布脚本时，Pi 最多可分配三个独立任务，各任务只接收对应数据集的规则契约。任务在合成数据上预检脚本并返回结果，由主流程汇总、补做和复核。效果预览、预实差计算和结论在生成时整理业务要求，直接调用工具。预实差脚本执行和单元结论证据选择通过程序校验后即可返回，文字效果卡和主题结论还会由模型复核。

规则润色会将当前候选的校验建议一起交给 Agent 复核。Agent 可修订后重交，也可确认当前版本。到达请求时限时，Pi 交付最近一份通过结构和来源检查的润色候选及其建议。尚未取得可用候选时沿用原有失败处理。其他任务按各自的执行和复核要求校验候选。

模型调用遇到临时故障时，Pi 保留当前任务状态并重试该轮，每个工作流最多额外重试两次。Go 对不合格的结果可携带校验反馈发起一次修复，仍由 Go 校验修复结果。预实差结果以 Oracle 独立复算为准，发布后的脚本按发布版本在隔离环境中执行。配置的模型须支持流式工具调用和多轮工具结果。规则润色、数据加工脚本编写与修订，以及基于加工结果的结论生成可继续修订和复核，受当前请求的时间和取消信号控制。加工和报告脚本的重跑从同一数据快照开始。同一份已失败脚本再次提交时结束修订并返回诊断。其他工作流最多执行 12 个模型轮次与 3 次候选提交。Pi 的单次请求一般限时 47 秒，规则润色、数据脚本和综合结论等耗时操作可用最多 95 秒，同时受整次预览或查询剩余时间约束。调用方取消时会立即终止。

Pi 的 `pi_workflow` 日志记录 Agent、派生的会话标识、操作、终态、计划步骤数、子任务分配与失败数、模型轮次与重试次数、候选提交与校验失败次数及耗时。排查时可按请求 ID 关联 Go 的校验反馈。

生产环境配置记录密钥引用和权限使用方。敏感值由凭据保管设施注入，发布记录和常规日志只包含脱敏标识。交付清单包含 React、Go、Pi 有版本标识的构建产物、运行时和依赖锁定信息、数据库迁移版本、环境模板及冒烟脚本。

## 生产发布流程

1. **准备依赖。** 初始化平台 PostgreSQL 及扩展，配置 IAM、已批准的业务源和需要启用的模型端点。验证只读凭据、结果表或 API 映射、稳定键、组织和字段边界。默认 Compose 同时启动 Redis。
2. **处理迁移。** 记录当前构建和数据库版本，准备可恢复备份，再由单一迁移入口执行迁移。上线优先采用与当前版本兼容的结构扩展，待应用升级并验证后再清理旧结构。
3. **启动服务。** 启动平台库，按部署方式完成迁移并启动 Go 和 Pi，发布相应 React 静态构建。检查 Go 的 `/healthz`，分别验证 IAM 登录、源端读取和 Pi 连通性。
4. **执行冒烟。** 使用 IAM 账号登录共享内容空间，以所有者身份保存并发布测试主题。管理员为独立服务账号签发限定输出的 Key，验证固定版本查询、续页、组织和字段边界及撤权。检查已保存对象的只读助手、请求 ID、审计和任务记录。使用隔离测试数据验证 90 天有效期上限、重试和恢复。[测试文档](test-plan.md)
5. **交付记录。** 保留构建标识、数据库迁移版本、测试结果、环境配置版本、发布人和回退点。目标环境的切换形态按 D07 确定。

## 观察、回退与恢复

- 按入口和耗时监控成功率、查询超时、扫描受限、限流和各依赖状态。定位使用请求 ID、租户、对象和版本；助手用本轮运行标识关联。日志省去令牌、源连接凭据、业务参数原值、原始数据和模型输入。
- 应用发布异常时停止流量扩大，校验上一构建与当前数据库及接口兼容后回切。若迁移破坏向后兼容，依据验证过的恢复步骤停写并从备份恢复，或按兼容修复版本前进。恢复后复核授权、当前指针、历史引用及审计，并记录恢复窗口内的数据影响。
- 业务配置回滚使用管理台的历史恢复、预览和重新发布流程。已绑定旧版本的主题与服务按其快照执行，按需要显式更新引用。
- 平台库按目标 RPO 与 RTO 备份并演练恢复。恢复时核对恢复点之后的数据准入收窄、撤回、对象授权变更及令牌撤销，补录至当前状态后开放受影响的访问。无法核对的令牌重新签发并撤销旧令牌。验证连接加密密钥和登记凭据，按需重建分析单元搜索向量。恢复证据包含恢复点、耗时、权限和发布查询校验。

### 已发布输出的新鲜度

在 macOS 或 Linux 上使用 Python 3.9 及以上版本。运行环境注入已有 Agent 的 `RULEHUB_API_KEY` 和 `RULEHUB_URL`。地址支持 HTTPS，本机回环地址也支持 HTTP。脚本对指定服务版本发起一次同步只读查询，沿用该 Agent 当前的订阅、组织和字段权限，调用会计入服务日志和配额。

例如，以下配置检查授权设备数据中最久未更新的一条记录。将主题、服务版本、章节、数据集、字段名及必需的业务参数换成发布契约中的实际值，将配置保存为 `freshness.json`。

```json
{
  "topicCode": "device_status",
  "serviceVersion": 3,
  "output": "data",
  "sectionCode": "devices",
  "datasetId": "inventory",
  "params": {},
  "watermarkPath": "/sections/*/datasets/*/records/*/data/updated_at",
  "aggregation": "oldest",
  "maxAgeSeconds": 3600
}
```

```sh
python3 scripts/check_freshness.py freshness.json
```

- 支持 `data` 加工数据、`conclusions` 结论及 `rules` 规则。结论可选择已授权的证据字段，例如 `/sections/*/datasets/*/conclusions/*/evidence/updated_at`。规则可选 `sceneCode` 查详情。规则默认列表只有版本等元数据，契约未提供可信的更新时间时，该项报告未知。
- `watermarkPath` 从响应根开始，支持 JSON Pointer 的 `~0`、`~1` 转义、从零开始的数组下标和选择数组全部元素的 `*`。水位须为带 `Z` 或明确 UTC 偏移的 RFC 3339 时间。请由业务方确认字段含义，例如批次完成时间、设备最后上报时间。脚本只读取指定字段，HTTP Date 和查询时间均不能作为水位。
- `oldest` 衡量选中样本的最大滞后，适合检查每个设备或分区。`latest` 衡量最近一次更新，适合检查本次查询范围内是否出现新数据。任一选定值缺失、无法解析、在未来，或响应仍有下一页，整次结果均为未知。可通过契约支持的参数缩小范围。结论只适用于匹配且可见的样本。
- 输出为单行脱敏 JSON。退出码 `0` 表示水位在阈值内，`1` 表示过期，两者均含向上取整的 `lagSeconds` 和样本数。`2` 表示无法判定，`3` 表示查询失败（如鉴权失败、超时、响应超过 1 MiB），`4` 表示配置或凭据输入无效。单次查询限时 20 秒。采集端可按退出码告警，无需记录原始行或令牌。隔离回归运行 `python3 scripts/test_check_freshness.py`。

## 企业 HTTPS 入口与本地验收

现有本地部署继续使用其回环地址。接入企业反向代理时，构建正式 IAM 版本，配置 `RULEHUB_PUBLIC_ORIGIN=https://rules.example.org`，将 `RULEHUB_TRUSTED_PROXIES` 设为实际代理到后端的对端 CIDR。Compose 模式下填写容器实际看到的对端地址。将 `HAIER_IAM_REDIRECT_URI` 和 IAM 登记值均设为 `https://rules.example.org/idp/callback`。域名及地址在此仅作配置示例。

代理终止 TLS，保留原 Host，并限制后端监听端口的可达范围。管理端写请求校验配置的 HTTPS 来源及 CSRF。以 Nginx 为例，在已配置域名和证书的 HTTPS server 内使用以下转发配置。

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_set_header Host $http_host;
    proxy_http_version 1.1;
    proxy_buffering off;
    proxy_read_timeout 150s;
}
```

如果管理台发布在 `/rulehub/`，构建前端时设置 `RULEHUB_BASE=/rulehub/`，运行服务时设置 `RULEHUB_PUBLIC_ORIGIN=https://rules.example.org/rulehub`。将 `HAIER_IAM_REDIRECT_URI` 和 IAM 登记的回调地址都设为 `https://rules.example.org/rulehub/idp/callback`。上述 Nginx 配置相应使用 `location /rulehub/` 和 `proxy_pass http://127.0.0.1:8080/;`，由代理在转发时去掉前缀。浏览器收到的登录 Cookie 路径应为 `/rulehub/idp/callback`。更新后从管理台重新发起登录，以取得新 Cookie。

主题接口与后台任务共享 PostgreSQL 配额。默认每个 Key 每分钟 120 次、同时执行 4 次，可通过 `RULEHUB_AGENT_REQUESTS_PER_MINUTE` 和 `RULEHUB_AGENT_MAX_CONCURRENT` 调整。源端请求另有超时与扫描上限。每个实例有两个后台任务协程，每个 Key 最多有 12 个待处理或执行中的任务。异步作业和执行结果保留 24 小时，到期后拒绝重取并定期清理。停用凭据、调整表级授权或退役依赖会影响归档读取。管理页显示最近 24 小时各调用方的调用量、成功率、P95 耗时、限流和超时次数。

本地验收使用当前服务管理方式、现有 IAM 与模型配置。隔离联调覆盖 PostgreSQL、Oracle、MySQL、StarRocks 和 HTTP；企业域名、证书和组织内真实下游 Agent 需要在相应环境另行验收。

Pi 的 `pi_workflow` 日志按请求和模型记录尝试次数、提供用量的尝试数及各类 token。可选配置 `RULEHUB_PI_USD_PER_MILLION` 为 JSON 对象，填入 `input`、`output`、`cacheRead`、`cacheWrite` 四项的实际约定单价（美元/百万 token）。仅当全部尝试均报告用量且已配置单价时输出 `estimatedUSD`。
