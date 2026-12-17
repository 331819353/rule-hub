package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	OperatorFormat    = "rule-plan/v2"
	OperatorCompiler  = "operators/v1"
	MaxOperatorRows   = 10_000_000
	MaxOperatorGroups = 500
	maxOperatorNodes  = 768
)

// InputTransform 是单个聚合输入的数值投影。case 不匹配时沿用原值，不改变同列的其他用途。
type InputTransform struct {
	Param *ChainParam `json:"param,omitempty"`
	Op    string      `json:"op"`
	When  *Predicate  `json:"when,omitempty"`
	Value string      `json:"value,omitempty"`
}

// OperatorStep 只允许在聚合后的指标上追加声明式运算，不接受脚本、物理列或连接信息。
type OperatorStep struct {
	Param      *ChainParam     `json:"param,omitempty"`
	Arguments  *ChainArguments `json:"arguments,omitempty"`
	Expression string          `json:"expression,omitempty"`
	Custom     *CustomOperator `json:"custom,omitempty"`
	Op         string          `json:"op"`
	Compare    string          `json:"compare,omitempty"`
	Value      string          `json:"value,omitempty"`
	Order      string          `json:"order,omitempty"`
	N          int             `json:"n,omitempty"`
	Ties       bool            `json:"ties,omitempty"`
	Notice     string          `json:"notice,omitempty"`
	Tone       string          `json:"tone,omitempty"`
}

// OperatorNode 用规范内容及父节点生成稳定标识。相同输入共享节点，规则到输出的对应关系由 Roots 的顺序保存。
type OperatorNode struct {
	ID      string        `json:"id"`
	Op      string        `json:"op"`
	Version int           `json:"version"`
	Parents []string      `json:"parents,omitempty"`
	Dataset string        `json:"dataset,omitempty"`
	Fields  []string      `json:"fields,omitempty"`
	Where   []Predicate   `json:"where,omitempty"`
	Input   *MeasureInput `json:"input,omitempty"`
	Calc    *Measure      `json:"calc,omitempty"`
	Step    *OperatorStep `json:"step,omitempty"`
}

// OperatorGraph 仅存储公开契约可表达的计算关系。按拓扑顺序冻结，执行时绝不反序列化可执行代码。
type OperatorGraph struct {
	Nodes []OperatorNode `json:"nodes"`
	Roots []string       `json:"roots"`
}

// operatorSpec 控制输入数、语义版本及执行阶段。只有结果阶段的算子允许从编辑器直接追加。
type operatorSpec struct {
	version, arity int
	stage          string
}

// operatorRegistry 在构建时注册白名单。变更语义须升版，未知版本禁止转用其他实现。
var operatorRegistry = map[string]operatorSpec{
	"relAggregate": {1, -1, "aggregate"}, "relRows": {1, -1, "detail"}, "scan": {1, 0, "read"}, "project": {1, 1, "batch"}, "filter": {1, 1, "batch"},
	"derive": {1, 1, "batch"}, "aggregate": {1, 1, "aggregate"},
	"calculate": {1, 1, "formula"}, "period": {1, 1, "formula"}, "join": {1, 2, "formula"}, "union": {1, 2, "formula"},
	"having": {1, 1, "result"}, "sort": {1, 1, "result"}, "limit": {1, 1, "result"},
	"denseRank": {1, 1, "result"}, "offset": {1, 1, "result"}, "rank": {1, 1, "result"}, "rowNumber": {1, 1, "result"}, "threshold": {1, 1, "result"},
	"lag": {1, 1, "result"}, "lead": {1, 1, "result"}, "distinct": {1, 1, "result"},
	"compute": {1, 1, "result"}, "custom": {1, 1, "result"}, "latest": {1, 1, "result"},
}

