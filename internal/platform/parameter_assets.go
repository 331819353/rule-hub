package platform

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
)

type parameterAsset struct {
	OwnerID     string `json:"ownerId,omitempty"`
	ID          string `json:"parameterId"`
	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Type        string `json:"type"`
	Shape       string `json:"shape,omitempty"`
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
	default:
		return nil, 0, missing()
	}
}

func createParameterAsset(rq *request) (any, int, error) {
	var input struct {
		Code        string `json:"code"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Type        string `json:"type"`
		Shape       string `json:"shape"`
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
	if rq.tenant.ParameterAssets == nil {
		rq.tenant.ParameterAssets = make(map[string]parameterAsset)
	}
	rq.tenant.ParameterAssets[asset.ID] = asset
	rq.audit("parameter_asset.create", asset.ID)
	return asset, http.StatusCreated, nil
}

func updateParameterAsset(rq *request, id string) (any, int, error) {
	asset, exists := rq.tenant.ParameterAssets[id]
	if !exists || rq.ownerMode && !rq.admin() && !rq.owns(asset.OwnerID) {
		return nil, 0, missing()
	}
	var input struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return nil, 0, invalid("请输入参数名称", "/name")
	}
	asset.Name, asset.Description = name, strings.TrimSpace(input.Description)
	rq.tenant.ParameterAssets[id] = asset
	rq.audit("parameter_asset.update", id)
	return asset, http.StatusOK, nil
}
