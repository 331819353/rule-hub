package platform

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"rulehub/internal/engine"
)

// chainProposal 保留规则覆盖和展示元数据，实际计算只有一条可核对的表达式。
// 禁止同时从模型接收另一份底层步骤，以免界面看到的链与执行的链不同。
type chainProposal = engine.RuleChain

// chainReader 只接受点号调用、JSON 字符串、正整数、布尔值和受限右侧子链。
// 不调用脚本解释器，不读取环境变量，所有引用均在当前授权字典内解析。
type chainReader struct {
	text              string
	pos, calls, depth int
	dict              chainDictionary
}

type chainCall struct {
	operatorEntry
	args     []any
	params   map[int]*engine.ChainParam
	position int
}

// skipSpace 只跳过引号外的空白，筛选值中的空格保持原样。
func (r *chainReader) skipSpace() {
	for r.pos < len(r.text) && strings.ContainsRune(" \t\r\n", rune(r.text[r.pos])) {
		r.pos++
	}
}

// take 仅在分隔符匹配时推进到下一个参数或调用。
func (r *chainReader) take(b byte) bool {
	r.skipSpace()
	if r.pos < len(r.text) && r.text[r.pos] == b {
		r.pos++
		return true
	}
	return false
}

// fail 按用户看到的字符返回定位，不回显原始参数或隐藏列名。
func (r *chainReader) fail(message string) error {
	return fmt.Errorf("算子链第 %d 个字符附近，%s", utf8.RuneCountInString(r.text[:r.pos])+1, message)
}

// acceptsSignature 校验固定参数及有上限的同类字符串列表。只把最后一个 s 作为可变长度参数。
func (e operatorEntry) acceptsSignature(sig string) bool {
	if strings.HasSuffix(e.signature, "+") || e.signature == "s*" {
		n := len(e.signature) - 1
		if e.signature == "s*" {
			n = 0
		}
		return len(sig) >= n && len(sig) <= 30 && strings.Trim(sig, "s") == ""
	}
	return slices.Contains(strings.Split(e.signature, "|"), sig)
}

