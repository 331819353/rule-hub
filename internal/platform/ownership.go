package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"rulehub/internal/engine"
)

const defaultContentScope = "tenant_support_a"

func accountCapabilities(admin bool) []string {
	caps := []string{"source.read", "source.create", "source.test", "resultTable.manage", "parameter.manage",
		"scene.read", "scene.create", "topic.read", "topic.create"}
	if !admin {
		return caps
	}
	caps = append(caps, "apiKey.manage", "user.read", "user.edit", "content.transfer", "callLog.read", "audit.read", "source.edit", "source.delete",
		"caller.read", "caller.create", "caller.delete", "caller.grant", "caller.issueToken", "caller.revokeToken")
	for _, resource := range []string{"scene", "topic", "ruleService", "conclusionService", "dataService"} {
		for _, action := range []string{"read", "create", "edit", "publish", "restore", "retire", "enable", "disable", "delete"} {
			caps = append(caps, resource+"."+action)
		}
	}
	return caps
}

func (rq *request) owns(owner string) bool {
	return owner != "" && owner == rq.account.user
}

func (rq *request) canOpenScope(t *tenantState) bool {
	if rq.admin() || t.ID == defaultContentScope || memberRole(t, rq.account.user) != "" {
		return true
	}
	for _, items := range t.Resources {
		for _, item := range items {
			if item.DeletedAt == nil && rq.owns(item.OwnerID) {
				return true
			}
		}
	}
	for _, source := range t.Sources {
		if rq.owns(source.OwnerID) {
			return true
		}
	}
	for _, parameter := range t.ParameterAssets {
		if rq.owns(parameter.OwnerID) {
			return true
		}
	}
	return len(t.MemberGrants[rq.account.user]) != 0
}

func (rq *request) canManageObject(kind string, o *object) bool {
	return rq.admin() || rq.ownerMode && !isService(kind) && rq.objectAccess(o) == "edit"
}

func (rq *request) canManageSource(source sourceRegistration) bool {
	return rq.admin() || rq.ownerMode && rq.owns(source.OwnerID)
}

// Table access uses the approved row ranges already registered for each source.
// Source ownership does not modify existing member grants or caller grants.
func (rq *request) userDataGrants() map[string]grant {
	return rq.dataGrantsFor(rq.account.user, rq.admin())
}

func (rq *request) dataGrantsFor(user string, admin bool) map[string]grant {
	existing := rq.tenant.MemberGrants[user]
	if !rq.ownerMode {
		return rq.tenant.assetGrants(existing)
	}
	grants := make(map[string]grant, len(existing))
	for id, access := range existing {
		if !access.Revoked {
			grants[id] = access
		}
	}
	for id, entry := range rq.tenant.ResultRegistrations {
		source, ok := rq.tenant.Sources[entry.Table.SourceID]
		if _, assigned := existing[id]; assigned || !ok || source.Disabled {
			continue
		}
		fields := make([]string, 0, len(entry.Table.Fields))
		for _, field := range entry.Table.Fields {
			fields = append(fields, field.ID)
		}
		grants[id] = grant{Organizations: entry.Organizations, Usable: fields, Readable: fields}
	}
	return rq.tenant.assetGrants(grants)
}

func (rq *request) referencesOwnedTopic(ref reference) bool {
	for _, topic := range rq.tenant.Resources["topics"] {
		if topic.DeletedAt != nil || !rq.owns(topic.OwnerID) {
			continue
		}
		matches := func(raw json.RawMessage) bool {
			return slices.ContainsFunc(references("topics", raw), func(dependency reference) bool {
				if dependency.Kind != ref.Kind || dependency.Code != ref.Code {
					return false
				}
				snapshot := dependency.storedSnapshot(rq.tenant)
				return snapshot != nil && snapshot == ref.storedSnapshot(rq.tenant)
			})
		}
		if matches(topic.Config) {
			return true
		}
		for _, version := range topic.Versions {
			if !version.Retired && matches(version.Config) {
				return true
			}
		}
	}
	return false
}

func (rq *request) linkedParameterIDs() map[string]bool {
	ids := map[string]bool{}
	scanUnit := func(raw json.RawMessage) {
		config, err := engine.DecodeConfig(raw)
		if err == nil {
			for _, binding := range config.UnifiedParameterBindings {
				ids[binding.ParameterID] = true
			}
			for _, dataset := range config.Datasets {
				for _, id := range dataset.APIParameterIDs() {
					ids[id] = true
				}
			}
		}
	}
	for _, unit := range rq.tenant.Resources["scenes"] {
		if unit.DeletedAt == nil && rq.owns(unit.OwnerID) {
			scanUnit(unit.Config)
		}
	}
	for _, topic := range rq.tenant.Resources["topics"] {
		if topic.DeletedAt != nil || !rq.owns(topic.OwnerID) {
			continue
		}
		for _, ref := range references("topics", topic.Config) {
			if snapshot := ref.snapshot(rq.tenant); snapshot != nil {
				scanUnit(snapshot.Config)
				for id := range rq.tenant.versionChainParameters(snapshot) {
					ids[id] = true
				}
			}
		}
	}
	return ids
}

