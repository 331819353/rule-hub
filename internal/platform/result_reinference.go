package platform

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/apiconnection"
	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// reinferMaxChecks bounds the full-result checks one apply may run. Each
// failed check reverts the one field it names, so a few rounds settle all
// but pathological interfaces without repeated 90-second reads.
const reinferMaxChecks = 5

// reinferChange is one difference between the stored registration and what the
// current automatic inference reads from the interface. Kind "type" changes the
// type of a registered field; kind "added" registers a column the interface now
// returns (for example a flattened nested field) that the registration lacks;
// kind "nullable" marks a registered field as nullable because the interface now
// omits it or sends null. Nullable also accompanies a type change, so each
// column still has a single change to select.
type reinferChange struct {
	Kind       string `json:"kind"`
	ColumnName string `json:"columnName"`
	FieldID    string `json:"fieldId,omitempty"`
	Alias      string `json:"alias"`
	From       string `json:"from,omitempty"`
	To         string `json:"to"`
	Nullable   bool   `json:"nullable,omitempty"`
}

// reinferRevert records a proposed change the full result refused, and why.
type reinferRevert struct {
	ColumnName string `json:"columnName"`
	Reason     string `json:"reason"`
}

// reinferPlan is the complete proposal for one registration: field changes,
// refreshed sample values for text fields, registered columns the interface
// no longer returns, and the discovery notes shown at first registration.
type reinferPlan struct {
	MetadataRevision int                 `json:"metadataRevision"`
	Changes          []reinferChange     `json:"changes"`
	SampleValues     map[string][]string `json:"sampleValues,omitempty"`
	MissingColumns   []string            `json:"missingColumns,omitempty"`
	SkippedColumns   []reinferRevert     `json:"skippedColumns,omitempty"`
	Notes            []string            `json:"notes,omitempty"`
}

// planReinference compares a stored API registration with a fresh discovery.
// Field identities, aliases and sort keys are kept, so analysis units that bind
// the fields keep working; only types change, non-null fields are relaxed to
// nullable, and new columns are offered. Nullability is never tightened: a
// response without gaps does not prove that later responses have none. The organization field always stays text. Sample values are
// refreshed for fields that are (or will be) text, keyed by field ID for
// existing fields and by column name for added ones until they get an ID.
func planReinference(entry resultRegistration, found apiconnection.DiscoveredResult) reinferPlan {
	plan := reinferPlan{MetadataRevision: entry.Table.MetadataRevision, Changes: []reinferChange{}, Notes: discoveryNotes(found)}
	discovered := make(map[string]apiconnection.DiscoveredColumn, len(found.Columns))
	for _, column := range found.Columns {
		discovered[column.Name] = column
	}
	aliases := map[string]bool{}
	for _, field := range entry.Table.Fields {
		aliases[field.Alias] = true
		column, ok := discovered[field.ColumnName]
		if !ok {
			plan.MissingColumns = append(plan.MissingColumns, field.ColumnName)
			continue
		}
		target := column.Type
		if field.ID == entry.Table.OrganizationFieldID && target != "string" {
			plan.SkippedColumns = append(plan.SkippedColumns, reinferRevert{ColumnName: field.ColumnName, Reason: "组织字段须保持文本类型"})
			target = "string"
		}
		// 组织字段缺值的记录本就不属于任何授权范围，无须放宽。
		relax := column.Nullable && !field.Nullable && field.ID != entry.Table.OrganizationFieldID
		if target != field.Type {
			plan.Changes = append(plan.Changes, reinferChange{Kind: "type", ColumnName: field.ColumnName, FieldID: field.ID, Alias: field.Alias, From: field.Type, To: target, Nullable: relax})
		} else if relax {
			plan.Changes = append(plan.Changes, nullableChange(field))
		}
		// Samples are kept for every sampled field: applyReinference stores them
		// only for fields that end up as text, whichever changes are selected.
		if len(column.SampleValues) > 0 && field.ID != entry.Table.OrganizationFieldID {
			plan.sample(field.ID, column.SampleValues)
		}
	}
	proposed := discoveredAliases(found.Columns)
	for _, column := range found.Columns {
		if slices.ContainsFunc(entry.Table.Fields, func(f engine.Field) bool { return f.ColumnName == column.Name }) {
			continue
		}
		if len(entry.Table.Fields)+countAdded(plan.Changes) >= 128 {
			plan.SkippedColumns = append(plan.SkippedColumns, reinferRevert{ColumnName: column.Name, Reason: "已达到 128 个字段上限"})
			continue
		}
		// Keep the alias unique against every registered and proposed alias.
		alias := proposed[column.Name]
		for i := 2; aliases[alias]; i++ {
			alias = proposed[column.Name] + strconv.Itoa(i)
		}
		aliases[alias] = true
		plan.Changes = append(plan.Changes, reinferChange{Kind: "added", ColumnName: column.Name, Alias: alias, To: column.Type, Nullable: column.Nullable})
		if len(column.SampleValues) > 0 {
			plan.sample(column.Name, column.SampleValues)
		}
	}
	return plan
}

