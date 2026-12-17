package platform

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// chainParameter 只公开可用的编码、说明和形状。资产编号及实际默认值只在服务端编译时使用。
type chainParameter struct {
	Label      string `json:"label"`
	Type       string `json:"type"`
	Shape      string `json:"shape,omitempty"`
	HasDefault bool   `json:"hasDefault,omitempty"`
	id         string
	fallback   json.RawMessage
}

// availableParameters 与参数目录使用相同的所有权检查。已绑定的参数可继续在当前单元引用。
func availableParameters(rq *request, cfg engine.Config) map[string]chainParameter {
	out := map[string]chainParameter{}
	linked := map[string]bool{}
	for _, ds := range sceneDatasets(cfg) {
		for _, id := range ds.APIParameterIDs() {
			linked[id] = true
		}
		for _, id := range rq.tenant.assetParameters(ds.TableID) {
			linked[id] = true
		}
	}
	for _, b := range cfg.UnifiedParameterBindings {
		linked[b.ParameterID] = true
	}
	for id, p := range rq.tenant.ParameterAssets {
		if rq.ownerMode && !rq.admin() && !rq.owns(p.OwnerID) && !linked[id] {
			continue
		}
		shape := p.Shape
		for _, b := range cfg.UnifiedParameterBindings {
			if b.ParameterID == id && textUsesList(p, b.Bindings) {
				shape = "list"
			}
		}
		fallback := p.Default
		if shape == "list" && p.Shape == "" && len(fallback) > 0 {
			fallback, _ = json.Marshal([]json.RawMessage{fallback})
		}
		out[p.Code] = chainParameter{Label: p.Name, Type: p.Type, Shape: shape, HasDefault: len(fallback) > 0, id: id, fallback: fallback}
	}
	// 同名单元参数仍受原来的约束及服务契约校验，不创建另一个服务参数。
	for _, p := range cfg.Parameters() {
		if _, ok := out[p.Name]; ok && linked[out[p.Name].id] {
			continue
		}
		var raw json.RawMessage
		if p.Default != nil {
			raw, _ = json.Marshal(p.Default)
		}
		out[p.Name] = chainParameter{Label: p.Name, Type: p.Type, HasDefault: p.Default != nil, fallback: raw}
	}
	return out
}

// overlapsInput 检查同一位置及其祖先、子项，避免覆盖已配置的固定条件或一个 JSON 子树。
func overlapsInput(path string, others []string) bool {
	return slices.ContainsFunc(others, func(v string) bool {
		return path == v || strings.HasPrefix(path, v+"/") || strings.HasPrefix(v, path+"/")
	})
}

// addInputScope 只列出当前来源上未占用的叶子位置。固定值和鉴权内容均不进入字典。
func (d *chainDictionary) addInputScope(s *Server, rq *request, cfg engine.Config, ds engine.Dataset, b registeredTable) {
	if b.Registration == nil || b.Registration.API == nil {
		return
	}
	taken := monthPaths(ds)
	for _, binding := range cfg.UnifiedParameterBindings {
		for _, field := range binding.Bindings {
			if field.DatasetID == ds.DatasetID && field.APIInput != "" {
				taken = append(taken, field.APIInput)
			}
		}
	}
	for a := b.Asset; a != nil; a = rq.tenant.Datasets[a.Parent] {
		for k := range a.Inputs {
			taken = append(taken, k)
		}
	}
	if d.APIInputs == nil {
		d.APIInputs = map[string][]string{}
	}
	for _, path := range s.businessInputPaths(rq, b) {
		if !overlapsInput(path, taken) {
			d.APIInputs[ds.DatasetID] = append(d.APIInputs[ds.DatasetID], path)
		}
	}
}

