package platform

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// assetSpec 只接收业务元数据。物理列、字段类型、上游权限和实际执行定义均由服务器补齐。
type assetSpec struct {
	Code        string            `json:"code"`
	Name        string            `json:"name"`
	Kind        string            `json:"kind"`
	Parent      string            `json:"parent"`
	Description string            `json:"description,omitempty"`
	Category    string            `json:"category,omitempty"`
	Tags        string            `json:"tags,omitempty"`
	Fields      []assetField      `json:"fields,omitempty"`
	Filter      *engine.Condition `json:"filter,omitempty"`
	Inputs      map[string]any    `json:"inputs,omitempty"`
	SQL         *sqlDefinition    `json:"sql,omitempty"`
	// ExternalExcluded 列出从“对外参数”中移除的字段标识。对外参数默认是数据表的全部
	// 已选字段（接口则是全部入参，不可移除），只作展示与对外说明，不参与预览过滤。
	// 记录移除项而非保留项，上游新增字段时默认对外。
	ExternalExcluded []string `json:"externalExcluded,omitempty"`
}
type assetField struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Unit        string `json:"unit,omitempty"`
}

// businessAsset 使用不可变的表标识保存各次修订，后代只引用明确版本，避免发布后被另一份定义静默覆盖。
type businessAsset struct {
	assetSpec
	Table        engine.Table    `json:"table"`
	Owner        string          `json:"owner"`
	Revision     int             `json:"revision"`
	Created      time.Time       `json:"created"`
	Parents      []string        `json:"parents"`
	Flow         *engine.Measure `json:"flow,omitempty"`
	Chain        string          `json:"chain,omitempty"`
	AutoBase     bool            `json:"autoBase,omitempty"`
	SourceDigest string          `json:"sourceDigest"`
}

// markAssetLineage 收集当前修订及所有分支的上游。不同指标可复用同一集合，避免重复访问共享依赖。
// 这里只定位引用，不授予任何权限。调用方始终从实际授权中选出这些标识。
func (t *tenantState) markAssetLineage(ids map[string]bool, id string) {
	if ids[id] || id == "" {
		return
	}
	ids[id] = true
	if a := t.Datasets[id]; a != nil {
		for _, parent := range a.Parents {
			t.markAssetLineage(ids, parent)
		}
	}
}

// assetRoots 展开实际读取路径，深度和节点上限同时防止循环和放大查询。
func (t *tenantState) assetRoots(id string) ([]string, error) {
	seen := map[string]bool{}
	var roots []string
	count := 0
	var walk func(string, int) error
	walk = func(key string, depth int) error {
		count++
		if depth > 16 || count > 64 || seen[key] {
			return badConfig("/parent", "数据集依赖循环、过深或分支过多")
		}
		a := t.Datasets[key]
		if a == nil {
			if _, ok := t.ResultRegistrations[key]; !ok {
				return badConfig("/parent", "上游来源不可用")
			}
			if !slices.Contains(roots, key) {
				roots = append(roots, key)
			}
			return nil
		}
		seen[key] = true
		for _, parent := range a.Parents {
			if err := walk(parent, depth+1); err != nil {
				return err
			}
		}
		delete(seen, key)
		return nil
	}
	err := walk(id, 0)
	return roots, err
}

// filterParameters 遍历条件树中直接绑定的统一参数，供血缘追踪、权限和版本校验共用。
func filterParameters(c *engine.Condition) []string {
	if c == nil {
		return nil
	}
	var ids []string
	if c.Parameter != "" && c.ValueSource == "shared" {
		ids = append(ids, c.Parameter)
	}
	for _, group := range [][]engine.Condition{c.All, c.Any} {
		for i := range group {
			ids = append(ids, filterParameters(&group[i])...)
		}
	}
	return ids
}

// previewParameter 描述可覆盖的参数，不回传上游实际默认值。
type previewParameter struct {
	Type     string `json:"type"`
	Shape    string `json:"shape,omitempty"`
	Required bool   `json:"required,omitempty"`
	// Optional 表示不传时不筛选，页面据此与“使用默认值”区分。
	Optional bool `json:"optional,omitempty"`
}

// previewParameters 为表单和入参校验共用一份声明，覆盖上游过滤与加工链中的参数。
// 同名参数在多处使用时，只要一处缺少默认值，就必须提供试算值。
func (t *tenantState) previewParameters(ids []string, measures ...engine.Measure) map[string]previewParameter {
	allowed := map[string]previewParameter{}
	uses := t.assetUses(ids...)
	for _, m := range measures {
		uses = append(uses, m.ParameterUses()...)
	}
	for _, u := range uses {
		p := u.Param
		allowed[p.Name] = previewParameter{Type: p.Type, Shape: p.Shape, Required: chainRequired(p) || allowed[p.Name].Required, Optional: skipped(p, nil)}
	}
	var visit func(*engine.Condition, *businessAsset)
	visit = func(c *engine.Condition, parent *businessAsset) {
		if c == nil {
			return
		}
		if c.Parameter != "" {
			name := c.Parameter
			kind := ""
			if c.ValueSource == "shared" {
				p := t.ParameterAssets[name]
				name, kind = p.Code, p.Type
			} else if parent != nil {
				for _, f := range parent.Table.Fields {
					if f.ID == c.FieldID {
						kind = f.Type
						break
					}
				}
			}
			if name != "" {
				// 已保存过滤条件必须有默认值，不覆盖加工参数的必填约束。
				if _, exists := allowed[name]; !exists {
					allowed[name] = previewParameter{Type: kind}
				}
			}
		}
		for _, children := range [][]engine.Condition{c.All, c.Any} {
			for i := range children {
				visit(&children[i], parent)
			}
		}
	}
	queue := slices.Clone(ids)
	seen := map[string]bool{}
	for i := 0; i < len(queue); i++ {
		id := queue[i]
		if seen[id] {
			continue
		}
		seen[id] = true
		if a := t.Datasets[id]; a != nil {
			visit(a.Filter, t.Datasets[a.Parent])
			queue = append(queue, a.Parents...)
		}
	}
	return allowed
}

// verifyAssetParams 防止拼错的参数悄悄回退为默认值。返回字段筛选与声明的参数独立校验。
func (t *tenantState) verifyAssetParams(ids []string, params map[string]any, measures ...engine.Measure) error {
	if len(params) == 0 {
		return nil
	}
	allowed := t.previewParameters(ids, measures...)
	for k := range params {
		if _, ok := allowed[k]; !ok {
			return invalid("试算参数未在所选数据集中声明", "/params/"+k)
		}
	}
	return nil
}

