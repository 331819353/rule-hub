package platform

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// chainExecution 只存在于一次请求，读取键同时包括数据集及绑定定义。脱敏清单不保存实参值。
type chainExecution struct {
	values map[string]any
	inputs map[string]map[string]any
	report []body
}

// chainRequired 无默认值的引用为必填。调用方显式提供 null 或无效值时始终拒绝。
func chainRequired(p *engine.ChainParam) bool { return len(p.Default) == 0 && len(p.AssetDefault) == 0 }

// decodeChainValue 保持固定值、默认值和十进制上游参数的原始 JSON 精度。
func decodeChainValue(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	err := dec.Decode(&v)
	return v, err
}

// chainLimits 说明某个整数参数可接受的闭区间。主题对同一参数的所有使用位置取交集。
type chainLimits struct {
	Min int64 `json:"min"`
	Max int64 `json:"max"`
}

// parameterLimits 复用引擎对明细条数、结果条数和月度偏移的限制，供契约、编译和运行共同校验。
func parameterLimits(op string, detail bool) *chainLimits {
	switch op {
	case "limit", "limitRows", "offset":
		if detail {
			return &chainLimits{0, engine.MaxOperatorRows}
		}
		if op == "offset" {
			return &chainLimits{0, engine.MaxOperatorGroups}
		}
		return &chainLimits{1, engine.MaxOperatorGroups}
	case "lag", "lead":
		return &chainLimits{1, 120}
	}
	return nil
}

// addLimits 将同名参数多个使用位置的范围合并，保留已有的更严限制。
func (limits *chainLimits) addLimits(item body) {
	if limits == nil {
		return
	}
	lo, hi := limits.Min, limits.Max
	if v, ok := normalizeSearchInteger(item["min"]); ok {
		lo = max(lo, v.(int64))
	}
	if v, ok := normalizeSearchInteger(item["max"]); ok {
		hi = min(hi, v.(int64))
	}
	item["min"], item["max"] = lo, hi
}

// validate 只接受已标准化整数，错误信息给出范围和参数编码，不包含输入值。
func (limits *chainLimits) validate(p *engine.ChainParam, v any) error {
	if limits == nil {
		return nil
	}
	if n, ok := v.(int64); !ok || n < limits.Min || n > limits.Max {
		return chainValueError(p, "需要 "+strconv.FormatInt(limits.Min, 10)+" 至 "+strconv.FormatInt(limits.Max, 10)+" 的整数")
	}
	return nil
}

