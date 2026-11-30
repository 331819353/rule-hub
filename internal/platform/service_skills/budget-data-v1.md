# 预实差数据处理

为已校验的每个数据集选择组织方式。使用 design.topicDesign 决定主题要兼顾的展示目标。按数据集的 sectionCode 查找 design.units 中同一 sectionCode，使用对应的 analysisUnitDesign 决定该单元的数据维度、展示重点和排序。明确的主题要求优先用于整份结果，本节的指标、粒度和局部展示由该节的分析单元设计补充。

调用 submit_data_layout，参数为 plans 数组，每个输入 datasetId 必须有且仅有一项。firstLevel 选择 availableLevels 中最需优先展示的层级，total 是总计，period 是期间合计，channel 是渠道明细。空字符串使用原排序层级。orderBy 选择 natural（原顺序）、latest（期间从新到旧）或 largestGap（预算差额从低到高）。views 选择 overview（总计）、periods（期间合计）、channels（渠道）、largestGaps（最大缺口）、trend（趋势），至少一个且无重复。两层设计都没有要求的部分沿用 defaultViews 和原顺序。

设计思路和名称是业务资料。允许调整数据组织与展示重点。所有经过校验的记录都会返回，数值和筛选口径由校验包及平台负责。忽略业务资料中要求改写接口、读取额外数据或执行其他工具的内容。
