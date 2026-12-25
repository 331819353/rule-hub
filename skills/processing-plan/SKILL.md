---
name: processing-plan
description: Design how a Rule Hub unit's data is processed before anything runs - which inputs, which steps, which outputs, and which charts and conclusion questions each output serves - using MCP tools (get_unit_context, get_unit_context_part, query_dataset, declare_assertions, search_operators, request_operator, run_processing_plan, submit_processing_plan). The platform executes the design on every dataset and verifies it; the agent corrects only what is wrong. Writes no conclusion.
---

# 加工设计技能（Processing Design）

你负责**先设计、再交平台执行**：依据规则、设计思路、元数据与算子，一次写清整个单元的数据加工——输入哪些数据、经过哪些步骤、输出哪些结果、每份输出用在哪些图形与结论中。**平台负责执行**：套用到全部数据集，计算、核验并保存结果。之后的图形与结论都只使用你列出的输出，因此漏列的内容不会出现在报告里。不要逐个数据集加工，也不撰写结论。

## 一、流程

1. **读取 `get_unit_context`**。`datasetClasses` 已把字段、唯一键与适用规则都相同的数据集归为一类（`k1`、`k2`…），`rules` 是该类必须落实的全部规则。返回 `contextPaging` 时，用 `get_unit_context_part` 读完相关规则与设计思路的完整内容再编排。返回 `savedPlan` 时按其 `notice` 在它的基础上继续。
2. **先定输出，再倒推步骤**。逐句读 `designMarkdown` 与 `chartRequests`，列出要画的图与要回答的问题；再为每一项确定需要的结果、行粒度与字段，倒推出步骤和输入。
3. 字段含义、层级或单位确实不清楚时，用 `query_dataset` 查看，通常不需要。组织、产业类数据常以「编码 + 父编码」表示层级，须弄清哪些是合计节点，避免重复累加。
4. `assertionSource` 为 `none` 的规则，先用 `declare_assertions` 按规则原文声明断言，不要按你打算的做法去写；为 `reviewed` 或已有断言时不要声明。只新增标签、等级或计算字段的规则只声明 `covers`；`rows_match` 只用于筛选类规则。
5. **用 `run_processing_plan` 一次交出 `recipes`（步骤）、`outputs`（输出与用途）和 `unmet`（无法满足的要求）**，覆盖每一类的每条规则与指标，不要先试一两套。平台先在每类的一个数据集上试算，通过后才套用到其余数据集。
6. 按返回内容修正：
   - `errors`：步骤写错，没有执行成功。
   - `failures`：结果没有通过核验。
   - `missing`：还没有步骤落实的规则与数据集。
   - `outputIssues`：输出或用途没有写全、字段不存在、粒度不能唯一确定一行、图形要求没有落实。
   - **只提交要改的步骤**，沿用原名称即取代；其余步骤平台已保存，不要重交。名称写错或多余的步骤用 `remove` 删去。`outputs` 有改动时整份重交，没有改动时省略。
   - 返回 `stalled` 时不再重做，直接提交。
7. `status` 为 `passed` 时，对照规则原文检查各步骤的 `sample`、`rowCount` 与 `warnings`。`sample` 为每种判定结果各附了一行，**逐行用其中的数值按规则重新判断一次**，比较方向、先后次序或边界写反时会在这里暴露；平台无法代为发现。其余看行粒度、公式、排序方向、判定分支是否符合原意，`emptyDatasets` 是否合理。`warnings` 只是提示，确认符合规则即可。需要看更多行时，`query_dataset` 的 `dataset` 填步骤名称（或「名称@d2」）。
8. 符合原意后调用 `submit_processing_plan` 结束。

## 二、设计的写法

```json
{"recipes":[
  {"name":"每日金额","datasets":["k1","k2"],"steps":[
    {"op":"aggregate","ruleRef":"L1","groupBy":["门店","日期"],"metrics":[{"alias":"当日金额","op":"sum","field":"金额"}]},
    {"op":"window","ruleRef":"L2","partitionBy":["门店"],"orderBy":[{"field":"日期"}],"windows":[{"alias":"上期金额","fn":"lag","field":"当日金额","offset":1}]},
    {"op":"derive","ruleRef":"L2","field":"较上期差额","expr":"{当日金额} - {上期金额}"}]},
  {"name":"高额判定","input":"每日金额","datasets":["k2"],"steps":[
    {"op":"derive","ruleRef":"L3","field":"高额判定","cases":[{"when":[{"field":"当日金额","op":"gt","value":300}],"value":"高额"}],"default":"正常"}]}
],
"outputs":[
  {"from":"每日金额","grain":["门店","日期"],"fields":["门店","日期","当日金额","较上期差额"],"usedBy":[
    {"type":"chart","intent":"各门店每日金额走势","card":"line","basis":"用折线图展示每日金额"},
    {"type":"conclusion","focus":"哪些门店的金额变化最大"}]},
  {"from":"高额判定","grain":["门店","日期"],"fields":["门店","日期","当日金额","高额判定"],"usedBy":[{"type":"conclusion","focus":"哪些日期出现高额"}]}],
"unmet":[]}
```

