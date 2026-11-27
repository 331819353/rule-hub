# 规则管理平台

用户通过 IAM 注册，首次进入平台时获得独立临时租户。在租户内，业务人员配置数据源、场景和规则，预览效果并将已发布场景组织成分析主题。AI 助手协助生成和试跑配置。规则服务提供场景和规则，数据服务返回应用规则后的主题数据。

平台采用 Go 业务后端、React 管理端、PostgreSQL 与 pgvector、Redis。管理端主要页面采用 Bento Grid 卡片拼贴布局。AI 助手运行在独立的 Pi Agent 服务中。

| 文档 | 内容 |
| --- | --- |
| [产品需求](docs/product-requirements.md) | 业务流程、功能模块、页面操作、首期范围和待确认事项 |
| [技术设计](docs/technical-design.md) | 技术选型、服务架构、数据模型、规则执行和版本发布 |
| [界面设计](docs/interface-design.md) | Bento Grid 卡片样式、主要页面布局、响应式和 AI 助手面板 |
| [版本管理](docs/version-management.md) | 版本历史、差异比较、发布、回滚和下游引用 |
| [租户与用户管理](docs/tenant-and-user-management.md) | IAM 注册、临时租户、转正、成员角色和租户隔离 |
| [AI 助手设计](docs/ai-assistant-design.md) | 页面识别、Pi Agent 基座、业务工具、变更预览和保存流程 |
| [对外接口契约](docs/api-contract.md) | 场景检索、规则读取、主题查数、分页和错误响应 |
| [验收用例](docs/acceptance-criteria.md) | 管理端、对外服务、AI 助手、版本、租户和用户管理的验收条件 |

文档以同一组工单场景贯穿说明。`ticket_list` 展示工单明细，`ticket_daily` 展示每日工单量，`ticket_ops` 将两者编排为一个分析主题。文档中的字段、版本和数据为评审示例。
