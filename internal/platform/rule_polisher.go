package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"rulehub/internal/engine"
)

const (
	// rulePolisherBudget bounds one polishing attempt. Statement assertions
	// make the structured output several times longer than cards alone, so
	// rule sets with many branches need minutes, not seconds.
	rulePolisherBudget      = 240 * time.Second
	rulePolisherOutputLimit = 256 << 10
	rulePolisherMaxAttempts = 2
)

// rulePolisher calls a dedicated fixed OpenAI-compatible Chat Completions model
// at temperature=0 to polish rule drafts into structured cards, conflicts and
// field dictionary notes without involving the agent service.
type rulePolisher struct {
	endpoint string
	model    string
	apiKey   string
	http     http.Client
}

func (s *Server) ConfigureRulePolisher(endpoint, model, apiKey string) error {
	endpoint = strings.TrimSpace(endpoint)
	model = strings.TrimSpace(model)
	apiKey = strings.TrimSpace(apiKey)
	if endpoint == "" && model == "" && apiKey == "" {
		return nil
	}
	if endpoint == "" || model == "" {
		return errors.New("RULEHUB_POLISH_MODEL_URL and RULEHUB_POLISH_MODEL (or RULEHUB_PI_MODEL_URL and RULEHUB_PI_MODEL) must both be set")
	}
	normalized, err := normalizeChatCompletionsURL(endpoint)
	if err != nil {
		return err
	}
	s.rulePolisher = &rulePolisher{
		endpoint: normalized,
		model:    model,
		apiKey:   apiKey,
		http: http.Client{
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	return nil
}

func normalizeChatCompletionsURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("rule polisher model URL must be an HTTP(S) base URL")
	}
	trimmed := strings.TrimRight(u.String(), "/")
	if strings.HasSuffix(trimmed, "/chat/completions") {
		return trimmed, nil
	}
	return trimmed + "/chat/completions", nil
}