// parseCalls 逐个检查清单、签名与括号。只有公式、集合与关联方法可包含右侧子链。
func (r *chainReader) parseCalls(suffix, nested bool) ([]chainCall, error) {
	r.depth++
	defer func() { r.depth-- }()
	if r.depth > 9 {
		return nil, r.fail("子链嵌套超过 8 层")
	}
	var calls []chainCall
	for {
		if len(calls) > 0 || suffix {
			if !r.take('.') {
				if len(calls) == 0 {
					return nil, r.fail("请以点号开始串接")
				}
				return calls, nil
			}
		}
		r.skipSpace()
		start := r.pos
		for r.pos < len(r.text) {
			c := r.text[r.pos]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
				break
			}
			r.pos++
		}
		method := r.text[start:r.pos]
		r.calls++
		if r.calls > 80 {
			return nil, r.fail("调用数量超过限制")
		}
		idx := slices.IndexFunc(r.dict.Library, func(e operatorEntry) bool { return e.Method == method })
		if idx < 0 || method == "" {
			return nil, r.fail("方法不在当前算子清单内")
		}
		entry := r.dict.Library[idx]
		if suffix && entry.Stage != "result" {
			return nil, r.fail("此处只能串接内置结果算子")
		}
		if !suffix && (len(calls) == 0) != (method == "datasource") {
			return nil, r.fail("每条输入链必须从 datasource 开始")
		}
		if !r.take('(') {
			return nil, r.fail(method + " 缺少左括号")
		}
		call := chainCall{operatorEntry: entry, position: r.calls}
		signature := ""
		if !r.take(')') {
			for {
				if len(call.args) >= 30 || r.pos >= len(r.text) {
					return nil, r.fail(method + " 参数不完整或过多")
				}
				if (!nested && entry.Stage == "formula" || entry.Stage == "relation" && strings.Contains(entry.signature, "i")) && len(call.args) == 0 && strings.HasPrefix(r.text[r.pos:], "datasource") {
					inner, err := r.parseCalls(false, true)
					if err != nil {
						return nil, err
					}
					call.args = append(call.args, inner)
					signature += "i"
				} else if strings.HasPrefix(r.text[r.pos:], "param") {
					i := len(call.args)
					kind := parameterSlot(method, i)
					if kind == "" {
						return nil, r.fail("此位置只接受固定的算子配置")
					}
					p, e := r.readParam(kind)
					if e != nil {
						return nil, e
					}
					if call.params == nil {
						call.params = map[int]*engine.ChainParam{}
					}
					call.params[i] = p
					if kind == "integer" {
						signature += "n"
						call.args = append(call.args, 1)
					} else {
						signature += "s"
						call.args = append(call.args, sampleParam(p))
					}
				} else if r.text[r.pos] == '{' && len(call.args) == 2 && (method == "input" || method == "use") {
					obj, e := r.readObject(method == "use")
					if e != nil {
						return nil, e
					}
					signature += "o"
					call.args = append(call.args, obj)
				} else if method == "input" && len(call.args) == 1 {
					v, e := r.readLiteral()
					if e != nil {
						return nil, e
					}
					switch v.(type) {
					case json.Number:
						signature += "n"
					case bool:
						signature += "b"
					case string:
						signature += "s"
					default:
						return nil, r.fail("固定入参只接受字符串、数值或布尔值")
					}
					call.args = append(call.args, v)
				} else {
					// JSON 解码器保留转义引号、点号、括号和逗号，条件值绝不作为链再次解析。
					dec := json.NewDecoder(strings.NewReader(r.text[r.pos:]))
					dec.UseNumber()
					var value any
					if !strings.ContainsRune("\"0123456789tf", rune(r.text[r.pos])) || dec.Decode(&value) != nil {
						return nil, r.fail(method + " 参数应为双引号字符串、整数或布尔值")
					}
					switch v := value.(type) {
					case string:
						if strings.ContainsRune(v, 0) {
							return nil, r.fail("字符串不允许空字符")
						}
						signature += "s"
					case bool:
						signature += "b"
					case json.Number:
						n, e := strconv.Atoi(string(v))
						if e != nil || n < 0 || n == 0 && method != "offset" && method != "limitRows" {
							return nil, r.fail("参数必须是正整数")
						}
						value = n
						signature += "n"
					default:
						return nil, r.fail("参数类型无效")
					}
					call.args = append(call.args, value)
					r.pos += int(dec.InputOffset())
				}
				if r.take(')') {
					break
				}
				if !r.take(',') {
					return nil, r.fail(method + " 缺少逗号或右括号")
				}
				r.skipSpace()
			}
		}
		if method == "filter" && len(call.args) == 3 && call.params[1] != nil {
			return nil, r.fail("比较符不能引用参数")
		}
		if method == "input" && len(calls) > 1 && calls[len(calls)-1].Method != "input" {
			return nil, r.fail("input 须紧接 datasource 或上一个 input")
		}
		if !entry.acceptsSignature(signature) {
			return nil, r.fail(fmt.Sprintf("%s 参数无效。%s", method, entry.Parameters))
		}
		calls = append(calls, call)
	}
}

// read 限制整条表达式大小，拒绝多语句、尾部垃圾和嵌入的控制字符。
func (d chainDictionary) read(text string, suffix bool) ([]chainCall, error) {
	if len(text) > 16384 || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return nil, errors.New("算子链须为不超过 16 KiB 的有效文本")
	}
	r := chainReader{text: text, dict: d}
	calls, e := r.parseCalls(suffix, false)
	if e != nil {
		return nil, e
	}
	if r.pos != len(r.text) {
		return nil, r.fail("仅允许以点号连续调用算子")
	}
	return calls, nil
}

// logicalID 优先使用稳定编号。业务名称必须唯一，未授权的字段不会进入此字典。
func logicalID(names map[string]string, ref, kind string) (string, error) {
	if strings.TrimSpace(ref) == "" {
		return "", fmt.Errorf("%s不能为空", kind)
	}
	if _, ok := names[ref]; ok {
		return ref, nil
	}
	match := ""
	for id, name := range names {
		if name != ref {
			continue
		}
		if match != "" {
			return "", fmt.Errorf("%s名称重复，请改用逻辑编号", kind)
		}
		match = id
	}
	if match == "" {
		return "", fmt.Errorf("%s不存在或未获授权，请从可用清单选择", kind)
	}
	return match, nil
}

// fieldNames 根据逻辑数据集建立字段名称索引，两个来源即使字段同名也分别解析。
func (d chainDictionary) fieldNames(id string) map[string]string {
	out := map[string]string{}
	for _, f := range d.Fields[id] {
		out[f.ID] = f.Name
	}
	return out
}

// str 只在参数签名已通过校验的字符串位置取值。
func (c chainCall) str(i int) string { return c.args[i].(string) }

