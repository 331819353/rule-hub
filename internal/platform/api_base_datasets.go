package platform

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// migrateAPIBaseDatasets 在现有迁移事务内锁定工作区。仅使用已经登记的字段，不请求上游或读取凭据。
// 迁移标记避免用户删除的定义在每次启动时重新出现。停用、未识别的连接在启用或同步时再补齐。
func migrateAPIBaseDatasets(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, "SELECT state FROM rulehub_tenants WHERE NOT (state ? 'apiBasePolicy') FOR UPDATE")
	if err != nil {
		return err
	}
	scopes, err := pgx.CollectRows(rows, pgx.RowTo[tenantState])
	if err != nil {
		return err
	}
	for i := range scopes {
		t := &scopes[i]
		rq := &request{tenant: t, id: "migration-api-base", account: session{user: "system"}}
		for _, id := range slices.Sorted(maps.Keys(t.ResultRegistrations)) {
			if _, err := (&Server{}).ensureAPIBase(rq, id); err != nil {
				// 单个来源权限不足或结构异常不应阻塞整个工作区启动。来源详情可重试同步。
				rq.audit("dataset.autoPending", id)
			}
		}
		t.APIBasePolicy = 1
		if err := (store{}).save(ctx, tx, t); err != nil {
			return err
		}
	}
	return nil
}

// apiBases 按物理登记标识去重，同一连接中不同的记录数组互不影响。保留人工定义和历史修订。
func (t *tenantState) apiBases(parent string) []*businessAsset {
	var items []*businessAsset
	for _, a := range t.Datasets {
		if a.Kind == "base" && a.Parent == parent {
			items = append(items, a)
		}
	}
	return items
}

// ensureAPIBase 在持有工作区写锁时为每个可读的接口结果补一份目录定义。沿用来源负责人
// 的实际授权、字段筛选、命名和依赖校验，管理员代为同步时也不会取得资产所有权。
func (s *Server) ensureAPIBase(rq *request, parent string) (string, error) {
	t := rq.tenant
	entry := t.ResultRegistrations[parent]
	source := t.Sources[entry.Table.SourceID]
	if entry.API == nil || source.API == nil || source.Disabled || source.API.AuthType == "haier_iam" ||
		entry.PendingRefresh || len(entry.Table.Fields) == 0 || len(t.apiBases(parent)) != 0 {
		return "", nil
	}
	owner := source.OwnerID
	if owner == "" {
		return "", invalid("请先为接口指定负责人", "/ownerId")
	}
	asOwner := &request{tenant: t, ownerMode: true, account: session{user: owner}}
	spec, err := s.datasetDraft(asOwner, parent)
	if err != nil {
		return "", err
	}
	a, err := s.newBusinessAsset(asOwner, spec, "")
	if err != nil {
		return "", err
	}
	a.AutoBase = true
	rq.audit("dataset.autoCreate", a.Code)
	return a.Table.ID, nil
}

// ensureSourceBases 在测试、启用和同步时复用同一补建逻辑，处理已有物理登记但尚无目录定义的连接。
func (s *Server) ensureSourceBases(rq *request, sourceID string) error {
	for _, id := range s.sourceRegisteredTableIDs(rq.tenant, sourceID) {
		if _, err := s.ensureAPIBase(rq, id); err != nil {
			return err
		}
	}
	return nil
}

