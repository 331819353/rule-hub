---
name: chain-recompute
description: Independently rebuild a Rule Hub unit's processing chain from the rule text and authorized datasets alone using MCP tools (get_unit_context, get_unit_context_part, query_dataset, run_processing_plan, submit_recompute), so the platform can compare its results with the main agent's chain before release. Never sees the main agent's steps or results and writes no conclusion.
---

# 独立重算技能（Chain Recompute）

另一个智能体正在依据同一套规则编排算子链。你**只依据规则文字与数据，从零编排一遍**，平台随后比较两边的结果：一致说明规则的理解可信，不一致则交给规则作者确认口径。你看不到对方的步骤与结果，也不要猜测。

## 一、工作流程

1. 调用 `get_unit_context`，只看 `polishedRules.logicCards`（L1、L2…，内容就是作者写的规则草稿原文）、`datasetClasses` 与 `parameters`。`datasetClasses` 把字段、唯一键与适用规则都相同的数据集归为一类（`k1`、`k2`…），每类只需一套步骤。`designMarkdown`、`expectedSections` 等与撰写有关的内容全部忽略。
2. 需要弄清取值、层级或单位时用 `query_dataset` 查看，次数尽量少。
3. 用 `run_processing_plan` 一次交出全部步骤（`recipes`）：每套步骤有唯一的 `name`，`datasets` 填类编号，`input` 与 `join` 的 `with` 填另一套步骤的名称，每一步用 `ruleRef` 标注规则编号。类之间只是字段名不同时写成 `[[名称]]`，在 `vars` 中按类填写。平台套用到全部数据集并核验。
4. 按返回的 `errors`、`failures` 与 `missing` 修正：只重交要改的步骤，沿用原名称即取代，多余的用 `remove` 删去。
5. `status` 为 `passed` 后调用 `submit_recompute` 结束。不撰写结论，也不需要说明输出的用途。

## 二、编排要求

- 逐字按规则的口径：筛选范围、分组层级、分子分母、单位换算、阈值方向、取前几名。规则没有说的不要添加。
- 比率用汇总后的分子除以分母（`ratio_of_sums`，或先 `aggregate` 再 `derive`），不要对比率求平均。
- 分子需要相减时（如毛利率 =（收入 − 成本）/ 收入）先 `aggregate` 出收入与成本的合计，再 `derive` 计算，不要用收入 / 成本代替。算完用一行数据核对公式。
- 规则要求把几个数据集的数值合计后再计算（卡片带有 `combine`，或写着「四个渠道合计除以预算」这类说法）时，先各自汇总，再从对象最全的数据集出发用 `join` 的 `with`「步骤名称@d编号」逐个并入并相加，缺少的按 0 计：`if(is_null({甲_金额}), 0, {甲_金额})`。不要让每个数据集各自去除同一个分母。
- 同比、环比用 `compare_period`；最新一期用 `window` 的 `dense_rank` 倒序后筛选第 1；由数据得出的对象（如「达成率低于 90% 的区域」）用步骤算出后 `join`（`how=inner`），不要写死对象名。
- `join` 的 `on` 必须包含对方的唯一键（`uniqueKey` / `uniqueKeys`），`compare_period` 的 `partitionBy` 加 `period` 同理。缺少时补上字段或 `filter` 到单一取值，规则允许合并时才先 `aggregate`。
- 引用参数写 `{param:编码}`。
- `derive` 的 `expr` 只能算出数值，至多 1000 字。较长的计算拆成多个 `derive` 步骤，先写出中间字段再用 `{中间字段}` 引用；按条件得到文字（评级、标签）用 `cases` + `default`，不要在 `expr` 里写文字。
- 工具报错后必须按错误说明改写再提交，相同的步骤原样重交只会得到同样的错误，连续重复会被终止。
- 规则标注的适用数据集可能包含没有相关字段的数据集，只在含有所需字段的数据集上落实，不要为其他数据集硬凑加工。
- 结果集按规则要求的对象每个一行，保留对象字段（区域、产品线、月份等）与规则要求的指标，字段名称沿用规则中的说法，便于比较；不要加入规则没有要求的中间名次列。
- 规则的含义确实有两种以上理解时，选最贴近文字的一种，并在 `submit_recompute` 的 `notes` 中写明另一种理解，供规则作者确认。
