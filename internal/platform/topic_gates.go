package platform

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 单元设计常写「仅当入参为某编码时执行」，但平台只按章节的执行条件（when）决定执行哪些单元，写在设计里的门槛
// 不起作用。本文件在发布时从设计文字中找出这类门槛：
//   - 两个单元的门槛互斥，却有单元没有设置执行条件：必然会同时执行不该执行的单元，拦下发布。
//   - 设计写死的编码与参数默认值不同：可能是有意为之，只提示。
// 误拦的代价高，因此只认明确的句式，读不准的一律当作没有门槛。

// unitGate 是单元设计中写明的执行门槛：参数取值属于（Not 为真时不属于）Values 时执行。
type unitGate struct {
	Not    bool
	Values []string
}

// gateReading 是从一段设计文字读出的结果。
type gateReading struct {
	// Gate 为空表示没有明确的执行门槛。
	Gate *unitGate
	// Fixed 是设计中与该参数写在一起的全部编码（不含举例与排除的编码），用于和默认值比较。
	Fixed []string
}

const (
	// gateValue 是一个取值：引号内的文字，或由字母、数字组成的编码。
	gateValue = "(?:[\"'“‘「『`][^\"'“”‘’「」『』`，。；;\\n]{1,40}[\"'”’」』`]|[A-Za-z0-9][A-Za-z0-9_\\-]*[A-Za-z0-9])"
	// gateObject 是门槛句中动词之后允许出现的宾语。写明具体内容（如「执行第二条」）的只是单元内的分支，不是整个单元的门槛。
	gateObject = `(?:(?:本|该|此|整个|当前)(?:分析)?(?:单元|章节?|板块|段落?|报告|分析|部分))?`
	gateEnd    = `\s*(?:$|[，,）)】\]]|否则|其[他它余])`
	gateJoin   = `^[\s，,]*(?:的?(?:情况下|时候|时))?[\s，,]*(?:则|就|均|都)?\s*`
)

var (
	// gateSkip 匹配取值之后的「时不执行」「则跳过」。
	gateSkip = regexp.MustCompile(gateJoin + `(?:不(?:再|得|予|应|需|用|要)?(?:执行|运行|启用|适用|触发|输出|生成|展示)|(?:禁止|停止|无需)(?:执行|运行|输出|生成|展示)|跳过)` + gateObject + gateEnd)
	// gateRun 匹配「时执行」；gateShow 匹配「时输出」，后者须另有「仅」「才」或「否则不」才算门槛。
	gateRun  = regexp.MustCompile(gateJoin + `(?:才|再|方可|可)?(?:会|能)?(?:执行|运行|启用|适用|触发)` + gateObject + gateEnd)
	gateShow = regexp.MustCompile(gateJoin + `(才|再|方可)?(?:会|能)?(?:输出|生成|展示)` + gateObject + gateEnd)
	// gateElse 匹配「否则不执行」「其余跳过」。
	gateElse = regexp.MustCompile(`(?:否则|其[他它余])[^。；;\n]{0,10}(?:不|跳过|禁止|停止)`)
	// gateOnly 匹配取值之前的「仅当」「只有」。
	gateOnly = regexp.MustCompile(`(?:仅|只)(?:有|当|在|限)?(?:当|在)?[^，,仅只]{0,6}$`)
	// gateHead 匹配取值之前的「执行条件：」「仅适用于」，其后写完取值即为门槛。
	gateHead = regexp.MustCompile(`(?:(?:执行|启动|启用|触发|适用|运行)(?:条件|门槛|范围|前提)[^，,]{0,8}|(?:仅|只)(?:适用于?|用于|执行|响应|处理)[^，,]{0,6})$`)
	// gateTitle 匹配单独成行的「执行条件」标题，下一行写取值。
	gateTitle = regexp.MustCompile(`(?:执行|启动|启用|触发|适用|运行)(?:条件|门槛|范围|前提)[\s：:*]*$`)
	gateDone  = regexp.MustCompile(`^\s*(?:的?(?:情况下|时候|时))?\s*$`)
	// gateSample 匹配举例，举例中的编码不代表设计写死了它。
	gateSample = regexp.MustCompile(`(?:例如|比如|譬如|示例|举例|如)[：:，,\s]*[^，,]{0,4}$`)
	gateItems  = regexp.MustCompile(gateValue)
)

// gateGeneric 是不点名参数的称呼，只有单元仅绑定一个文本参数时才能确定所指。
const gateGeneric = `(?:本次|传入|当前)?(?:入参|参数)(?:值|编码|取值)?`

