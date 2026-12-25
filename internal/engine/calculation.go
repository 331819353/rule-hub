package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"

	"strings"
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

// Rollup 是数据源返回的单个分组，平均值传回总和与笔数，交给 DataFusion 还原精确平均值。
type Rollup struct {
	Keys         []string
	Month, Value string
	Count        int
}

// InputKey 按稳定逻辑标识与聚合定义去重，避免同一个分子被多个公式反复查询。
func (in MeasureInput) InputKey() string { key, _ := json.Marshal(in); return string(key) }

// Evaluate 预览与在线指标共用同一执行图。保留旧格式先展示舍入再判定阈值的约定。
func Evaluate(ms []Measure, data map[string]Result, totals map[string][]Rollup) ([]MeasureValue, error) {
	return evaluateRelations(ms, data, totals)
}
