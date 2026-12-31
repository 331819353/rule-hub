package platform

import (
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// 接口入参的非空检查。绑定了参数的接口入参，在参数既非必填也没有默认值、数据源的固定查询参数又留空时，
// 调用方一旦省略该参数，上游就会收到空值并拒绝（如「行维度为空」）。发版时据此提前拦下；
// 已上线的发行版遇到同样情况时，用本地的 422 指明缺少哪个参数，而不是转述上游的错误。

// boundInput 是一个绑定了参数的接口入参：names 是写入它的参数，filled 表示省略参数时仍有取值。
type boundInput struct {
	path   string
	names  []string
	filled bool
}

// hasInputValue 判断一个默认值是否有内容；空文本、空数组与 null 都视为没有。
func hasInputValue(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(v) != ""
	case []any:
		return len(v) > 0
	case json.RawMessage:
		var decoded any
		return len(v) > 0 && json.Unmarshal(v, &decoded) == nil && hasInputValue(decoded)
	}
	return true
}

// boundInputs 汇总一个数据集绑定了参数的接口入参。search 是主题的检索参数，为 nil 时只看单元自身的绑定。
func boundInputs(cfg engine.Config, ds engine.Dataset, section string, search []topicSearchParameter, assets map[string]parameterAsset) []boundInput {
	var out []boundInput
	add := func(path, name string, filled bool) {
		if path == "" {
			return
		}
		i := slices.IndexFunc(out, func(b boundInput) bool { return b.path == path })
		if i < 0 {
			out, i = append(out, boundInput{path: path}), len(out)
		}
		if name != "" && !slices.Contains(out[i].names, name) {
			out[i].names = append(out[i].names, name)
		}
		out[i].filled = out[i].filled || filled
	}
	// guaranteed 判断省略参数时是否仍会得到取值：必填参数由调用方保证，其余看参数库默认值。
	guaranteed := func(id string) bool {
		return hasInputValue(assets[id].Default) ||
			slices.ContainsFunc(search, func(p topicSearchParameter) bool { return p.ParameterID == id && p.Required })
	}
	for _, p := range search {
		for _, b := range p.Bindings {
			if b.SectionCode == section && b.DatasetID == ds.DatasetID {
				add(b.APIInput, p.Name, p.Required || hasInputValue(b.Default) || hasInputValue(p.chainDefaults[section]) || hasInputValue(assets[p.ParameterID].Default))
			}
		}
	}
	for _, p := range cfg.UnifiedParameterBindings {
		for _, b := range p.Bindings {
			if b.DatasetID == ds.DatasetID {
				add(b.APIInput, assets[p.ParameterID].Code, hasInputValue(b.Default) || guaranteed(p.ParameterID))
			}
		}
	}
	for _, p := range ds.APIInputParams {
		for _, id := range p.ParameterIDs {
			add(p.Input, assets[id].Code, hasInputValue(p.Defaults[id]) || guaranteed(id))
		}
	}
	for _, f := range ds.APIInputFilters {
		for _, value := range f.Values {
			if value.ParameterID == "" {
				add(f.Input, "", true)
			} else {
				add(f.Input, assets[value.ParameterID].Code, guaranteed(value.ParameterID))
			}
		}
	}
	return out
}

// inputLabel 返回入参的显示名称，去掉 JSON Pointer 的开头斜线。
func inputLabel(path string) string { return strings.TrimPrefix(path, "/") }

// blankAPIInputs 检查待发布主题的每个接口数据集，列出省略参数时会以空值请求上游的入参。
func (s *Server) blankAPIInputs(rq *request, raw json.RawMessage) ([]string, error) {
	if rq.tx == nil {
		return nil, nil
	}
	topic, err := configDecode[topicConfig](raw)
	if err != nil {
		return nil, err
	}
	fixed := map[string]string{} // 同一数据源只读取一次凭据
	var problems []string
	for _, unit := range topic.Sections {
		v := unit.reference().snapshot(rq.tenant)
		if v == nil {
			continue
		}
		cfg, err := engine.DecodeConfig(v.Config)
		if err != nil {
			return nil, err
		}
		for i, ds := range sceneDatasets(cfg) {
			binding, found := s.resolveTable(rq.tenant, ds.TableID)
			if !found || binding.Registration == nil || binding.Registration.API == nil {
				continue
			}
			for _, input := range boundInputs(cfg, ds, unit.Code, topic.SearchParameters, rq.tenant.ParameterAssets) {
				if input.filled {
					continue
				}
				source := binding.Table.SourceID
				query, loaded := fixed[source]
				if !loaded {
					credentials, err := s.getAPICredentials(rq, source)
					if err != nil {
						return nil, err
					}
					query = credentials.QueryParams
					fixed[source] = query
				}
				if apiconnection.FixedInputBlank(query, input.path) {
					problems = append(problems, "「"+unit.Title+"」的数据集「"+effectDatasetName(ds, binding.Table.Name, i)+"」：接口入参 "+inputLabel(input.path)+
						" 在省略参数「"+strings.Join(input.names, "、")+"」时为空，上游会拒绝请求。请把该参数设为必填，或为它设置默认值。")
				}
			}
		}
	}
	return problems, nil
}

// missingInputProblem 在上游拒绝请求、而本次确有绑定的入参为空时，改为指明缺少的参数；其他情况返回原错误。
// 只在上游已拒绝时使用：有些入参允许留空（如不限组织），不能仅凭空值就拒绝调用。
func (rq *request) missingInputProblem(err error, cfg engine.Config, datasetID string, values map[string]any, query string) error {
	var rejected *apiconnection.ResponseError
	if !errors.As(err, &rejected) {
		return err
	}
	if datasetID == "" && len(cfg.Datasets) > 0 {
		datasetID = cfg.Datasets[0].DatasetID
	}
	ds, ok := datasetByID(cfg, datasetID)
	if !ok {
		return err
	}
	var missing []string
	for _, input := range boundInputs(cfg, ds, "", nil, rq.tenant.ParameterAssets) {
		value, sent := values[input.path]
		if len(input.names) > 0 && (sent && !hasInputValue(value) || !sent && apiconnection.FixedInputBlank(query, input.path)) {
			missing = append(missing, strings.Join(input.names, "、")+"（接口入参 "+inputLabel(input.path)+"）")
		}
	}
	if len(missing) == 0 {
		// 绑定的入参都有取值而上游仍拒绝：调用方只会看到上游的原话，日志又没有当时的入参，事后分不清是取值不被接受，
		// 还是某个没有绑定参数的入参为空。这里记下入参的名称与是否为空，不记录取值。
		sent, blank := inputPresence(values)
		slog.Warn("api source rejected the request", "requestId", rq.id, "datasetId", datasetID, "sentInputs", sent, "blankInputs", blank)
		return err
	}
	return issue(422, "PARAMETERS_INCOMPLETE", "请传入参数 "+strings.Join(missing, "；")+"。本次没有取值，接口返回："+rejected.Message, "params")
}

// inputPresence 按名称列出本次传给接口的入参，并单列其中没有内容的。只返回名称，不含取值。
func inputPresence(values map[string]any) (sent, blank []string) {
	for _, path := range slices.Sorted(maps.Keys(values)) {
		sent = append(sent, inputLabel(path))
		if !hasInputValue(values[path]) {
			blank = append(blank, inputLabel(path))
		}
	}
	return sent, blank
}