func (s *Server) topicUnitVersions(rq *request, topic *object) body {
	items := []body{}
	seen := map[reference]bool{}
	for _, dependency := range references("topics", topic.Config) {
		version := dependency.storedSnapshot(rq.tenant)
		if version == nil || !rq.canAccessReference(dependency) {
			continue
		}
		key := reference{Kind: dependency.Kind, Code: dependency.Code, Version: version.Version}
		if seen[key] {
			continue
		}
		seen[key] = true
		unit := rq.tenant.Resources[key.Kind][key.Code]
		view := versionView(unit, version)
		if key.Kind == "scenes" {
			view["chain"] = unit.chainStateView()
		}
		effective := key.snapshot(rq.tenant)
		if effective == nil {
			continue
		}
		config, err := engine.DecodeConfig(effective.Config)
		if err != nil || !s.sceneConfigAccess(rq, config, false) {
			continue
		}
		view["config"] = effective.Config
		if params := rq.tenant.versionChainParameters(effective); len(params) > 0 {
			view["chainParameters"] = params
		}
		view["kind"] = key.Kind
		items = append(items, view)
	}
	return listing(items)
}

func migrateContentOwnership(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT state FROM rulehub_tenants WHERE NOT (state ? 'ownershipPolicy') FOR UPDATE`)
	if err != nil {
		return err
	}
	scopes, err := pgx.CollectRows(rows, pgx.RowTo[tenantState])
	if err != nil {
		return err
	}
	for i := range scopes {
		scope := &scopes[i]
		scope.assignLegacyOwners()
		if err := (store{}).save(ctx, tx, scope); err != nil {
			return err
		}
	}
	return nil
}

func (t *tenantState) assignLegacyOwners() {
	creators := map[[2]string]string{}
	for _, event := range t.Audit {
		kind, action, found := strings.Cut(event.Action, ".")
		key := [2]string{kind, event.Object}
		if found && action == "create" && event.Actor != "" && creators[key] == "" {
			creators[key] = event.Actor
		}
	}
	creator := func(kind, code string) string {
		if user := creators[[2]string{kind, code}]; user != "" {
			return user
		}
		if len(t.Members) == 1 {
			for user := range t.Members {
				return user
			}
		}
		return localAdminUserID
	}
	for kind, items := range t.Resources {
		for code, o := range items {
			if o.OwnerID == "" {
				o.OwnerID = creator(objectTypes[kind], code)
			}
		}
	}
	for id, source := range t.Sources {
		if source.OwnerID == "" {
			source.OwnerID = creator("source", id)
			t.Sources[id] = source
		}
	}
	for id, parameter := range t.ParameterAssets {
		if parameter.OwnerID == "" {
			parameter.OwnerID = creator("parameter_asset", id)
			t.ParameterAssets[id] = parameter
		}
	}
	t.OwnershipPolicy = 1
}

func (s *Server) contentCatalog(rq *request, kind string) (any, int, error) {
	if !slices.Contains([]string{"scenes", "topics", "sources", "datasets", "parameter-assets", "result-table-registrations",
		"conclusion-services", "callers", "versions", "chains", "chain-runs", "call-logs", "audit-logs"}, kind) {
		return nil, 0, missing()
	}
	if (isService(kind) || slices.Contains([]string{"callers", "call-logs", "audit-logs"}, kind)) && !rq.admin() {
		return nil, 0, denied()
	}
	ctx := rq.r.Context()
	tx, err := s.store.db.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, "SELECT state FROM rulehub_tenants ORDER BY tenant_id")
	if err != nil {
		return nil, 0, err
	}
	scopes, err := pgx.CollectRows(rows, pgx.RowTo[tenantState])
	if err != nil {
		return nil, 0, err
	}
	items := []body{}
	for i := range scopes {
		scope := &scopes[i]
		if !rq.canOpenScope(scope) {
			continue
		}
		view := *rq
		view.tenant, view.tx = scope, tx
		result, _, err := s.tenantRequest(&view, []string{kind})
		if err != nil {
			return nil, 0, err
		}
		raw, err := json.Marshal(result.(body)["items"])
		if err != nil {
			return nil, 0, err
		}
		var entries []body
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&entries); err != nil {
			return nil, 0, err
		}
		for _, entry := range entries {
			if kind == "sources" && scope.ID != defaultContentScope && rq.admin() {
				id, _ := entry["sourceId"].(string)
				if _, saved := scope.Sources[id]; !saved {
					continue
				}
			}
			// 目录只为当前账号可见的主题、单元与数据集标注服务状态。调用方及授权管理仍限管理员。
			code, _ := entry["code"].(string)
			if asset, ok := entry["asset"].(map[string]any); ok {
				code, _ = asset["code"].(string)
			}
			if subject := resourceSubject(kind, code); subject != "" {
				rq.catalogSubject(scope, subject, entry)
			}
			entry["scope"] = scope.ID
			items = append(items, entry)
		}
	}
	for _, field := range []string{"publishedAt", "calledAt", "at"} {
		if len(items) != 0 && items[0][field] != nil {
			slices.SortStableFunc(items, func(a, b body) int {
				left, _ := a[field].(string)
				right, _ := b[field].(string)
				from, errLeft := time.Parse(time.RFC3339Nano, left)
				to, errRight := time.Parse(time.RFC3339Nano, right)
				if errLeft == nil && errRight == nil {
					return to.Compare(from)
				}
				return strings.Compare(right, left)
			})
			break
		}
	}
	return listing(items), http.StatusOK, nil
}

func (s *Server) transferContent(rq *request, parts []string) (any, int, error) {
	if !rq.admin() {
		return nil, 0, denied()
	}
	if len(parts) != 3 || rq.r.Method != http.MethodPut {
		return nil, 0, missing()
	}
	var input struct {
		OwnerID string `json:"ownerId"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	if err := s.activeUser(rq, input.OwnerID); err != nil {
		return nil, 0, err
	}
	kind, code := parts[1], parts[2]
	switch kind {
	case "sources":
		source, exists := rq.tenant.Sources[code]
		if !exists {
			return nil, 0, missing()
		}
		source.OwnerID = input.OwnerID
		rq.tenant.Sources[code] = source
	case "datasets":
		// 同一编码的全部历史修订一同移交。新负责人不能因此获得上游的数据读取授权。
		a := rq.tenant.Datasets[code]
		if a == nil {
			return nil, 0, missing()
		}
		access := rq.dataGrantsFor(input.OwnerID, false)
		for id, version := range rq.tenant.Datasets {
			if version.Code == a.Code {
				if _, ok := access[id]; !ok {
					return nil, 0, badConfig("/ownerId", "新负责人缺少上游字段权限")
				}
				version.Owner = input.OwnerID
			}
		}
	case "parameter-assets":
		parameter, exists := rq.tenant.ParameterAssets[code]
		if !exists {
			return nil, 0, missing()
		}
		parameter.OwnerID = input.OwnerID
		rq.tenant.ParameterAssets[code] = parameter
	case "scenes", "topics":
		o := rq.tenant.Resources[kind][code]
		if o == nil || o.DeletedAt != nil {
			return nil, 0, missing()
		}
		if o.OwnerID != input.OwnerID {
			rq.transferInputGrants(kind, o, input.OwnerID)
			o.OwnerID = input.OwnerID
			if kind == "topics" {
				for _, outputKind := range managedTopicOutputKinds {
					if output := rq.tenant.Resources[outputKind][code]; output != nil && output.ManagedTopic == code {
						output.OwnerID = input.OwnerID
					}
				}
			}
		}
	default:
		return nil, 0, missing()
	}
	// 单独对外的单元与数据集，受管服务随负责人一同移交。
	subject := code
	if a := rq.tenant.Datasets[code]; kind == kindDatasets && a != nil {
		subject = a.Code
	}
	if service := managedService(rq.tenant, resourceSubject(kind, subject)); service != nil {
		service.OwnerID = input.OwnerID
	}
	rq.audit(kind+".transfer", code)
	return body{"ownerId": input.OwnerID}, http.StatusOK, nil
}

func (rq *request) transferInputGrants(kind string, o *object, owner string) {
	from := rq.dataGrantsFor(o.OwnerID, false)
	if rq.tenant.MemberGrants == nil {
		rq.tenant.MemberGrants = make(map[string]map[string]grant)
	}
	to := rq.tenant.MemberGrants[owner]
	if to == nil {
		to = make(map[string]grant)
		rq.tenant.MemberGrants[owner] = to
	}
	copyTables := func(raw json.RawMessage) {
		config, err := engine.DecodeConfig(raw)
		if err == nil {
			for _, dataset := range sceneDatasets(config) {
				if access, available := from[dataset.TableID]; available {
					if _, existing := to[dataset.TableID]; !existing {
						to[dataset.TableID] = access
					}
				}
			}
		}
	}
	copyConfig := func(raw json.RawMessage) {
		if kind == "scenes" {
			copyTables(raw)
			return
		}
		for _, ref := range references("topics", raw) {
			if version := ref.snapshot(rq.tenant); version != nil {
				copyTables(version.Config)
			}
		}
	}
	copyConfig(o.Config)
	for _, version := range o.Versions {
		if !version.Retired {
			copyConfig(version.Config)
		}
	}
}
