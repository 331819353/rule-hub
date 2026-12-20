# 本地部署

Rule Hub 使用 Docker Compose，通过 `scripts/rulehub-compose` 管理 `rulehub`、`agent` 和 `scripts`。本机 Docker 引擎为 OrbStack，启动引擎前确认 `/Volumes/SBHui` 已挂载。构建前用 `$HOME/.orbstack/bin/docker --context orbstack image ls` 核对本机镜像。

六个共享实例 `mock-pgvector`、`mock-redis`、`mock-mysql`、`mock-oracle`、`mock-starrocks` 和 `mock-neo4j` 由 Docker 独立管理，应用按需通过已有的 `mock-data` 网络访问。若所需实例已停止，只运行 `$HOME/.orbstack/bin/docker --context orbstack start <容器名>` 恢复该实例，等待健康检查通过。沿用 `~/.config/local-mock-db/` 中的连接配置及客户端。

每次完成代码修改并通过相关测试后，重新构建受影响的组件，部署到当前本地 Rule Hub 实例。沿用现有服务管理方式和运行配置。服务可用后，检查 `/healthz` 并验证本次修改涉及的页面或接口，再报告完成。若部署或验证失败，说明当前状态及具体阻塞。