// nullableChange 只放宽可空性，类型保持登记值。
func nullableChange(field engine.Field) reinferChange {
	return reinferChange{Kind: "nullable", ColumnName: field.ColumnName, FieldID: field.ID, Alias: field.Alias, To: field.Type, Nullable: true}
}

// onlyNullable 判断本次变更是否全为放宽可空性。这类变更不影响字段类型与取值，下游数据集可继续使用。
func onlyNullable(changes []reinferChange) bool {
	return len(changes) > 0 && !slices.ContainsFunc(changes, func(c reinferChange) bool { return c.Kind != "nullable" })
}

// sample records refreshed sample values under key.
func (p *reinferPlan) sample(key string, values []string) {
	if p.SampleValues == nil {
		p.SampleValues = map[string][]string{}
	}
	p.SampleValues[key] = slices.Clone(values)
}

// countAdded counts the proposed new columns.
func countAdded(changes []reinferChange) int {
	n := 0
	for _, change := range changes {
		if change.Kind == "added" {
			n++
		}
	}
	return n
}

// applyReinference returns a copy of entry with the given changes applied. A
// type change clears the field's enumeration, which held typed values. New
// fields get IDs in the table's existing "fld_<identity>_<n>" scheme and are
// appended to the stored relation description. Text sample values are
// replaced by the fresh discovery when samples is non-nil (a nil map keeps the
// stored ones); fields that are no longer text lose theirs.
// The metadata revision is not touched here; the caller bumps it on save.
func applyReinference(entry resultRegistration, changes []reinferChange, samples map[string][]string) resultRegistration {
	table := entry.Table
	table.Fields = slices.Clone(entry.Table.Fields)
	relation := entry.Relation
	relation.Columns = slices.Clone(entry.Relation.Columns)
	identity := strings.TrimPrefix(table.ID, "tbl_local_")
	used := map[string]bool{}
	for _, field := range table.Fields {
		used[field.ID] = true
	}
	next := len(table.Fields) + 1
	addedIDs := map[string]string{}
	for _, change := range changes {
		switch change.Kind {
		case "type", "nullable":
			index := slices.IndexFunc(table.Fields, func(f engine.Field) bool { return f.ID == change.FieldID })
			if index < 0 {
				continue
			}
			if change.Kind == "type" && table.Fields[index].Type != change.To {
				table.Fields[index].Type, table.Fields[index].Enum = change.To, nil
			}
			if change.Nullable {
				table.Fields[index].Nullable = true
				for i := range relation.Columns {
					if relation.Columns[i].Name == change.ColumnName {
						relation.Columns[i].Nullable = true
					}
				}
			}
		case "added":
			id := "fld_" + identity + "_" + strconv.Itoa(next)
			for used[id] {
				next++
				id = "fld_" + identity + "_" + strconv.Itoa(next)
			}
			used[id], addedIDs[change.ColumnName] = true, id
			next++
			table.Fields = append(table.Fields, engine.Field{ID: id, Alias: change.Alias, ColumnName: change.ColumnName, Type: change.To, Nullable: change.Nullable})
			relation.Columns = append(relation.Columns, dbconnection.ResultColumn{Name: change.ColumnName, Type: change.To, Nullable: change.Nullable})
		}
	}
	// Keep the stored relation description in step with the field types.
	for i, column := range relation.Columns {
		for _, field := range table.Fields {
			if field.ColumnName == column.Name {
				relation.Columns[i].Type = field.Type
			}
		}
	}
	values := map[string][]string{}
	for _, field := range table.Fields {
		if field.Type != "string" || field.ID == table.OrganizationFieldID {
			continue
		}
		if fresh, ok := samples[field.ID]; ok {
			values[field.ID] = fresh
		} else if fresh, ok := samples[field.ColumnName]; ok && addedIDs[field.ColumnName] == field.ID {
			values[field.ID] = fresh
		} else if old, ok := entry.SampleValues[field.ID]; ok && samples == nil {
			values[field.ID] = old
		}
	}
	if len(values) == 0 {
		values = nil
	}
	entry.Table, entry.Relation, entry.SampleValues = table, relation, values
	return entry
}