// checkStep 校验各算子的互斥参数。拒绝无效字段，避免用户以为一个被忽略的条件已生效。
func checkStep(s OperatorStep, ordered bool, monthly bool) error {
	if operatorRegistry[s.Op].stage != "result" {
		return fmt.Errorf("不支持的结果算子 %q", s.Op)
	}
	allowed := OperatorStep{Op: s.Op}
	if s.Param != nil && slices.Contains([]string{"having", "threshold", "limit", "offset", "lag", "lead"}, s.Op) {
		allowed.Param = s.Param
	}
	switch s.Op {
	case "compute":
		if _, e := parseExpression(s.Expression); e != nil {
			return e
		}
		allowed.Expression = s.Expression
	case "latest":
		if !monthly {
			return errors.New("取最新月份需要月度输入")
		}
	case "having", "threshold":
		if !validComparison(s.Compare) || decimalOperand(s.Value) == nil {
			return errors.New("请提供有效的比较符和十进制阈值")
		}
		allowed.Compare, allowed.Value = s.Compare, s.Value
		if s.Op == "threshold" {
			if strings.TrimSpace(s.Notice) == "" || len(s.Notice) > 300 || !slices.Contains([]string{"", "positive", "warning", "muted"}, s.Tone) {
				return errors.New("请核对提示内容和样式")
			}
			allowed.Notice, allowed.Tone = s.Notice, s.Tone
		}
	case "sort", "rank", "rowNumber", "denseRank":
		if s.Order != "asc" && s.Order != "desc" {
			return errors.New("排序与排名须指定方向")
		}
		allowed.Order = s.Order
	case "offset":
		if !ordered || s.N < 0 || s.N > MaxOperatorGroups {
			return errors.New("指标偏移需要先排序，范围为 0 至 500")
		}
		allowed.N = s.N
	case "limit":
		if !ordered || s.N < 1 || s.N > MaxOperatorGroups {
			return errors.New("请先排序或排名，再选取每期前 1 至 500 项")
		}
		allowed.N, allowed.Ties = s.N, s.Ties
	case "lag", "lead":
		if !monthly || s.N < 1 || s.N > 120 {
			return errors.New("月度窗口须提供期间字段及 1 至 120 个月的偏移")
		}
		allowed.N = s.N
	}
	if allowed != s {
		return fmt.Errorf("算子 %s 包含不适用参数", s.Op)
	}
	return nil
}

// checkOperatorOptions 在字段授权字典上确认关联粒度、投影输入类型以及算子顺序。
func checkOperatorOptions(m Measure, fields map[string]map[string]string) error {
	if len(m.Steps) > 16 {
		return errors.New("每个指标最多追加 16 个算子")
	}
	if m.Join != "" && (m.Join != "manyToOne" || m.Right == nil || len(m.Right.By) >= len(m.Left.By) || strings.HasPrefix(m.Formula, "union")) {
		return errors.New("多对一关联需要右侧使用左侧分组键的较短前缀")
	}
	if m.Right != nil {
		left, err := m.Left.outputFields(fields)
		if err != nil {
			return err
		}
		right, err := m.Right.outputFields(fields)
		if err != nil {
			return err
		}
		for i, k := range m.Right.By {
			if i >= len(m.Left.By) || right[k] != left[m.Left.By[i]] {
				return errors.New("左右关联键的顺序或类型不匹配")
			}
		}
	}
	for _, in := range m.Inputs() {
		f, err := in.outputFields(fields)
		if err != nil {
			return err
		}
		for _, p := range in.Where {
			if !p.Param.acceptsField(f[p.Field]) {
				return errors.New("筛选参数与字段类型不匹配")
			}
			if (f[p.Field] == "integer" || f[p.Field] == "decimal") && decimalOperand(p.Value) == nil {
				return errors.New("数值筛选条件须使用十进制数")
			}
		}
		if d := in.Derive; d != nil {
			if in.Field == "" || !slices.Contains([]string{"sum", "avg", "max", "min", "unique"}, in.Op) {
				return errors.New("派生只支持数值聚合")
			}
			switch d.Op {
			case "cast":
				if d.When != nil || d.Value != "" {
					return errors.New("转换为数值不接受其他参数")
				}
			case "case", "coalesce":
				if decimalOperand(d.Value) == nil || (d.When != nil) != (d.Op == "case") {
					return errors.New("派生值或条件不完整")
				}
				if w := d.When; w != nil && (f[w.Field] == "" || !w.Param.acceptsField(f[w.Field]) || !validComparison(w.Op) || len(w.Value) > 200 || (f[w.Field] == "integer" || f[w.Field] == "decimal") && decimalOperand(w.Value) == nil) {
					return errors.New("派生条件字段或比较值无效")
				}
			default:
				return errors.New("未知的派生算子")
			}
		}
	}
	return checkStepOrder(m)
}