// assetParamDependencies 收集整个血缘的参数。只有旧式共享筛选会在执行时查找参数库默认值。
func (t *tenantState) assetParamDependencies(id string) map[string]bool {
	ids, deps := map[string]bool{}, map[string]bool{}
	t.markAssetLineage(ids, id)
	for key := range ids {
		a := t.Datasets[key]
		if a == nil {
			continue
		}
		for _, p := range filterParameters(a.Filter) {
			deps[p] = true
		}
		uses := a.SQL.uses(key)
		if a.Flow != nil {
			uses = append(uses, a.Flow.ParameterUses()...)
		}
		for _, u := range uses {
			if p := u.Param.ID; p != "" {
				if _, linked := deps[p]; !linked {
					deps[p] = false
				}
			}
		}
	}
	return deps
}

// assetParameters 按稳定顺序列出当前修订引用的所有参数。
func (t *tenantState) assetParameters(id string) []string {
	return slices.Sorted(maps.Keys(t.assetParamDependencies(id)))
}

// assetSourceDigest 绑定所有物理来源的字段与参数结构。连接凭据、采样值和行数据不参与快照。
func (t *tenantState) assetSourceDigest(id string) string {
	roots, err := t.assetRoots(id)
	if err != nil {
		return ""
	}
	var deps []any
	for _, root := range roots {
		r := t.ResultRegistrations[root]
		s, ok := t.Sources[r.Table.SourceID]
		if !ok || s.Disabled || r.PendingRefresh {
			return ""
		}
		// 格式只影响请求编码，不改变目录字段。规则编制仍通过完整来源配置校验格式变化。
		if s.API != nil && len(s.API.QueryInputFormats) != 0 {
			api := *s.API
			api.QueryInputFormats = nil
			s.API = &api
		}
		deps = append(deps, []any{r.Table, r.Relation, r.API, s.ID, s.Connection, s.API})
	}
	// 算子链已封存参数默认值，沿用旧筛选的依赖摘要，修改参数库默认值不改变已发布算子。
	refs := t.assetParamDependencies(id)
	for _, key := range slices.Sorted(maps.Keys(refs)) {
		p, ok := t.ParameterAssets[key]
		if !ok {
			return ""
		}
		if refs[key] {
			deps = append(deps, []any{key, p.Code, p.Type, p.Shape, jsonDigest(p.Default)})
		} else {
			deps = append(deps, []any{key, p.Code, p.Type, p.Shape})
		}
	}
	return jsonFingerprint(deps)
}

// assetBinding 解析投影元数据。读取由逻辑数据集专用路径完成，禁止将合成字段直接交给数据库。
func (t *tenantState) assetBinding(a *businessAsset) registeredTable {
	b := registeredTable{Table: a.Table, Asset: a, Disabled: a.SourceDigest == "" || a.SourceDigest != t.assetSourceDigest(a.Table.ID)}
	if a.Flow == nil {
		id := a.Parent
		for n := 0; n < 16 && t.Datasets[id] != nil; n++ {
			if t.Datasets[id].Flow != nil {
				return b
			}
			id = t.Datasets[id].Parent
		}
		if e, ok := t.ResultRegistrations[id]; ok {
			b.Registration = &e
		}
	}
	return b
}

// assetGrants 由物理授权逐层派生字段可见性。过滤所需字段同样核对，不允许通过聚合或过滤探测被收回的数据。
func (t *tenantState) assetGrants(g map[string]grant) map[string]grant {
	if len(t.Datasets) == 0 {
		return g
	}
	g = maps.Clone(g)
	if g == nil {
		g = map[string]grant{}
	}
	for id := range t.Datasets {
		delete(g, id)
	}
	for depth := 0; depth < 16; depth++ {
		changed := false
		for id, a := range t.Datasets {
			if _, ok := g[id]; ok {
				continue
			}
			valid := true
			for _, key := range a.Parents {
				x, ok := g[key]
				if !ok || x.Revoked {
					valid = false
					break
				}
				needed := []string{}
				if a.Flow != nil {
					for _, in := range a.Flow.SourceInputs() {
						if in.Dataset == key {
							needed = append(needed, in.FieldIDs()...)
						}
					}
				} else {
					for _, f := range a.Table.Fields {
						needed = append(needed, f.ID)
					}
					var addConditions func(*engine.Condition)
					addConditions = func(c *engine.Condition) {
						if c == nil {
							return
						}
						if c.FieldID != "" {
							needed = append(needed, c.FieldID)
						}
						if c.RightFieldID != "" {
							needed = append(needed, c.RightFieldID)
						}
						for i := range c.Any {
							addConditions(&c.Any[i])
						}
						for i := range c.All {
							addConditions(&c.All[i])
						}
					}
					addConditions(a.Filter)
				}
				for _, field := range needed {
					if !slices.Contains(x.Readable, field) || !slices.Contains(x.Usable, field) {
						valid = false
						break
					}
				}
			}
			if !valid {
				continue
			}
			ids := make([]string, len(a.Table.Fields))
			for i, f := range a.Table.Fields {
				ids[i] = f.ID
			}
			g[id] = grant{Usable: ids, Readable: ids}
			changed = true
		}
		if !changed {
			break
		}
	}
	return g
}

// assetChildren 供内部依赖检查使用，不因访问者看不到下游而允许删除。
func (t *tenantState) assetChildren(id string) []string {
	refs, _ := t.assetReferences(id, nil, nil)
	return refs
}

