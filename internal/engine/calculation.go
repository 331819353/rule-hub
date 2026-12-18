package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"sort"
	"strings"
	"time"
)

// MeasureInput 绑定逻辑字段，禁止模型传物理表名或 SQL。两侧按相同顺序的业务键对齐。
type MeasureInput struct {
	APIInputs []ChainInput    `json:"apiInputs,omitempty"`
	Dataset   string          `json:"dataset"`
	Field     string          `json:"field,omitempty"`
	Op        string          `json:"op"`
	By        []string        `json:"by,omitempty"`
	Where     []Predicate     `json:"where,omitempty"`
	Month     string          `json:"month,omitempty"`
	Derive    *InputTransform `json:"derive,omitempty"`
	// SplitMonthInput 只允许拆分已由数据集授权绑定给出的多个年月，不能推算或添加月份。
	SplitMonthInput string    `json:"splitMonthInput,omitempty"`
	Relation        *Relation `json:"relation,omitempty"`
	SourceFields    []string  `json:"sourceFields,omitempty"`
}

// Predicate 使用枚举比较符和值，运行时按授权后的字段类型求值。
type Predicate struct {
	Param *ChainParam `json:"param,omitempty"`
	Field string      `json:"field"`
	Op    string      `json:"op"`
	Value string      `json:"value"`
}

// Decision 明示每个区间的边界与呈现，未命中的值保留数值但不加提示。
type Decision struct {
	Op     string `json:"op"`
	Value  string `json:"value"`
	Notice string `json:"notice"`
	Tone   string `json:"tone,omitempty"`
}

// Measure 只允许受控代数、聚合和期间运算。输入先聚合再对齐，避免一对多倍增。
type Measure struct {
	ScaleParam *ChainParam   `json:"scaleParam,omitempty"`
	Rules      []string      `json:"rules"`
	Label      string        `json:"label"`
	Left       MeasureInput  `json:"left"`
	Right      *MeasureInput `json:"right,omitempty"`
	Formula    string        `json:"formula"`
	Unit       string        `json:"unit,omitempty"`
	Scale      string        `json:"scale,omitempty"`
	Precision  int           `json:"precision"`
	Decisions  []Decision    `json:"decisions,omitempty"`
	Order      string        `json:"order,omitempty"`
	Rank       bool          `json:"rank,omitempty"`
	// Join 指定右侧按左侧分组键前缀对齐。Steps 在独立指标分支上按顺序执行。
	Join  string         `json:"join,omitempty"`
	Steps []OperatorStep `json:"steps,omitempty"`
	// 只有能证明统一快照的读取才允许严格时点比较。现有多源连接器无法提供共同水位。
	SameSnapshot bool `json:"sameSnapshot,omitempty"`
}

// MeasureValue 保留决定值、对象维度、期间及两侧的证据笔数。展示不重新求值。
type MeasureValue struct {
	Metric     int      `json:"metric"`
	Object     []string `json:"object"`
	Period     string   `json:"period,omitempty"`
	Value      string   `json:"value"`
	Notice     string   `json:"notice,omitempty"`
	Tone       string   `json:"tone,omitempty"`
	Rank       int      `json:"rank,omitempty"`
	Rows       []int    `json:"rows"`
	Components []string `json:"components"`
	// Exact 仅新版用于比较与证据，显示精度仍由 Value 控制。
	Exact string `json:"exact,omitempty"`
	Side  int    `json:"side,omitempty"`
}

// Detail 判断是否为明细输出：只有一条明细链（筛选、派生、排序、截取等），不聚合成数值，
// 结果按行列交付。明细输出不能带公式右侧、结果算子、换算、阈值或排名。
func (m Measure) Detail() bool {
	return m.Left.Op == "rows" && m.Left.Relation != nil
}

// Inputs 按公式顺序列出依赖，避免未声明的数据集混入当前指标。
func (m Measure) Inputs() []MeasureInput {
	if m.Right == nil {
		return []MeasureInput{m.Left}
	}
	return []MeasureInput{m.Left, *m.Right}
}

// decimalOperand 拒绝非十进制字串和无界指数，金额不经二进制浮点。
func decimalOperand(x string) *big.Rat {
	if x == "" || len(x) > 80 || strings.Trim(x, "-+.0123456789") != "" {
		return nil
	}
	n, ok := new(big.Rat).SetString(x)
	if !ok {
		return nil
	}
	return n
}

