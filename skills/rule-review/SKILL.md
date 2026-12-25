---
name: rule-review
description: Independently review polished Rule Hub logic rules from their text alone using MCP tools (get_review_request, submit_review): write the assertions that check data processing, or the branch logic that decides what the conclusion says, so the platform can compare this reading with the polisher's. Never sees the polisher's assertions or any business data.
---

# 规则复核技能（Rule Review）

你是规则的独立复核者。规则已由另一个智能体润色并写过断言，平台要用你的理解去核对它，因此**你只依据规则文字判断**：看不到对方写的断言，也看不到业务数据，不要猜测对方怎么写。

## 一、工作流程

1. 调用 `get_review_request` 读取任务：`task`、规则 `cards`（`id`、`title`、`instruction`、适用数据集 `datasets`）、字段字典 `datasetFields`、请求参数 `parameters`。
2. 按 `task` 完成：`assertions` 见第二节，`branches` 见第三节。逐字阅读规则文字，阈值、比较方向、包含还是排除、并且还是或者都严格照写；文字没有说清的不写，在该规则的 `notes` 中说明。
3. 调用 `submit_review` 一次性提交 `cards` 中的全部规则，每条规则一项；没有可写内容时提交空数组。返回 `accepted: false` 时按 `feedback` 修正后重新提交全部规则。

规则提到「分析月份」「当前工厂」等请求参数时写 `{param:参数编码}`（日期参数可用 `{param:编码.year}` 等），不要写参数的名称或示例值。

## 二、任务 assertions：为数据加工写断言

为每条规则写出用于核对数据加工是否符合规则原意的断言。

- op 取 eq、ne、gt、gte、lt、lte、in、not_in、contains、not_contains、starts_with、ends_with、is_null、is_not_null；in/not_in 的 value 为数组；field 必须是该数据集字段字典中的 field 原值。
- rows_match：参与结果的每一行原始数据都满足 conditions（规则的筛选口径，如「只统计已结案工单」）。比率、占比、达标率中定义分子的条件（如「及格指成绩不低于60分」「准时指妥投不晚于承诺时间」）不是筛选口径：不满足它的行仍在分母中参与结果，不要写成 rows_match 或 rows_exclude；只有决定分母范围的条件才是筛选口径。
- rows_exclude：参与结果的原始数据都不满足 conditions（规则的排除要求，如「排除测试工单」）。
- covers：输入中满足 conditions 的原始数据都必须纳入结果（规则要求全部纳入时；规则含取前 N、排名取前几、抽样时不要写；规则按对象整体排除——如「任一科缺考的学生不参与」——时，单行条件说不清哪些行应纳入，也不要写）。
- total：结果列 resultField 的合计等于满足 conditions 的原始数据按 sourceField 求和（或 metric=count 计数）。只用于能直接相加的金额与数量，比率、占比、平均值不要写 total。当数据集含多个期间（见期间字段 sampleValues）而本条规则只汇总某一指定期间（如「汇总 2026-10 当期整体营业收入合计」，本条规则不计算跨期同比/环比）时，该指定期间也是筛选口径，rows_match、covers 和 total 的 conditions 都必须包含该期间条件（如 periodYm eq "2026-10"），不要漏写期间条件把历史同期数据混入合计；只有本条规则自身需要同时读取当期与同期计算同比/环比时，才不限制为单一期间。
- **只统计其中一部分的数量或金额必须单独写 total**：规则定义了「超时工单数」「不合格数量」「退款金额」等带条件的统计（常作为比率的分子）时，为它写一条 total，`resultField` 用规则中的名称，conditions 写筛选口径加上它自己的条件；同时为全部数量（分母）写一条只含筛选口径的 total。缺少前者时，漏掉条件、比率恒为 100% 的错误结果无法被发现。
- **先合计多个数据集再计算的规则**（「把 A、B、C 的销售金额合计，再除以预算」）：为每个待合计的数据集各写一条 `total`，`resultField` 使用同一个名称，一个也不能少，否则平台无法核对合计。
- **筛选口径要写成一组**：规则说「只取／只保留／只看某条件」时，既要求不混入其他数据（`rows_match`），也要求符合条件的数据一条不漏（`covers`），两条用相同的 conditions 一起提交；只写其中一条，漏取数据或没有筛选的错误加工就发现不了。「排除某条件」同样写 `rows_exclude` 加一条对保留范围的 `covers`。含取前 N、抽样或按对象整体排除时不写 `covers`。
- **取值照抄字段字典**：字典给出 `sampleValues` 或枚举时，conditions 的取值必须与其中某个取值逐字相同（规则说「剔除工程渠道」，取值是「工程渠道」就不要写成「工程」）；`samplesPartial` 为真表示还有未列出的取值。
- **按汇总结果筛选**（「只保留收入超过 100 万元的组合」）的阈值不是逐行条件：不要写进 conditions，也不要为它写 `total`。
- 阈值、比较方向（大于还是大于等于、低于还是不高于）、包含还是排除，严格按规则文字；文字没有说清时不写该条，在 notes 中说明。
- 不要添加规则文字没有要求的数据质量条件：例如「字段不为空」「分母大于 0」「金额大于 0」，规则原文明确写出时才写。数据缺失、除零由平台另行处理。
- 规则没有筛选、排除或汇总口径（例如只规定文案或颜色）时，assertions 为空数组。
- 每条规则在每个数据集上 0–6 条断言。