// businessInputPaths 为数据集试算和算子链提供同一份可填写的接口入参。
// 嵌套对象只列出可单独填写的叶子，过滤分页、认证位置，不向页面发送来源的实际取值。
func (s *Server) businessInputPaths(rq *request, b registeredTable) []string {
	if !isAPIResultTable(b) || b.Disabled {
		return nil
	}
	all := rq.queryInputScope(s, b.Table.SourceID)
	parents := map[string]bool{}
	for _, path := range all {
		if index := strings.LastIndexByte(path, '/'); index > 0 {
			parents[path[:index]] = true
		}
	}
	formats := rq.tenant.apiFormats(b.Table.SourceID)
	paths := []string{}
	for _, path := range all {
		// 显式声明的数组或 JSON 可整体覆盖。子项仍可独立使用，但一次请求不允许父子同时赋值。
		if (!parents[path] || formats[path] == "array" || formats[path] == "json") && b.Registration.API.BusinessInput(path) {
			paths = append(paths, path)
		}
	}
	return paths
}

// readLiteral 使用 JSON 原生值并保留十进制精度，只在受限的参数与映射语法中调用。
func (r *chainReader) readLiteral() (any, error) {
	r.skipSpace()
	dec := json.NewDecoder(strings.NewReader(r.text[r.pos:]))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || v == nil {
		return nil, r.fail("需要有效的非空 JSON 值")
	}
	if s, ok := v.(string); ok && strings.ContainsRune(s, 0) {
		return nil, r.fail("参数不能包含空字符")
	}
	r.pos += int(dec.InputOffset())
	return v, nil
}

// readParam 只允许已授权的编码。设计自定义后缀时，从受限的数值位置推断形参类型。
func (r *chainReader) readParam(kind string) (*engine.ChainParam, error) {
	if !strings.HasPrefix(r.text[r.pos:], "param") {
		return nil, r.fail("请用 param 引用参数")
	}
	r.pos += 5
	if !r.take('(') {
		return nil, r.fail("param 缺少左括号")
	}
	raw, e := r.readLiteral()
	name, ok := raw.(string)
	if e != nil || !ok || !codePattern.MatchString(name) {
		return nil, r.fail("参数编码无效")
	}
	def, found := r.dict.Parameters[name]
	if r.dict.formal {
		def = chainParameter{Type: kind}
		found = kind == "decimal" || kind == "integer"
	}
	if !found {
		return nil, r.fail("参数未声明或无权使用，请从参数库选择")
	}
	p := &engine.ChainParam{Name: name, Type: def.Type, ID: def.id, Shape: def.Shape, AssetDefault: def.fallback}
	if kind != "input" && def.Shape != "" && !(kind == "member" && def.Shape == "list") ||
		kind == "integer" && p.Type != "integer" || kind == "decimal" && p.Type != "decimal" && p.Type != "integer" {
		return nil, r.fail("参数类型或形状与算子不匹配")
	}
	if r.take(',') {
		if r.dict.formal {
			return nil, r.fail("请在调用算子时为实参设置默认值")
		}
		v, e := r.readLiteral()
		if e != nil {
			return nil, e
		}
		normalized, e := canonicalParam(p, v)
		if e != nil {
			return nil, r.fail("参数默认值与类型不匹配")
		}
		p.Default, _ = json.Marshal(normalized)
	}
	if !r.take(')') {
		return nil, r.fail("param 只接受编码和可选默认值")
	}
	return p, nil
}

// canonicalParam 对试算、已标准化的服务请求与冻结默认值使用统一的内部日期、数值及区间格式。
func canonicalParam(p *engine.ChainParam, raw any) (any, error) {
	if raw == nil {
		return nil, errors.New("参数不可为 null")
	}
	if _, ok := raw.(searchRange); ok && p.Shape == "range" {
		return raw, nil
	}
	decl := topicSearchParameter{Name: p.Name, Type: p.Type, Shape: p.Shape}
	if p.Type == "date" {
		decl.InputFormat = "YYYY-MM-DD"
	}
	v, e := decl.normalizeInput(raw, "params."+p.Name)
	if e != nil || v == nil {
		return nil, errors.New("参数类型或格式错误")
	}
	if s, ok := v.(string); ok && strings.ContainsRune(s, 0) {
		return nil, errors.New("参数不能含空字符")
	}
	if list, ok := v.([]any); ok {
		for _, item := range list {
			if item == nil || strings.ContainsRune(fmt.Sprint(item), 0) {
				return nil, errors.New("清单不可含空项")
			}
		}
	}
	return v, nil
}

