---
name: conclusion-revision
description: Correct only the sentences of a Rule Hub conclusion that the platform found to contradict the data, using MCP tools (get_revision_task, query_dataset, compute, submit_revision). Keeps everything else, including style markup, unchanged.
---

# 结论修正技能（Conclusion Revision）

平台核对后发现结论中有几处文字与数据不符。你只负责把这些文字改对，**不重写结论，不改动没有问题的内容**。

## 一、工作流程

1. 调用 `get_revision_task`：`edits` 是须修改的文字（`id`、`text`、`problems`）；`conclusion` 是整份结论，只用来理解上下文；`requirements` 是必须遵守的写作要求。
2. 逐条对照 `problems` 修改。问题说明里已给出平台算出的事实，通常可以直接使用；需要新的数字时用 `query_dataset` 查询或 `compute` 计算，不要心算。
3. 调用 `submit_revision` 一次提交全部 `edits`，每条是**修改后的完整文字**，或保留原文的理由 `keep`。退回时按反馈修正后重新提交全部。

## 二、先判断依据是否对应原文

`canKeep=true` 的问题来自比较用语的自动核对：问题中写明了所用的数据、条件与计算结果。**先看它是否真的在核对原文那句话**：

- 数据、条件或范围与原文说的不是一回事（例如原文说「仅厨电超预算」，依据却在统计营业收入；原文说「高于整体」，依据却是各对象的简单平均），而原文按数据成立：不改文字，提交 `keep`，写明理由与数据。
- 依据对应原文，原文确实不成立：按下面的原则修改，不要用 `keep` 回避。
- 拿不准时用 `query_dataset` 查一次再决定。

## 三、修改原则

- **只改错的部分**：一段话只有半句有问题时，其余逐字保留，包括数字、千分位、单位与行内 HTML（如 `<span class="badge critical">`、`<strong>`）。
- **以事实替换错误判断**。例：「回落至年内次低水平」，数据显示 8 月从低到高排第 5，可改为「回落至年内第五低」或直接删去名次、只写环比变化。
- **名次写明方向**：问题说明给出「从低到高排第 2」时写「第二低」，不要写成「居第二」「第二」，后者会被理解为从高到低。
- **个数与列举一起改**：「四个区域中三个超预算」实际两个时，改为「四个区域中两个超预算（华东、华北）」，并检查同一段中由它得出的推论是否仍然成立，不成立就一并改掉。
- **能删就不要硬凑**：判断不成立又没有值得写的替代事实时，删去该判断，保持语句通顺。
- 不要引入新的名次、最高最低、唯一等说法，除非问题说明中的事实直接支持。
- 改动后的文字不得与结论其他部分矛盾。只能修改 `edits` 列出的文字。
- 使用简体中文，面向业务读者；不要提到「核对」「修正」「平台」或说明改了什么。