// assetReferences 按对象而非编码检查可见性，避免同名草稿或其他成员的流程经血缘、删除提示泄露。
// restricted 只表示仍有不可见依赖，所有删除入口都必须同时检查此标记和可见引用。
func (t *tenantState) assetReferences(id string, rq *request, grants map[string]grant) ([]string, bool) {
	var out []string
	restricted := false
	for _, code := range sceneReferencesToTable(t.Resources["scenes"], id) {
		if rq == nil || rq.objectAccess(t.Resources["scenes"][code]) != "" {
			out = append(out, code)
		} else {
			restricted = true
		}
	}
	for key, a := range t.Datasets {
		if slices.Contains(a.Parents, id) {
			if g, ok := grants[key]; rq == nil || rq.admin() || rq.owns(a.Owner) || ok && !g.Revoked {
				out = append(out, a.Code)
			} else {
				restricted = true
			}
		}
	}
	for _, flow := range t.Workflows {
		if slices.Contains(flow.Parents, id) {
			if rq == nil || rq.owns(flow.Owner) {
				out = append(out, flow.Code)
			} else {
				restricted = true
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out), restricted
}

// assetReferenceViews 列出操作者可见的下游引用，供数据集页显示名称并跳转：分析单元（区分草稿与已发布版本）、
// 下级数据集与加工流程。可见范围与 assetReferences 一致。
func (rq *request) assetReferenceViews(id string, grants map[string]grant) []body {
	t := rq.tenant
	out := []body{}
	for _, code := range sceneReferencesToTable(t.Resources["scenes"], id) {
		scene := t.Resources["scenes"][code]
		if rq.objectAccess(scene) == "" {
			continue
		}
		draft := len(sceneReferencesToTable(map[string]*object{code: {Config: scene.Config}}, id)) > 0
		out = append(out, body{"kind": "scenes", "code": code, "name": cmp.Or(nameOf(scene.Config), code), "draft": draft, "published": scene.CurrentVersion != nil})
	}
	for key, a := range t.Datasets {
		if g, ok := grants[key]; slices.Contains(a.Parents, id) && (rq.admin() || rq.owns(a.Owner) || ok && !g.Revoked) {
			out = append(out, body{"kind": "datasets", "code": a.Code, "id": key, "name": a.Name})
		}
	}
	for _, flow := range t.Workflows {
		if slices.Contains(flow.Parents, id) && rq.owns(flow.Owner) {
			out = append(out, body{"kind": "workflows", "code": flow.Code, "name": cmp.Or(flow.Name, flow.Code)})
		}
	}
	slices.SortFunc(out, func(a, b body) int {
		return cmp.Or(strings.Compare(b["kind"].(string), a["kind"].(string)), strings.Compare(a["code"].(string), b["code"].(string)))
	})
	return out
}

// filterBinding 用显式参数或已声明的默认值生成当前请求的条件树。无值时拒绝运行，绝不删除限制条件。
func (t *tenantState) filterBinding(c *engine.Condition, params map[string]any, depth int) (*engine.Condition, error) {
	if c == nil {
		return nil, nil
	}
	if depth > 8 || len(c.Any)+len(c.All) > 32 {
		return nil, invalid("条件分组过多或超过八层", "/filter")
	}
	v := *c
	v.All = slices.Clone(c.All)
	v.Any = slices.Clone(c.Any)
	for _, group := range [][]engine.Condition{v.All, v.Any} {
		for i := range group {
			child, e := t.filterBinding(&group[i], params, depth+1)
			if e != nil {
				return nil, e
			}
			group[i] = *child
		}
	}
	if v.ValueSource != "" && v.Parameter == "" {
		return nil, invalid("参数条件需要选择或填写参数编码", "/filter")
	}
	if v.Parameter != "" {
		name := v.Parameter
		if v.ValueSource == "shared" {
			p, ok := t.ParameterAssets[name]
			if !ok {
				return nil, invalid("统一参数不存在", "/filter")
			}
			name = p.Code
			if len(p.Default) > 0 {
				if e := json.Unmarshal(p.Default, &v.Value); e != nil {
					return nil, invalid("统一参数默认值无效", "/filter")
				}
			}
		} else if v.ValueSource != "local" || !codePattern.MatchString(name) {
			return nil, invalid("请选择统一或局部参数", "/filter")
		}
		if x, ok := params[name]; ok {
			v.Value = x
		}
		if v.Value == nil {
			return nil, invalid("参数 "+name+" 缺少取值或默认值", "/filter")
		}
		v.ValueSource = ""
		v.Parameter = ""
	}
	return &v, nil
}

// assetConditionText 以可读字段名显示逻辑树，区分且、或与参数，条件显示不参与执行。
func assetConditionText(c *engine.Condition, names map[string]string) string {
	if c == nil {
		return ""
	}
	if len(c.Any)+len(c.All) > 0 {
		group, op := c.All, ""
		if len(c.Any) > 0 {
			group, op = c.Any, " OR "
		}
		parts := []string{}
		for i := range group {
			parts = append(parts, assetConditionText(&group[i], names))
		}
		if op == "" {
			return strings.Join(parts, "")
		}
		return " → (" + strings.Join(parts, op) + ")"
	}
	// 字段间比较（rightFieldId）以 where 表达式展示，例如 where("实际 > 目标")。
	if c.RightFieldID != "" {
		symbol := map[string]string{"eq": "=", "neq": "<>", "gt": ">", "gte": ">=", "lt": "<", "lte": "<="}[c.Operator]
		if symbol == "" {
			symbol = c.Operator
		}
		// chainCallText 用 json.Marshal 会把 > < 转义成 \u003e；这里单独编码以保持可读，
		// 不改动通用编码，避免影响已保存链文本的指纹。
		var expr bytes.Buffer
		enc := json.NewEncoder(&expr)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(chainName(names, c.FieldID) + " " + symbol + " " + chainName(names, c.RightFieldID))
		return ".where(" + strings.TrimSpace(expr.String()) + ")"
	}
	value := fmt.Sprint(c.Value)
	if c.Parameter != "" {
		value = "$" + c.Parameter
	}
	if c.Operator == "eq" {
		return chainCallText("filter", chainName(names, c.FieldID), value)
	}
	if c.Operator == "neq" {
		return chainCallText("filter", chainName(names, c.FieldID), "ne", value)
	}
	return chainCallText("filter", chainName(names, c.FieldID), c.Operator, value)
}

// newBusinessAsset 在保存时用默认值校验定义，禁止把临时试算参数当作已保存的默认值。
func (s *Server) newBusinessAsset(rq *request, spec assetSpec, previous string) (*businessAsset, error) {
	if err := rq.tenant.checkDirectUnique(rq, spec, previous); err != nil {
		return nil, err
	}
	// 新建时未给编码：由服务端分配编码，名称、分类、标签、说明用户填了就保留，留空才沿用草稿建议。
	if previous == "" && spec.Code == "" && spec.Kind == "sql" {
		if err := rq.completeSQLSpec(&spec); err != nil {
			return nil, err
		}
	} else if previous == "" && spec.Code == "" {
		generated, err := s.datasetDraft(rq, spec.Parent)
		if err != nil {
			return nil, err
		}
		if generated.Kind != spec.Kind {
			return nil, invalid("数据集类型与上游不匹配", "/kind")
		}
		spec.Code = generated.Code
		fill := func(v *string, suggested string) {
			if strings.TrimSpace(*v) == "" {
				*v = suggested
			}
		}
		fill(&spec.Name, generated.Name)
		fill(&spec.Category, generated.Category)
		fill(&spec.Tags, generated.Tags)
		fill(&spec.Description, generated.Description)
	}
	return s.prepareBusinessAsset(rq, spec, previous, nil)
}

// directDataset 返回已从同一来源对象直取的数据集（任一修订），没有时返回 nil。
// 直取数据集与来源对象一一对应：同一张表、视图或接口结果只保留一份业务定义，
// 后续调整通过该数据集的新修订完成；排除编码为 except 的数据集，便于修订自身时跳过。
func (t *tenantState) directDataset(parent, except string) *businessAsset {
	var found *businessAsset
	for _, a := range t.Datasets {
		if a.Kind != "base" || a.Parent != parent || a.Code == except {
			continue
		}
		// 多份历史定义或修订并存时，取最近创建的一份作为提示对象。
		if found == nil || a.Created.After(found.Created) {
			found = a
		}
	}
	return found
}

// checkDirectUnique 只在保存时校验，预览不受限制。新建直取集时若来源对象已有直取集返回 409；
// 修订已有数据集时只排除自身编码，防止把修订改挂到另一份直取集所用的来源对象上。
// 当前账号看不到已有数据集时不透露其名称，只提示联系负责人。
func (t *tenantState) checkDirectUnique(rq *request, spec assetSpec, previous string) error {
	if spec.Kind != "base" {
		return nil
	}
	except := ""
	if old := t.Datasets[previous]; old != nil {
		except = old.Code
	}
	existing := t.directDataset(spec.Parent, except)
	if existing == nil {
		return nil
	}
	_, visible := rq.userDataGrants()[existing.Table.ID]
	if visible || rq.owns(existing.Owner) || rq.admin() {
		return issue(409, "DATASET_EXISTS", "该来源对象已生成直取数据集「"+existing.Name+"」，请在原数据集上创建新修订，或基于它定制", "/parent")
	}
	return issue(409, "DATASET_EXISTS", "该来源对象已生成直取数据集，请联系其负责人授权后基于它定制", "/parent")
}

// prepareBusinessAsset 验证唯一编码、上游类型与投影。预览时允许尚未设默认值的条件使用本次传值。
func (s *Server) prepareBusinessAsset(rq *request, spec assetSpec, previous string, previewParams map[string]any) (*businessAsset, error) {
	// 修订沿用原字段标识。SQL 与其他类型的字段来源不同，互相改换会使下游引用失效。
	if old := rq.tenant.Datasets[previous]; old != nil && old.Kind != spec.Kind && (old.Kind == "sql" || spec.Kind == "sql") {
		return nil, invalid("已保存的数据集不能在 SQL 与其他类型之间转换，请新建数据集", "/kind")
	}
	if spec.Kind == "sql" {
		return s.prepareSQLAsset(rq, spec, previous, previewParams)
	}
	if spec.SQL != nil {
		return nil, invalid("只有 SQL 数据集可以填写语句", "/sql")
	}
	return s.buildBusinessAsset(rq, spec, previous, previewParams)
}

// buildBusinessAsset 在上游来源已就绪后生成定义。SQL 数据集的来源由 prepareSQLAsset 事先建立。
func (s *Server) buildBusinessAsset(rq *request, spec assetSpec, previous string, previewParams map[string]any) (*businessAsset, error) {
	t := rq.tenant
	spec.Name = strings.TrimSpace(spec.Name)
	if !codePattern.MatchString(spec.Code) || spec.Name == "" || len([]rune(spec.Name)) > 40 || len(spec.Fields) == 0 {
		return nil, invalid("请填写数据集名称、有效编码并选择字段", "/code")
	}
	revision := 1
	for _, v := range t.Datasets {
		if v.Code != spec.Code {
			continue
		}
		if previous == "" || !rq.owns(v.Owner) && !rq.admin() || v.Flow != nil {
			return nil, invalid("数据集编码已存在", "/code")
		}
		revision = max(revision, v.Revision+1)
	}
	if previous != "" {
		old := t.Datasets[previous]
		if old == nil || old.Code != spec.Code || old.Revision != revision-1 {
			return nil, issue(409, "VERSION_CONFLICT", "请选择最新修订再保存", "/previous")
		}
	}
	b, ok := s.resolveTable(t, spec.Parent)
	g, allowed := rq.userDataGrants()[spec.Parent]
	if !ok || !allowed || g.Revoked || b.Disabled {
		return nil, denied()
	}
	switch spec.Kind {
	case "base":
		if b.Asset != nil || b.Registration == nil || b.Registration.Relation.Query != nil || spec.Filter != nil {
			return nil, invalid("直取数据集必须选择已加载的物理表、视图或接口", "/parent")
		}
	case "sql":
		if b.Asset != nil || b.Registration == nil || b.Registration.Relation.Query == nil || spec.Filter != nil {
			return nil, invalid("SQL 数据集的筛选条件请写在语句中", "/filter")
		}
	case "filtered":
		if b.Asset == nil || spec.Filter == nil {
			return nil, invalid("定制数据集需要已有数据集及过滤条件", "/filter")
		}
	default:
		return nil, invalid("仅允许新建直取、SQL 或定制数据集", "/kind")
	}
	if len(spec.Inputs) > 0 {
		if b.Registration == nil || b.Registration.API == nil || spec.Kind != "base" {
			return nil, invalid("仅直取接口可定义请求入参", "/inputs")
		}
		paths := s.businessInputPaths(rq, b)
		for path, value := range spec.Inputs {
			if !slices.Contains(paths, path) {
				return nil, invalid("接口参数未声明", "/inputs")
			}
			if err := t.checkAPIValue(b.Table.SourceID, path, value, "/inputs"); err != nil {
				return nil, err
			}
		}
	}
	if err := checkExternalExcluded(&spec, b); err != nil {
		return nil, err
	}
	// 统一参数只能使用当前账号能选择的标量，字段和参数必须有相同类型。
	var checkParameter func(*engine.Condition) error
	checkParameter = func(c *engine.Condition) error {
		if c == nil {
			return nil
		}
		// 局部参数属于分析单元，数据集没有局部参数定义，过滤只接受固定值或统一参数。
		if c.ValueSource == "local" {
			return invalid("数据集过滤不支持局部参数，请改用固定值或统一参数", "/filter")
		}
		if c.ValueSource == "shared" {
			p, ok := t.ParameterAssets[c.Parameter]
			if !ok || rq.ownerMode && !rq.admin() && !rq.owns(p.OwnerID) {
				return denied()
			}
			if p.Shape != "" || !slices.ContainsFunc(b.Table.Fields, func(f engine.Field) bool { return f.ID == c.FieldID && f.Type == p.Type }) {
				return invalid("统一参数必须为与筛选字段同类型的单值", "/filter")
			}
		}
		for _, group := range [][]engine.Condition{c.All, c.Any} {
			for i := range group {
				if err := checkParameter(&group[i]); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := checkParameter(spec.Filter); err != nil {
		return nil, err
	}
	condition, err := t.filterBinding(spec.Filter, previewParams, 0)
	if err != nil {
		return nil, err
	}
	cfg := assetQuery(b.Table)
	cfg.DataScope.FixedFilter = condition
	if _, e := engine.CheckQuery(cfg, b.Table, nil, assetOptions(g)); e != nil {
		return nil, e
	}
	tab := engine.Table{ID: "tbl_" + randomToken()[:16], SourceID: b.Table.SourceID, Name: spec.Name, Kind: b.Table.Kind, MetadataRevision: revision}
	names := map[string]string{}
	for _, field := range b.Table.Fields {
		names[field.ID] = field.Alias
	}
	selected := map[string]bool{}
	aliases := map[string]bool{}
	for i, choice := range spec.Fields {
		idx := slices.IndexFunc(b.Table.Fields, func(f engine.Field) bool { return f.ID == choice.ID })
		if idx < 0 || selected[choice.ID] || !slices.Contains(g.Usable, choice.ID) || !slices.Contains(g.Readable, choice.ID) {
			return nil, invalid("字段不可用或重复选择", "/fields")
		}
		f := b.Table.Fields[idx]
		if strings.TrimSpace(choice.Name) != "" {
			f.Alias = strings.TrimSpace(choice.Name)
		}
		if f.Alias == "" || f.Alias == "__rowKey" || aliases[f.Alias] || len([]rune(f.Alias)) > 80 {
			return nil, invalid("字段名称必须唯一且有效", "/fields")
		}
		selected[f.ID] = true
		aliases[f.Alias] = true
		spec.Fields[i].Name = f.Alias
		tab.Fields = append(tab.Fields, f)
	}
	a := &businessAsset{assetSpec: spec, Table: tab, Owner: rq.account.user, Revision: revision, Created: time.Now().UTC(), Parents: []string{spec.Parent}, Chain: chainCallText("datasource", b.Table.Name) + assetConditionText(spec.Filter, names)}
	if previous != "" {
		a.Owner = t.Datasets[previous].Owner
	}
	if t.Datasets == nil {
		t.Datasets = map[string]*businessAsset{}
	}
	t.Datasets[tab.ID] = a
	a.SourceDigest = t.assetSourceDigest(tab.ID)
	if _, valid := rq.userDataGrants()[tab.ID]; !valid || a.SourceDigest == "" {
		delete(t.Datasets, tab.ID)
		return nil, invalid("检查上游权限、依赖深度和字段结构", "/parent")
	}
	return a, nil
}

// assetQuery 读取父级时去掉单元内的派生列和样式，避免在各层重复执行同一条业务规则。
func assetQuery(t engine.Table) engine.Config {
	cfg := engine.Config{Name: t.Name, DataScope: engine.Scope{TableID: t.ID}}
	return cfg.ForSourceRows()
}

// assetOptions 保持逐层读取的组织权限和字段权限。
func assetOptions(g grant) engine.Options {
	return engine.Options{OrganizationIDs: g.Organizations, ReadableFieldIDs: g.Readable, UsableFieldIDs: g.Usable, Limit: engine.MaxOperatorRows, ScanLimit: engine.MaxOperatorRows}
}

// assetRequest 管理同一工作区内的业务定义，预览只回传有限行，不把样本写入配置。
func (s *Server) assetRequest(rq *request, parts []string) (any, int, error) {
	t := rq.tenant
	// datasets/{code}/releases 与 api-document 以数据集编码为准，各次修订共用。
	if len(parts) >= 3 {
		return s.subjectRequest(rq, resourceSubject(kindDatasets, parts[1]), parts[2:])
	}
	if len(parts) == 2 && parts[1] == "sql-draft" {
		return s.sqlDraft(rq)
	}
	if len(parts) == 2 && parts[1] == "draft" && rq.r.Method == http.MethodGet {
		if err := sourceWritePermission(rq); err != nil {
			return nil, 0, err
		}
		spec, err := s.datasetDraft(rq, rq.r.URL.Query().Get("parent"))
		if err != nil {
			return nil, 0, err
		}
		// 直取草稿交给 DeerFlow 补齐业务资料，失败时留空由人工补全；定制草稿沿用上游已确认的资料。
		// assist=0 表示编辑已保存的数据集，表单沿用已保存内容，只需上游字段清单，跳过补齐。
		var assist *datasetAssist
		if spec.Kind == "base" && rq.r.URL.Query().Get("assist") != "0" {
			cancel := requestDeadline(rq, datasetAssistBudget+10*time.Second)
			defer cancel()
			var result datasetAssist
			spec, result = s.assistDatasetDraft(rq.r.Context(), rq, spec)
			assist = &result
		}
		b, _ := s.resolveTable(t, spec.Parent)
		// 仅返回表单所需的路径，不把试算配置混入可持久化的业务定义。
		return struct {
			assetSpec
			QueryInputs       []string          `json:"queryInputs,omitempty"`
			QueryInputFormats map[string]string `json:"queryInputFormats,omitempty"`
			Assist            *datasetAssist    `json:"assist,omitempty"`
		}{spec, s.businessInputPaths(rq, b), t.apiFormats(b.Table.SourceID), assist}, 200, nil
	}
	grants := rq.userDataGrants()
	if len(parts) == 1 && rq.r.Method == http.MethodGet {
		items := []body{}
		for id, a := range t.Datasets {
			_, visible := grants[id]
			if !visible && !rq.owns(a.Owner) && !rq.admin() {
				continue
			}
			parents := []string{}
			for _, pid := range a.Parents {
				if p, ok := s.resolveTable(t, pid); ok {
					parents = append(parents, p.Table.Name)
				}
			}
			src := t.Sources[a.Table.SourceID]
			binding := t.assetBinding(a)
			children, restricted := t.assetReferences(id, rq, grants)
			entry := body{"asset": a, "parentNames": parents, "sourceName": src.Name, "sourceManageable": src.ID != "" && rq.canManageSource(src),
				"children": children, "references": rq.assetReferenceViews(id, grants), "restrictedChildren": restricted, "editable": rq.owns(a.Owner) || rq.admin(), "available": visible && !binding.Disabled}
			if visible {
				if isAPIResultTable(binding) {
					entry["queryInputs"] = s.businessInputPaths(rq, binding)
					entry["queryInputFormats"] = t.apiFormats(src.ID)
				}
				if params := t.previewParameters([]string{id}); len(params) != 0 {
					entry["previewParameters"] = params
				}
			}
			items = append(items, entry)
		}
		slices.SortFunc(items, func(a, b body) int {
			return b["asset"].(*businessAsset).Created.Compare(a["asset"].(*businessAsset).Created)
		})
		return listing(items), 200, nil
	}
	// PATCH datasets/{id} 就地修改业务资料（名称、分类、标签、说明），只改提交的项，不产生新修订。
	if len(parts) == 2 && rq.r.Method == http.MethodPatch {
		var input assetProfile
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
		if err := t.updateAssetProfile(rq, parts[1], input); err != nil {
			return nil, 0, err
		}
		return t.Datasets[parts[1]], 200, nil
	}
	if len(parts) == 2 && rq.r.Method == http.MethodDelete {
		id := parts[1]
		a := t.Datasets[id]
		if a == nil || !rq.owns(a.Owner) && !rq.admin() {
			return nil, 0, missing()
		}
		refs, restricted := t.assetReferences(id, rq, grants)
		if restricted {
			return nil, 0, issue(409, "DEPENDENCY_CONFLICT", "还有其他受限引用，请联系数据负责人核对后再删除。", "")
		}
		if len(refs) > 0 {
			return nil, 0, issue(409, "DEPENDENCY_CONFLICT", "仍有引用，请先处理 "+strings.Join(refs, "、"), "")
		}
		if err := t.checkDatasetRelease(a); err != nil {
			return nil, 0, err
		}
		t.discardAsset(id)
		if t.latestDataset(a.Code) == nil {
			t.retireSubject(resourceSubject(kindDatasets, a.Code))
		}
		// 无下游的加工输出可独立删除，草稿保留但不再跳向失效的输出。
		for _, draft := range t.Workflows {
			if draft.Output == id {
				draft.Output = ""
			}
		}
		rq.audit("dataset.delete", a.Code)
		return body{"deleted": true}, 200, nil
	}
	if rq.r.Method != http.MethodPost || len(parts) > 2 {
		return nil, 0, missing()
	}
	var input struct {
		Spec        *assetSpec      `json:"spec"`
		ID          string          `json:"id"`
		Previous    string          `json:"previous"`
		Params      map[string]any  `json:"params"`
		FieldValues map[string]any  `json:"fieldValues"`
		APIInputs   map[string]any  `json:"apiInputs"`
		Filters     []previewFilter `json:"filters"`
	}
	if e := rq.decode(&input); e != nil {
		return nil, 0, e
	}
	preview := len(parts) == 2 && parts[1] == "preview"
	if len(parts) == 2 && !preview {
		return nil, 0, missing()
	}
	if !preview && (len(input.FieldValues) > 0 || len(input.Filters) > 0 || len(input.APIInputs) > 0) {
		return nil, 0, invalid("试算字段只能用于预览", "/fieldValues")
	}
	var a *businessAsset
	if input.Spec != nil {
		if !preview && sourceWritePermission(rq) != nil {
			return nil, 0, denied()
		}
		spec := *input.Spec
		var err error
		if preview {
			spec.Code = "preview_" + randomToken()[:12]
			if spec.Name == "" {
				spec.Name = "预览"
			}
			a, err = s.prepareBusinessAsset(rq, spec, "", input.Params)
		} else {
			a, err = s.newBusinessAsset(rq, spec, input.Previous)
		}
		if err != nil {
			return nil, 0, err
		}
		if !preview {
			rq.audit("dataset.create", a.Code)
			return a, 201, nil
		}
		defer t.discardAsset(a.Table.ID)
		grants = rq.userDataGrants()
	} else if preview {
		a = t.Datasets[input.ID]
	}
	if a == nil {
		return nil, 0, missing()
	}
	if _, allowed := grants[a.Table.ID]; !allowed {
		return nil, 0, denied()
	}
	if err := t.verifyAssetParams([]string{a.Table.ID}, input.Params); err != nil {
		return nil, 0, err
	}
	if _, _, e := bindMeasures(t.assetFlows(a.Table.ID), input.Params); e != nil {
		return nil, 0, e
	}
	if _, e := t.checkSQLParams(input.Params, a.Table.ID); e != nil {
		return nil, 0, e
	}
	if err := s.checkTrialInputs(rq, t.assetBinding(a), input.FieldValues, input.APIInputs); err != nil {
		return nil, 0, err
	}
	result, e := s.assetSample(rq, a, grants, input.Params, input.FieldValues, input.APIInputs, input.Filters)
	return result, 200, e
}

// assetUsesField 递归检查条件树左右侧引用，保障接口不会遗漏隐藏筛选所需的字段。
func assetUsesField(c *engine.Condition, id string) bool {
	if c == nil {
		return false
	}
	if c.FieldID == id || c.RightFieldID == id {
		return true
	}
	for _, children := range [][]engine.Condition{c.All, c.Any} {
		for i := range children {
			if assetUsesField(&children[i], id) {
				return true
			}
		}
	}
	return false
}

// walkAssetResults 保持组织及授权投影不变。上游为空时也向下传递列结构。
func (s *Server) walkAssetResults(rq *request, a *businessAsset, g map[string]grant, params, inputs map[string]any, plan *operatorRead, visit func(engine.Result) error) error {
	return s.walkAssetQuery(rq, a, g, params, inputs, plan, assetQuery(a.Table), visit)
}

// walkAssetQuery 在上游完成授权、过滤及加工后再执行最终投影，临时筛选不改变加工链的聚合范围。
func (s *Server) walkAssetQuery(rq *request, a *businessAsset, g map[string]grant, params, inputs map[string]any, plan *operatorRead, cfg engine.Config, visit func(engine.Result) error) error {
	plan, restore := plan.withFilters(engine.FilterFieldIDs(cfg, nil))
	defer restore()
	return s.walkAssetRows(rq, a, g, params, inputs, plan, func(rows []engine.RawRow) error {
		r, e := engine.Execute(rq.r.Context(), cfg, apiResultReadTable(a.Table), rows, nil, assetOptions(g[a.Table.ID]))
		if e != nil {
			return e
		}
		if r.Truncated || r.ScanLimited {
			return blockedPlan("不完整的数据集批次")
		}
		return visit(r)
	})
}

// walkAssetRows 将连续过滤合并为授权物理扫描，每批沿用跨页递增的内部位置。发布的多列结果可继续逐批进入下一条加工链。
func (s *Server) walkAssetRows(rq *request, a *businessAsset, g map[string]grant, params, inputs map[string]any, plan *operatorRead, emit func([]engine.RawRow) error) error {
	t := rq.tenant
	if t.assetBinding(a).Disabled {
		return blockedPlan("上游来源或字段结构变化，请重新核对数据集")
	}
	var filters []engine.Condition
	top := a
	for {
		if x, ok := g[top.Table.ID]; !ok || x.Revoked {
			return denied()
		}
		if top.Kind != "filtered" {
			break
		}
		c, e := t.filterBinding(top.Filter, params, 0)
		if e != nil {
			return e
		}
		filters = append(filters, *c)
		top = t.Datasets[top.Parent]
		if top == nil {
			return missing()
		}
	}
	if plan == nil {
		plan = &operatorRead{}
	}

	n := 0
	project := func(result engine.Result) error {
		rows := projectAssetRows(nil, result, a.Table)
		for i := range rows {
			rows[i][apiRowKeyFieldID] = fmt.Sprintf("%010d", n+i)
		}
		n += len(rows)
		return emit(rows)
	}
	if top.Flow != nil {
		if len(inputs) != 0 {
			return blockedPlan("加工产物不接受直接接口入参，请在来源分支绑定")
		}
		// 加工输出有自己的字段编号，下游过滤不再对应上游接口的列。来源分支各自补充所需字段。
		previous := plan.filters
		plan.filters = nil
		defer func() { plan.filters = previous }()
		pos := 0
		forward := func(rows []engine.RawRow) error {
			if len(filters) == 0 {
				return emit(rows)
			}
			cfg := assetQuery(top.Table)
			cfg.DataScope.FixedFilter = &engine.Condition{All: filters}
			r, e := engine.Execute(rq.r.Context(), cfg, apiResultReadTable(top.Table), rows, nil, assetOptions(g[top.Table.ID]))
			if e != nil {
				return e
			}
			return project(r)
		}
		if top.Flow.Left.Op == "rows" {
			_, err := s.walkTable(rq, *top.Flow, g, params, plan, func(grid relationOutput) error {
				if len(grid.Columns) != len(top.Table.Fields) {
					return blockedPlan("加工字段数量与封存契约不一致")
				}
				for j, c := range grid.Columns {
					if c.Type != top.Table.Fields[j].Type {
						return blockedPlan("加工字段类型与封存契约不一致")
					}
				}
				rows := make([]engine.RawRow, 0, len(grid.Rows))
				for _, v := range grid.Rows {
					row := engine.RawRow{apiRowKeyFieldID: fmt.Sprintf("%010d", pos)}
					pos++
					for j, f := range top.Table.Fields {
						row[f.ID] = v[j]
					}
					rows = append(rows, row)
				}
				return forward(rows)
			})
			return err
		}
		result, _, err := s.processMeasure(rq, *top.Flow, g, params, plan)
		if err != nil {
			return err
		}
		return forward(measureRows(*top.Flow, result))
	}
	entry, ok := t.ResultRegistrations[top.Parent]
	x, granted := g[top.Parent]
	if !ok || !granted || x.Revoked {
		return denied()
	}
	cfg := assetQuery(entry.Table)
	if len(filters) > 0 {
		cfg.DataScope.FixedFilter = &engine.Condition{All: filters}
	}
	if len(top.Inputs) > 0 || len(inputs) > 0 {
		cfg.APIInputValues = map[string]any{}
		maps.Copy(cfg.APIInputValues, top.Inputs)
		for path := range inputs {
			delete(cfg.APIInputValues, path)
		}
		cfg.ChainInputs = inputs
	}
	if top.SQL != nil {
		values, err := top.SQL.arguments(params, false)
		if err != nil {
			return err
		}
		cfg.QueryValues = values
	}
	if entry.API != nil {
		// 每个端点独立验证必要字段，避免上一个分支的字段约束污染另一个端点。
		previous := plan.budget.RequiredFields
		// 加工输出的 col1 等编号仅属于下游，不能当成物理接口的字段要求。
		plan.budget.RequiredFields = map[string]bool{}
		defer func() { plan.budget.RequiredFields = previous }()
		// 过滤列即使未展示也必须由上游返回，防止缺列被错误当作空值。
		for _, field := range entry.Table.Fields {
			if slices.Contains(x.Usable, field.ID) && slices.Contains(x.Readable, field.ID) {
				for _, condition := range filters {
					if assetUsesField(&condition, field.ID) {
						plan.budget.RequiredFields[field.ID] = true
						break
					}
				}
			}
		}
		for _, f := range a.Table.Fields {
			plan.budget.RequiredFields[f.ID] = true
		}
	}

	return s.walkDatasetPlan(rq, cfg, "", g, nil, engine.Options{}, nil, plan, project)
}

// projectAssetRows 只保留已选字段。用读取顺序给投影增加内部排序键，不要求业务人员暴露上游主键。
func projectAssetRows(out []engine.RawRow, r engine.Result, table engine.Table) []engine.RawRow {
	fields := map[string]string{}
	for _, f := range r.Columns {
		fields[f.FieldID] = f.Field
	}
	for _, row := range r.Rows {
		data := engine.RawRow{apiRowKeyFieldID: fmt.Sprintf("%010d", len(out))}
		for _, f := range table.Fields {
			data[f.ID] = row.Data[fields[f.ID]]
		}
		out = append(out, data)
	}
	return out
}

// previewFilter 仅接受单个返回字段和固定比较值，不允许引用隐藏列、改变参数绑定或改写上游过滤。
type previewFilter struct {
	FieldID  string `json:"fieldId"`
	Operator string `json:"operator"`
	Value    any    `json:"value,omitempty"`
}

// checkTrialInputs 按实际来源校验试算通道。接口入参会送往上游，不能用返回列名代替。
// 返回值的比较条件统一走 filters，永远不会写到接口请求中。
func (s *Server) checkTrialInputs(rq *request, b registeredTable, values, inputs map[string]any) error {
	if isAPIResultTable(b) && len(values) != 0 {
		return invalid("接口数据集请从接口入参中选择参数，返回字段可用于过滤", "/fieldValues")
	}
	if len(inputs) == 0 {
		return nil
	}
	paths := s.businessInputPaths(rq, b)
	for path, value := range inputs {
		if !slices.Contains(paths, path) {
			return invalid("请选择当前接口可用的入参", "/apiInputs")
		}
		if err := rq.tenant.checkAPIValue(b.Table.SourceID, path, value, "/apiInputs"); err != nil {
			return err
		}
	}
	return nil
}

// assetPreviewQuery 仅对已选且可读可用的返回字段组合等值参数与临时过滤条件。
// 在补充内部行键和读取数据前校验类型，零行结果也不能绕过校验。
func assetPreviewQuery(table engine.Table, access grant, values map[string]any, extra []previewFilter) (engine.Config, error) {
	cfg := assetQuery(table)
	if len(values)+len(extra) == 0 {
		return cfg, nil
	}
	if len(extra) > 32 {
		return cfg, invalid("最多添加 32 项过滤条件", "/filters")
	}
	allowed := map[string]bool{}
	var filters []engine.Condition
	for _, f := range table.Fields {
		if !slices.Contains(access.Readable, f.ID) || !slices.Contains(access.Usable, f.ID) {
			continue
		}
		allowed[f.ID] = true
		if value, selected := values[f.ID]; selected {
			filters = append(filters, engine.Condition{FieldID: f.ID, Operator: "eq", Value: value})
		}
	}
	if len(filters) != len(values) {
		return cfg, invalid("请选择当前数据集保留的返回字段", "/fieldValues")
	}
	for _, f := range extra {
		if !allowed[f.FieldID] {
			return cfg, invalid("过滤字段必须为当前保留的返回字段", "/filters")
		}
		filters = append(filters, engine.Condition{FieldID: f.FieldID, Operator: f.Operator, Value: f.Value})
	}
	cfg.DataScope.FixedFilter = &engine.Condition{All: filters}
	if _, err := engine.CheckQuery(cfg, table, nil, assetOptions(access)); err != nil {
		return cfg, invalid("试算值与返回字段类型不匹配，请检查填写的值", "/fieldValues")
	}
	return cfg, nil
}

// assetSample 对筛选后的所有批次统计总行数、空值和重复行，仅返回前 60 行作为可见样本。
func (s *Server) assetSample(rq *request, a *businessAsset, g map[string]grant, params, fieldValues, apiInputs map[string]any, filters []previewFilter) (body, error) {
	cfg, err := assetPreviewQuery(a.Table, g[a.Table.ID], fieldValues, filters)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(streamContext(rq.r.Context()), apiResultTimeout)
	defer cancel()
	work := *rq
	work.r = rq.r.WithContext(ctx)
	rq = &work
	read := &operatorRead{}
	counter := engine.NewDistinctCounter(rq.r.Context())
	defer counter.Close()
	nulls := map[string]int{}
	var result engine.Result
	count, sampleBytes := 0, 0
	err = s.walkAssetQuery(rq, a, g, params, apiInputs, read, cfg, func(batch engine.Result) error {
		result.Columns = batch.Columns
		count += len(batch.Rows)
		for _, row := range batch.Rows {
			encoded, e := json.Marshal(row.Data)
			if e != nil {
				return e
			}
			if len(result.Rows) < 60 && sampleBytes < 4<<20 {
				sampleBytes += len(encoded)
				if sampleBytes <= 4<<20 || len(result.Rows) == 0 {
					result.Rows = append(result.Rows, row)
				}
			}
			if e = counter.Add(string(encoded)); e != nil {
				return blockedPlan(e.Error())
			}
			for _, c := range batch.Columns {
				if row.Data[c.Field] == nil {
					nulls[c.Field]++
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	n, err := counter.Count()
	if err != nil {
		return nil, blockedPlan(err.Error())
	}
	if result.Rows == nil {
		result.Rows = []engine.Row{}
	}
	return body{"columns": result.Columns, "rows": result.Rows, "count": count, "counts": []int{read.rows, count}, "nulls": nulls, "duplicates": count - n}, nil
}

// measureRows 将聚合维度、期间、数值和提示映射为可被下游再次读取的字段。
func measureRows(m engine.Measure, vs []engine.MeasureValue) []engine.RawRow {
	out := make([]engine.RawRow, 0, len(vs))
	for i, v := range vs {
		row := engine.RawRow{apiRowKeyFieldID: fmt.Sprintf("%010d", i), "value": v.Value, "notice": v.Notice, "period": v.Period, "rank": v.Rank}
		for j, key := range v.Object {
			row["key"+strconv.Itoa(j+1)] = key
		}
		out = append(out, row)
	}
	return out
}

// checkExternalExcluded 校验对外参数的移除项：接口数据集的对外参数是全部入参，
// 不可移除；数据表只能移除本数据集已选的字段。移除项去重并按字段顺序排列，
// 同一组移除得到相同的定义指纹。
func checkExternalExcluded(spec *assetSpec, b registeredTable) error {
	if len(spec.ExternalExcluded) == 0 {
		spec.ExternalExcluded = nil
		return nil
	}
	if spec.Kind == "sql" {
		return invalid("SQL 数据集的对外参数由语句中的参数决定", "/externalExcluded")
	}
	if isAPIResultTable(b) {
		return invalid("接口数据集的对外参数为全部入参，不能移除", "/externalExcluded")
	}
	removed := map[string]bool{}
	for _, id := range spec.ExternalExcluded {
		removed[id] = true
	}
	ordered := make([]string, 0, len(removed))
	for _, f := range spec.Fields {
		if removed[f.ID] {
			ordered = append(ordered, f.ID)
			delete(removed, f.ID)
		}
	}
	if len(removed) > 0 {
		return invalid("对外参数只能移除本数据集已选的字段", "/externalExcluded")
	}
	spec.ExternalExcluded = ordered
	return nil
}

// assetProfile 是可就地修改的业务资料。字段为 nil 表示不修改该项。
// 这些资料只用于展示、检索和按名称引用，不影响取数结果，因此不必生成新修订；
// 字段、来源、过滤条件等会改变数据的配置，通过“编辑”保存为新修订。
type assetProfile struct {
	Name        *string `json:"name"`
	Category    *string `json:"category"`
	Tags        *string `json:"tags"`
	Description *string `json:"description"`
}

// updateAssetProfile 就地修改数据集的业务资料：同一编码的全部修订一起更新，
// 取数、指纹与下游绑定都使用编码与表标识，不受影响。改名时下级定制数据集
// “查看取数逻辑”中的来源名称同步更新；为保证算子可按名称唯一引用，新名称不能与其他数据集重复。
func (t *tenantState) updateAssetProfile(rq *request, id string, p assetProfile) error {
	a := t.Datasets[id]
	if a == nil || !rq.owns(a.Owner) && !rq.admin() {
		return missing()
	}
	if p.Name == nil && p.Category == nil && p.Tags == nil && p.Description == nil {
		return invalid("请提交要修改的业务资料", "")
	}
	if p.Name != nil {
		if a.Flow != nil {
			return invalid("加工结果的名称随来源定义，不能修改", "/name")
		}
		name := strings.TrimSpace(*p.Name)
		if name == "" || len([]rune(name)) > 40 {
			return invalid("请填写 1 至 40 个字符的数据集名称", "/name")
		}
		for _, other := range t.Datasets {
			if other.Code != a.Code && other.Name == name {
				return invalid("已有数据集使用该名称，请换一个名称", "/name")
			}
		}
		p.Name = &name
	}
	trim := func(v *string, limit int, field string) error {
		if v == nil {
			return nil
		}
		*v = strings.TrimSpace(*v)
		if len([]rune(*v)) > limit {
			return invalid(fmt.Sprintf("内容不能超过 %d 个字符", limit), field)
		}
		return nil
	}
	for _, e := range []error{trim(p.Category, 80, "/category"), trim(p.Tags, 200, "/tags"), trim(p.Description, 1000, "/description")} {
		if e != nil {
			return e
		}
	}
	old := map[string]string{}
	for key, v := range t.Datasets {
		if v.Code != a.Code {
			continue
		}
		if p.Name != nil {
			old[key] = v.Table.Name
			v.Name, v.Table.Name = *p.Name, *p.Name
		}
		if p.Category != nil {
			v.Category = *p.Category
		}
		if p.Tags != nil {
			v.Tags = *p.Tags
		}
		if p.Description != nil {
			v.Description = *p.Description
		}
	}
	for _, child := range t.Datasets {
		if previous, ok := old[child.Parent]; ok {
			prefix := chainCallText("datasource", previous)
			if rest, found := strings.CutPrefix(child.Chain, prefix); found {
				child.Chain = chainCallText("datasource", *p.Name) + rest
			}
		}
	}
	rq.audit("dataset.profile", a.Code)
	return nil
}
