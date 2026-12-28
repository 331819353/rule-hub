package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
)

// ChainParam 保存已验证的参数契约。默认值保留 JSON 数值精度，调用者的实际值只在本次执行中解析。
type ChainParam struct {
	Name         string          `json:"name"`
	Type         string          `json:"type"`
	Shape        string          `json:"shape,omitempty"`
	ID           string          `json:"parameterId,omitempty"`
	Default      json.RawMessage `json:"default,omitempty"`
	AssetDefault json.RawMessage `json:"assetDefault,omitempty"`
	// Optional 只用于 SQL 数据集：参数位于可选条件中，没有取值时去掉该条件，不视为必填。
	Optional bool `json:"optional,omitempty"`
}

// ChainInput 将来源的业务查询位置与一个固定值或参数引用绑定。格式和码表均在编译时封存。
type ChainInput struct {
	Path    string            `json:"path"`
	Param   *ChainParam       `json:"param,omitempty"`
	Fixed   json.RawMessage   `json:"fixed,omitempty"`
	Format  string            `json:"format,omitempty"`
	Mapping map[string]string `json:"mapping,omitempty"`
}

// ChainArguments 将已发布自定义算子的形参映射到当前链可用的实参，定义本身保持不变。
type ChainArguments map[string]*ChainParam

// scanKey 将读取条件纳入扫描标识。未配置入参的历史图仍用原数据集编号，权限始终按原编号检查。
func scanKey(dataset string, inputs []ChainInput) string {
	if len(inputs) == 0 {
		return dataset
	}
	// 同一组互不重叠的路径与声明顺序无关，按路径规范化副本，保证编辑器仍按书写顺序回显。
	ordered := slices.Clone(inputs)
	slices.SortFunc(ordered, func(a, b ChainInput) int { return strings.Compare(a.Path, b.Path) })
	raw, _ := json.Marshal(ordered)
	hash := sha256.Sum256(raw)
	return dataset + "#" + hex.EncodeToString(hash[:])
}

// ScanKey 区分同一来源在不同分支的请求，并让相同请求共享一个扫描和预算。
func (in MeasureInput) ScanKey() string { return scanKey(in.Dataset, in.APIInputs) }

// scanKey 让关系暂存、复用和指标读取使用完全相同的扫描标识。
func (q *Relation) scanKey() string { return scanKey(q.Dataset, q.APIInputs) }

// ParameterUse 标明参数的实际消费位置。Path 仅用于内部试算说明，不构成对外查询契约。
type ParameterUse struct {
	Param                 *ChainParam
	Dataset, Method, Path string
	Detail                bool // 截取明细与截取聚合结果的上限不同。
}

// acceptsField 在筛选、条件派生和关系明细之间共用类型检查，数值类型允许精确互比。
func (p *ChainParam) acceptsField(kind string) bool {
	return p == nil || p.Type == kind || relNumber(p.Type) && relNumber(kind)
}

// ParameterUses 遍历公式两侧、嵌套明细和已绑定的自定义算子。复用同一遍历结果推断血缘、必填与取数前校验。
func (m Measure) ParameterUses() []ParameterUse {
	var uses []ParameterUse
	add := func(p *ChainParam, id, method, path string, detail bool) {
		if p != nil {
			uses = append(uses, ParameterUse{Param: p, Dataset: id, Method: method, Path: path, Detail: detail})
		}
	}
	var rel func(*Relation)
	rel = func(q *Relation) {
		if q == nil {
			return
		}
		for _, s := range q.Steps {
			for i := range s.Args {
				add(s.Params[i], q.Dataset, s.Op, "", true)
			}
			rel(s.Right)
		}
	}
	for _, in := range m.Inputs() {
		for _, src := range in.Sources() {
			for _, x := range src.APIInputs {
				add(x.Param, src.Dataset, "input", x.Path, false)
			}
		}
		rel(in.Relation)
		for _, w := range in.Where {
			add(w.Param, in.Dataset, "filter", "", false)
		}
		if d := in.Derive; d != nil {
			add(d.Param, in.Dataset, d.Op, "", false)
			if d.When != nil {
				add(d.When.Param, in.Dataset, d.Op, "", false)
			}
		}
	}
	add(m.ScaleParam, m.Left.Dataset, "scale", "", false)
	for _, s := range m.Steps {
		add(s.Param, m.Left.Dataset, s.Op, "", false)
		if s.Custom == nil {
			continue
		}
		for _, inner := range s.Custom.Steps {
			if inner.Param == nil {
				continue
			}
			p := inner.Param
			if s.Arguments != nil {
				p = (*s.Arguments)[p.Name]
			}
			add(p, m.Left.Dataset, inner.Op, "", false)
		}
	}
	return uses
}