// validComparison 统一条件和业务阈值可用的比较符。
func validComparison(op string) bool {
	return slices.Contains([]string{"gt", "gte", "eq", "ne", "lt", "lte"}, op)
}

// CheckMeasures 对每项运算的真实字段、数据集范围、公式和样式做静态检查。
// 计算仅能引用该规则获准的数据集，样式只能附着在已声明的计算上。
func CheckMeasures(ms []Measure, rules []RuleCoverage, fields map[string]map[string]string) error {
	if len(ms) == 0 || len(ms) > 48 {
		return errors.New("需提供 1 至 48 个明确指标")
	}
	byID := map[string]RuleCoverage{}
	needed := map[[2]string]bool{}
	for _, r := range rules {
		byID[r.RuleID] = r
		// 全部润色为样式渲染规则的规则在结论输出时套用，不要求算子链覆盖。
		if r.Rendered {
			continue
		}
		for _, d := range r.Applied {
			needed[[2]string{r.RuleID, d}] = true
		}
	}
	for _, m := range ms {
		if err := checkOperatorOptions(m, fields); err != nil {
			return err
		}
		if strings.TrimSpace(m.Label) == "" || len([]rune(m.Label)) > 60 || len(m.Unit) > 32 || m.Precision < 0 || m.Precision > 8 || len(m.Decisions) > 12 || len(m.Rules) == 0 || !slices.Contains([]string{"", "asc", "desc"}, m.Order) {
			return errors.New("指标名称、精度、排序或分支无效")
		}
		if m.Scale != "" && decimalOperand(m.Scale) == nil {
			return errors.New("单位换算倍数不明确")
		}
		if m.Left.Op == "rows" && !m.Detail() {
			return errors.New("明细输出缺少明细链")
		}
		if m.Detail() && (m.Formula != "value" || m.Right != nil || len(m.Steps) > 0 || len(m.Decisions) > 0 || m.Scale != "" || m.ScaleParam != nil || m.Rank || m.Order != "") {
			return fmt.Errorf("「%s」是明细输出，不能再接公式、结果算子、换算或阈值；排序与截取请用 orderBy、limitRows", m.Label)
		}
		switch m.Formula {
		case "value", "mom", "yoy":
			if m.Right != nil || m.Formula != "value" && m.Left.Month == "" {
				return errors.New("单侧指标或比较期定义错误")
			}
		case "ratio", "percent", "difference", "sum", "profitPercent", "union", "unionAll":
			if m.Right == nil || len(m.Right.By) != len(m.Left.By) && m.Join != "manyToOne" || (m.Left.Month == "") != (m.Right.Month == "") {
				return errors.New("分子与分母缺少同粒度的关联键")
			}
		default:
			return errors.New("公式暂不支持，请拆分为明确的聚合或比率")
		}
		for _, d := range m.Decisions {
			if !validComparison(d.Op) || decimalOperand(d.Value) == nil || strings.TrimSpace(d.Notice) == "" || len(d.Notice) > 300 || !slices.Contains([]string{"", "warning", "positive", "muted"}, d.Tone) {
				return errors.New("判断阈值、提示或样式无效")
			}
		}
		for _, in := range m.Inputs() {
			f, err := in.outputFields(fields)
			if err != nil {
				return err
			}
			if len(in.SourceFields) > 0 {
				return errors.New("指标不能直接指定取数投影")
			}
			if len(f) == 0 || len(in.By) > 6 || len(in.Where) > 12 || in.Month != "" && f[in.Month] == "" {
				return fmt.Errorf("「%s」数据集或期间字段不可用", m.Label)
			}
			switch in.Op {
			case "rows":
				// 明细输出的列由明细链确定，上面的 outputFields 已逐列校验。
			case "count":
				if in.Field != "" && f[in.Field] == "" {
					return errors.New("计数字段不存在")
				}
			case "distinct":
				if f[in.Field] == "" {
					return errors.New("去重字段不存在")
				}
			case "sum", "avg", "min", "max", "unique":
				if !slices.Contains([]string{"integer", "decimal"}, f[in.Field]) && !(f[in.Field] == "string" && in.Derive != nil && in.Derive.Op == "cast") {
					return fmt.Errorf("「%s」须使用可读数值字段", m.Label)
				}
			default:
				return fmt.Errorf("「%s」运算方式无效", m.Label)
			}
			for i, k := range in.By {
				if f[k] == "" || slices.Contains(in.By[:i], k) {
					return errors.New("分组键缺失或重复")
				}
			}
			for _, w := range in.Where {
				if f[w.Field] == "" || !validComparison(w.Op) || len(w.Value) > 200 {
					return errors.New("筛选字段或条件无效")
				}
			}
		}
		for _, in := range m.SourceInputs() {
			logic := false
			for _, id := range m.Rules {
				r, ok := byID[id]
				if !ok || !slices.Contains(r.Applied, in.Dataset) {
					return fmt.Errorf("「%s」引用了未授权的规则范围 %s", m.Label, id)
				}
				// 设计思路要求的指标与逻辑规则一样可以独立查询。
				if r.Kind == "logic" || r.Kind == CoverageMetric {
					logic = true
				}
				delete(needed, [2]string{id, in.Dataset})
			}
			if !logic {
				return errors.New("样式须绑定计算规则，不能独立查询")
			}
		}
	}
	if len(needed) > 0 {
		return errors.New("计划遗漏了启用规则或其适用的数据集")
	}
	return nil
}