// checkStepOrder 在生成图前再次验证步骤及上下游排序约束，直接执行的输入也不能绕过注册表。
func checkStepOrder(m Measure) error {
	if len(m.Steps) > 16 {
		return errors.New("每个指标最多追加 16 个算子")
	}
	_, err := checkChain(m.Steps, m.Order != "" || m.Rank, m.Left.Month != "" && m.Formula != "mom" && m.Formula != "yoy", m.Unit, false)
	return err
}

// nodeID 仅散列运算本身以及上游标识。下游改动不影响共用的读取、过滤和聚合。
func nodeID(n OperatorNode) string {
	n.ID = ""
	raw, _ := json.Marshal(n)
	id := sha256.Sum256(raw)
	return hex.EncodeToString(id[:16])
}

// validate 对冻结的拓扑逐点检查，拒绝重复、循环、断链、不可达及内容被替换的节点。
func (g OperatorGraph) validate() error {
	if len(g.Nodes) == 0 || len(g.Nodes) > maxOperatorNodes || len(g.Roots) == 0 || len(g.Roots) > 48 {
		return errors.New("算子图大小超过预算或缺少输出")
	}
	seen := map[string]bool{}
	for _, n := range g.Nodes {
		spec, ok := operatorRegistry[n.Op]
		if !ok || spec.version != n.Version || (spec.arity >= 0 && spec.arity != len(n.Parents) || spec.arity < 0 && (len(n.Parents) == 0 || len(n.Parents) > 16)) || n.ID != nodeID(n) || seen[n.ID] {
			return errors.New("算子版本、标识或输入数无效")
		}
		for _, id := range n.Parents {
			if !seen[id] {
				return errors.New("算子上游不存在或构成循环")
			}
		}
		seen[n.ID] = true
	}
	used := map[string]bool{}
	for _, id := range g.Roots {
		if !seen[id] {
			return errors.New("找不到算子输出")
		}
		used[id] = true
	}
	for i := len(g.Nodes) - 1; i >= 0; i-- {
		n := g.Nodes[i]
		if !used[n.ID] {
			return errors.New("包含与输出无关的算子")
		}
		for _, id := range n.Parents {
			used[id] = true
		}
	}
	return nil
}

// BuildOperatorGraph 将每项规则降低为受限操作，按内容合并共同前缀。保留每个指标的独立输出位置。
func BuildOperatorGraph(ms []Measure) (*OperatorGraph, error) {
	g := &OperatorGraph{}
	seen := map[string]bool{}
	add := func(n OperatorNode) string {
		n.Version = operatorRegistry[n.Op].version
		n.ID = nodeID(n)
		if !seen[n.ID] {
			seen[n.ID] = true
			g.Nodes = append(g.Nodes, n)
		}
		return n.ID
	}
	for _, m := range ms {
		if err := checkStepOrder(m); err != nil {
			return nil, err
		}
		// 明细输出：读取各来源后直接由 relRows 节点执行明细链，节点本身就是该输出的根。
		if m.Detail() {
			var inputs []string
			for _, src := range m.Left.Sources() {
				scan := add(OperatorNode{Op: "scan", Dataset: src.ScanKey()})
				inputs = append(inputs, add(OperatorNode{Op: "project", Parents: []string{scan}, Dataset: src.ScanKey(), Fields: src.FieldIDs()}))
			}
			in := m.Left
			g.Roots = append(g.Roots, add(OperatorNode{Op: "relRows", Parents: inputs, Input: &in}))
			continue
		}
		parents := []string{}
		for _, in := range m.Inputs() {
			if in.Relation != nil {
				var inputs []string
				for _, src := range in.Sources() {
					scan := add(OperatorNode{Op: "scan", Dataset: src.ScanKey()})
					inputs = append(inputs, add(OperatorNode{Op: "project", Parents: []string{scan}, Dataset: src.ScanKey(), Fields: src.FieldIDs()}))
				}
				parents = append(parents, add(OperatorNode{Op: "relAggregate", Parents: inputs, Input: &in}))
				continue
			}
			id := add(OperatorNode{Op: "scan", Dataset: in.ScanKey()})
			fields := in.FieldIDs()
			slices.Sort(fields)
			id = add(OperatorNode{Op: "project", Parents: []string{id}, Dataset: in.ScanKey(), Fields: fields})
			if len(in.Where) > 0 {
				id = add(OperatorNode{Op: "filter", Dataset: in.ScanKey(), Parents: []string{id}, Where: in.Where})
			}
			if in.Derive != nil {
				id = add(OperatorNode{Op: "derive", Dataset: in.ScanKey(), Parents: []string{id}, Input: &MeasureInput{Field: in.Field, Derive: in.Derive}})
			}
			id = add(OperatorNode{Op: "aggregate", Dataset: in.ScanKey(), Parents: []string{id}, Input: &in})
			parents = append(parents, id)
		}
		op := "calculate"
		switch {
		case m.Formula == "union" || m.Formula == "unionAll":
			op = "union"
		case m.Right != nil:
			op = "join"
		case m.Formula == "mom" || m.Formula == "yoy":
			op = "period"
		}
		calc := m
		calc.Label, calc.Rules, calc.Decisions, calc.Order, calc.Rank, calc.Steps = "", nil, nil, "", false, nil
		id := add(OperatorNode{Op: op, Parents: parents, Calc: &calc})
		for _, step := range m.ResultSteps() {
			id = add(OperatorNode{Op: step.Op, Parents: []string{id}, Step: &step})
		}
		g.Roots = append(g.Roots, id)
	}
	return g, g.validate()
}