// validateChainDefaults 即使试算时传了实参，也要验证未来省略时使用的默认值和映射。
func validateChainDefaults(m engine.Measure) error {
	x := &chainExecution{}
	for _, u := range m.ParameterUses() {
		if chainRequired(u.Param) {
			continue
		}
		v, err := x.get(u.Param)
		if err != nil {
			return err
		}
		if err = parameterLimits(u.Method, u.Detail).validate(u.Param, v); err != nil {
			return err
		}
	}
	for _, in := range m.SourceInputs() {
		for _, b := range in.APIInputs {
			if b.Param != nil && !chainRequired(b.Param) {
				if _, err := x.wireInput(b); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// get 在当前调用的不可变参数集上解析引用。显式默认优先于封存资产默认，错误只说明参数与期望条件。
func (x *chainExecution) get(p *engine.ChainParam) (any, error) {
	raw, ok := x.values[p.Name]
	if !ok {
		fallback := p.Default
		if len(fallback) == 0 {
			fallback = p.AssetDefault
		}
		if len(fallback) == 0 {
			return nil, chainValueError(p, "缺少必填参数")
		}
		var err error
		raw, err = decodeChainValue(fallback)
		if err != nil {
			return nil, chainValueError(p, "默认值无效")
		}
	}
	v, e := canonicalParam(p, raw)
	if e != nil {
		return nil, chainValueError(p, e.Error())
	}
	return v, nil
}

// chainValueError 所有入口使用一致的参数错误代码，避免把调用值带入流式事件或审计。
func chainValueError(p *engine.ChainParam, msg string) error {
	return issue(400, "INVALID_PARAMETERS", msg+"（"+p.Name+"）", "params."+p.Name)
}

// wireInput 逐项完成日期格式与码表映射，保持数组和区间类型。CSV 只接受无分隔歧义的成员。
func (x *chainExecution) wireInput(b engine.ChainInput) (any, error) {
	if b.Param == nil {
		return decodeChainValue(b.Fixed)
	}
	p := b.Param
	v, e := x.get(p)
	if e != nil {
		return nil, e
	}
	if b.Mapping == nil && b.Format == "" {
		return (topicSearchParameter{Type: p.Type}).apiInputValue(v), nil
	}
	members := inputMembers(v)
	text := make([]string, len(members))
	for i, member := range members {
		raw := fmt.Sprint(member)
		switch {
		case b.Mapping != nil:
			mapped, found := b.Mapping[raw]
			if !found {
				return nil, chainValueError(p, "未配置对应的上游码值")
			}
			text[i] = mapped
		case b.Format == "csv":
			if raw == "" || strings.ContainsAny(raw, ",\r\n") {
				return nil, chainValueError(p, "清单项不能含逗号、换行或空值")
			}
			text[i] = raw
		default:
			layout := time.DateOnly
			if p.Type == "timestamp" {
				layout = time.RFC3339Nano
			}
			t, err := time.Parse(layout, raw)
			if err != nil || dateLayouts[b.Format] == "" {
				return nil, chainValueError(p, "日期格式不匹配")
			}
			text[i] = t.Format(dateLayouts[b.Format])
		}
		members[i] = text[i]
	}
	if b.Format == "csv" {
		return strings.Join(text, ","), nil
	}
	if p.Shape == "list" {
		return members, nil
	}
	return members[0], nil
}

// newChainExecution 在首个分支读取前核对每个上游输入、码表和固定值。相同读取契约只解析一次。
func newChainExecution(ms []engine.Measure, values map[string]any) (*chainExecution, error) {
	x := &chainExecution{values: values, inputs: map[string]map[string]any{}}
	for _, m := range ms {
		for _, use := range m.ParameterUses() {
			p := use.Param
			_, explicit := values[p.Name]
			x.report = append(x.report, body{"name": p.Name, "type": p.Type, "method": use.Method, "dataset": use.Dataset, "path": use.Path, "defaulted": !explicit, "required": chainRequired(p)})
		}
		for _, in := range m.SourceInputs() {
			if len(in.APIInputs) == 0 || x.inputs[in.ScanKey()] != nil {
				continue
			}
			inputs := map[string]any{}
			for _, b := range in.APIInputs {
				v, err := x.wireInput(b)
				if err != nil {
					return nil, err
				}
				inputs[b.Path] = v
				if b.Param == nil {
					x.report = append(x.report, body{"method": "input", "dataset": in.Dataset, "path": b.Path, "fixed": true})
				}
			}
			x.inputs[in.ScanKey()] = inputs
		}
	}
	return x, nil
}

// sourceConfig 只把本次分支的入参附到配置副本，阻止覆盖已有的受控条件。
func (x *chainExecution) sourceConfig(cfg engine.Config, key string) (engine.Config, error) {
	if len(x.inputs[key]) == 0 {
		return cfg, nil
	}
	merged := maps.Clone(cfg.ChainInputs)
	if merged == nil {
		merged = map[string]any{}
	}
	for path, v := range x.inputs[key] {
		if overlapsInput(path, slices.Collect(maps.Keys(merged))) {
			return cfg, blockedPlan("接口参数与单元配置重叠")
		}
		merged[path] = v
	}
	cfg.ChainInputs = merged
	return cfg, nil
}

// textValue 只写入已有的字面值槽位，不解析或拼接调用者提供的表达式。
func (x *chainExecution) textValue(p **engine.ChainParam, dst *string, maxLen int) error {
	if *p == nil {
		return nil
	}
	v, e := x.get(*p)
	if e != nil {
		return e
	}
	s := fmt.Sprint(v)
	if len(s) > maxLen {
		return chainValueError(*p, "参数超过该算子的长度限制")
	}
	*p = nil
	*dst = s
	return nil
}

// bindRelation 按参数原位置写入明细条件。清单在 IN 的值位置逐项展开，不向表达式解析器注入文本。
func (x *chainExecution) bindRelation(q *engine.Relation) error {
	if q == nil {
		return nil
	}
	for i := range q.Steps {
		s := &q.Steps[i]
		if err := x.bindRelation(s.Right); err != nil {
			return err
		}
		if len(s.Params) == 0 {
			continue
		}
		args := make([]string, 0, len(s.Args))
		for j, raw := range s.Args {
			p := s.Params[j]
			if p == nil {
				args = append(args, raw)
				continue
			}
			v, err := x.get(p)
			if err != nil {
				return err
			}
			if err := parameterLimits(s.Op, true).validate(p, v); err != nil {
				return err
			}
			for _, item := range inputMembers(v) {
				args = append(args, fmt.Sprint(item))
			}
		}
		s.Params = nil
		s.Args = args
	}
	return nil
}

// bindSteps 自定义形参只能从调用点的具名实参取得。当前请求修改的是定义副本。
func (x *chainExecution) bindSteps(steps []engine.OperatorStep, args *engine.ChainArguments) error {
	for i := range steps {
		s := &steps[i]
		if s.Custom != nil {
			if s.Custom.Version > 0 {
				if err := checkCustomArguments(*s.Custom, s.Arguments); err != nil {
					return err
				}
			}
			if e := x.bindSteps(s.Custom.Steps, s.Arguments); e != nil {
				return e
			}
			s.Arguments = nil
			continue
		}
		if s.Param == nil {
			continue
		}
		if args != nil {
			s.Param = (*args)[s.Param.Name]
		}
		if s.Param == nil {
			return errors.New("缺少自定义算子实参")
		}
		if s.Op == "threshold" || s.Op == "having" {
			if e := x.textValue(&s.Param, &s.Value, 80); e != nil {
				return e
			}
			continue
		}
		v, e := x.get(s.Param)
		if e != nil {
			return e
		}
		limits := parameterLimits(s.Op, false)
		if limits == nil {
			return errors.New("未知的整数算子")
		}
		if err := limits.validate(s.Param, v); err != nil {
			return err
		}
		s.N = int(v.(int64))
		s.Param = nil
	}
	return nil
}

// materialize 对含引用的指标做深复制，发布摘要、两路校验、并发读取及历史版本永远保留原始引用。
func (x *chainExecution) materialize(m engine.Measure) (engine.Measure, error) {
	if !slices.ContainsFunc(m.ParameterUses(), func(use engine.ParameterUse) bool { return use.Method != "input" }) {
		return m, nil
	}
	raw, e := json.Marshal(m)
	if e != nil {
		return m, e
	}
	var out engine.Measure
	if e = json.Unmarshal(raw, &out); e != nil {
		return m, e
	}
	for _, in := range []*engine.MeasureInput{&out.Left, out.Right} {
		if in == nil {
			continue
		}
		if e = x.bindRelation(in.Relation); e != nil {
			return m, e
		}
		// 从根节点一次校验，内层子链仍可读取外层 with 声明的命名结果。
		if in.Relation != nil {
			if _, err := in.Relation.Schema(nil); err != nil {
				return m, issue(400, "INVALID_PARAMETERS", "参数与明细字段或算子范围不匹配", "params")
			}
		}
		for i := range in.Where {
			w := &in.Where[i]
			if e = x.textValue(&w.Param, &w.Value, 200); e != nil {
				return m, e
			}
		}
		if d := in.Derive; d != nil {
			if e = x.textValue(&d.Param, &d.Value, 80); e != nil {
				return m, e
			}
			if w := d.When; w != nil {
				if e = x.textValue(&w.Param, &w.Value, 200); e != nil {
					return m, e
				}
			}
		}
	}
	if e = x.textValue(&out.ScaleParam, &out.Scale, 80); e != nil {
		return m, e
	}
	if e = x.bindSteps(out.Steps, nil); e != nil {
		return m, e
	}
	return out, nil
}

// bindMeasures 完整解析一组方案后才允许取数，让后续分支的错误在首个请求前返回。
func bindMeasures(ms []engine.Measure, values map[string]any) ([]engine.Measure, *chainExecution, error) {
	x, err := newChainExecution(ms, values)
	if err != nil {
		return nil, nil, err
	}
	out := make([]engine.Measure, len(ms))
	for i, m := range ms {
		if out[i], err = x.materialize(m); err != nil {
			return nil, nil, err
		}
	}
	return out, x, nil
}

// assetFlows 依稳定编号遍历已发布加工血缘。一份依赖即使被多分支引用也只检查一次。
func (t *tenantState) assetFlows(ids ...string) []engine.Measure {
	lineage := map[string]bool{}
	for _, id := range ids {
		t.markAssetLineage(lineage, id)
	}
	var out []engine.Measure
	for _, id := range slices.Sorted(maps.Keys(lineage)) {
		if a := t.Datasets[id]; a != nil && a.Flow != nil {
			out = append(out, *a.Flow)
		}
	}
	return out
}

// sceneChainUses 把处理内部的引用归入对外可见的逻辑数据集，禁止向主题暴露内部资产编号与 API 路径。
func (t *tenantState) sceneChainUses(cfg engine.Config, ms []engine.Measure) []engine.ParameterUse {
	var uses []engine.ParameterUse
	for _, m := range ms {
		uses = append(uses, m.ParameterUses()...)
	}
	for _, ds := range sceneDatasets(cfg) {
		for _, m := range t.assetFlows(ds.TableID) {
			for _, u := range m.ParameterUses() {
				u.Dataset = ds.DatasetID
				uses = append(uses, u)
			}
		}
	}
	return uses
}

// flowParams 仅分发该加工血缘明确引用的服务参数，沿用原有的本地参数，不扩大其他数据集的作用域。
func (t *tenantState) flowParams(id string, legacy, normalized map[string]any) map[string]any {
	if len(normalized) == 0 {
		return legacy
	}
	out := map[string]any{}
	maps.Copy(out, legacy)
	for _, m := range t.assetFlows(id) {
		for _, u := range m.ParameterUses() {
			if value, ok := normalized[u.Param.Name]; ok {
				out[u.Param.Name] = value
			}
		}
	}
	return out
}

// compiledParams 将纯算子参数与原有单元查询分开，防止把阈值和排名上限误交给物理字段过滤。
func (t *tenantState) compiledParams(cfg engine.Config, ms []engine.Measure, values map[string]any) map[string]any {
	legacy := maps.Clone(values)
	for _, u := range t.sceneChainUses(cfg, ms) {
		if !slices.ContainsFunc(cfg.ParameterBindings, func(v engine.ParameterBinding) bool { return v.Name == u.Param.Name }) {
			delete(legacy, u.Param.Name)
		}
	}
	for _, binding := range cfg.UnifiedParameterBindings {
		name := t.ParameterAssets[binding.ParameterID].Code
		if v, found := values[name]; found {
			legacy[name] = v
		}
	}
	for _, ds := range sceneDatasets(cfg) {
		for _, id := range ds.APIParameterIDs() {
			name := t.ParameterAssets[id].Code
			if v, found := values[name]; found {
				legacy[name] = v
			}
		}
	}
	return legacy
}

// measureDatasets 收集左右及嵌套来源，供试算的上游参数检查和脱敏说明使用。
func measureDatasets(m engine.Measure) []string {
	var ids []string
	for _, src := range m.SourceInputs() {
		if !slices.Contains(ids, src.Dataset) {
			ids = append(ids, src.Dataset)
		}
	}
	return ids
}

// versionChainParameters 为已获配置查看权的工作区提供预览控件元数据。实际值、取数路径和执行包保持私有。
func (t *tenantState) versionChainParameters(v *version) map[string]bool {
	ids := map[string]bool{}
	var pack executionPackage
	cfg, err := engine.DecodeConfig(v.Config)
	if err != nil || len(v.RulePackage) > 0 && json.Unmarshal(v.RulePackage, &pack) != nil {
		return ids
	}
	for _, u := range t.sceneChainUses(cfg, pack.Measures) {
		if id := u.Param.ID; id != "" {
			ids[id] = ids[id] || chainRequired(u.Param)
		}
	}
	return ids
}