// compareOp 保留严格与包含等号的边界差异。
func compareOp(c int, op string) bool {
	switch op {
	case "gt":
		return c > 0
	case "gte":
		return c >= 0
	case "eq":
		return c == 0
	case "ne":
		return c != 0
	case "lt":
		return c < 0
	case "lte":
		return c <= 0
	}
	return false
}

// groupValue 的值在当次计算内使用，不能跨请求复用。
type groupValue struct {
	keys     []string
	month    string
	n        int
	v        *big.Rat
	distinct map[string]bool
}

// measureKey 使用结构化键，防止维度内的分隔符导致不同对象串值。
func measureKey(keys []string, month string) string {
	b, _ := json.Marshal([]any{keys, month})
	return string(b)
}

// aggregateInput 在已执行范围、组织和参数过滤的结果上聚合，空值和重复唯一键不作零值处理。
func aggregateInput(in MeasureInput, src Result) (map[string]*groupValue, error) {
	if src.ScanLimited || src.Truncated || len(src.Rows) > 50000 {
		return nil, errors.New("数据不完整或超过五万行预算")
	}
	names := map[string]string{}
	kinds := map[string]string{}
	for _, f := range src.Columns {
		names[f.FieldID] = f.Field
		kinds[f.FieldID] = f.Type
	}
	for _, k := range in.FieldIDs() {
		if names[k] == "" {
			return nil, errors.New("必要字段不可见，请核对授权")
		}
	}
	groups := map[string]*groupValue{}
rows:
	for _, row := range src.Rows {
		for _, w := range in.Where {
			raw := row.Data[names[w.Field]]
			if raw == nil {
				continue rows
			}
			c := strings.Compare(fmt.Sprint(raw), w.Value)
			if kinds[w.Field] == "decimal" || kinds[w.Field] == "integer" {
				x, y := decimalOperand(fmt.Sprint(raw)), decimalOperand(w.Value)
				if x == nil || y == nil {
					return nil, errors.New("筛选条件不是有效数值")
				}
				c = x.Cmp(y)
			}
			if !compareOp(c, w.Op) {
				continue rows
			}
		}
		var keys []string
		for _, k := range in.By {
			v := row.Data[names[k]]
			if v == nil {
				return nil, errors.New("关联键缺失")
			}
			keys = append(keys, fmt.Sprint(v))
		}
		month := ""
		if in.Month != "" {
			month = fmt.Sprint(row.Data[names[in.Month]])
			if len(month) >= 10 {
				month = month[:7]
			}
			if _, err := time.Parse("2006-01", month); err != nil {
				return nil, errors.New("期间字段须为年月或日期")
			}
		}
		if err := in.addGroup(groups, keys, month, row.Data[names[in.Field]]); err != nil {
			return nil, err
		}
	}
	if in.Op == "avg" {
		for _, g := range groups {
			g.v.Quo(g.v, big.NewRat(int64(g.n), 1))
		}
	}
	return groups, nil
}

// FieldIDs 返回聚合、过滤和对齐实际依赖的字段，供授权和列裁剪使用。
func (in MeasureInput) FieldIDs() []string {
	ids := append(slices.Clone(in.By), in.SourceFields...)
	for _, k := range []string{in.Field, in.Month} {
		if k != "" && !slices.Contains(ids, k) {
			ids = append(ids, k)
		}
	}
	for _, w := range in.Where {
		if !slices.Contains(ids, w.Field) {
			ids = append(ids, w.Field)
		}
	}
	if in.Derive != nil && in.Derive.When != nil && !slices.Contains(ids, in.Derive.When.Field) {
		ids = append(ids, in.Derive.When.Field)
	}
	return ids
}

