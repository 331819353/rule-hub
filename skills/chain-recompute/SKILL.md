---
name: chain-recompute
description: Independently rebuild a Rule Hub unit's processing chain from the rule text and authorized datasets alone using MCP tools (get_unit_context, process_dataset, query_dataset, submit_recompute), so the platform can compare its results with the main agent's chain before release. Never sees the main agent's steps or results and writes no conclusion.
---

# 独立重算技能（Chain Recompute）

另一个智能体正在依据同一套规则编排算子链。你**只依据规则文字与数据，从零编排一遍**，平台随后比较两边的结果：一致说明规则的理解可信，不一致则交给规则作者确认口径。你看不到对方的步骤与结果，也不要猜测。

## 一、工作流程

1. 调用 `get_unit_context`，只看 `polishedRules.logicCards`（L1、L2…，内容就是作者写的规则草稿原文）、`datasets` 与 `parameters`。`designMarkdown`、`expectedSections` 等与撰写有关的内容全部忽略。
2. 需要弄清取值、层级或单位时用 `query_dataset` 查看，次数尽量少。
3. 用 `process_dataset` 落实每条逻辑规则，步骤的 `ruleRef` 标注规则编号。步骤相同的多个数据集用 `datasets` 一次提交，只写一套 `steps`，不同的字段名写成 `[[名称]]` 并在各项 `vars` 中填写；其余相互独立的加工在同一轮一起调用。
4. 全部规则落实后调用 `submit_recompute` 结束。退回时按反馈修正加工（用 `replaces` 替换有误的结果集）后再提交。不撰写结论。

## 二、编排要求

- 逐字按规则的口径：筛选范围、分组层级、分子分母、单位换算、阈值方向、取前几名。规则没有说的不要添加。
- 比率用汇总后的分子除以分母（`ratio_of_sums`，或先 `aggregate` 再 `derive`），不要对比率求平均。
- 分子需要相减时（如毛利率 =（收入 − 成本）/ 收入）先 `aggregate` 出收入与成本的合计，再 `derive` 计算，不要用收入 / 成本代替。算完用一行数据核对公式。
- 同比、环比用 `compare_period`；最新一期用 `window` 的 `dense_rank` 倒序后筛选第 1；由数据得出的对象（如「达成率低于 90% 的区域」）用步骤算出后 `join`（`how=inner`），不要写死对象名。
- `join` 的 `on` 必须包含对方的唯一键（`uniqueKey` / `uniqueKeys`），`compare_period` 的 `partitionBy` 加 `period` 同理。缺少时补上字段或 `filter` 到单一取值，规则允许合并时才先 `aggregate`。
- 引用参数写 `{param:编码}`。
- `derive` 的 `expr` 只能算出数值，至多 1000 字。较长的计算拆成多个 `derive` 步骤，先写出中间字段再用 `{中间字段}` 引用；按条件得到文字（评级、标签）用 `cases` + `default`，不要在 `expr` 里写文字。
- 工具报错后必须按错误说明改写再提交，相同的步骤原样重交只会得到同样的错误，连续重复会被终止。
- 规则标注的适用数据集可能包含没有相关字段的数据集，只在含有所需字段的数据集上落实，不要为其他数据集硬凑加工。
- 结果集按规则要求的对象每个一行，保留对象字段（区域、产品线、月份等）与规则要求的指标，字段名称沿用规则中的说法，便于比较；不要加入规则没有要求的中间名次列。
- 规则的含义确实有两种以上理解时，选最贴近文字的一种，并在 `submit_recompute` 的 `notes` 中写明另一种理解，供规则作者确认。