// CheckOperatorBindings 按指标反推图与查找表，保证不存在额外读表、缺失输入或替换过的计算分支。
func (p CompiledRulePlan) CheckOperatorBindings(ms []Measure) error {
	if p.Format != OperatorFormat || p.Compiler != OperatorCompiler || p.Graph == nil {
		return errors.New("算子版本不匹配")
	}
	expected, err := BuildOperatorGraph(ms)
	if err != nil {
		return err
	}
	a, _ := json.Marshal(expected)
	b, _ := json.Marshal(p.Graph)
	if string(a) != string(b) {
		return errors.New("冻结的算子与指标定义不一致")
	}
	byInput := map[string]map[string][]string{}
	for _, m := range ms {
		for _, in := range m.SourceInputs() {
			key := in.InputKey()
			if byInput[key] == nil {
				byInput[key] = map[string][]string{}
			}
			for _, r := range m.Rules {
				byInput[key][r] = []string{in.Dataset}
			}
		}
	}
	for _, block := range p.QueryBlocks {
		if block.Input == nil || len(block.DatasetIDs) != 1 || block.Input.Dataset != block.DatasetIDs[0] {
			return errors.New("算子读取的来源无效")
		}
		k := block.Input.InputKey()
		x, _ := json.Marshal(byInput[k])
		y, _ := json.Marshal(block.RuleInputs)
		if byInput[k] == nil || string(x) != string(y) {
			return errors.New("算子与来源规则不一致")
		}
		delete(byInput, k)
	}
	if len(byInput) != 0 {
		return errors.New("算子缺少取数块")
	}
	return nil
}

// ResultSteps 按实际执行次序展开旧的分级与排名配置，让显示的算子链和冻结图采用同一顺序。
func (m Measure) ResultSteps() []OperatorStep {
	steps := []OperatorStep{}
	// 既有分支按声明顺序优先命中，追加的显式分级允许覆盖此前的提示。
	for i := len(m.Decisions) - 1; i >= 0; i-- {
		d := m.Decisions[i]
		steps = append(steps, OperatorStep{Op: "threshold", Compare: d.Op, Value: d.Value, Notice: d.Notice, Tone: d.Tone})
	}
	if m.Rank || m.Order != "" {
		step := OperatorStep{Op: "sort", Order: m.Order}
		if m.Rank {
			step.Op = "rank"
		}
		if step.Order == "" {
			step.Order = "desc"
		}
		steps = append(steps, step)
	}
	steps = append(steps, m.Steps...)
	return steps
}
