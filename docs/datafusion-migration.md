# DataFusion 算子计算服务

## 调用路径

Rule Hub 在构建时嵌入 [operators.yaml](../internal/datafusion/operators.yaml)，启动时严格解析一次。编排界面、Agent 搜索、参数检查、已发布执行图校验和查询编译都读取这份清单。管理接口 `GET /api/v1/admin/records/{contentScope}/studio/operators` 的内置卡片带有 `engine=datafusion`。

| 清单字段 | 用途 |
| --- | --- |
| `version` 和 `engine` | 约束清单格式与计算服务 |
| `methods` 和 `shared` | 75 个调用方法及其中共用于明细链的 5 个方法，含阶段、签名、提示和示例 |
| `nodes` | 25 种指标图节点的版本、阶段与父节点数量 |
| `processing` | 筛选、派生、汇总、排序、选列、截取、关联、窗口、期间比较和透视 |
| `queries` | 数据集查询，含分组、抽样与分页 |

变更契约须同时实现编译器和测试，按用途补齐分类。修改 YAML 后重新构建 `rulehub`，不能在线注入 SQL、执行代码或连接参数。未知字段、重复名称、格式或后端错误会使启动失败。

- Go 负责权限、输入契约、计划编译、受限的来源读取与下推、Arrow 编解码、血缘及展示。已授权的来源汇总可作为输入。独立的报告校验与证据核对不能替代执行服务。
- 明细计划由 [datafusion_compile.go](../internal/engine/datafusion_compile.go) 生成，指标节点由 [datafusion_metric.go](../internal/engine/datafusion_metric.go) 生成。加工和数据集查询共用 [process_compile.go](../internal/platform/process_compile.go)。组合算子展开后复用同一编译过程。
- [server.py](../datafusion/server.py) 为每次执行创建隔离的 DataFusion 会话。筛选、关联、分组、排序、窗口、采样和投影在 DataFusion 中运行。[functions.py](../datafusion/functions.py) 注册精确分数、文本、统计及业务日历函数。用户编写的脚本继续由独立的 `scripts` 沙箱处理。
- 不再选择旧计算模式。执行服务不可用、过载、超时、编码失败、收到不完整结果或超出资源预算时，拒绝本次结果并返回错误。不会在 Go 本地重算。

## 行为与边界

明细及指标比较尽量保留精确值。循环小数使用分子、分母或最简分数，显示时才按指定精度舍入。加工步骤继续按六位小数交付计算值。超出 DECIMAL256 或函数精度预算时明确失败。日期按原书写格式查找前一期，跨年周按 ISO 周处理。交叉与条件关联在展开前核实两侧实际行数和比较预算。

混合类型列的排序、排名、最小值与最大值使用统一顺序。升序依次为 NULL、空字符串、数值、其他文字，同值按输入次序稳定排列。旧规则在数值间按数值比较、在异类间按文字比较，会产生循环次序。含数字和非数字期间标签的列也受此调整影响，连续期间宜统一字段格式。过滤条件仍按原来的比较规则解释。

## 运行与排查

两个服务只通过 `/run/rulehub-datafusion/engine.sock` 传输。计算容器无网络，不访问数据库或持久化结果。每条查询的输入、临时表、溢写文件由父进程按子进程生命周期回收。应用的请求截止时间短于下表配置时，沿用较短的时限。

| 环境变量 | 默认值 | 范围 |
| --- | ---: | --- |
| `RULEHUB_DATAFUSION_TIMEOUT_SECONDS` | 300 | 含排队、传输及计算的调用时限 |
| `RULEHUB_DATAFUSION_QUEUE_SECONDS` | 15 | 单个请求等待执行名额的上限 |
| `RULEHUB_DATAFUSION_PARALLEL` | 2 | 同时运行的业务工作进程数 |
| `RULEHUB_DATAFUSION_MEMORY_MIB` | 256 | 每次查询的 DataFusion 内存池 |
| `RULEHUB_DATAFUSION_TEMP_MIB` | 512 | 每次查询输入、临时表与溢写总额 |

应用先发送 `Q`，收到 `A` 后才上传数据。最多保留 32 个待处理的业务连接，队满或等待过久返回繁忙。计划未按时到达会释放名额，调用方取消时关闭连接并停止工作进程。正常查询必须收到完整结果和结束帧。探针使用独立名额，发送 `H` 后实际运行固定求和查询。繁忙不一定导致探针失败。

使用项目已有运行配置，在本机确认外接盘已挂载且 Docker 上下文为 OrbStack 后执行以下命令。

```sh
docker context show
docker image ls
scripts/check-rulehub
scripts/rulehub-compose build datafusion rulehub
scripts/rulehub-compose up -d --no-deps --no-build --wait datafusion
scripts/rulehub-compose up -d --no-deps --no-build --wait rulehub
scripts/rulehub-compose ps
curl -fsS http://127.0.0.1:18080/healthz
```

`/healthz` 在平台库可连接、计算探针成功时返回 `status=ready` 和 `datafusion=ready`。排查时分别看 `queueMs`、`dataFusionMs`、`inputBytes`、`peakRssBytes` 及脱敏后的 `reason`。总耗时包含等待时间。持续排队先检查并发和慢查询。调整并发或临时空间时一起核对容器内存、tmpfs 和进程限额。默认两名业务工作进程共用 1100 MiB 的 tmpfs，临时文件也会计入容器内存。

## 验证

检查脚本优先使用 `RULEHUB_TEST_DATAFUSION_SOCKET` 指定的计算实例，否则使用已挂载的默认套接字或创建一次性隔离计算容器。测试不创建数据库。只在专用的双工作进程测试实例上设置 `RULEHUB_TEST_DATAFUSION_QUEUE=1`，它会短暂占满业务名额来检查取消与探针。

固定和随机用例校验 1,300 份明细结果、5,151 份加工与查询结果的摘要，另有明细扩展、指标、资源限制及协议中断测试。混合列排序变更单独核对了 53 份受影响的参考结果。使用 `RULEHUB_MEASURE_CONCURRENT_ROWS=500` 可运行 `TestProcessEngineConcurrency`，比较 1、2、3、4、8 个并发调用者的完整输出和血缘。
