package platform

import (
	"encoding/json"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// apiFormats 只返回路径到传值格式的映射，不读取连接中保存的任何参数值。
func (t *tenantState) apiFormats(sourceID string) map[string]string {
	if t != nil {
		if cfg := t.Sources[sourceID].API; cfg != nil {
			return cfg.QueryInputFormats
		}
	}
	return nil
}

// datasetFormats 优先从实际绑定的目录修订或物理结果解析来源，兼容旧单表配置。
func (rq *request) datasetFormats(cfg engine.Config, id string) map[string]string {
	if rq == nil || rq.tenant == nil {
		return nil
	}
	if id == "" && len(cfg.Datasets) > 0 {
		id = cfg.Datasets[0].DatasetID
	}
	ds, ok := datasetByID(cfg, id)
	if !ok {
		ds.TableID = cfg.DataScope.TableID
	}
	if a := rq.tenant.Datasets[ds.TableID]; a != nil {
		return rq.tenant.apiFormats(a.Table.SourceID)
	}
	if r, ok := rq.tenant.ResultRegistrations[ds.TableID]; ok {
		return rq.tenant.apiFormats(r.Table.SourceID)
	}
	return rq.tenant.apiFormats(ds.SourceID)
}

// checkAPIValue 让保存的默认值、入参过滤和临时试算在发起请求前通过同一格式校验。
func (t *tenantState) checkAPIValue(source, path string, value any, field string) error {
	format := t.apiFormats(source)[path]
	switch value.(type) {
	case string, bool, json.Number, float64:
	case []any:
		if format != "array" && format != "json" && format != "repeat" {
			return invalid("请先将该接口入参设为数组、JSON 或重复参数", field)
		}
	case map[string]any:
		if format != "json" {
			return invalid("请先将该接口入参设为 JSON", field)
		}
	default:
		return invalid("接口入参值无效", field)
	}
	if _, err := apiconnection.QueryValue(format, value); err != nil {
		return invalid(err.Error(), field)
	}
	return nil
}