// apiBaseIDs 只返回当前账号可见的最新基础修订供来源详情跳转，不泄露其他人的受限定义。
func (t *tenantState) apiBaseIDs(rq *request, parent string, grants map[string]grant) []string {
	latest := map[string]int{}
	for _, a := range t.Datasets {
		latest[a.Code] = max(latest[a.Code], a.Revision)
	}
	var ids []string
	for _, a := range t.apiBases(parent) {
		_, visible := grants[a.Table.ID]
		if a.Revision == latest[a.Code] && (visible || rq.owns(a.Owner) || rq.admin()) {
			ids = append(ids, a.Table.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// apiResultKey 统一点路径的可选根前缀。不同取数地址的同名数组仍是独立结果。
func apiResultKey(path, records string) [2]string {
	return [2]string{path, strings.TrimPrefix(records, "$.")}
}

// addAPIRecords 在同一授权请求上登记另一组记录，复用原有读数、推断、类型核验和分页限制。
// 只接受记录路径，禁止通过这个入口更换地址、凭据或请求体。
func (s *Server) addAPIRecords(rq *request, source sourceRegistration, records, name string) error {
	if !rq.canManageSource(source) || sourceWritePermission(rq) != nil {
		return denied()
	}
	records = strings.TrimSpace(records)
	if records == "" || records == "$" {
		return invalid("请填写响应对象内另一组记录的路径，例如 data.items", "/recordsPath")
	}
	ids := s.sourceRegisteredTableIDs(rq.tenant, source.ID)
	if len(ids) == 0 {
		return invalid("请先同步接口的主记录路径", "/recordsPath")
	}
	for _, id := range ids {
		ep := rq.tenant.ResultRegistrations[id].API
		if ep != nil && apiResultKey(ep.Path, ep.RecordsPath) == apiResultKey(source.API.Options.ResultPath, records) {
			return issue(409, "DUPLICATE_CODE", "该记录路径已登记，请直接查看数据集", "/recordsPath")
		}
	}
	if strings.TrimSpace(name) == "" {
		name = records[strings.LastIndexByte(records, '.')+1:]
	}
	name, err := sourceName(name)
	if err != nil {
		return err
	}
	view, _, err := s.discoverAndRegister(rq, source.ID, name, "", nil, records)
	if err != nil {
		return err
	}
	id := view.(body)["tableId"].(string)
	entry := rq.tenant.ResultRegistrations[id]
	entry.FollowsSource, entry.AdditionalRecords = true, true
	rq.tenant.ResultRegistrations[id] = entry
	return nil
}

// compatibleAPIAssets 只记录同步前仍然有效、且确实依赖这次登记的定义。仅追加列时旧投影仍然
// 完整，保留引用及历史字段范围。更换取数路径、分页或失效过的定义仍需人工核对。
func (t *tenantState) compatibleAPIAssets(parents map[string]bool) []*businessAsset {
	var assets []*businessAsset
	if len(parents) == 0 {
		return nil
	}
	for id, a := range t.Datasets {
		roots, err := t.assetRoots(id)
		if err == nil && slices.ContainsFunc(roots, func(root string) bool { return parents[root] }) && !t.assetBinding(a).Disabled {
			assets = append(assets, a)
		}
	}
	return assets
}

// refreshAPIAssets 仅更新兼容结构的依赖摘要。仍由系统维护的基础集在增加可见列时生成同编码的新修订，
// 旧修订保持字段和标识不变。人工编辑过的最新修订不会被自动扩列或覆盖。
func (s *Server) refreshAPIAssets(rq *request, assets []*businessAsset) error {
	t := rq.tenant
	for _, a := range assets {
		a.SourceDigest = t.assetSourceDigest(a.Table.ID)
		if !a.AutoBase {
			continue
		}
		latest := true
		for _, other := range t.Datasets {
			if other.Code == a.Code && other.Revision > a.Revision {
				latest = false
				break
			}
		}
		if !latest || len(t.ResultRegistrations[a.Parent].Table.Fields) <= len(a.Fields) {
			continue
		}
		owner := &request{tenant: t, ownerMode: true, account: session{user: a.Owner}}
		if _, allowed := owner.userDataGrants()[a.Table.ID]; !allowed {
			continue
		}
		spec, err := s.datasetDraft(owner, a.Parent)
		if err != nil {
			return err
		}
		if len(spec.Fields) <= len(a.Fields) {
			continue
		}
		spec.Code, spec.Name = a.Code, a.Name
		next, err := s.newBusinessAsset(owner, spec, a.Table.ID)
		if err != nil {
			return err
		}
		next.AutoBase = true
		rq.audit("dataset.autoRevise", a.Code)
	}
	return nil
}

// detachUnusedAPIBases 只在明确移除登记、删除来源或更换地址的事务内调用。自动生成且没有
// 下游的定义随来源移除。人工修订、已移交的定义及任何被引用的修订保留，交给现有依赖检查拦截。
func (rq *request) detachUnusedAPIBases(parent string) {
	t := rq.tenant
	entry := t.ResultRegistrations[parent]
	if entry.API == nil {
		return
	}
	owner := t.Sources[entry.Table.SourceID].OwnerID
	for _, a := range t.apiBases(parent) {
		if !a.AutoBase || a.Owner != owner || len(t.assetChildren(a.Table.ID)) != 0 {
			continue
		}
		delete(t.Datasets, a.Table.ID)
		rq.audit("dataset.delete", a.Code)
	}
}