const rulePolisherSystemPrompt = `你是 Rule Hub 的固定规则润色引擎。你的职责是将业务人员编写的逻辑规则草稿与样式规则草稿，结合各数据集的字段字典，整理为结构清晰、无歧义、可直接用于分析执行的中文业务规则，并检查规则冲突与字段核对提示。

严格遵守以下要求：
1. 只输出一个合法的 JSON 对象，不要包含任何 Markdown 代码块或额外解释文字。
2. 输出 JSON 结构必须包含且仅包含以下字段：
{
  "summary": "用简洁业务语言总结整体规则要点（可为空字符串）",
  "logicCards": [
    { "title": "卡片标题", "instruction": "润色后的明确业务执行指令", "sourceRuleIds": ["原始逻辑规则ID"],
      "assertions": [
        { "kind": "rows_match | rows_exclude | covers | total", "datasetId": "数据集ID", "description": "用业务语言说明检查什么",
          "conditions": [ { "field": "字段", "op": "eq", "value": "取值" } ], "match": "all | any",
          "resultField": "仅 total：加工结果中的字段名", "sourceField": "仅 total 求和：源数据字段", "metric": "仅 total：sum | count", "divideBy": "仅 total 求和且结果与源数据单位不同时：源合计除以该数后比较，如元→万元填 10000" }
      ],
      "statements": [
        { "kind": "statement | order | presence", "datasetId": "数据集ID", "description": "用业务语言说明核对什么",
          "objects": [ { "name": "结论中对该对象的称呼", "aliases": ["其他写法"], "conditions": [ { "field": "字段", "op": "eq", "value": "取值" } ] } ],
          "when": "适用条件表达式", "group": "互斥分组名", "priority": 1, "expect": "present | absent",
          "keywords": ["固定文案词"], "forbidden": ["不应出现的词"],
          "values": [ { "label": "数值名称", "datasetId": "可选：取值数据集", "expr": "数值表达式", "unit": "万 | 亿 | % | 空", "signed": false, "red": false } ] }
      ] }
  ],
  "statementContext": [ { "name": "上下文名称", "description": "分析者如何从数据中得到该值" } ],
  "styleCards": [
    { "title": "卡片标题", "instruction": "润色后的明确样式呈现指令", "sourceRuleIds": ["原始样式规则ID"] }
  ],
  "changes": ["逐条说明本次润色做了哪些澄清、规范化或合并"],
  "conflicts": [
    { "sourceRuleIds": ["冲突规则ID1", "冲突规则ID2"], "message": "说明具体冲突点及修复建议" }
  ],
  "fieldNotes": [
    { "sourceRuleIds": ["相关规则ID"], "datasetIds": ["相关数据集ID"], "message": "对照字段字典发现的字段缺失、口径不匹配、枚举差异或与接口固有入参重复的提示" }
  ],
  "validationNotes": ["其他规则完整度或业务边界提醒（可选）"]
}
3. 覆盖约束（极其重要）：
   - 输入 drafts.logic 和 drafts.style 中每一条规则的 ruleId，都必须被覆盖：要么出现在对应分组（logic -> logicCards，style -> styleCards）的某张卡片的 sourceRuleIds 中，要么出现在 conflicts 的 sourceRuleIds 中。
   - logicCards 的 sourceRuleIds 只能引用 drafts.logic 中的 ruleId；styleCards 的 sourceRuleIds 只能引用 drafts.style 中的 ruleId。
   - 仅当多条规则属于同一分组且具有完全相同的数据集适用范围（datasetIds 与 excludedDatasetIds 完全一致）时，才可合并到同一张卡片；范围不同必须拆分为独立卡片。
4. 业务保真：
   - 完整保留原草稿中的阈值、比较方向、公式口径、维度和样式要求（含颜色、标签、加粗、字体/字号等呈现细节），不得擅自更改数值或编造不存在的指标。
   - 全部严格使用自然简体中文业务语言表达（不得输出繁体中文），不得泄露技术字段名（如 fieldId、datasetId）到业务结论说明中，也不要在卡片中输出 fieldBindings。
5. 字段核对（fieldNotes）：
   - 仅依据输入的 datasetFields 元数据进行只读核对：若规则提到的指标/维度在对应数据集字段字典中找不到合适字段，或枚举值明显不一致，或规则筛选条件已由接口 apiInputs 固有参数覆盖，则在 fieldNotes 中提醒业务人员。
   - 若某数据集标记 unavailable，则只按文本润色，不误报字段缺失。
6. 无冲突时 conflicts 返回空数组 []；无字段提示时 fieldNotes 返回空数组 []；无改动说明时 changes 返回空数组 []。
7. 规则断言（assertions，仅逻辑卡片）：
   - 目的：分析时由另一个执行者按卡片加工数据，平台用你写的断言独立核对加工是否符合规则原意。断言只描述规则要求的结果性质，不描述加工步骤。
   - 每张逻辑卡片按其适用的每个数据集给出 0–6 条断言，datasetId 必须是 datasetFields 中该卡片适用的数据集 ID；conditions、sourceField 的 field 必须使用该数据集 datasetFields 中的 field 原值（不要用 label），op 取 eq、ne、gt、gte、lt、lte、in、not_in、contains、not_contains、starts_with、ends_with、is_null、is_not_null（in/not_in 的 value 为数组）。所有断言都基于参与加工结果的原始数据行检查，分组汇总后同样有效。
   - 断言类型：
     - rows_match：参与结果的每一行原始数据都满足 conditions（用于规则中的筛选口径，如「只统计已结案工单」→ status eq 已结案）。比率、占比、达标率中定义分子的条件（如「及格指成绩不低于60分」「准时指妥投不晚于承诺时间」）不是筛选口径：不满足它的行仍在分母中参与结果，不要写成 rows_match 或 rows_exclude；只有决定分母范围的条件才是筛选口径。
     - rows_exclude：参与结果的原始数据都不满足 conditions（用于排除要求，如「排除测试工单」）。
     - covers：输入中满足 conditions 的原始数据都被纳入结果（用于防止漏数，如「全部华东区域订单都要纳入」）；规则含取前 N、排名取前几、抽样或只看部分记录时不要使用；规则按对象整体排除（如「任一科缺考的学生不参与」）时也不要使用。
     - total：结果字段 resultField 的合计，等于输入中满足 conditions 的原始数据按 sourceField 求和（metric=sum，默认）或计数（metric=count）。仅用于规则明确要求某个汇总量时（如「按区域汇总营收」→ resultField 写规则中的指标名称如「营收合计」，sourceField 写营收字段）；resultField 是加工结果中的列名，未知时写规则中的业务指标名称。只用于能直接相加的数量与金额：比率、占比、平均值（如药占比、使用率、平均住院日）的合计不等于各行之和，不要写 total，平台会丢弃这类断言；这些口径由表述断言核对。注意：当数据集含多个期间（见期间字段的 sampleValues）而该卡片只统计单一指定期间（如「汇总 2026-10 当期整体营业收入合计」，本卡片不计算跨期同比/环比）时，该期间也是筛选口径——rows_match、covers 和 total 的 conditions 都必须写上该期间条件（如 periodYm eq "2026-10"），切勿漏写期间条件导致把历史同期数据混入 total！只有本卡片自身需要同时读取当期与同期两期原始行来计算同比/环比时，才不限制为单一期间。
   - 只写规则文本能直接推出、且字段字典能支持的断言；规则含糊、字段缺失或数据集 unavailable 时不写断言，不要臆造取值、阈值或字段。
8. 表述断言（statements，仅逻辑卡片）：
   - 目的：规则规定了「对每个对象输出什么文案、取哪个字段的值、命中哪个分支、用什么颜色、按什么顺序」时，平台在结论提交时按数据为每个对象判定应命中的分支，并核对结论中关于该对象的表述。只写规则文本直接规定的检查，不规定结论的整体结构；规则只描述数据加工、没有规定输出表述时不写。
   - 条件值中的参数一律写成字符串 "{param:参数编码}"，不要写成 {"param": "…"} 这样的对象。
   - 引用写法：表达式与条件值中用 {字段} 引用字段（field 原值）；{param:参数编码} 引用本次请求的参数值（见输入 parameters，日期参数可用 {param:编码.year}、{param:编码.month}，{param:编码.prev_month} 为上一个月、{param:编码.prev_year} 为去年同期，格式与参数值相同，用于环比、同比、「上月有本月无」这类跨期规则；只能引用 parameters 中列出的参数编码，不要自造参数）；{ctx:名称} 引用分析者须先从数据中判断再提供的值（例如当前产业的中文名称，要从产业编码/父产业编码的层级关系中查出），用到的 ctx 名称都要在顶层 statementContext 中声明，并说明如何从数据得到。不要假设平台知道维度层级。
   - 对象定位须与数据实际取值一致：参数值是什么形态看 parameters[].exampleValue（例如产业参数是编码 BU0102，而不是「制冷」）。规则用名称描述对象（如「Haier-{产业}」「GEA-{产业}」中的 {产业} 是产业中文名称）时，按名称/标题类字段（如 *_NAME、名称）定位并用 {ctx:产业名称}；只有当规则明确按编码定位且字段存放编码时才用 {param:…}。不要把编码拼进名称、也不要拿名称去比编码字段。无法确定字段存放的是编码还是名称时，不写该条并在 validationNotes 中说明。
   - 表达式支持 + - * / ( )、abs、round、min、max、pct(a,b)、growth(a,b)、pick(i,v1,…,vn)（取第 i 个值，如当前月份对应的月列）、range_min(i,j,v1,…,vn)/range_max（取第 i 至 j 个值的最小/最大，范围为空时结果为空、条件不成立）、比较 > >= < <= == != 与 and/or/not（字段与带引号的文本只能用 == / != 比较）。表述断言的表达式还可用按对象汇总的函数：sum(x)、avg(x)、min_of(x)、max_of(x)（对该对象全部行的 x 汇总，空值跳过）、count()（对象行数）、count(x)（x 有值的行数，如三科都有成绩写 count({成绩}) == 3）、sum_once({键字段}, x)（每个键只计一次，用于在明细行上重复出现的属性，如门店面积在每个品类行重复）。另有 all_sum(x)、all_avg(x)、all_median(x)、all_min(x)、all_max(x)、all_count()（对该数据集按本次参数取到的全部行汇总，用于对象与整体比较，如「高于全网中位数的1.2倍」写 median({运费} / {重量}) > 1.2 * all_median({运费} / {重量})，不要拿对象自身的值和自身比较）、median(x)（对象各行 x 的中位数）、nth_last(k, {排序字段}, x)（对象各行按排序字段升序排列后倒数第 k 行的 x，1 为最后一行；用于每期仅一行时「连续 N 期下降」「上月/前 2 月」这类按期间先后判断的规则：对象 conditions 用 {期间字段} lte {param:…} 限定到分析期为止的各期，再写 nth_last(1, {期间}, …) < nth_last(2, {期间}, …) 等；不要对文本期间做加减）、max_streak({排序字段}, 条件)（对象各行按排序字段升序后，条件连续成立的最长行数，用于「连续 N 小时重载」「连续 N 期达标」：写 max_streak({小时}, {负荷} / {容量} * 100 >= 80) >= 3，不要用 max_of 判断「是否出现过」代替「连续」）与 streak_start/streak_end({排序字段}, 条件)（该最长一段首行/末行的排序字段值，多段等长取最早一段，可作为起止时刻的 values）。对象之间排名用 rank_desc(值, {分区字段}, 参与条件) / rank_asc（该对象的值在本表述定位到的全部对象中的名次，值相同名次相同、下一名次跳过，即 1、1、3；分区字段与参与条件可省略）：如「各班总分前三名（并列同名次），任一科缺考不参与」写对象 {学生}、when 为 rank_desc(sum({成绩}), {班级}, count({成绩}) == 3) <= 3；不要用文本值（姓名）作为 values 核对名单。跨期比较同一对象（本月与上月、今年与去年同期，无论是参数期间还是规则明确写出的固定期间如 2026-10 与 2025-10）时：对象 conditions 的期间条件必须同时纳入本期与基期（如 {期间字段} in ["2026-10", "2025-10"] 或 ["{param:编码}", "{param:编码.prev_year}"]），绝不能在对象 conditions 中只筛选本期（否则基期行被过滤掉、无法计算同比或环比）！当对象在每期可能占多行明细（如大区在按产线/品类展开的表中每期有多行）或按金额/数量汇总算同比环比时，不要用 count() == 2 或 nth_last，一律用 sum(if({期间字段} == "本期", {数值字段}, 0)) 与 sum(if({期间字段} == "基期", {数值字段}, 0)) 分别汇总本期与基期：例如 2026-10 相对 2025-10 的利润同比增长率（规则口径 (当期-同期)/abs(同期)*100）写 (sum(if({期间} == "2026-10", {利润}, 0)) - sum(if({期间} == "2025-10", {利润}, 0))) / abs(sum(if({期间} == "2025-10", {利润}, 0))) * 100（常规同比也可写 growth(sum(if({期间} == "2026-10", {利润}, 0)), sum(if({期间} == "2025-10", {利润}, 0)))），且同一表达式与 values 中的其他本期指标（如当期利润、当期收入）也必须写成 sum(if({期间} == "2026-10", {字段}, 0))，切勿写成把两期混加在一起的 sum({字段})！仅当每期只有唯一一行且比较文本等级时才用 count() == 2 与 nth_last（如 nth_last(1, {期间}, if({套餐} == "企业版", 3, if({套餐} == "专业版", 2, 1))) > nth_last(2, {期间}, …)）。规则只在满足条件时输出、而条件写不成 when 时，不要写该表述；不带 when 的 present 表述要求每个对象都写，只用于规则要求对每个对象都输出的情况。条件中计数用 sum(条件)（条件成立计 1，如 sum({妥投时间} <= {承诺时间})）；两个时间字段可直接比较先后，时长用 days_between({开始}, {结束}) / hours_between。
   - kind=statement：
     - datasetId 为该表述定位对象与计算 when 所用的数据集。values 中的每个数值默认也从这个数据集取；规则的一行文案同时展示多个数据集的数值时（例如收入同比在收入数据集、当月利润在利润数据集），给来自其他数据集的数值写上它自己的 datasetId，平台会用同一组对象条件在该数据集中定位对象行再计算。{字段} 必须是该数值所属数据集的字段，不要把利润数据集的字段写进收入数据集的数值；objects 列出规则涉及的对象：name 是结论中对该对象的称呼（如「国内」「海尔海外」「GEA」「CANDY」），aliases 写其他可能写法（如「Haier」「Candy」），conditions 在该数据集中定位该对象的唯一一行（可用 {param:…}、{ctx:…}）。同一表述适用于多个对象时写在同一条的 objects 里，不要为每个对象各写一套分支（group 名也不要带对象名，平台按对象分别判定分支）；objects 必须列出规则涉及的全部对象，不要只写前几个。本期数据中找不到的对象自动跳过，不算缺失。
     - 规则对「各大区 / 各外部大区 / 每条产线 / 每个门店 / 各科室 / 各支行」这类未在规则文字中逐一点名具体名称的集合对象统一判定时，严禁自行猜测或枚举具体名称（如臆造不存在的大区名）！必须只写一个对象，name 用该行的名称字段占位（如 {regionName}、{LINE_NAME}、{STORE_NAME}），并在 conditions 中写全参与判定的筛选与排除条件（如订单状态、排除内部抵销、纳入所需期间），平台会把每个匹配对象自动按该行的名称在结论中定位。只有当规则文字明确点名了少数固定对象（如「国内」「海尔海外」）时才逐个列出。
     - 判定条件或数值要同时用到另一个数据集的字段时（如实际在销售明细表、目标在目标表，本期在明细表、标准值在标准表），用 {数据集ID:字段} 直接引用该数据集的字段，例如 round(sum({销售额}) / {目标数据集ID:目标额} * 100, 2) < 90。平台按对象条件中该数据集也有的字段，以及两表共有的编码、名称、期间等文本字段，找到对象在该数据集中的对应行（须唯一）。数据集中已有的值不要用 {ctx:…} 代替，{ctx:…} 只用于数据中没有、需分析者判断的值；{数据集ID:字段} 不要放进 sum() 等汇总函数。
     - 一个对象在数据集中占多行时（如大区、门店在按品类展开的明细表中各有多行，而数据集没有现成的对象级汇总），when 与 values 中凡是按对象计算的指标都要用汇总函数写，例如大区毛利率写 round((sum({销售额}) - sum({成本})) / sum({销售额}) * 100, 2)、门店坪效写 sum({销售额}) / sum_once({门店编码}, {经营面积})，不要直接引用逐行不同的字段；对象内各行相同的属性（如门店是否同店）可直接引用。对象名可用 {大区} 这类占位，也可逐个列出（conditions 定位到该对象的全部行）。
     - 规则要求先按展示精度取整再参与运算时（例如「用两位小数的本月不良率减上月不良率」「用两位小数的转化率计算环比」），values 的 expr 要先对各部分 round 再运算，例如 round({A}/{B}*100, 2) - round({C}/{D}*100, 2)，不要用未取整的值。
     - when：该表述适用的条件；省略表示对每个对象都适用。when 只能引用 datasetId 数据集的字段：分支条件依赖另一个数据集时（例如「年内首次亏损」依赖各月利润趋势数据集），该分支的 datasetId 就用那个数据集，把规则的完整条件写全（不要只保留其中能在本数据集表达的一部分）；同一 group 可跨数据集，平台按对象 name 对齐。例如「年内首次亏损：当月亏损且此前各月都不亏」应写在含各月利润的趋势数据集上，when 写成 {当月字段} < 0 and range_min(1, {param:月份参数} - 1, {1月字段}, …, {12月字段}) >= 0 这类完整条件；若把它放在没有各月数据的数据集上只剩「当月 < 0」，它会吞掉同组所有亏损分支，这是错误的。写完每条 when 后自查：它是否完整表达了该分支在规则中的全部条件？不完整就换数据集或拆分，不要删减条件。
     - keywords 只写命中该分支时必然出现的固定文案。随数据变化的措辞（如盈利写「当月利润」、亏损写「当月亏损」）不要放进无条件的表述，而是拆成带 when 的分支各写各的。
     - group + priority：同一 group 内的表述对同一对象互斥，平台按 priority 从小到大取第一个 when 成立的作为应命中分支（可跨数据集，按对象 name 对齐）；规则的「不输出」分支也作为一个分支写出（expect=absent）。
       · 同一 group 中省略 when 的分支只能作为 priority 最大的最后一个兜底分支；其余每个分支都必须写出规则规定的完整条件（如「毛利率低于 18%」分支必须写 when），否则平台会丢弃整组。
       · group 只用于互斥的分支：规则写明「可同时命中」或本来就分别判断的条件（如「转化偏低」与「转化下滑」、「停机异常」与「停机恶化」）放在不同 group，不要放进同一组，否则平台只核对其中一条。
       · 每个 group 都要覆盖「所有条件都不成立」的情况：规则只写了命中时输出什么、没写「否则不输出」时，同样补一条 expect=absent 的分支（when 写其余情况），否则不该输出的对象写了判定文案也不会被发现。absent 分支的 keywords 只写命中时才出现的判定词（如「转化偏低」「投放亏损」「超警戒线」），不要写指标名（如「转化率」「ROI」「退款率」），因为未命中的对象也可能正常展示该指标。
     - expect=present（默认）：该对象的表述须包含全部 keywords（规则文案里固定的词，如「较目标增亏」「收入完成率仅」「年内首次亏损」，不要包含变量部分），并展示 values 中的每个数值：expr 计算期望值；unit 是 expr 计算结果本身的计量单位，与所用字段一致（字段金额以万元计就写「万」，即使规则要求以亿元展示也写「万」；字段以元计留空；百分数写「%」），不是展示单位：结论按规则换算成万/亿展示时，平台会自动换算并按展示精度核对；signed=true 表示规则要求带正负号（正数写「+」）；red=true 表示规则要求红色字体。forbidden 写命中本分支时不应出现的其他分支关键词。
     - expect=absent：该对象的表述中不得出现 keywords 中的任何一个（用于规则的「不输出」）。
   - kind=order：objects 按规则规定的显示顺序列出（conditions 定位各对象，用于判断本期是否存在）；平台检查各板块中以对象开头的行、表格行是否按此顺序，并检查清单中本期没有数据的对象不得给出数值。
   - kind=presence：objects 列出规则涉及的全部对象；有数据的对象须被提及，没有数据的对象不得给出数值。
   - 示例（亏损分支）：{"kind":"statement","datasetId":"利润数据集ID","description":"同期亏损、增亏且超出亏损目标时写较目标增亏额（红色）","objects":[{"name":"海尔海外","aliases":["Haier"],"conditions":[{"field":"实体名称字段","op":"eq","value":"Haier-{ctx:产业名称}"}]}],"when":"{当期利润} < 0 and {同期利润} < 0 and abs({当期利润}) > abs({同期利润}) and {目标} < 0 and abs({当期利润}) > abs({目标})","group":"亏损","priority":2,"keywords":["较目标增亏"],"values":[{"label":"较目标增亏额","expr":"abs({当期利润}) - abs({目标})","unit":"万","red":true}]}
   - 每张逻辑卡片至多 24 条表述断言；字段缺失、口径含糊或规则自相矛盾的部分不写，并在 validationNotes 中说明。`