// reinferResultTable reruns automatic inference on a registered interface
// result. Without apply it only reports the proposal. With apply it saves the
// selected changes (all of them when columns is omitted) after checking every
// authorized row under the new types. When the full result refuses a proposed
// type, that one change is withdrawn (a new column falls back to text) and the
// check runs again, at most reinferMaxChecks times; withdrawn changes are
// reported. Field IDs never change, so bound analysis units keep their fields,
// but rules that rely on a changed type need republishing: the response lists
// the analysis units that use the table.
func (s *Server) reinferResultTable(rq *request, entry resultRegistration) (any, int, error) {
	var input struct {
		MetadataRevision int      `json:"metadataRevision"`
		Apply            bool     `json:"apply"`
		Columns          []string `json:"columns"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	if entry.API == nil {
		return nil, 0, badConfig("/tableId", "数据库结果表的字段由数据库定义，无需重新推断")
	}
	if input.MetadataRevision != entry.Table.MetadataRevision {
		return nil, 0, issue(409, "VERSION_CONFLICT", "结果表登记已被更新，请刷新后重试", "/metadataRevision")
	}
	settings, credentials, err := s.apiResultSettings(rq, entry.Table.SourceID)
	if err != nil {
		return nil, 0, err
	}
	ctx, cancel := context.WithTimeout(rq.r.Context(), apiResultTimeout)
	defer cancel()
	found, err := s.apiTester.DiscoverResult(ctx, settings, credentials, *entry.API)
	if err != nil {
		return nil, 0, resultSourceError(ctx, err)
	}
	plan := planReinference(entry, found)
	// 预览和应用都不能使用过滤组织之前收集的原始分类取值。
	if entry.Table.OrganizationFieldID != "" {
		plan.SampleValues = nil
	}
	if !input.Apply {
		return plan, http.StatusOK, nil
	}
	changes, err := selectReinferChanges(plan.Changes, input.Columns)
	if err != nil {
		return nil, 0, err
	}
	// A non-nil map means "refresh": text fields without fresh samples lose theirs.
	samples := plan.SampleValues
	if samples == nil {
		samples = map[string][]string{}
	}
	var reverted []reinferRevert
	updated := applyReinference(entry, changes, samples)
	for attempt := 1; ; attempt++ {
		if attempt > reinferMaxChecks {
			return nil, 0, badConfig("/columns", "多个字段的推断类型与完整接口数据不符，请减少本次应用的字段后重试")
		}
		ctx, cancel := context.WithTimeout(rq.r.Context(), apiResultTimeout)
		checkErr := s.checkAPIResultRows(ctx, updated.Table, entry.Organizations, settings, credentials, *entry.API)
		if checkErr == nil {
			cancel()
			break
		}
		var mismatch *apiRowMismatch
		index := -1
		if errors.As(checkErr, &mismatch) {
			index = slices.IndexFunc(changes, func(c reinferChange) bool { return c.ColumnName == mismatch.column })
		}
		if index < 0 || changes[index].Kind == "nullable" || changes[index].To == "string" {
			// The failure is not caused by a proposed change: report it as is.
			err := fieldTypeValidationError(ctx, updated.Table, checkErr)
			cancel()
			return nil, 0, err
		}
		cancel()
		change := changes[index]
		reverted = append(reverted, reinferRevert{ColumnName: change.ColumnName,
			Reason: "接口第 " + strconv.Itoa(mismatch.row) + " 条记录" + mismatch.reason + "，无法按「" + fieldTypeLabel(change.To) + "」读取"})
		if change.Kind == "added" {
			changes[index].To = "string"
		} else if change.Nullable {
			// 只撤回类型，缺键的事实不受类型校验影响。
			changes[index].Kind, changes[index].From, changes[index].To = "nullable", "", change.From
		} else {
			changes = slices.Delete(changes, index, index+1)
		}
		updated = applyReinference(entry, changes, samples)
	}
	updated.Table.MetadataRevision++
	// 登记结构属于下游数据集的依赖摘要。仅放宽可空性时同步更新摘要，否则下游会被误判为来源已变更而停用。
	// 须在保存前选出当前仍有效的数据集，不能借此恢复因其他变更停用的数据集。
	var compatible []*businessAsset
	if onlyNullable(changes) {
		compatible = rq.tenant.compatibleAPIAssets(map[string]bool{updated.Table.ID: true})
	}
	rq.tenant.ResultRegistrations[updated.Table.ID] = updated
	rq.audit("resultTable.update", updated.Table.ID)
	if err := s.refreshAPIAssets(rq, compatible); err != nil {
		return nil, 0, err
	}
	view := s.resultRegistrationView(rq.tenant, updated)
	view["appliedChanges"] = changes
	if len(reverted) > 0 {
		view["revertedChanges"] = reverted
	}
	if codes := sceneReferencesToTable(rq.tenant.Resources["scenes"], updated.Table.ID); len(codes) > 0 {
		view["affectedSceneCodes"] = codes
	}
	return view, http.StatusOK, nil
}

// selectReinferChanges keeps the proposed changes for the chosen columns. An
// omitted list selects every change; a column outside the proposal is refused.
func selectReinferChanges(changes []reinferChange, columns []string) ([]reinferChange, error) {
	if columns == nil {
		return slices.Clone(changes), nil
	}
	selected := make([]reinferChange, 0, len(columns))
	for i, column := range columns {
		index := slices.IndexFunc(changes, func(c reinferChange) bool { return c.ColumnName == column })
		if index < 0 || slices.ContainsFunc(selected, func(c reinferChange) bool { return c.ColumnName == column }) {
			return nil, invalid("所选字段不在本次推断结果中，请重新推断后再应用", "/columns/"+strconv.Itoa(i))
		}
		selected = append(selected, changes[index])
	}
	return selected, nil
}