// readGate 从设计文字中读出某个参数的门槛与写死的编码。names 是参数的编码与名称；
// generic 表示同时读取「入参」这一泛称；others 是单元绑定的其他参数的编码与名称，它们不是取值。
func readGate(text string, names []string, generic bool, others ...string) gateReading {
	var subjects, known []string
	for _, name := range others {
		known = append(known, strings.TrimSpace(simplify(name)))
	}
	for _, name := range names {
		if name = strings.TrimSpace(simplify(name)); name == "" {
			continue
		}
		known = append(known, name)
		quoted := regexp.QuoteMeta(name)
		// 编码须是完整的词，不能是另一个编码的一部分。
		if codeWord.MatchString(name) {
			quoted = `\b` + quoted + `\b`
		}
		subjects = append(subjects, quoted)
	}
	if generic {
		subjects = append(subjects, gateGeneric)
	}
	// 每种称呼分别匹配：「入参：rowParamOrg = X」中，「入参」后的参数编码不是取值，不能因此漏掉后面真正的条件。
	patterns := make([]*regexp.Regexp, len(subjects))
	for i, subject := range subjects {
		patterns[i] = regexp.MustCompile(`(?i)(?:` + subject + `)[）)」』”"'` + "`" + `\s]*(?:的?(?:取值|值|编码))?\s*` +
			`(?:必须|须|应|只能|仅|恰好|固定|明确)?\s*` +
			`(?:(不等于|不属于|不是|不为|不在|≠|!=|<>|not\s+in\b)|==|=|＝|等于|属于|为|是|在|取|in\b|：|:)\s*[\[（(【{]?\s*` +
			`(` + gateValue + `(?:\s*(?:、|,|/|或者?|和|及)\s*` + gateValue + `)*)\s*[\]）)】}]?(?:\s*(?:之一|中的?(?:任[一意]个?|之一)))?`)
	}
	var in, out, fixed []string
	titled := false
	for _, sentence := range statementBreak.Split(strings.ReplaceAll(simplify(text), "*", ""), -1) {
		if strings.TrimSpace(sentence) == "" {
			continue
		}
		for _, pattern := range patterns {
			for _, at := range pattern.FindAllStringSubmatchIndex(sentence, -1) {
				var values []string
				for _, item := range gateItems.FindAllString(sentence[at[4]:at[5]], -1) {
					item = strings.Trim(item, "\"'“”‘’「」『』` ")
					if item != "" && !blankWord(item) && !overlapFold(known, []string{item}) {
						values = append(values, item)
					}
				}
				head := strings.TrimRight(sentence[:at[0]], " `「『“\"'（(")
				if len(values) == 0 || gateSample.MatchString(head) {
					continue
				}
				negative := at[2] >= 0
				switch runs := gateMeaning(head, strings.Trim(sentence[at[1]:], " |"), titled); {
				case runs > 0 && !negative, runs < 0 && negative:
					in, fixed = append(in, values...), append(fixed, values...)
				case runs != 0:
					out = append(out, values...)
				case !negative:
					fixed = append(fixed, values...)
				}
			}
		}
		titled = gateTitle.MatchString(sentence)
	}
	reading := gateReading{Fixed: uniqueFold(fixed)}
	in, out = uniqueFold(in), uniqueFold(out)
	switch {
	case len(in) > 0 && !overlapFold(in, out):
		reading.Gate = &unitGate{Values: in}
	case len(in) == 0 && len(out) > 0:
		reading.Gate = &unitGate{Not: true, Values: out}
	}
	return reading
}

// gateMeaning 判断取值前后的文字说的是什么：1 表示满足时执行整个单元，-1 表示满足时不执行，0 表示不是单元的门槛。
// titled 表示上一行是「执行条件」标题。
func gateMeaning(head, rest string, titled bool) int {
	// 「或」连接的条件只满足其一即可执行，单看一个参数得不出门槛。
	if strings.Contains(head[strings.LastIndexAny(head, "，,")+1:], "或") {
		return 0
	}
	if gateSkip.MatchString(rest) {
		// 「且」连接的条件对「执行」仍是必要条件，对「不执行」则不是。
		if strings.Contains(head, "且") {
			return 0
		}
		return -1
	}
	shown := gateShow.FindStringSubmatch(rest)
	switch {
	case gateRun.MatchString(rest),
		shown != nil && (shown[1] != "" || gateOnly.MatchString(head) || gateElse.MatchString(rest)),
		gateDone.MatchString(rest) && (titled || gateHead.MatchString(head)):
		return 1
	}
	return 0
}