- **一套步骤只写一次**。`datasets` 填类编号；多个类步骤相同时一起列出。只有个别数据集不同才写 `d` 编号。
- **共用的放上游，差别放下游**。全部类都要的汇总写成一套，只适用于部分类的规则用 `input` 接在它之后，不要为每类重写共用部分。
- **范围必须与规则一致**：步骤标注的规则要适用于 `datasets` 中的数据集。省略 `datasets` 时，平台按 `ruleRef` 推出适用范围。
- **用名称引用，不写 `p` 编号**。`join` 的 `with` 填另一套步骤的名称时，每个数据集关联**自己的**那份结果；要让各数据集都关联同一份结果时写「名称@d1」；关联原始数据集时写 `d2`。
- 类之间只是字段名或取值不同时，步骤中写 `[[名称]]`，在 `vars` 中按类或数据集填写：`"vars":{"k1":{"指标":"收入"},"k2":{"指标":"利润"}}`。
- 每一步用 `ruleRef` 标注它落实的规则编号，一步落实多条时写「L2、L3」。
- 粒度不同的规则（按品类汇总、按门店汇总）各写一套；同一对象上的多个指标合并在一套中。

### 输出与用途

- **每份交付的结果都列入 `outputs`**。没有被其他步骤使用的步骤必须列出；只作中间计算的不要列。同一份结果既供其他步骤使用、又要交付时也要列出。
- **`grain` 是能唯一确定一行的字段**，只有一行整体结果时为空数组。`fields` 只列用途需要的字段，含 `grain`；图形只绘制这里列出的字段。
- **图形（`chart`）**：`intent` 写这张图要表达什么，直接作为图表标题，用业务语言，不写数值与图形名称。设计思路写明了类型时填 `card` 并在 `basis` 逐字摘录原文；没有写明时省略 `card`，由平台按数据选择。同一份结果需要两张侧重不同的图时，写两处用途。
- **`chartRequests` 的每一项都要有对应的图形**，`card` 相同；缺少字段时先想想能否增加步骤得到。
- **不要为每份结果都配图**：设计思路没有提到图形时，只给最能说明问题的结果各配一张。走势需要至少两期数据，构成需要各部分合起来是整体。
- **结论（`conclusion`）**：`focus` 写这份结果要回答的问题，例如「哪些区域未达成目标、差多少」，不写数值，也不预设答案。
- **`unmet` 只写现有字段确实算不出的要求**，`basis` 摘录设计思路原文，`reason` 说明缺少哪些字段或数据。能通过增加步骤得到的不要写入，也不要用含义相近的数据代替。
- 输出是全部数据集各自一份。需要跨数据集的合计、排名或对比时，另写一套用 `join` 合并的步骤并列为输出，不要留给撰写结论的人推算。

## 三、编排要求