// parameterSlot 对每种方法明确开放值位置。方法、字段、比较符、表达式、版本和路径都不能动态改变。
func parameterSlot(method string, index int) string {
	switch method {
	case "input":
		if index == 1 {
			return "input"
		}
	case "filter", "between", "notBetween", "like", "notLike":
		if index > 0 {
			return "value"
		}
	case "in", "notIn":
		if index > 0 {
			return "member"
		}
	case "caseWhen":
		if index == 2 {
			return "value"
		}
		if index == 3 {
			return "decimal"
		}
	case "coalesce", "scale":
		if index == 0 {
			return "decimal"
		}
	case "having", "threshold":
		if index == 1 {
			return "decimal"
		}
	case "limit", "limitRows", "offset", "lag", "lead":
		if index == 0 {
			return "integer"
		}
	}
	return ""
}

// sampleParam 仅为编译期的字段和关系类型检查提供占位。执行前必须按契约解析全部引用。
func sampleParam(p *engine.ChainParam) string {
	switch p.Type {
	case "date":
		return "2000-01-01"
	case "timestamp":
		return "2000-01-01T00:00:00Z"
	case "boolean":
		return "true"
	default:
		return "1"
	}
}

// readObject 解码自定义调用的形参表或输入码表，逐项拒绝重复键及可执行内容。
func (r *chainReader) readObject(custom bool) (any, error) {
	r.pos++
	args := engine.ChainArguments{}
	values := map[string]string{}
	for n := 0; n < 128; n++ {
		r.skipSpace()
		var key string
		if custom && r.pos < len(r.text) && r.text[r.pos] != '"' {
			start := r.pos
			for r.pos < len(r.text) && strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_0123456789-", rune(r.text[r.pos])) {
				r.pos++
			}
			key = r.text[start:r.pos]
		} else {
			raw, e := r.readLiteral()
			if e != nil {
				return nil, e
			}
			key, _ = raw.(string)
		}
		if key == "" || !r.take(':') {
			return nil, r.fail("请填写具名参数或对照表")
		}
		r.skipSpace()
		if custom {
			if args[key] != nil {
				return nil, r.fail("重复的自定义参数")
			}
			p, e := r.readParam("value")
			if e != nil {
				return nil, e
			}
			args[key] = p
		} else {
			v, e := r.readLiteral()
			s, ok := v.(string)
			if _, exists := values[key]; exists || e != nil || !ok || s == "" {
				return nil, r.fail("对照表需要唯一键和非空字符串值")
			}
			values[key] = s
		}
		if r.take('}') {
			if custom {
				return &args, nil
			}
			return values, nil
		}
		if !r.take(',') {
			return nil, r.fail("请用逗号分隔各项")
		}
	}
	return nil, r.fail("参数表过大")
}

// bindInput 固定一个允许写入的查询位置并验证输出格式。短名称只对应一个顶层查询键。
func (d chainDictionary) bindInput(id string, prev []engine.ChainInput, c chainCall) ([]engine.ChainInput, error) {
	path := c.str(0)
	if !strings.HasPrefix(path, "/") {
		path = "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(path)
	}
	if !slices.Contains(d.APIInputs[id], path) {
		return nil, errors.New("接口入参未开放、已被绑定或属于分页及认证配置")
	}
	for _, v := range prev {
		if overlapsInput(path, []string{v.Path}) {
			return nil, errors.New("同一分支的接口入参不能重复绑定")
		}
	}
	x := engine.ChainInput{Path: path, Param: c.params[1]}
	if x.Param == nil {
		if len(c.args) > 2 {
			return nil, errors.New("固定入参不需要转换")
		}
		x.Fixed, _ = json.Marshal(c.args[1])
	} else if len(c.args) == 3 {
		x.Format, _ = c.args[2].(string)
		x.Mapping, _ = c.args[2].(map[string]string)
		if x.Param.Shape == "range" || !(len(x.Mapping) > 0 || x.Format == "csv" && x.Param.Shape == "list" || dateLayouts[x.Format] != "" && (x.Param.Type == "date" || x.Param.Type == "timestamp")) {
			return nil, errors.New("接口入参格式与类型不匹配")
		}
	}
	return append(prev, x), nil
}