// input 将取数、明细条件、派生、分组与唯一聚合绑定成同一个输入，避免擅自挪动聚合后的筛选。
func (d chainDictionary) input(calls []chainCall) (engine.MeasureInput, []chainCall, error) {
	var in engine.MeasureInput
	id, err := d.datasetID(calls[0].str(0))
	if err != nil {
		return in, nil, err
	}
	in.Dataset = id
	fields := d.fieldNames(id)
	field := func(c chainCall, i int) (string, error) {
		v, e := logicalID(fields, c.str(i), "字段")
		if e != nil {
			return "", fmt.Errorf("第 %d 步 %s，%w", c.position, c.Method, e)
		}
		return v, nil
	}
	for i, c := range calls[1:] {
		if c.Stage == "aggregate" {
			in.Op = c.Method
			if in.Op == "countDistinct" {
				in.Op = "distinct"
			}
			if len(c.args) > 0 {
				in.Field, err = field(c, 0)
			}
			return in, calls[i+2:], err
		}
		switch c.Method {
		case "input":
			in.APIInputs, err = d.bindInput(id, in.APIInputs, c)
		case "filter":
			if len(in.By) != 0 || in.Derive != nil {
				return in, nil, errors.New("filter 应放在派生、分组之前，汇总后请用 having")
			}
			w := engine.Predicate{Param: c.params[len(c.args)-1], Op: "eq", Value: c.str(len(c.args) - 1)}
			if len(c.args) == 3 {
				w.Op = c.str(1)
			}
			w.Field, err = field(c, 0)
			in.Where = append(in.Where, w)
		case "group":
			for j := range c.args {
				key, e := field(c, j)
				if e != nil {
					return in, nil, e
				}
				in.By = append(in.By, key)
			}
		case "month":
			if in.Month != "" {
				return in, nil, errors.New("月份字段不能重复设置")
			}
			in.Month, err = field(c, 0)
		case "splitMonth":
			if in.SplitMonthInput != "" || !slices.Contains(d.Months[id], c.str(0)) {
				return in, nil, errors.New("请指定唯一且已绑定的分月接口参数")
			}
			in.SplitMonthInput = c.str(0)
		case "cast", "coalesce", "caseWhen":
			if in.Derive != nil || len(in.By) != 0 {
				return in, nil, errors.New("每条输入仅可在分组前指定一次数值派生")
			}
			in.Derive = &engine.InputTransform{Op: c.Method}
			if c.Method == "coalesce" {
				in.Derive.Value = c.str(0)
				in.Derive.Param = c.params[0]
			}
			if c.Method == "caseWhen" {
				in.Derive.Op = "case"
				in.Derive.Value = c.str(3)
				in.Derive.Param = c.params[3]
				in.Derive.When = &engine.Predicate{Param: c.params[2], Op: c.str(1), Value: c.str(2)}
				in.Derive.When.Field, err = field(c, 0)
			}
		default:
			return in, nil, fmt.Errorf("第 %d 步 %s 前缺少聚合，请先指定 sum、count 等算子", c.position, c.Method)
		}
		if err != nil {
			return in, nil, err
		}
	}
	if len(in.By) > 0 && calls[len(calls)-1].Method == "group" {
		in.Op = "count"
		return in, nil, nil
	}
	return in, nil, errors.New("请在数据集后指定分组或聚合方式")
}

// resultSteps 只构造清单支持的结果步骤，已发布算子在这里解析为当前账号拥有的固定版本。
func (d chainDictionary) resultSteps(calls []chainCall) ([]engine.OperatorStep, error) {
	var steps []engine.OperatorStep
	for _, c := range calls {
		if c.Stage != "result" && c.Stage != "custom" {
			return nil, fmt.Errorf("第 %d 步 %s 不能放在当前结果之后", c.position, c.Method)
		}
		s := engine.OperatorStep{Op: c.Method}
		switch c.Method {
		case "use":
			s.Op = "custom"
			s.Custom = d.catalog.lookup(operatorRef{Code: c.str(0), Version: c.args[1].(int)})
			if s.Custom == nil {
				return nil, errors.New("引用的算子版本未发布、已停用或不可用")
			}
			if len(c.args) == 3 {
				s.Arguments = c.args[2].(*engine.ChainArguments)
			}
			if e := checkCustomArguments(*s.Custom, s.Arguments); e != nil {
				return nil, e
			}
		case "threshold", "having":
			s.Param = c.params[1]
			if len(c.args) < 2 {
				return nil, errors.New("单参数 having 只可用于多指标聚合")
			}
			s.Compare, s.Value = c.str(0), c.str(1)
			if c.Method == "threshold" {
				s.Notice = c.str(2)
				if len(c.args) == 4 {
					s.Tone = c.str(3)
				}
			}
		case "compute":
			s.Expression = c.str(0)
		case "sort", "rank", "rowNumber", "denseRank":
			s.Order = c.str(0)
		case "limit", "lag", "lead", "offset":
			s.Param = c.params[0]
			s.N = c.args[0].(int)
			if len(c.args) == 2 {
				s.Ties = c.args[1].(bool)
			}
		case "distinct", "latest":
		default:
			return nil, errors.New("结果算子尚未实现")
		}
		steps = append(steps, s)
	}
	return steps, nil
}