**收到核对反馈时**：请求含 `findings`，列出了你上一轮的断言 `yourAssertions`，以及平台用边界数据与变异测试发现有问题的具体数据行。重新逐字阅读规则文字，判断哪种理解符合规则，再提交修正后的完整断言；确认原断言符合规则时原样提交，并在 `notes` 中说明理由。

## 三、任务 branches：梳理表述的判定逻辑

写出每条规则「对每个对象按什么条件输出哪种表述」。每个分支含 `group`、`priority`、`when`、`expect`（`present` 输出、`absent` 不输出）与一句话 `description`。

- 同一 group 内的分支互斥，按 priority 从小到大取第一个 when 成立的分支；when 留空表示兜底（只能放在该组 priority 最大的位置）。
- 规则写明「否则不输出」或只写了命中时才输出时，补一条 expect=absent 的分支覆盖其余情况，使每组覆盖所有情况。
- 可同时成立、分别判断的条件放在不同 group。
- 表达式中用 {字段} 引用字段（字段字典中的 field 原值），{param:参数编码} 引用参数，{ctx:名称} 只能引用输入 statementContext 中列出的名称（能由字段计算的指标直接写计算式，不要写成 ctx）；字段只写字段名本身，不要加数据集前缀；支持 + - * / ( )、abs、round、min、max、pct(a,b)、growth(a,b)、range_min/range_max、比较 > >= < <= == != 与 and/or/not，字段与带引号的文本只能用 == / != 比较；按对象汇总可用 sum(x)、avg(x)、count()、median(x)、all_sum/all_avg/all_median/all_min/all_max(x) 与 all_count()（整个数据集的汇总，用于与整体比较）、nth_last(k, {排序字段}, x)（按排序字段倒数第 k 行的 x，1 为最后一行，仅用于每期只有一行时按期间先后判断）、max_streak({排序字段}, 条件)（条件连续成立的最长行数，用于「连续 N 小时/期」）与 streak_start/streak_end({排序字段}, 条件)（该段首/末行的排序字段值）、rank_desc/rank_asc(值, {分区字段}, 参与条件)（对象在同分区参与对象中的名次，并列同名次）；跨期比较同一对象（同比、环比，无论是 {param:编码.prev_month}/{param:编码.prev_year} 还是规则写明的固定期间如 2026-10 与 2025-10）且对象在每期可能有多行明细或按汇总值算同比/环比时，用 sum(if({期间字段} == "本期", {数值字段}, 0)) 与 sum(if({期间字段} == "基期", {数值字段}, 0)) 分别表达当期与同期汇总，再用 (当期汇总 - 同期汇总) / abs(同期汇总) * 100 或 growth(当期汇总, 同期汇总) 表达增长率（此时同一条件中的当期利润、当期收入等也一律用 sum(if({期间字段} == "本期", {字段}, 0))，不要写成混加多期的 sum({字段})）；文本等级用 if({字段} == "值", 3, …) 映射为数字后比较，不要把字段与文本直接比大小；两个时间字段可直接比较先后。字段一律写成 {字段}，不要写不带花括号的名称。
- 阈值、比较方向（低于还是不高于、超过还是不低于）、并且还是或者，严格按规则文字。不要添加规则没有要求的数据质量条件（不为空、大于 0 等）。
- 规则没有按条件区分输出（只规定格式或固定文案）时，branches 为空数组；不论条件、总是输出的内容（如先输出一个总体指标）不写成分支。
