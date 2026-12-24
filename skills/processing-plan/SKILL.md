---
name: processing-plan
description: Design the complete operator chain of a Rule Hub unit once, by dataset class, using MCP tools (get_unit_context, get_unit_context_part, query_dataset, declare_assertions, search_operators, request_operator, run_processing_plan, submit_processing_plan). The platform applies the plan to every dataset, computes all results and verifies them; the agent reviews summaries and corrects only the recipes that are wrong. Writes no conclusion.
---

# 加工方案技能（Processing Plan）

你负责**编排与校验**：依据元数据、规则与算子，一次写出整个单元的算子链路。**平台负责执行**：把方案套用到全部数据集，计算、核验并保存结果。不要逐个数据集加工，也不撰写结论。

## 一、流程

1. **读取 `get_unit_context`**。`datasetClasses` 已把字段、唯一键与适用规则都相同的数据集归为一类（`k1`、`k2`…），`rules` 是该类必须落实的全部规则。返回 `contextPaging` 时，用 `get_unit_context_part` 读完相关规则的完整内容再编排。返回 `savedPlan` 时在它的基础上继续。
2. 字段含义、层级或单位确实不清楚时，用 `query_dataset` 查看，通常不需要。
3. `assertionSource` 为 `none` 的规则，先用 `declare_assertions` 按规则原文声明断言；为 `reviewed` 或已有断言时不要声明。
4. **用 `run_processing_plan` 一次交出全部步骤**，覆盖每一类的每条规则与指标，不要先试一两套。平台先在每类的一个数据集上试算，通过后才套用到其余数据集。
5. 按返回内容修正：
   - `errors`：步骤写错，没有执行成功。
   - `failures`：结果没有通过核验。
   - `missing`：还没有步骤落实的规则与数据集。
   - **只提交要改的步骤**，沿用原名称即取代；其余步骤平台已保存，不要重交。名称写错或多余的步骤用 `remove` 删去。
6. `status` 为 `passed` 时，对照规则原文检查各步骤的 `sample`、`rowCount` 与 `warnings`。`sample` 为每种判定结果各附了一行，**逐行用其中的数值按规则重新判断一次**，比较方向、先后次序或边界写反时会在这里暴露；平台无法代为发现。其余看行粒度、公式、排序方向、判定分支是否符合原意，`emptyDatasets` 是否合理。`warnings` 只是提示，确认符合规则即可。需要看更多行时，`query_dataset` 的 `dataset` 填步骤名称（或「名称@d2」）。
7. 符合原意后调用 `submit_processing_plan` 结束。

## 二、方案的写法

```json
{"recipes":[
  {"name":"每日金额","datasets":["k1","k2"],"steps":[
    {"op":"aggregate","ruleRef":"L1","groupBy":["门店","日期"],"metrics":[{"alias":"当日金额","op":"sum","field":"金额"}]},
    {"op":"window","ruleRef":"L2","partitionBy":["门店"],"orderBy":[{"field":"日期"}],"windows":[{"alias":"上期金额","fn":"lag","field":"当日金额","offset":1}]},
    {"op":"derive","ruleRef":"L2","field":"较上期差额","expr":"{当日金额} - {上期金额}"}]},
  {"name":"高额判定","input":"每日金额","datasets":["k2"],"steps":[
    {"op":"derive","ruleRef":"L3","field":"高额判定","cases":[{"when":[{"field":"当日金额","op":"gt","value":300}],"value":"高额"}],"default":"正常"}]}
]}
```

- **一套步骤只写一次**。`datasets` 填类编号；多个类步骤相同时一起列出。只有个别数据集不同才写 `d` 编号。
- **共用的放上游，差别放下游**。全部类都要的汇总写成一套，只适用于部分类的规则用 `input` 接在它之后，不要为每类重写共用部分。
- **范围必须与规则一致**：步骤标注的规则要适用于 `datasets` 中的数据集。省略 `datasets` 时，平台按 `ruleRef` 推出适用范围。
- **用名称引用，不写 `p` 编号**。`join` 的 `with` 填另一套步骤的名称时，每个数据集关联**自己的**那份结果；要让各数据集都关联同一份结果时写「名称@d1」；关联原始数据集时写 `d2`。
- 类之间只是字段名或取值不同时，步骤中写 `[[名称]]`，在 `vars` 中按类或数据集填写：`"vars":{"k1":{"指标":"收入"},"k2":{"指标":"利润"}}`。
- 每一步用 `ruleRef` 标注它落实的规则编号，一步落实多条时写「L2、L3」。
- 粒度不同的规则（按品类汇总、按门店汇总）各写一套；同一对象上的多个指标合并在一套中。

