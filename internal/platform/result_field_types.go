package platform

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// resultFieldTypeInput is one requested type change on a registered field.
type resultFieldTypeInput struct {
	FieldID string `json:"fieldId"`
	Type    string `json:"type"`
}

// registrableAPITypes are the scalar types the interface reader can convert.
var registrableAPITypes = []string{"string", "integer", "decimal", "boolean", "date", "timestamp"}

// updateResultFieldTypes lets an administrator correct the types automatic
// registration inferred for an interface result table. The change is checked
// against the complete live result before it is saved: every authorized row
// must read under the new types, so a wrong correction fails here rather than
// in a later preview or service call. A changed field loses its enumeration
// and, unless it stays text, its sample values, since both were typed values.
// The response lists the analysis units that use the table, because their
// published rules that rely on a changed field must be republished.
// Database result tables keep the types their database declares.
func (s *Server) updateResultFieldTypes(rq *request, entry resultRegistration) (any, int, error) {
	var input struct {
		MetadataRevision int                    `json:"metadataRevision"`
		Fields           []resultFieldTypeInput `json:"fields"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	if entry.API == nil {
		return nil, 0, badConfig("/fields", "数据库结果表的字段类型由数据库定义，不能在此修改")
	}
	if input.MetadataRevision != entry.Table.MetadataRevision {
		return nil, 0, issue(409, "VERSION_CONFLICT", "结果表登记已被更新，请刷新后重试", "/metadataRevision")
	}
	if len(input.Fields) == 0 || len(input.Fields) > len(entry.Table.Fields) {
		return nil, 0, invalid("请至少修改一个字段的类型", "/fields")
	}
	table := entry.Table
	table.Fields = slices.Clone(entry.Table.Fields)
	changed := map[string]string{}
	for i, change := range input.Fields {
		index := slices.IndexFunc(table.Fields, func(f engine.Field) bool { return f.ID == change.FieldID })
		path := "/fields/" + strconv.Itoa(i)
		if index < 0 || changed[change.FieldID] != "" {
			return nil, 0, invalid("请选择已登记且不重复的字段", path+"/fieldId")
		}
		if !slices.Contains(registrableAPITypes, change.Type) {
			return nil, 0, invalid("字段类型须为文本、整数、小数、布尔、日期或时间戳", path+"/type")
		}
		field := &table.Fields[index]
		if field.ID == table.OrganizationFieldID && change.Type != "string" {
			return nil, 0, badConfig(path+"/type", "组织字段须保持文本类型")
		}
		changed[field.ID] = change.Type
		if field.Type != change.Type {
			field.Type, field.Enum = change.Type, nil
		}
	}
	if slices.EqualFunc(table.Fields, entry.Table.Fields, func(a, b engine.Field) bool { return a.Type == b.Type }) {
		return s.resultRegistrationView(rq.tenant, entry), http.StatusOK, nil
	}
	settings, credentials, err := s.apiResultSettings(rq, table.SourceID)
	if err != nil {
		return nil, 0, err
	}
	ctx, cancel := context.WithTimeout(rq.r.Context(), apiResultTimeout)
	defer cancel()
	if err := s.checkAPIResultRows(ctx, table, entry.Organizations, settings, credentials, *entry.API); err != nil {
		return nil, 0, fieldTypeValidationError(ctx, table, err)
	}
	table.MetadataRevision++
	entry.Table = table
	// Keep the stored relation description in step with the field types.
	entry.Relation.Columns = slices.Clone(entry.Relation.Columns)
	for i, column := range entry.Relation.Columns {
		for _, field := range table.Fields {
			if field.ColumnName == column.Name {
				entry.Relation.Columns[i] = dbconnection.ResultColumn{Name: column.Name, Type: field.Type, Nullable: column.Nullable}
			}
		}
	}
	for _, field := range table.Fields {
		if field.Type != "string" && entry.SampleValues[field.ID] != nil {
			// Copy before deleting so the stored registration is not changed in place.
			entry.SampleValues = maps.Clone(entry.SampleValues)
			delete(entry.SampleValues, field.ID)
		}
	}
	rq.tenant.ResultRegistrations[table.ID] = entry
	rq.audit("resultTable.update", table.ID)
	view := s.resultRegistrationView(rq.tenant, entry)
	if codes := sceneReferencesToTable(rq.tenant.Resources["scenes"], table.ID); len(codes) > 0 {
		view["affectedSceneCodes"] = codes
	}
	return view, http.StatusOK, nil
}

// fieldTypeValidationError names the field whose live values do not read
// under the requested type. Only administrators reach this path, so the
// registered column name may be shown. Other failures (rule errors, an
// unreachable interface) keep their usual mapping.
func fieldTypeValidationError(ctx context.Context, table engine.Table, err error) error {
	var mismatch *apiRowMismatch
	if errors.As(err, &mismatch) && mismatch.column != "" {
		for _, field := range table.Fields {
			if field.ColumnName == mismatch.column {
				return badConfig("/fields", "接口第 "+strconv.Itoa(mismatch.row)+" 条授权记录的字段「"+field.ColumnName+"」"+mismatch.reason+
					"，无法按「"+fieldTypeLabel(field.Type)+"」读取，请改回原类型或改为文本")
			}
		}
	}
	var ruleError *engine.Error
	if errors.As(err, &ruleError) {
		return err
	}
	return resultSourceError(ctx, err)
}

// fieldTypeLabel is the business name of a registered field type.
func fieldTypeLabel(kind string) string {
	switch kind {
	case "string":
		return "文本"
	case "integer":
		return "整数"
	case "decimal":
		return "小数"
	case "boolean":
		return "布尔"
	case "date":
		return "日期"
	case "timestamp":
		return "时间戳"
	}
	return kind
}