// compileChain 按表达式的先后顺序转换为原有的受限指标。字段类型、规则覆盖、单位和排序依赖仍须通过 CheckMeasures。
func (d chainDictionary) compileChain(text string, base engine.Measure) (engine.Measure, error) {
	m := engine.Measure{Label: base.Label, Rules: base.Rules, Unit: base.Unit, Precision: base.Precision, SameSnapshot: base.SameSnapshot, Formula: "value"}
	calls, err := d.read(text, false)
	if err != nil {
		return m, err
	}
	if calls[len(calls)-1].Method == "group" {
		m.Unit = "条"
		m.Precision = 0
	}
	// 只选数据集并按字段筛选的链也是明细输出：整条链绑定为明细关系，交付筛选后的行。
	if !slices.ContainsFunc(calls[1:], func(c chainCall) bool { return c.Method != "filter" && c.Method != "input" }) {
		q, err := d.bindRelation(calls)
		if err != nil {
			return m, err
		}
		m.Left = engine.MeasureInput{Dataset: q.Dataset, Op: "rows", Relation: q}
	} else {
		in, rest, e := d.chainInput(calls)
		if e != nil {
			return m, e
		}
		m.Left = in
		if err := d.compileTail(&m, rest); err != nil {
			return m, err
		}
	}
	// 明细输出按行列交付，不带数值单位与小数位。
	if m.Detail() {
		m.Unit, m.Precision = "", 0
	}
	if err := validateChainDefaults(m); err != nil {
		return m, err
	}
	return m, nil
}

// compileTail 解析明细或聚合之后的公式、换算与结果步骤。
func (d chainDictionary) compileTail(m *engine.Measure, rest []chainCall) error {
	if len(rest) > 0 && rest[0].Stage == "formula" {
		c := rest[0]
		rest = rest[1:]
		m.Formula = c.Method
		if m.Formula == "add" {
			m.Formula = "sum"
		}
		if len(c.args) > 0 {
			right, tail, e := d.chainInput(c.args[0].([]chainCall))
			if e != nil {
				return e
			}
			if len(tail) != 0 || right.Op == "rows" {
				return errors.New("右侧输入应在聚合后结束")
			}
			m.Right = &right
			if len(c.args) == 2 {
				m.Join = c.str(1)
				if m.Join != "manyToOne" {
					return errors.New("可选关联方式仅限 manyToOne")
				}
			}
		}
	}
	if len(rest) > 0 && rest[0].Stage == "scale" {
		m.ScaleParam = rest[0].params[0]
		m.Scale = rest[0].str(0)
		if m.Scale == "" {
			return errors.New("换算倍数不能为空")
		}
		rest = rest[1:]
	}
	var err error
	m.Steps, err = d.resultSteps(rest)
	return err
}

// compileProposals 将每个指标分别解析，标出错误所属指标，保留规则绑定供 freezeOperators 检查覆盖范围。
func (d chainDictionary) compileProposals(items []chainProposal) ([]engine.Measure, error) {
	out := make([]engine.Measure, len(items))
	for i, item := range items {
		m, err := d.compileChain(item.Chain, engine.Measure{Rules: item.Rules, Label: item.Label, Unit: item.Unit, Precision: item.Precision, SameSnapshot: item.SameSnapshot})
		if err != nil {
			return nil, fmt.Errorf("第 %d 个指标，%w", i+1, err)
		}
		out[i] = m
	}
	return out, nil
}