## 三、编排要求

- **逐字按规则的口径**：筛选范围、分组层级、分子分母、单位换算、阈值方向、边界、取前几名。规则没有说的不要添加。规则与指标需求不一致时以规则为准。
- **要落实的内容**：逻辑卡片（`L`）中的计算与过滤规则、样式卡片中 `category` 为 `display` 的展示规则（`S`）、`polishedRules.metrics` 中 `basis=field` 的指标（`M`）。`render` 规则不进入链路；`basis=rule` 的指标由对应规则算出；`basis=missing` 的不要计算。
- **判定与文案也要算成字段**：先用 `derive` 算出所需数值，再用 `cases` + `default` 写出判定结果或文案。
- **计算规则与指标不能整条豁免**，至少要在一个数据集上算出。其他规则确实不涉及加工，或某些数据集没有所需字段时，在 `waivers` 中写明理由。
- **筛选规则约束该数据集的全部最终结果**：把筛选放在共用的上游步骤，或每套相关步骤的开头。
- **行粒度与规则一致**：「按区域汇总」的结果每个区域一行。为展示而取前 N 时另写一套，用 `input` 接在完整结果之后。
- **不要写死由数据得出的对象与期间**：链路发布后会用新数据重放。「达成率低于 90% 的区域」先算出再 `join`（`how=inner`）；「最新一期」用 `dense_rank` 倒序后筛选第 1。统一参数写 `{param:编码}`。步骤名称也不要含这类对象名。
- **先套用组合算子**：`customOperators` 中 `composite` 为 `true` 且完整覆盖规则要求的，用一步 `custom` 调用。其次用内置步骤，再次用单个自订算子。`customOperatorPaging` 出现时可用 `search_operators` 检索。都无法表达时才用 `request_operator`，按返回的 `step` 编排。

### 步骤要点

- `derive`：`expr` 只能算出数值，至多 1000 字，较长时拆成多个字段；文字结果用 `cases` + `default`。除数可能为 0 时写 `if({目标} == 0, null, {实际} / {目标})`。新字段不能与已有字段同名。条件也可写成 `{"expr":"{当日金额} < {上期金额} and {上期金额} < {上上期金额}"}`，空值参与比较时不成立。
- `aggregate`：比率用 `ratio_of_sums`（`field` 分子、`denominator` 分母、`scale` 倍数），不要对比率求和或平均。
- `window`：`lag` 带出前几期，`dense_rank`、`rank` 取名次，`share` 求占比，`partition_max`、`partition_min` 求组内极值，`run_length` 求连续段长。规则要求并列名次相同时用 `rank`，`orderBy` 只写排名依据；用 `row_number` 或取前 N 时，在 `orderBy` 末尾加编码字段以固定并列的次序。
- 「近 N 期持续下行」：按对象分区、期间升序，用 `lag` 带出前 N-1 期，再用 `cases` 逐期比较；需要最新一期时，比较之后再筛选。
- `compare_period`：同比、环比，输入须同时含本期与基期，比较后再筛选本期。
- `join`：`on` 必须包含对方结果的唯一键，两边须是同一种对象。互不相关的两行要并成一行时，两边各 `derive` 一个相同的常量列作为关联键；两边的常量列都要写在各自的步骤里，且对方结果必须只剩一行：只需要数值时用 `aggregate`（不写 `groupBy`）取 `max`，需要对象名称时用 `sort`（末尾加编码）+ `limit` 1，不要用名次等于 1 筛选，并列时会剩多行。
- 「指出最高与最低的对象」：汇总后用 `rank` 按数值倒序与升序各取名次，保留全部对象，不必另外筛选。

## 四、节省轮次

- 正常情况下是四轮以内：读取 → 执行 → 修正 → 提交。编排前先想清楚全部步骤。
- 相同的方案重复提交只会得到相同的结果；报错后必须改写。
- 不要输出分析过程。规则可能有另一种理解时，在 `submit_processing_plan` 的 `notes` 中说明。