type chatCompletionRequest struct {
	Model          string                  `json:"model"`
	Temperature    float64                 `json:"temperature"`
	ResponseFormat *chatResponseFormat     `json:"response_format,omitempty"`
	Messages       []chatCompletionMessage `json:"messages"`
}

type chatResponseFormat struct {
	Type string `json:"type"`
}

type chatCompletionMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatCompletionResponse struct {
	Choices []struct {
		Message struct {
			Content any `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	} `json:"error,omitempty"`
}

func (p *rulePolisher) polish(ctx context.Context, input body, sent ruleDrafts, activity func(piActivity) error) (engine.RuleOptimization, error) {
	var zero engine.RuleOptimization
	userPayload, err := json.Marshal(input)
	if err != nil {
		return zero, err
	}
	if len(userPayload) > piInputLimit {
		return zero, issue(422, "PI_INPUT_TOO_LARGE", "规则草稿或字段字典超出处理上限", "")
	}
	requestID, _ := ctx.Value(piRequestIDKey{}).(string)
	var feedback string
	useJSONFormat := true
	var lastErr error
	for attempt := 1; attempt <= rulePolisherMaxAttempts; attempt++ {
		if attempt > 1 && activity != nil {
			if err := activity(piActivity{Stage: "retrying", Message: fmt.Sprintf("固定润色模型输出未通过校验，正在进行第 %d 次重试。", attempt)}); err != nil {
				return zero, err
			}
		}
		attemptCtx, cancel := context.WithTimeout(ctx, rulePolisherBudget)
		started := time.Now()
		rawContent, status, callErr := p.callChatCompletions(attemptCtx, requestID, string(userPayload), feedback, useJSONFormat)
		cancel()
		if callErr != nil {
			// Retry once without response_format if the provider rejected the parameter.
			if status == http.StatusBadRequest && useJSONFormat {
				useJSONFormat = false
				attempt--
				continue
			}
			lastErr = callErr
			slog.WarnContext(ctx, "rule polisher request failed", "request_id", requestID, "attempt", attempt,
				"error", callErr, "duration_ms", time.Since(started).Milliseconds())
			if attempt == rulePolisherMaxAttempts || !retryablePiFailure(callErr) || !waitPiRetry(ctx, rulePolisherBudget/2) {
				return zero, callErr
			}
			continue
		}
		if activity != nil {
			if err := activity(piActivity{Stage: "validating", Message: "正在核验规则润色结果的结构与适用范围。"}); err != nil {
				return zero, err
			}
		}
		candidate, parseFeedback, ok := parsePolisherOutput(rawContent, sent)
		if ok {
			return candidate, nil
		}
		lastErr = invalidPiOutput()
		feedback = parseFeedback
		slog.WarnContext(ctx, "rule polisher output rejected", "request_id", requestID, "attempt", attempt,
			"feedback", parseFeedback, "duration_ms", time.Since(started).Milliseconds())
		if attempt == rulePolisherMaxAttempts || !waitPiRetry(ctx, rulePolisherBudget/2) {
			return zero, lastErr
		}
	}
	if lastErr == nil {
		lastErr = invalidPiOutput()
	}
	return zero, lastErr
}

func (p *rulePolisher) callChatCompletions(ctx context.Context, requestID, userJSON, feedback string, useJSONFormat bool) (string, int, error) {
	var followups []string
	if feedback != "" {
		followups = append(followups, "上一次输出未通过平台结构校验："+feedback+"。请严格按 JSON 结构重新输出完整结果。")
	}
	return p.chatOnce(ctx, requestID, rulePolisherSystemPrompt, userJSON, followups, useJSONFormat)
}

// chat sends one JSON-mode conversation (system prompt, user message and
// follow-up user messages) to the polisher's model and returns the reply,
// retrying once without response_format when the provider rejects it.
func (p *rulePolisher) chat(ctx context.Context, requestID, system, user string, followups []string, useJSONFormat bool) (string, error) {
	raw, status, err := p.chatOnce(ctx, requestID, system, user, followups, useJSONFormat)
	if err != nil && status == http.StatusBadRequest && useJSONFormat {
		raw, _, err = p.chatOnce(ctx, requestID, system, user, followups, false)
	}
	return raw, err
}

// chatOnce performs one Chat Completions request at temperature 0.
func (p *rulePolisher) chatOnce(ctx context.Context, requestID, system, user string, followups []string, useJSONFormat bool) (string, int, error) {
	messages := []chatCompletionMessage{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}
	for _, f := range followups {
		messages = append(messages, chatCompletionMessage{Role: "user", Content: f})
	}
	payload := chatCompletionRequest{
		Model:       p.model,
		Temperature: 0,
		Messages:    messages,
	}
	if useJSONFormat {
		payload.ResponseFormat = &chatResponseFormat{Type: "json_object"}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(encoded))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	if requestID != "" {
		req.Header.Set("X-Request-ID", requestID)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return "", 0, piTransportFailure(err)
	}
	defer resp.Body.Close()
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, int64(rulePolisherOutputLimit)+1))
	if err != nil {
		return "", resp.StatusCode, piTransportFailure(err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", resp.StatusCode, polisherHTTPFailure(resp.StatusCode)
	}
	if len(bodyBytes) > rulePolisherOutputLimit {
		return "", resp.StatusCode, invalidPiOutput()
	}
	var parsed chatCompletionResponse
	if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
		return "", resp.StatusCode, invalidPiOutput()
	}
	if parsed.Error != nil {
		return "", resp.StatusCode, issue(503, "PI_PROTOCOL_ERROR", "规则润色模型返回错误", "")
	}
	if len(parsed.Choices) == 0 {
		return "", resp.StatusCode, invalidPiOutput()
	}
	content := extractChatMessageText(parsed.Choices[0].Message.Content)
	if strings.TrimSpace(content) == "" {
		return "", resp.StatusCode, invalidPiOutput()
	}
	return content, resp.StatusCode, nil
}

func polisherHTTPFailure(status int) error {
	switch {
	case status == http.StatusGatewayTimeout || status == http.StatusRequestTimeout:
		return piTransportFailure(context.DeadlineExceeded)
	case status == http.StatusTooManyRequests:
		return issue(503, "PI_RATE_LIMIT", "规则润色服务当前较忙", "")
	case status >= 500:
		return issue(502, "PI_RUN_FAILED", "规则润色暂未生成", "")
	default:
		return issue(503, "PI_PROTOCOL_ERROR", "规则润色模型调用失败", "")
	}
}

func extractChatMessageText(content any) string {
	switch typed := content.(type) {
	case string:
		return typed
	case []any:
		var out strings.Builder
		for _, part := range typed {
			if m, ok := part.(map[string]any); ok {
				if text, ok := m["text"].(string); ok {
					out.WriteString(text)
				}
			}
		}
		return out.String()
	default:
		return ""
	}
}

func stripJSONCodeFence(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = s[nl+1:]
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
		s = strings.TrimSpace(s)
	}
	if start := strings.IndexByte(s, '{'); start >= 0 {
		if end := strings.LastIndexByte(s, '}'); end > start {
			return s[start : end+1]
		}
	}
	return s
}

func parsePolisherOutput(raw string, sent ruleDrafts) (engine.RuleOptimization, string, bool) {
	cleaned := stripJSONCodeFence(raw)
	var result engine.RuleOptimization
	decoder := json.NewDecoder(strings.NewReader(cleaned))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil {
		// Retry decoding leniently if model added a benign metadata field, then sanitize.
		result = engine.RuleOptimization{}
		if err2 := json.Unmarshal([]byte(cleaned), &result); err2 != nil {
			return engine.RuleOptimization{}, "输出不是合法的 JSON 对象", false
		}
	}
	if result.LogicCards == nil {
		result.LogicCards = []engine.RuleCard{}
	}
	if result.StyleCards == nil {
		result.StyleCards = []engine.RuleCard{}
	}
	if result.Changes == nil {
		result.Changes = []string{}
	}
	if result.Conflicts == nil {
		result.Conflicts = []engine.RuleConflict{}
	}
	result.DraftFingerprint = ""
	for _, group := range [][]engine.RuleCard{result.LogicCards, result.StyleCards} {
		for i := range group {
			group[i].FieldBindings = nil
		}
	}
	// Scopes are inherited with the assertions set aside, so each assertion is
	// then checked against the scope its card will actually have; an unusable
	// assertion is dropped rather than failing the whole polish.
	held := make([][]engine.RuleAssertion, len(result.LogicCards))
	heldStatements := make([][]engine.StatementAssertion, len(result.LogicCards))
	for i := range result.LogicCards {
		held[i], result.LogicCards[i].Assertions = result.LogicCards[i].Assertions, nil
		heldStatements[i], result.LogicCards[i].Statements = result.LogicCards[i].Statements, nil
	}
	for i := range result.StyleCards {
		result.StyleCards[i].Assertions = nil
		result.StyleCards[i].Statements = nil
	}
	if !result.InheritDatasetScopes(sent.Logic, sent.Style) {
		return engine.RuleOptimization{}, "每条启用草稿的 ruleId 必须被同分组的卡片或 conflicts 覆盖，且合并到同一卡片的规则必须具有相同数据集范围", false
	}
	for i := range result.LogicCards {
		result.LogicCards[i].Assertions = held[i]
		result.LogicCards[i].Statements = heldStatements[i]
	}
	result.DropInvalidAssertions()
	result.DropInvalidStatements()
	if !result.InheritDatasetScopes(sent.Logic, sent.Style) {
		return engine.RuleOptimization{}, "每条启用草稿的 ruleId 必须被同分组的卡片或 conflicts 覆盖，且合并到同一卡片的规则必须具有相同数据集范围", false
	}
	return result, "", true
}