// codeWord 匹配以字母、数字开头和结尾的编码。
var codeWord = regexp.MustCompile(`^[A-Za-z0-9_](?:.*[A-Za-z0-9_])?$`)

// blankWord 判断取值是否表示「空」，「参数为 null 时」不是编码。
func blankWord(v string) bool {
	return slices.Contains([]string{"null", "none", "nil", "empty", "undefined", "true", "false", "空"}, strings.ToLower(v))
}

// uniqueFold 去掉重复的取值，不区分大小写，保留先后次序。
func uniqueFold(values []string) []string {
	var out []string
	for _, v := range values {
		if !overlapFold(out, []string{v}) {
			out = append(out, v)
		}
	}
	return out
}

// overlapFold 判断两组取值是否有相同的，不区分大小写，与执行条件的比较方式一致。
func overlapFold(a, b []string) bool {
	return slices.ContainsFunc(a, func(x string) bool {
		return slices.ContainsFunc(b, func(y string) bool { return strings.EqualFold(x, y) })
	})
}

// excludes 判断两个门槛是否不可能同时满足：取值范围没有交集，或一方的取值全部被另一方排除。
// 两个「不属于」总有共同的取值，不算互斥。
func (g unitGate) excludes(other unitGate) bool {
	switch {
	case !g.Not && !other.Not:
		return !overlapFold(g.Values, other.Values)
	case g.Not && other.Not:
		return false
	case g.Not:
		return other.excludes(g)
	}
	return !slices.ContainsFunc(g.Values, func(v string) bool { return !overlapFold(other.Values, []string{v}) })
}

// text 写出门槛，用于提示。
func (g unitGate) text() string {
	verb := "为 "
	if g.Not {
		verb = "不为 "
	}
	return verb + strings.Join(g.Values, "、")
}