// 分组决定最终交付多少行，规则编制与交互式串接共用这一约束。
const groupingLanguage = "区分输出分组与汇总对象。按某维度汇总各明细的数值时，每个维度值只输出一行，group 只含明确要求的分组列。明细的名称、编号、排序指标不额外分组。只有明确要求逐项细分时才增加分组键。"

const linkPrompt = `你是算子串接 Agent。依据 instruction 在 currentChain 上完成指定修改，保留未要求变更的计算及单位，返回完整的新链。只返回一个 JSON 对象 {"chain":"datasource(\"sales\").count()","questions":[]}。含糊、无法满足或缺少所需的版本时 chain 为空并在 questions 提问。禁止 SQL、外部调用与执行代码。` + chainLanguage + groupingLanguage

// resolveChainEdit 对手写和 Agent 串接使用同一授权字典。禁止同一次请求再混入单步编辑或替换规则标识。
func (s *Server) resolveChainEdit(rq *request, cfg engine.Config, review *ruleReview, c *compilationCandidate, edit *operatorEdit, catalog operatorCatalog) error {
	if edit.Metric == nil || *edit.Metric < 0 || *edit.Metric >= len(c.Package.Measures) || (edit.Chain == "") == (edit.Link == "") ||
		edit.At != nil || edit.Side != 0 || edit.Shared || edit.Remove != nil || edit.Step != nil || edit.Filter != nil || edit.Agent != nil || edit.Use != nil {
		return invalid("请选择一个指标，提交算子链或串接要求", "/edit")
	}
	target := c.Package.Measures[*edit.Metric]
	if draftOperator([]engine.Measure{target}) != nil {
		return invalid("请先注册或移除该指标的草稿算子", "/edit")
	}
	d, err := s.modelDictionary(rq, cfg, review, catalog)
	if err != nil {
		return err
	}
	text := edit.Chain
	if edit.Link != "" {
		if strings.TrimSpace(edit.Link) == "" || utf8.RuneCountInString(edit.Link) > 1200 {
			return invalid("串接要求为 1 至 1200 字", "/edit/link")
		}
		input, _ := json.Marshal(body{"instruction": edit.Link, "currentChain": d.expression(target), "unit": target.Unit, "precision": target.Precision, "datasets": d.Datasets, "fields": d.Fields, "apiMonthInputs": d.Months, "parameters": d.Parameters, "apiInputs": d.APIInputs, "operators": d.Library})
		raw, usage, e := s.meteredChat(rq, c.Package.Plan.InputDigest)(rq.r.Context(), "operator-linker", linkPrompt, string(input), 4096)
		if e != nil {
			return blockedPlan(e.Error())
		}
		var reply chainReply
		if decodePlan(raw, &reply) != nil {
			return blockedPlan("Agent 未返回符合契约的算子链")
		}
		if len(reply.Questions) > 0 {
			return blockedPlan("请补充串接要求。" + truncateRunes(reply.Questions[0], 160))
		}
		text = reply.Chain
		c.Package.Usage = append(c.Package.Usage, usage)
	}
	m, e := d.compileChain(text, target)
	if e != nil {
		return invalid(e.Error(), "/edit/chain")
	}
	edit.replacement = &m
	return nil
}

// datasetID 把 datasource(...) 的参数解析为逻辑编号：先按编号与编码匹配，找不到再按展示名称匹配。
// 名称在租户内唯一（改名时校验），同名时报错要求改用编码；编码优先，名称恰好等于某个编码时不会误指。
func (d chainDictionary) datasetID(ref string) (string, error) {
	id, err := logicalID(d.Datasets, ref, "数据集")
	if err == nil || len(d.DatasetNames) == 0 {
		return id, err
	}
	if byName, e := logicalID(d.DatasetNames, ref, "数据集"); e == nil {
		return byName, nil
	} else if strings.Contains(e.Error(), "重复") {
		return "", e
	}
	return "", err
}

// verifiedChains 要求每一条建议都能重新解析并通过覆盖矩阵、字段和单位检查。任何一条无效就拒绝整组。
func (d chainDictionary) verifiedChains(items []engine.RuleChain, rules []engine.RuleCoverage) ([]engine.Measure, error) {
	if len(items) == 0 || len(items) > 48 {
		return nil, fmt.Errorf("需提供 1 至 48 条完整指标链")
	}
	ms, err := d.compileProposals(items)
	if err != nil {
		return nil, err
	}
	if err = engine.CheckMeasures(ms, rules, d.types); err != nil {
		return nil, err
	}
	return ms, nil
}