// ExecuteMeasures 复用各侧聚合结果，按完整业务键对齐，使用有理数计算后按确认的精度比较。
// 跨期只读已授权的基期，同期分母为零或缺期时明确停止，不能扩展授权或伪造基期。
func ExecuteMeasures(ms []Measure, data map[string]Result) ([]MeasureValue, error) {
	return Evaluate(ms, data, nil)
}

// Rollup 是数据源返回的单个分组，平均值传回总和与笔数，除法在 Go 中完成。
type Rollup struct {
	Keys         []string
	Month, Value string
	Count        int
}

// InputKey 按稳定逻辑标识与聚合定义去重，避免同一个分子被多个公式反复查询。
func (in MeasureInput) InputKey() string { key, _ := json.Marshal(in); return string(key) }

// Evaluate 同时处理已下推的分组和必须走授权引擎的派生数据集。
func Evaluate(ms []Measure, data map[string]Result, totals map[string][]Rollup) ([]MeasureValue, error) {
	// 带关系链的请求必须消费完整的源记录，不能在旧入口直接对原表聚合而跳过派生或关联。
	for _, m := range ms {
		if m.Left.Relation != nil || m.Right != nil && m.Right.Relation != nil {
			return evaluateRelations(ms, data, totals)
		}
	}
	cache := map[string]map[string]*groupValue{}
	aggregate := func(in MeasureInput) (map[string]*groupValue, error) {
		key, _ := json.Marshal(in)
		if v, ok := cache[string(key)]; ok {
			return v, nil
		}
		if rows, ok := totals[string(key)]; ok {
			groups := map[string]*groupValue{}
			for _, row := range rows {
				id := measureKey(row.Keys, row.Month)
				v := decimalOperand(row.Value)
				if v == nil || row.Count <= 0 || groups[id] != nil || len(row.Keys) != len(in.By) || in.Op == "unique" && row.Count != 1 {
					return nil, errors.New("分组结果不完整或关联键重复")
				}
				if in.Op == "avg" {
					v.Quo(v, big.NewRat(int64(row.Count), 1))
				}
				groups[id] = &groupValue{keys: row.Keys, month: row.Month, n: row.Count, v: v}
			}
			cache[string(key)] = groups
			return groups, nil
		}
		src, ok := data[in.Dataset]
		if !ok {
			return nil, errors.New("缺少必要数据集")
		}
		groups, err := aggregateInput(in, src)
		if err == nil {
			cache[string(key)] = groups
		}
		return groups, err
	}
	var out []MeasureValue
	for i, m := range ms {
		// 防止损坏的历史定义导致运行时精度异常或空指针。
		if m.Precision < 0 || m.Precision > 8 || m.Scale != "" && decimalOperand(m.Scale) == nil {
			return nil, errors.New("指标精度或单位无效")
		}
		if !slices.Contains([]string{"value", "mom", "yoy", "ratio", "percent", "difference", "sum", "profitPercent"}, m.Formula) {
			return nil, errors.New("公式不受支持")
		}
		for _, d := range m.Decisions {
			if !validComparison(d.Op) || decimalOperand(d.Value) == nil {
				return nil, errors.New("指标阈值无效")
			}
		}
		left, err := aggregate(m.Left)
		if err != nil {
			return nil, err
		}
		if len(left) == 0 {
			return nil, fmt.Errorf("「%s」没有可核对的记录", m.Label)
		}
		var right map[string]*groupValue
		if m.Right != nil {
			right, err = aggregate(*m.Right)
			if err != nil {
				return nil, err
			}
			if len(left) != len(right) {
				return nil, fmt.Errorf("「%s」关联两侧对象不一致", m.Label)
			}
		}
		var rows []MeasureValue
		latest := map[string]string{}
		if m.Formula == "mom" || m.Formula == "yoy" {
			for _, g := range left {
				k := measureKey(g.keys, "")
				latest[k] = max(latest[k], g.month)
			}
		}
		for k, g := range left {
			v := new(big.Rat).Set(g.v)
			x := MeasureValue{Metric: i, Object: g.keys, Period: g.month, Rows: []int{g.n}, Components: []string{v.RatString()}}
			h := right[k]
			if len(latest) > 0 {
				if latest[measureKey(g.keys, "")] != g.month {
					continue
				}
				d, _ := time.Parse("2006-01", g.month)
				n := -1
				if m.Formula == "yoy" {
					n = -12
				}
				h = left[measureKey(g.keys, d.AddDate(0, n, 0).Format("2006-01"))]
			}
			if m.Formula != "value" {
				if h == nil {
					return nil, fmt.Errorf("「%s」缺少同一对象的关联行或基期", m.Label)
				}
				x.Rows = append(x.Rows, h.n)
				x.Components = append(x.Components, h.v.RatString())
				switch m.Formula {
				case "sum":
					v.Add(v, h.v)
				case "difference":
					v.Sub(v, h.v)
				default:
					if h.v.Sign() == 0 {
						return nil, fmt.Errorf("「%s」分母为零，无法判断", m.Label)
					}
					if len(latest) > 0 {
						v.Sub(v, h.v)
						v.Quo(v, new(big.Rat).Abs(h.v))
					} else {
						v.Quo(v, h.v)
					}
					if m.Formula == "profitPercent" && h.v.Sign() < 0 {
						v.Sub(big.NewRat(2, 1), v)
					}
					if m.Formula != "ratio" {
						v.Mul(v, big.NewRat(100, 1))
					}
				}
			}
			if m.Scale != "" {
				v.Mul(v, decimalOperand(m.Scale))
			}
			x.Value = v.FloatString(m.Precision)
			if decimalOperand(x.Value) == nil {
				return nil, errors.New("结果超出数值精度预算")
			}
			for _, d := range m.Decisions {
				if compareOp(decimalOperand(x.Value).Cmp(decimalOperand(d.Value)), d.Op) {
					x.Notice, x.Tone = d.Notice, d.Tone
					break
				}
			}
			rows = append(rows, x)
		}
		sort.Slice(rows, func(a, b int) bool {
			l, r := rows[a], rows[b]
			if l.Period != r.Period {
				return l.Period < r.Period
			}
			if m.Order != "" || m.Rank {
				c := decimalOperand(l.Value).Cmp(decimalOperand(r.Value))
				if c != 0 {
					if m.Order == "asc" {
						return c < 0
					}
					return c > 0
				}
			}
			return measureKey(l.Object, l.Period) < measureKey(r.Object, r.Period)
		})
		if m.Rank {
			start := 0
			for j := range rows {
				if j == 0 || rows[j].Period != rows[j-1].Period {
					start = j
				}
				if j == start || rows[j].Value != rows[j-1].Value {
					rows[j].Rank = j - start + 1
				} else {
					rows[j].Rank = rows[j-1].Rank
				}
			}
		}
		out = append(out, rows...)
		if len(out) > 500 {
			return nil, errors.New("必要指标超过展示预算，请缩小查询范围")
		}
	}
	return out, nil
}