// unitParameterIDs 列出单元使用的统一参数，包括只供分析参考的绑定与数据集接口入参。
func unitParameterIDs(cfg engine.Config) []string {
	var ids []string
	for _, b := range cfg.UnifiedParameterBindings {
		ids = append(ids, b.ParameterID)
	}
	for _, ds := range cfg.Datasets {
		ids = append(ids, ds.APIParameterIDs()...)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// unitReading 是一个单元设计的读取结果。
type unitReading struct {
	// Params 是能确定所指参数的门槛与编码，键为参数 ID。
	Params map[string]gateReading
	// Generic 是只写「入参」、而单元绑定了多个文本参数时的读取结果，所指参数在 IDs 之中，见 settle。
	Generic gateReading
	IDs     []string
}

// readUnitGates 读出单元对各文本参数的门槛与写死的编码。文字取执行时使用的设计思路与逻辑规则。
func readUnitGates(cfg engine.Config, raw []byte, assets map[string]parameterAsset) unitReading {
	parts := []string{rulePreviewAnalysis(cfg, raw)}
	for _, card := range publishedEffectRules(cfg).LogicCards {
		parts = append(parts, card.Instruction)
	}
	text := strings.Join(parts, "\n")
	ids := unitParameterIDs(cfg)
	var names []string
	for _, id := range ids {
		names = append(names, assets[id].Code, assets[id].Name)
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return assets[id].Type != "string" })
	out := unitReading{Params: map[string]gateReading{}, IDs: ids}
	for _, id := range ids {
		out.Params[id] = readGate(text, []string{assets[id].Code, assets[id].Name}, len(ids) == 1, names...)
	}
	if len(ids) > 1 {
		out.Generic = readGate(text, nil, true, names...)
	}
	return out
}

// settle 确定「入参」所指的参数并并入 Params。candidates 是单元绑定且主题可以传入的文本参数，evidence 返回某个参数
// 已知的编码（默认值、执行条件的取值、其他位置点名该参数写出的编码）。只剩一个候选，或只有一个候选用过这里的编码时
// 才算确定；否则返回假，不作猜测。
func (u *unitReading) settle(candidates []string, evidence func(string) []string) bool {
	if len(candidates) > 1 {
		candidates = slices.DeleteFunc(slices.Clone(candidates), func(id string) bool {
			return !overlapFold(evidence(id), u.Generic.Fixed) && (u.Generic.Gate == nil || !overlapFold(evidence(id), u.Generic.Gate.Values))
		})
	}
	if len(candidates) != 1 {
		return false
	}
	reading := u.Params[candidates[0]]
	// 同时点名写过门槛时，以点名的为准。
	if reading.Gate == nil {
		reading.Gate = u.Generic.Gate
	}
	reading.Fixed = uniqueFold(slices.Concat(reading.Fixed, u.Generic.Fixed))
	u.Params[candidates[0]] = reading
	return true
}

// gateCheck 是主题发布前对单元门槛的核对结果。
type gateCheck struct {
	// conflict 说明互斥但没有设置执行条件的单元，为空时可以发布；field 指向其中第一个单元的执行条件。
	conflict, field string
	// warnings 是设计写死的编码与参数默认值不一致，以及门槛所指参数不明的提示，不影响发布。
	warnings []string
}

// checkUnitGates 核对主题内各单元的门槛。单元按最新发布版本读取，不改动 topic。
// 只核对主题检索参数中有的参数，否则作者无法设置执行条件，拦下后没有解决办法。
func (topic topicConfig) checkUnitGates(t *tenantState) (gateCheck, error) {
	var check gateCheck
	topic.Sections = slices.Clone(topic.Sections)
	if err := topic.pinUnitVersions(t); err != nil {
		return check, err
	}
	if err := topic.resolveUnifiedSearch(t); err != nil {
		return check, err
	}
	units := make([]unitReading, len(topic.Sections))
	for i, s := range topic.Sections {
		v := s.reference().snapshot(t)
		if v == nil {
			continue
		}
		cfg, err := engine.DecodeConfig(v.Config)
		if err != nil {
			return check, sectionError(err, s.Code, false)
		}
		units[i] = readUnitGates(cfg, v.Config, t.ParameterAssets)
	}
	check.warnings = topic.settleGates(units, t.ParameterAssets)
	var conflicts []string
	for _, p := range topic.SearchParameters {
		if p.ParameterID == "" {
			continue
		}
		label := parameterLabel(p.Label, p.Name)
		// 列出与其他单元互斥的单元；其中没有设置执行条件的需要作者处理。
		var described, open []string
		for i, s := range topic.Sections {
			gate := units[i].Params[p.ParameterID].Gate
			if gate == nil || !slices.ContainsFunc(units, func(other unitReading) bool {
				o := other.Params[p.ParameterID].Gate
				return o != nil && gate.excludes(*o)
			}) {
				continue
			}
			described = append(described, "「"+s.Title+"」写明"+gate.text()+" 时执行")
			if s.When == nil {
				open = append(open, s.Title)
				if check.field == "" {
					check.field = fmt.Sprintf("/config/sections/%d/when", i)
				}
			}
		}
		if len(open) > 0 {
			conflicts = append(conflicts, "以下单元按参数「"+label+"」互斥："+strings.Join(described, "，")+"。但「"+strings.Join(open, "」「")+
				"」没有设置执行条件，仍会每次执行。请在主题的「单元配置」中为它们设置执行条件后再发布。")
		}
		for i, s := range topic.Sections {
			if text := fixedCodeWarning(units[i].Params[p.ParameterID].Fixed, t.ParameterAssets[p.ParameterID]); text != "" {
				check.warnings = append(check.warnings, "「"+s.Title+"」"+text)
			}
		}
	}
	check.conflict = strings.Join(conflicts, "")
	return check, nil
}

// settleGates 为只写「入参」的门槛确定所指参数，返回无法确定时的提示。线索只取已经确定的内容：
// 参数默认值、各章节执行条件的取值，以及设计中点名参数写出的编码。
func (topic topicConfig) settleGates(units []unitReading, assets map[string]parameterAsset) []string {
	known := map[string][]string{}
	for _, p := range topic.SearchParameters {
		if p.ParameterID == "" {
			continue
		}
		asset := assets[p.ParameterID]
		if len(asset.Default) > 0 {
			if value, err := asset.normalizeDefault(asset.Default, asset.Shape, "/default"); err == nil {
				known[p.ParameterID] = parameterTexts(value)
			}
		}
		for i, s := range topic.Sections {
			if s.When != nil && s.When.Parameter == p.Name {
				known[p.ParameterID] = append(known[p.ParameterID], s.When.Values...)
			}
			reading := units[i].Params[p.ParameterID]
			known[p.ParameterID] = append(known[p.ParameterID], reading.Fixed...)
			if reading.Gate != nil {
				known[p.ParameterID] = append(known[p.ParameterID], reading.Gate.Values...)
			}
		}
	}
	var warnings []string
	for i, s := range topic.Sections {
		generic := units[i].Generic
		if generic.Gate == nil && len(generic.Fixed) == 0 {
			continue
		}
		var candidates, labels []string
		for _, p := range topic.SearchParameters {
			if p.ParameterID != "" && slices.Contains(units[i].IDs, p.ParameterID) {
				candidates = append(candidates, p.ParameterID)
				labels = append(labels, parameterLabel(p.Label, p.Name))
			}
		}
		if units[i].settle(candidates, func(id string) []string { return known[id] }) || generic.Gate == nil || s.When != nil || len(candidates) == 0 {
			continue
		}
		warnings = append(warnings, "「"+s.Title+"」写明入参"+generic.Gate.text()+" 时执行，但它绑定了多个参数（"+strings.Join(labels, "、")+
			"），无法确定指哪一个，也没有设置执行条件，仍会每次执行。请在主题的「单元配置」中设置执行条件，或在单元设计中写明参数编码。")
	}
	return warnings
}

// releaseCheck 供校验与发布使用：有互斥单元没有设置执行条件时报错，否则返回提示。
func (topic topicConfig) releaseCheck(t *tenantState) (gateCheck, error) {
	check, err := topic.checkUnitGates(t)
	if err == nil && check.conflict != "" {
		return check, badConfig(check.field, check.conflict)
	}
	return check, err
}

// fixedCodeWarning 说明设计写死的编码都不是参数默认值；没有默认值、没有写死编码或其中包含默认值时返回空串。
func fixedCodeWarning(fixed []string, asset parameterAsset) string {
	if len(fixed) == 0 || len(asset.Default) == 0 {
		return ""
	}
	value, err := asset.normalizeDefault(asset.Default, asset.Shape, "/default")
	defaults := parameterTexts(value)
	if err != nil || len(defaults) == 0 || overlapFold(fixed, defaults) {
		return ""
	}
	return "的设计写的是 " + strings.Join(fixed, "、") + "，参数「" + parameterLabel(asset.Name, asset.Code) + "」的默认值是 " + strings.Join(defaults, "、") +
		"。省略该参数时会使用默认值，请确认两者是否应当一致。"
}

// parameterLabel 写出参数的名称与编码，两者相同时只写一个。
func parameterLabel(label, code string) string {
	if label = strings.TrimSpace(label); label == "" || label == code {
		return code
	}
	return label + "（" + code + "）"
}

// unboundUnit 是一个将要执行的章节及其单元配置。
type unboundUnit struct {
	unit section
	cfg  engine.Config
}

// unboundNotices 提示没有按本次入参筛选的数据集。主题参数只筛选绑定了它的数据集，其余数据集会读入全部授权数据；
// 数字可能包含入参范围以外的数据，而页面上看不出来。本次执行的单元全都没有绑定时，入参完全没有生效，同样提示。
// 作者在单元中明确排除的数据集不提示，算子引用了该参数的数据集也视为已使用。
func (topic topicConfig) unboundNotices(units []unboundUnit, name func(engine.Dataset, int) string) []string {
	if topic.branch == nil {
		return nil
	}
	var out []string
	for _, p := range topic.SearchParameters {
		values := parameterTexts(topic.branch.params[p.Name])
		if p.ParameterID == "" || len(values) == 0 {
			continue
		}
		var missing []string
		for _, item := range units {
			for i, ds := range sceneDatasets(item.cfg) {
				switch {
				case slices.ContainsFunc(p.Bindings, func(b topicSearchBinding) bool {
					return b.SectionCode == item.unit.Code && (b.DatasetID == ds.DatasetID || b.DatasetID == "")
				}):
				case !slices.ContainsFunc(item.cfg.UnifiedParameterBindings, func(b engine.UnifiedParameterBinding) bool {
					return b.ParameterID == p.ParameterID && slices.Contains(b.ExcludedDatasetIDs, ds.DatasetID)
				}):
					missing = append(missing, item.unit.Title+" · "+name(ds, i))
				}
			}
		}
		if len(missing) > 0 {
			out = append(out, "「"+strings.Join(missing, "」「")+"」没有绑定参数「"+parameterLabel(p.Label, p.Name)+"」，未按 "+
				truncateRunes(strings.Join(values, "、"), 60)+" 筛选，数字可能包含该范围以外的数据。需要筛选时，请在分析单元中为数据集绑定该参数；有意使用更大范围时，请在设计思路中要求写明范围。")
		}
	}
	return out
}