var dateLayouts = map[string]string{"YYYYMMDD": "20060102", "YYYY-MM-DD": time.DateOnly, "YYYY/MM/DD": "2006/01/02", "YYYYMM": "200601", "YYYY-MM": "2006-01", "YYYY": "2006"}

// paramText 只将声明中的显式默认值写回文本，绝不展开资产默认值和本次输入。
func paramText(p *engine.ChainParam, value any) any {
	if p == nil {
		return value
	}
	name, _ := json.Marshal(p.Name)
	s := "param(" + string(name)
	if p.Default != nil {
		s += "," + string(p.Default)
	}
	return chainInputText(s + ")")
}

// inputCalls 保留固定值类型、路径及码表，供链回显、核对和再次编辑。
func inputCalls(inputs []engine.ChainInput) string {
	var b strings.Builder
	for _, v := range inputs {
		args := []any{v.Path, paramText(v.Param, v.Fixed)}
		if v.Format != "" {
			args = append(args, v.Format)
		} else if v.Mapping != nil {
			args = append(args, v.Mapping)
		}
		b.WriteString(chainCallText("input", args...))
	}
	return b.String()
}

// formalParameters 从封存后缀提取允许传入的具名参数。
func formalParameters(d engine.CustomOperator) engine.ChainArguments {
	out := engine.ChainArguments{}
	for _, s := range d.Steps {
		if s.Param != nil {
			out[s.Param.Name] = s.Param
		}
	}
	return out
}

// customCall 按形参名排序生成稳定且可再次调用的文本。
func customCall(d engine.CustomOperator, args *engine.ChainArguments) string {
	if args == nil || len(*args) == 0 {
		return chainCallText("use", d.Code, d.Version)
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(*args)) {
		name, _ := json.Marshal(k)
		parts = append(parts, string(name)+":"+string(paramText((*args)[k], nil).(chainInputText)))
	}
	return chainCallText("use", d.Code, d.Version, chainInputText("{"+strings.Join(parts, ",")+"}"))
}

// customApplication 在目录中给出调用签名。作者可以换成本单元的同类型参数。
func customApplication(d engine.CustomOperator) string {
	args := formalParameters(d)
	return customCall(d, &args)
}

// customParameterText 提供自定义算子独立的形参类型说明。
func customParameterText(d engine.CustomOperator) string {
	args := formalParameters(d)
	var parts []string
	for _, name := range slices.Sorted(maps.Keys(args)) {
		parts = append(parts, name+" ("+args[name].Type+")")
	}
	return strings.Join(parts, "、")
}

// checkCustomArguments 保证每一个形参都有一个同类型实参，额外参数或未知名称不得被静默忽略。
func checkCustomArguments(d engine.CustomOperator, args *engine.ChainArguments) error {
	var actual engine.ChainArguments
	if args != nil {
		actual = *args
	}
	if len(actual) != len(formalParameters(d)) {
		return errors.New("请完整填写自定义算子的具名参数")
	}
	for _, s := range d.Steps {
		if s.Param == nil {
			continue
		}
		p := actual[s.Param.Name]
		if p == nil || p.Shape != "" || p.Type != s.Param.Type && !(p.Type == "integer" && s.Param.Type == "decimal") {
			return errors.New("自定义算子的参数名称或类型不匹配")
		}
	}
	return nil
}