// addGroup 将一行合并到跨批状态。平均值仅在全部输入完整后做除法，去重集合在同一查询中保留。
func (in MeasureInput) addGroup(groups map[string]*groupValue, keys []string, month string, raw any) error {
	key := measureKey(keys, month)
	g := groups[key]
	if g == nil {
		if len(groups) >= 500 {
			return errors.New("结果超过 500 个对象，不能截断")
		}
		g = &groupValue{keys: keys, month: month, v: new(big.Rat)}
		groups[key] = g
	}
	return in.addValue(g, raw)
}

// addValue 统一单组的精确累计规则，供映射和外部有序流共用。
func (in MeasureInput) addValue(g *groupValue, raw any) error {
	if in.Field != "" && raw == nil {
		if in.Op == "count" || in.Op == "distinct" {
			return nil
		}
		return errors.New("必要数值缺失")
	}
	g.n++
	switch in.Op {
	case "count":
		g.v.SetInt64(int64(g.n))
	case "distinct":
		if g.distinct == nil {
			g.distinct = map[string]bool{}
		}
		g.distinct[fmt.Sprint(raw)] = true
		g.v.SetInt64(int64(len(g.distinct)))
	default:
		v, precise := raw.(*big.Rat)
		if !precise {
			v = decimalOperand(fmt.Sprint(raw))
		}
		if v == nil {
			return errors.New("来源值不是精确数值")
		}
		switch in.Op {
		case "sum", "avg":
			g.v.Add(g.v, v)
		case "unique":
			if g.n > 1 {
				return errors.New("一对一关联出现重复键")
			}
			g.v.Set(v)
		case "min", "max":
			if g.n == 1 || in.Op == "min" && v.Cmp(g.v) < 0 || in.Op == "max" && v.Cmp(g.v) > 0 {
				g.v.Set(v)
			}
		}
	}
	return nil
}
