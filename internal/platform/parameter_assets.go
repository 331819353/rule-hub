package platform

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

type parameterAsset struct {
	OwnerID     string          `json:"ownerId,omitempty"`
	ID          string          `json:"parameterId"`
	Code        string          `json:"code"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Type        string          `json:"type"`
	Shape       string          `json:"shape,omitempty"`
	Default     json.RawMessage `json:"default,omitempty"`
	References  []body          `json:"references,omitempty"`
}

// normalizeDefault uses the asset's storage format, independent of the date
// and timestamp formats configured by callers. Old text bindings can promote a
// scalar to a list, in which case its default becomes a single member.
func (asset parameterAsset) normalizeDefault(raw json.RawMessage, shape, field string) (any, error) {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, invalid("默认值的 JSON 格式无效", field)
	}
	if value == nil {
		return nil, nil
	}
	declaration := topicSearchParameter{Type: asset.Type, Shape: shape, InputFormat: "YYYY-MM-DD"}
	if asset.Type == "timestamp" {
		declaration.InputFormat = "RFC3339"
	}
	if asset.Type == "string" && asset.Shape == "" && shape == "list" {
		value = []any{value}
	}
	return declaration.normalizeInput(value, field)
}

// setDefault validates and stores canonical JSON so decimals, dates and range
// bounds retain their meaning across catalog edits and tenant reloads.
func (asset *parameterAsset) setDefault(raw json.RawMessage) error {
	asset.Default = nil
	if len(raw) == 0 {
		return nil
	}
	value, err := asset.normalizeDefault(raw, asset.Shape, "/default")
	if err != nil || value == nil {
		return err
	}
	asset.Default, err = json.Marshal(value)
	return err
}

func (s *Server) parameterAssets(rq *request, parts []string) (any, int, error) {
	method := rq.r.Method
	if len(parts) == 1 && method == http.MethodGet {
		var linked map[string]bool
		if strings.HasPrefix(rq.r.URL.Path, adminPath+"/records/") && rq.r.URL.Query().Get("linked") == "true" {
			linked = rq.linkedParameterIDs()
		}
		items := make([]parameterAsset, 0, len(rq.tenant.ParameterAssets))
		for _, asset := range rq.tenant.ParameterAssets {
			if !rq.ownerMode || rq.admin() || rq.owns(asset.OwnerID) || linked[asset.ID] {
				asset.References = parameterAssetReferences(rq, asset.ID)
				items = append(items, asset)
			}
		}
		slices.SortFunc(items, func(a, b parameterAsset) int { return cmp.Compare(a.Code, b.Code) })
		return listing(items), http.StatusOK, nil
	}
	if !rq.ownerMode && !rq.admin() {
		return nil, 0, denied()
	}
	switch {
	case len(parts) == 1 && method == http.MethodPost:
		return createParameterAsset(rq)
	case len(parts) == 2 && method == http.MethodPut:
		return updateParameterAsset(rq, parts[1])
	case len(parts) == 2 && method == http.MethodDelete:
		return deleteParameterAsset(rq, parts[1])
	default:
		return nil, 0, missing()
	}
}

// createParameterAsset validates the parameter and its optional default before
// reserving its code in the tenant catalog.
func createParameterAsset(rq *request) (any, int, error) {
	var input struct {
		Code        string          `json:"code"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Type        string          `json:"type"`
		Shape       string          `json:"shape"`
		Default     json.RawMessage `json:"default"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	code, name := strings.TrimSpace(input.Code), strings.TrimSpace(input.Name)
	if !codePattern.MatchString(code) {
		return nil, 0, invalid("参数编码须由字母、数字、下划线或连字符组成，且以字母或数字开头，最长 64 个字符", "/code")
	}
	if name == "" {
		return nil, 0, invalid("请输入参数名称", "/name")
	}
	if !slices.Contains([]string{"string", "date", "timestamp", "integer", "decimal", "boolean"}, input.Type) {
		return nil, 0, invalid("请选择有效的参数类型", "/type")
	}
	if input.Shape == "scalar" {
		input.Shape = ""
	}
	switch input.Shape {
	case "", "list", "range":
	default:
		return nil, 0, invalid("请选择单值、清单或区间", "/shape")
	}
	if input.Shape == "range" && !rangeParameterType(input.Type) {
		return nil, 0, invalid("区间参数须使用日期、时间戳或数值类型", "/shape")
	}
	for _, existing := range rq.tenant.ParameterAssets {
		if existing.Code == code {
			return nil, 0, issue(http.StatusConflict, "PARAMETER_CODE_CONFLICT", "已存在该参数编码", "/code")
		}
	}
	asset := parameterAsset{OwnerID: rq.account.user, ID: "param_" + randomToken()[:22], Code: code, Name: name, Description: strings.TrimSpace(input.Description), Type: input.Type, Shape: input.Shape}
	if err := asset.setDefault(input.Default); err != nil {
		return nil, 0, err
	}
	if rq.tenant.ParameterAssets == nil {
		rq.tenant.ParameterAssets = make(map[string]parameterAsset)
	}
	rq.tenant.ParameterAssets[asset.ID] = asset
	rq.audit("parameter_asset.create", asset.ID)
	return asset, http.StatusCreated, nil
}

// parameterAssetReferences lists the objects that name a parameter, so edits and
// deletions can explain their impact instead of breaking a published contract.
func parameterAssetReferences(rq *request, id string) []body {
	var references []body
	record := func(kind, code string, versions ...int) {
		entry := body{"kind": kind, "code": code}
		if o := rq.tenant.Resources[kind][code]; o != nil {
			if n := nameOf(o.Config); n != "" {
				entry["name"] = n
			}
		}
		if len(versions) > 0 {
			entry["versions"] = versions
		}
		references = append(references, entry)
	}
	for _, a := range rq.tenant.Datasets {
		if slices.Contains(filterParameters(a.Filter), id) || slices.ContainsFunc(a.SQL.uses(""), func(u engine.ParameterUse) bool { return u.Param.ID == id }) || a.Flow != nil && slices.ContainsFunc(a.Flow.ParameterUses(), func(u engine.ParameterUse) bool { return u.Param.ID == id }) {
			references = append(references, body{"kind": "datasets", "code": a.Code, "name": a.Name, "versions": []int{a.Revision}})
		}
	}
	for code, unit := range rq.tenant.Resources["scenes"] {
		if unit.DeletedAt != nil {
			continue
		}
		// 草稿引用或已发布版本（含冻结的计算包）引用都要列出，发布版本不能静默失去入参。
		versions := sceneVersionsReferencingParameter(rq, code, id)
		if sceneReferencesParameter(unit.Config, id) || len(versions) > 0 {
			record("scenes", code, versions...)
		}
	}
	for code, resource := range rq.tenant.Resources["topics"] {
		if resource.DeletedAt != nil {
			continue
		}
		var topic topicConfig
		if json.Unmarshal(resource.Config, &topic) != nil {
			if mentionsParameter(resource.Config, id) {
				record("topics", code)
			}
			continue
		}
		if slices.ContainsFunc(topic.SearchParameters, func(p topicSearchParameter) bool { return p.ParameterID == id }) ||
			slices.ContainsFunc(topic.UnifiedSearchParameters, func(p topicUnifiedParameter) bool { return p.ParameterID == id }) {
			record("topics", code)
		}
	}
	return references
}

// updateParameterAsset preserves an omitted default, clears an explicit null
// and validates the resulting value against the updated type and shape.
func updateParameterAsset(rq *request, id string) (any, int, error) {
	asset, exists := rq.tenant.ParameterAssets[id]
	if !exists || rq.ownerMode && !rq.admin() && !rq.owns(asset.OwnerID) {
		return nil, 0, missing()
	}
	var input struct {
		Code        *string         `json:"code"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Type        *string         `json:"type"`
		Shape       *string         `json:"shape"`
		Default     json.RawMessage `json:"default"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return nil, 0, invalid("请输入参数名称", "/name")
	}
	updated := asset
	// The code names the caller-facing input, so it stays editable; the record
	// identity is the parameter id, which edits never change.
	if input.Code != nil {
		code := strings.TrimSpace(*input.Code)
		if !codePattern.MatchString(code) {
			return nil, 0, invalid("参数编码须由字母、数字、下划线或连字符组成，且以字母或数字开头，最长 64 个字符", "/code")
		}
		for otherID, existing := range rq.tenant.ParameterAssets {
			if otherID != id && existing.Code == code {
				return nil, 0, issue(http.StatusConflict, "PARAMETER_CODE_CONFLICT", "已存在该参数编码", "/code")
			}
		}
		updated.Code = code
	}
	if input.Type != nil {
		if !slices.Contains([]string{"string", "date", "timestamp", "integer", "decimal", "boolean"}, *input.Type) {
			return nil, 0, invalid("请选择有效的参数类型", "/type")
		}
		updated.Type = *input.Type
	}
	if input.Shape != nil {
		shape := *input.Shape
		if shape == "scalar" {
			shape = ""
		}
		switch shape {
		case "", "list", "range":
		default:
			return nil, 0, invalid("请选择单值、清单或区间", "/shape")
		}
		if shape == "range" && !rangeParameterType(updated.Type) {
			return nil, 0, invalid("区间参数须使用日期、时间戳或数值类型", "/shape")
		}
		updated.Shape = shape
	}
	if updated.Shape == "range" && !rangeParameterType(updated.Type) {
		return nil, 0, invalid("区间参数须使用日期、时间戳或数值类型", "/shape")
	}
	if input.Default != nil || updated.Type != asset.Type || updated.Shape != asset.Shape {
		value := input.Default
		if value == nil {
			value = asset.Default
		}
		if err := updated.setDefault(value); err != nil {
			return nil, 0, err
		}
	}
	updated.Name, updated.Description = name, strings.TrimSpace(input.Description)
	rq.tenant.ParameterAssets[id] = updated
	rq.audit("parameter_asset.update", id)
	return updated, http.StatusOK, nil
}

func deleteParameterAsset(rq *request, id string) (any, int, error) {
	asset, exists := rq.tenant.ParameterAssets[id]
	if !exists || rq.ownerMode && !rq.admin() && !rq.owns(asset.OwnerID) {
		return nil, 0, missing()
	}
	if references := parameterAssetReferences(rq, id); len(references) > 0 {
		problem := issue(http.StatusConflict, "DEPENDENCY_CONFLICT", "仍有数据集、分析单元、主题或规则配置使用此参数，请先处理引用", "")
		problem.Details = body{"dependents": references}
		return nil, 0, problem
	}
	delete(rq.tenant.ParameterAssets, id)
	rq.audit("parameter_asset.delete", id)
	return body{"parameterId": id}, http.StatusOK, nil
}

// sceneReferencesParameter checks field bindings and dataset request inputs. Config decoding
// is strict, so a unit saved by a newer platform build can carry fields this
// build does not know; the raw text is then used instead of assuming no reference.
func sceneReferencesParameter(raw json.RawMessage, id string) bool {
	config, err := engine.DecodeConfig(raw)
	if err != nil {
		return mentionsParameter(raw, id)
	}
	return slices.ContainsFunc(config.UnifiedParameterBindings, func(binding engine.UnifiedParameterBinding) bool {
		return binding.ParameterID == id
	}) || slices.ContainsFunc(config.Datasets, func(dataset engine.Dataset) bool {
		return slices.Contains(dataset.APIParameterIDs(), id)
	})
}

func mentionsParameter(raw json.RawMessage, id string) bool {
	return len(raw) > 0 && strings.Contains(string(raw), `"`+id+`"`)
}

// sceneVersionsReferencingParameter reports which published analysis-unit versions
// embed a parameter id in their config or frozen rule package. A released contract
// cannot silently lose an input, so the versions are named in the conflict details.
func sceneVersionsReferencingParameter(rq *request, code, id string) []int {
	unit, ok := rq.tenant.Resources["scenes"][code]
	if !ok || unit.DeletedAt != nil {
		return nil
	}
	var versions []int
	for number, released := range unit.Versions {
		if released != nil && (mentionsParameter(released.Config, id) || mentionsParameter(released.RulePackage, id) || mentionsParameter(released.withChain(unit.chainFor(released)).RulePackage, id)) {
			versions = append(versions, number)
		}
	}
	slices.Sort(versions)
	return versions
}