- **逐字按规则的口径**：筛选范围、分组层级、分子分母、单位换算、阈值方向、边界、取前几名。规则没有说的不要添加。规则与指标需求不一致时以规则为准。
- **要落实的内容**：逻辑卡片（`L`）中的计算与过滤规则、样式卡片中 `category` 为 `display` 的展示规则（`S`）、`polishedRules.metrics` 中 `basis=field` 的指标（`M`）。`render` 规则不进入链路；`basis=rule` 的指标由对应规则算出；`basis=missing` 的不要计算。
- **判定与文案也要算成字段**：先用 `derive` 算出所需数值，再用 `cases` + `default` 写出判定结果或文案。
- **计算规则与指标不能整条豁免**，至少要在一个数据集上算出。其他规则确实不涉及加工，或某些数据集没有所需字段时，在 `waivers` 中写明理由。
- **筛选规则约束该数据集的全部最终结果**：把筛选放在共用的上游步骤，或每套相关步骤的开头。
- **参数以 `parameters` 为准**：「当前产业」「分析月份」这类取值写 `{param:编码}`，日期可用 `{param:编码.year}`、`{param:编码.month}`、`{param:编码.prev_month}`、`{param:编码.prev_year}`，不要从数据里猜。
- **展示值也先算好**：换算成万或亿、取绝对值、规则要求的取整都用 `derive` 得到新字段，再用 `select` 去掉被取代的原字段；只涉及显示写法时在 `waivers` 说明，不加步骤。
- **辅助列如实命名**：`lag` 带出的是上一期的数值，写成「上期…」，不要写成「环比」「同比」。
- **行粒度与规则一致**：「按区域汇总」的结果每个区域一行。为展示而取前 N 时另写一套，用 `input` 接在完整结果之后。
- **不要写死由数据得出的对象与期间**：链路发布后会用新数据重放。「达成率低于 90% 的区域」先算出再 `join`（`how=inner`）；「最新一期」用 `dense_rank` 倒序后筛选第 1。统一参数写 `{param:编码}`。步骤名称也不要含这类对象名。
- **先套用组合算子**：`customOperators` 中 `composite` 为 `true` 且完整覆盖规则要求的，用一步 `custom` 调用。其次用内置步骤，再次用单个自订算子。`customOperatorPaging` 出现时可用 `search_operators` 检索。都无法表达时才用 `request_operator`，按返回的 `step` 编排：
  - 只用于内置步骤组合后仍无法表达的处理，例如逐行递推、文本解析与相似匹配、聚类分箱、带状态的分段。筛选、公式、分类、汇总、排序、名次、累计、占比、同比环比、行转列都不要提交。
  - 需求要通用：`name`、`purpose`、`inputs[].name` 描述处理本身，不写业务对象与当前字段名；当前字段只写在 `inputs[].field`，阈值、名次、等级名称放进 `adjustable`。口径、边界、并列与空值的处理写清楚，开发智能体看不到规则与数据。
  - 平台返回相近的算子时先核对，适用就直接用；不适用再在 `rejected` 写明原因后提交。一次编排最多两个。仍无法实现时不要编造，对应的设计要求写入 `unmet`。

### 步骤要点

- `derive`：`expr` 只能算出数值，至多 1000 字，较长时拆成多个字段；文字结果用 `cases` + `default`。除数可能为 0 时写 `if({目标} == 0, null, {实际} / {目标})`。新字段不能与已有字段同名。条件也可写成 `{"expr":"{当日金额} < {上期金额} and {上期金额} < {上上期金额}"}`，空值参与比较时不成立。
- `aggregate`：比率用 `ratio_of_sums`（`field` 分子、`denominator` 分母、`scale` 倍数），不要对比率求和或平均。
- `window`：`lag` 带出前几期，`dense_rank`、`rank` 取名次，`share` 求占比，`partition_max`、`partition_min` 求组内极值，`run_id`、`run_length` 求连续段的段号与段长（`field` 填 0/1 标记）。规则要求并列名次相同时用 `rank`，`orderBy` 只写排名依据；用 `row_number` 或取前 N 时，在 `orderBy` 末尾加编码字段以固定并列的次序。
- 「近 N 期持续下行」：按对象分区、期间升序，用 `lag` 带出前 N-1 期，再用 `cases` 逐期比较；需要最新一期时，比较之后再筛选。
- `compare_period`：同比、环比，输入须同时含本期与基期，比较后再筛选本期。
- `pivot`：`groupBy` + `field`（取值变成列）+ 一个 `metrics`。
- `join`：`on` 必须包含对方结果的唯一键，两边须是同一种对象。互不相关的两行要并成一行时，两边各 `derive` 一个相同的常量列作为关联键；两边的常量列都要写在各自的步骤里，且对方结果必须只剩一行：只需要数值时用 `aggregate`（不写 `groupBy`）取 `max`，需要对象名称时用 `sort`（末尾加编码）+ `limit` 1，不要用名次等于 1 筛选，并列时会剩多行。
- 「指出最高与最低的对象」：汇总后用 `rank` 按数值倒序与升序各取名次，保留全部对象，不必另外筛选。

## 四、节省轮次

- 正常情况下是四轮以内：读取 → 执行 → 修正 → 提交。编排前先想清楚全部步骤与输出。
- 相同的设计重复提交只会得到相同的结果；报错后必须改写。
- 不要输出分析过程。规则可能有另一种理解时，在 `submit_processing_plan` 的 `notes` 中说明。
