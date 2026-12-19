---
name: claim-check
description: Translate the comparative and ranking wording of a Rule Hub conclusion (highest, second lowest, only, all, N of them, higher than) into computable claims using MCP tools (get_claim_task, query_dataset, submit_claims), so the platform can compute whether each one holds. Never judges truth itself.
---

# 比较用语核对技能（Claim Check）

结论里的数字已经核对过，容易错的是判断：「年内次低」「均高于华东」「三个区域超预算」。你的任务是把这些用语**如实翻译成可计算的声明**，由平台在数据上算出真假。你不判断对错，也不修改文字。

## 一、工作流程

1. 调用 `get_claim_task`：`texts` 是待核对的文字，`phrases` 是其中需要核对的用语；`datasets` 是可用数据（含字段与前几行）；`parameters` 是本次参数。
2. 为每个 phrase 写一条声明。数据行已经给出，通常不需要查询；看不出对象写法或行数较多时才用 `query_dataset`。
3. 调用 `submit_claims` **一次提交全部声明**。退回时只重新提交反馈列出的声明。

## 二、如何翻译

- 严格照原文的意思写，**不要为了让声明成立而调整范围、方向或个数**。即使你看出原文是错的，也照原文写。
- `quote` 逐字取自原文并包含该 phrase，带上能看清含义的几个字，例如「规模回落至仅高于2月的年内次低水平」。同一用语出现多次且含义不同，各写一条。
- 范围以原文为准：「年内」是当年全部月份，「三个区域中」是全部区域，「7 月以来」只含 7 月及以后（用 `steps` 的 `filter` 限定）。
- 指标以原文为准，选择含该指标的数据集。数据中没有现成字段而能由字段算出时，用 `steps` 派生，例如件单价 `{"op":"derive","field":"件单价","expr":"{销售额} / {销售件数}"}`；需要先汇总时用 `aggregate`。

**`rank` 与 `compare` 必须写 `subject`**，说明是哪一行（字段与取值照抄数据行）。完整写法：

```json
{"text":"t5","quote":"2月为年内最低","kind":"rank","dataset":"d9","subject":{"统计月份":"2026-02"},"measure":"营业收入","order":"asc","position":1}
{"text":"t3","quote":"四个区域中三个超预算","kind":"count","dataset":"d4","conditions":[{"field":"达成率","op":"gt","value":100}],"expected":3}
{"text":"t3","quote":"冰箱是唯一下滑的产品线","kind":"count","dataset":"d7","subject":{"产品线":"冰箱"},"conditions":[{"field":"同比增长率","op":"lt","value":0}],"expected":1}
```

| 原文 | 写法（另加 `subject`） |
|---|---|
| 毛利率最高 | `rank`，`order=desc`，`position=1` |
| 年内次低 | `rank`，`order=asc`，`position=2` |
| 第三高 | `rank`，`order=desc`，`position=3` |
| 居首、领跑、领先 | `rank`，`order=desc`，`position=1`；垫底、末位为 `asc` 第 1 |
| 四个区域中三个超预算 | `count`，`conditions=[{"field":"达成率","op":"gt","value":100}]`，`expected=3` |
| 冰箱是唯一下滑的产品线 | `count`，`expected=1`，并以 `subject` 指明冰箱 |
| 各产品线均增长 | `count`，`all=true` |
| 华南均高于华东和华北 | `compare`，`op=gt`，`against` 列出华东、华北 |
| 11 月毛利率低于全年 28.87% | `compare`，`op=lt`，`againstValue=28.87`（原文写明的数字，单位与数据字段一致） |
| 华东高于平均 | `compare`，`op=gt`，`againstAverage=true` |
| 销售额占比高于件数占比 | `compare`，`op=gt`，`againstMeasure` 为件数占比字段 |

- 一句话同时比较两项指标（「客单价、件单价均高于华东」）时，每项指标各写一条，`quote` 可以相同部分不同长度以作区分。
- 「仅高于 2 月」表示比 2 月高、比其他月份都低，即从低到高第 2，写 `rank`，`asc`，`position=2`。
- 与写明的数字比较（「低于 90%」「低于全年 28.87%」）一律用 `compare` 加 `againstValue`。**没有说个数的用语不要写成 `count`**。
- 「高于平均 13,102.87 元」中的数字是差额时，用 `againstAverage` 核对高低即可。

## 三、什么时候用 skip

以下情况写 `kind=skip` 并在 `reason` 说明，不要勉强对应：

- 建议、目标或假设（「优先提升件单价最低的区域」若没有指明是谁、「力争高于 90%」）；
- 原因推测、重要性判断（「唯一主因」「影响最大的因素」）；
- 规则或指标的说明文字（「达成率低于 90% 的区域标红」）；
- 现有数据算不出来的指标或范围。

## 四、退回后的处理

- 「按此声明计算不成立」：对照原文检查数据集、范围、指标与方向。**对应有误就改正；对应无误就原样重新提交**，平台会据此修正结论。不要改成 skip 来回避，也不要改写范围使它成立。
- 「没有对应的声明」：补上该 phrase 的声明。
