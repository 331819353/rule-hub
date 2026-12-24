package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"rulehub/internal/engine"
)

type keyTopicRequest struct {
	// Kind 为 topic、unit 或 dataset，省略时为 topic。Code 是对象编码，normalize 后为对象标识。
	Kind     string          `json:"kind,omitempty"`
	Code     string          `json:"code"`
	Scope    string          `json:"scope"`
	CallerID string          `json:"callerId,omitempty"`
	Outputs  []serviceOutput `json:"outputTypes,omitempty"`
	// Versions 是授权的发行版号。省略时跟随当前生效的发行版；编辑凭据时省略表示保留原有授权。
	Versions []int `json:"versions,omitempty"`
}

// normalize 校验授权项并把编码换成对象标识，之后各处只使用标识。
func (entry *keyTopicRequest) normalize() error {
	entry.Kind = cmp.Or(entry.Kind, subjectTopic)
	if !codePattern.MatchString(entry.Scope) || !codePattern.MatchString(entry.Code) || subjectAPIs[entry.Kind] == "" {
		return invalid("授权对象的类别与编码须有效", "/topics")
	}
	entry.Code = subjectKey(entry.Kind, entry.Code)
	return nil
}

type keyBinding struct {
	CallerID    string                       `json:"callerId,omitempty"`
	Provisioned bool                         `json:"provisioned,omitempty"`
	Services    map[serviceOutput]keyService `json:"services"`
}

type keyService struct {
	Code        string `json:"code"`
	FromVersion int    `json:"fromVersion"`
	// Versions 是授权的发行版，升序。为空表示旧授权：跟随当前生效的发行版。
	Versions []int `json:"versions,omitempty"`
}

// authorizedVersion 返回未指定版本的调用应使用的发行版：当前生效的发行版已授权时用它，否则用已授权中最新的可用发行版。
// 一个都不可用时返回 0。
func (k keyService) authorizedVersion(service *object, current int) int {
	if len(k.Versions) == 0 || slices.Contains(k.Versions, current) {
		return current
	}
	for _, n := range slices.Backward(k.Versions) {
		if v := service.Versions[n]; v != nil && !v.Retired {
			return n
		}
	}
	return 0
}

// topicReleaseOptions 列出主题可供授权的发行版，从新到旧；停止对外的主题返回空列表。
func topicReleaseOptions(t *tenantState, topic *object) []body {
	items := []body{}
	if t.Status == "frozen" || topic == nil || topic.Disabled || topic.DeletedAt != nil {
		return items
	}
	service, current, _ := currentTopicService(t, topic, "conclusion-services")
	if current == nil {
		return items
	}
	for _, n := range slices.Backward(slices.Sorted(maps.Keys(service.Versions))) {
		if v := service.Versions[n]; !v.Retired && releaseOfTopic(v, topic.Code) {
			items = append(items, releaseView(t, topic.Code, service, v))
		}
	}
	return items
}

// releaseOfTopic 判断服务版本是否属于该主题。
func releaseOfTopic(v *version, topicCode string) bool {
	cfg, err := configDecode[serviceConfig](v.Config)
	return err == nil && cfg.Topic == topicCode
}

// selectReleases 校验并记录所选发行版。未选择时保持原行为，跟随当前生效的发行版。
func (b *keyBinding) selectReleases(t *tenantState, topicCode string, versions []int) error {
	if len(versions) == 0 {
		return nil
	}
	selected := slices.Sorted(slices.Values(versions))
	if len(slices.Compact(slices.Clone(selected))) != len(selected) {
		return invalid("请勿重复选择同一个发行版", "/topics/versions")
	}
	for output, svc := range b.Services {
		service := t.Resources[kindForOutput(output)][svc.Code]
		for _, n := range selected {
			if service == nil || service.Versions[n] == nil || service.Versions[n].Retired || !releaseOfTopic(service.Versions[n], topicCode) {
				return invalid("所选发行版不存在或已下线，请刷新后重新选择", "/topics/versions")
			}
		}
		svc.Versions, svc.FromVersion = selected, selected[0]
		b.Services[output] = svc
	}
	return nil
}

// sameReleases 判断编辑后的选择是否与原授权相同；省略版本表示保留原授权。
func (b keyBinding) sameReleases(versions []int) bool {
	if len(versions) == 0 {
		return true
	}
	selected := slices.Sorted(slices.Values(versions))
	for _, svc := range b.Services {
		if !slices.Equal(svc.Versions, selected) {
			return false
		}
	}
	return true
}

// When an output first becomes available to pre-account keys, pre-existing
// versions other than the active version must stay outside their history.
// Version numbers for newly published snapshots increase monotonically.
type keyServiceBaseline struct {
	First           int `json:"first"`
	ExistingThrough int `json:"existingThrough"`
}

func (cfg serviceConfig) publishedTopic(t *tenantState, service *version) *version {
	ref := cfg.topicReference()
	if ref.Version == 0 && service.Manifest != nil {
		ref.Version = service.Manifest.Current[ref.Kind+"/"+ref.Code]
		if ref.Version == 0 {
			return nil
		}
	}
	return ref.storedSnapshot(t)
}

// The tenant row stays locked across both calls, covering publish, rollback,
// disable and re-enable. A service can move between topics on publication.
func topicKeyBaselineRecorder(t *tenantState, kind string, obj *object) func() {
	topics := map[string]bool{}
	kinds := []string{kind}
	if kind == "topics" {
		topics[obj.Code] = true
		kinds = topicOutputKinds
	} else {
		add := func(raw []byte) {
			if cfg, err := configDecode[serviceConfig](raw); err == nil && cfg.Topic != "" {
				topics[cfg.Topic] = true
			}
		}
		add(obj.Config)
		if obj.CurrentVersion != nil && obj.Versions[*obj.CurrentVersion] != nil {
			add(obj.Versions[*obj.CurrentVersion].Config)
		}
	}
	return func() {
		if t.Status == "frozen" {
			return
		}
		for code := range topics {
			topic := t.subject(code)
			if topic == nil || topic.Disabled || topic.DeletedAt != nil {
				continue
			}
			for _, outputKind := range kinds {
				service, current, _ := currentTopicService(t, topic, outputKind)
				if current == nil || service.LegacyKeyHistory[code].First != 0 {
					continue
				}
				if service.LegacyKeyHistory == nil {
					service.LegacyKeyHistory = map[string]keyServiceBaseline{}
				}
				last := current.Version
				for n := range service.Versions {
					last = max(last, n)
				}
				service.LegacyKeyHistory[code] = keyServiceBaseline{First: current.Version, ExistingThrough: last}
			}
		}
	}
}

func topicServiceBindings(t *tenantState, topic *object) map[serviceOutput]keyService {
	services := map[serviceOutput]keyService{}
	if t.Status == "frozen" || topic == nil || topic.Disabled || topic.DeletedAt != nil {
		return services
	}
	for _, kind := range topicOutputKinds {
		service, release, _ := currentTopicService(t, topic, kind)
		if release != nil {
			services[availableOutputs(objectTypes[kind])[0]] = keyService{Code: service.Code, FromVersion: release.Version}
		}
	}
	return services
}

func provisionKeyCaller(rq *request, t *tenantState, topic *object, entry keyTopicRequest, name string) (keyBinding, error) {
	binding := keyBinding{Services: topicServiceBindings(t, topic), CallerID: entry.CallerID}
	if entry.Outputs != nil {
		selected := map[serviceOutput]keyService{}
		for _, output := range entry.Outputs {
			service, ok := binding.Services[output]
			if _, duplicate := selected[output]; !ok || duplicate {
				return binding, invalid("请选择已发布且不重复的输出类型", "/topics/outputTypes")
			}
			selected[output] = service
		}
		if len(selected) == 0 {
			return binding, invalid("请至少选择一种输出", "/topics/outputTypes")
		}
		binding.Services = selected
	}
	if err := binding.selectReleases(t, topic.Code, entry.Versions); err != nil {
		return binding, err
	}
	if entry.CallerID != "" {
		principal := t.Callers[entry.CallerID]
		if principal == nil || principal.Status != "active" {
			return binding, invalid("请选择当前空间中有效的服务账号", "/topics/callerId")
		}
		for output, service := range binding.Services {
			kind := kindForOutput(output)
			typ := objectTypes[kind]
			key := typ + "/" + service.Code
			versions, ok := principal.Services[key]
			if !ok || !slices.Contains(subscriptionOutputs(principal, key, typ), output) {
				return binding, invalid("服务账号未订阅所选输出", "/topics/outputTypes")
			}
			// Named accounts may carry an explicit subscription to older versions.
			// The subscription is checked again on each individual request.
			if slices.ContainsFunc(service.Versions, func(n int) bool { return len(versions) > 0 && !slices.Contains(versions, n) }) {
				return binding, invalid("服务账号未订阅所选发行版", "/topics/versions")
			}
			if len(versions) > 0 && len(service.Versions) == 0 {
				service.FromVersion = slices.Min(versions)
				binding.Services[output] = service
			}
		}
		return binding, nil
	}
	principal := &caller{ID: "caller_" + randomToken()[:16], Name: name + " · " + topic.Code, Status: "active", Services: map[string][]int{}, Outputs: map[string][]serviceOutput{}, Data: map[string]grant{}}
	for output, svc := range binding.Services {
		key := objectTypes[kindForOutput(output)] + "/" + svc.Code
		principal.Services[key] = slices.Clone(svc.Versions)
		principal.Outputs[key] = []serviceOutput{output}
	}
	view := *rq
	view.tenant, view.ownerMode = t, true
	source := view.dataGrantsFor(topic.OwnerID, false)
	ids := map[string]bool{}
	// 授权以发行版锁定的单元为准，主题的内部版本可能已增减单元。选择多个发行版时合并各自用到的数据集。
	for _, target := range binding.grantedReleases(t, topic) {
		for _, ref := range target.units {
			unit := ref.snapshot(target.view)
			if unit == nil {
				return binding, missing()
			}
			config, err := engine.DecodeConfig(unit.Config)
			if err != nil {
				return binding, err
			}
			for _, dataset := range sceneDatasets(config) {
				if _, ok := source[dataset.TableID]; ok {
					t.markAssetLineage(ids, dataset.TableID)
				}
			}
		}
	}
	for _, id := range binding.grantedTables(t, topic) {
		t.markAssetLineage(ids, id)
	}
	for id := range ids {
		if access, ok := source[id]; ok {
			principal.Data[id] = access
		}
	}
	if t.Callers == nil {
		t.Callers = map[string]*caller{}
	}
	t.Callers[principal.ID] = principal
	view.audit("caller.issueTopicKey", principal.ID)
	binding.CallerID = principal.ID
	binding.Provisioned = true
	return binding, nil
}

// grantedRelease 是一个发行版引用的分析单元，以及解析这些引用时使用的版本视图。
type grantedRelease struct {
	view  *tenantState
	units []reference
}

// grantedTables 列出授权的发行版直接提供的数据集。
func (b keyBinding) grantedTables(t *tenantState, topic *object) []string {
	var out []string
	service, current, _ := currentTopicService(t, topic, "conclusion-services")
	if service == nil {
		return out
	}
	releases := []*version{current}
	for _, n := range b.Services[outputConclusions].Versions {
		releases = append(releases, service.Versions[n])
	}
	for _, release := range releases {
		if release == nil {
			continue
		}
		if cfg, err := configDecode[serviceConfig](release.Config); err == nil && cfg.Dataset != nil {
			out = append(out, cfg.Dataset.TableID)
		}
	}
	return out
}

// grantedReleases 列出授权涉及的发行版；没有指定版本时为当前生效的发行版。没有锁定主题的旧服务使用主题当前版本。
func (b keyBinding) grantedReleases(t *tenantState, topic *object) []grantedRelease {
	service, current, _ := currentTopicService(t, topic, "conclusion-services")
	var releases []*version
	if versions := b.Services[outputConclusions].Versions; len(versions) > 0 && service != nil {
		for _, n := range versions {
			releases = append(releases, service.Versions[n])
		}
	} else {
		releases = []*version{current}
	}
	var out []grantedRelease
	for _, release := range releases {
		if release != nil {
			if cfg, err := configDecode[serviceConfig](release.Config); err == nil && len(cfg.LockedTopic) > 0 {
				locked := *t
				locked.release = release.Manifest
				out = append(out, grantedRelease{&locked, references("topics", cfg.LockedTopic)})
				continue
			}
		}
		// 主题下线或服务停用后没有当前版本，不授予任何单元，而不是以空指针中断请求。
		if current := subjectReference(topic.Code, 0).storedSnapshot(t); current != nil {
			out = append(out, grantedRelease{t, references("topics", current.Config)})
		}
	}
	return out
}

func callerHasTokens(t *tenantState, callerID string) bool {
	for _, token := range t.Tokens {
		if token != nil && token.CallerID == callerID {
			return true
		}
	}
	return false
}

// revokeKeyCallers removes machine callers provisioned specifically for key
// from tenant t so revoking an API key releases topic deletion dependencies.
func revokeKeyCallers(t *tenantState, key apiKey) bool {
	changed := false
	for topicCode, binding := range key.Bindings {
		if key.Topics[topicCode] != t.ID || binding.CallerID == "" {
			continue
		}
		c := t.Callers[binding.CallerID]
		if c == nil {
			continue
		}
		if binding.Provisioned || (!callerHasTokens(t, binding.CallerID) && c.Name == key.Name+" · "+topicCode) {
			delete(t.Callers, binding.CallerID)
			changed = true
		}
	}
	return changed
}

func kindForOutput(output serviceOutput) string {
	if output == outputConclusions {
		return "conclusion-services"
	}
	return ""
}

// Keys issued before machine accounts existed retain the owner's live data
// grants. Record their current release floors once so existing cursors survive
// a subsequent publication without opening versions predating the upgrade.
func migrateKeyBindings(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, "SELECT "+apiKeyColumns+" FROM rulehub_api_keys WHERE bindings IS NULL AND revoked_at IS NULL FOR UPDATE")
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (apiKey, error) { return scanAPIKey(row) })
	if err != nil {
		return err
	}
	for _, key := range keys {
		bindings := map[string]keyBinding{}
		for topicCode, scope := range key.Topics {
			t, err := (store{}).load(ctx, tx, scope, true)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			bindings[topicCode] = keyBinding{Services: topicServiceBindings(t, t.subject(topicCode))}
		}
		if _, err := tx.Exec(ctx, "UPDATE rulehub_api_keys SET bindings=$2 WHERE key_id=$1", key.ID, bindings); err != nil {
			return err
		}
	}
	return nil
}

func (k apiKey) access(rq *request, t *tenantState, topicCode, kind string, versionNumber int) (*caller, *object, *version, serviceConfig, error) {
	var empty serviceConfig
	if k.Topics[topicCode] != t.ID {
		return nil, nil, nil, empty, denied()
	}
	topic := t.subject(topicCode)
	if t.Status == "frozen" || topic == nil || topic.Disabled || subjectReference(topicCode, 0).storedSnapshot(t) == nil {
		return nil, nil, nil, empty, missing()
	}
	typ := objectTypes[kind]
	outputs := availableOutputs(typ)
	if len(outputs) == 0 {
		return nil, nil, nil, empty, missing()
	}
	output := outputs[0]
	binding := k.Bindings[topicCode]
	sub, subscribed := binding.Services[output]
	legacy := binding.CallerID == ""
	if !legacy && !subscribed {
		return nil, nil, nil, empty, issue(http.StatusForbidden, "OUTPUT_NOT_SUBSCRIBED", "凭据未订阅此输出", "")
	}
	service, release, cfg := currentTopicService(t, topic, kind)
	currentService, currentRelease := service, release
	migrated := sub
	if legacy && (!subscribed || service != nil && sub.Code != service.Code) {
		if release == nil {
			return nil, nil, nil, empty, missing()
		}
		sub.Code = service.Code
	}
	if versionNumber == 0 {
		if release == nil || service.Code != sub.Code {
			return nil, nil, nil, empty, missing()
		}
		// 凭据只授权了部分发行版时，未指定版本的调用使用已授权的发行版，不随新发布自动切换。
		versionNumber = sub.authorizedVersion(service, release.Version)
	}
	if versionNumber == 0 {
		return nil, nil, nil, empty, denied()
	}
	if release == nil || versionNumber != release.Version || service.Code != sub.Code {
		service = t.Resources[kind][sub.Code]
		if service == nil || service.Disabled || service.CurrentVersion == nil || service.ManagedTopic != "" && service.ManagedTopic != topicCode {
			return nil, nil, nil, empty, missing()
		}
		release = (reference{kind, service.Code, versionNumber}).storedSnapshot(t)
		if release == nil {
			return nil, nil, nil, empty, missing()
		}
		var err error
		cfg, err = configDecode[serviceConfig](release.Config)
		if err != nil {
			return nil, nil, nil, empty, err
		}
		if cfg.Topic != topicCode || cfg.publishedTopic(t, release) == nil {
			return nil, nil, nil, empty, missing()
		}
	}
	if legacy {
		baseline := service.LegacyKeyHistory[topicCode]
		// Before the first subsequent state change, the active version may
		// only exist in the original migration snapshot or the live pointer.
		allowed := subscribed && migrated.Code == service.Code && versionNumber == migrated.FromVersion
		if baseline.First > 0 {
			allowed = allowed || versionNumber == baseline.First || versionNumber > baseline.ExistingThrough
		} else {
			allowed = allowed || currentService == service && currentRelease == release
		}
		if !allowed {
			return nil, nil, nil, empty, denied()
		}
	} else if versionNumber < sub.FromVersion || len(sub.Versions) > 0 && !slices.Contains(sub.Versions, versionNumber) {
		return nil, nil, nil, empty, denied()
	}
	serviceKey := typ + "/" + service.Code
	var data map[string]grant
	if !legacy {
		principal := t.Callers[binding.CallerID]
		if principal == nil || principal.Status != "active" {
			return nil, nil, nil, empty, denied()
		}
		allowed, ok := principal.Services[serviceKey]
		if !ok || len(allowed) > 0 && !slices.Contains(allowed, versionNumber) {
			return nil, nil, nil, empty, denied()
		}
		if err := requireOutputs(principal, serviceKey, typ, output); err != nil {
			return nil, nil, nil, empty, err
		}
		data = principal.Data
		if binding.Provisioned {
			view := *rq
			view.tenant, view.ownerMode = t, true
			live := view.dataGrantsFor(topic.OwnerID, true)
			merged := make(map[string]grant, len(live)+len(principal.Data))
			maps.Copy(merged, live)
			for tableID, g := range principal.Data {
				merged[tableID] = g
			}
			data = merged
		}
	} else {
		view := *rq
		view.tenant, view.ownerMode = t, true
		data = view.dataGrantsFor(topic.OwnerID, false)
	}
	// 派生授权跟随目录出现和消失，仅保留此服务版本所需的部分，避免其他人建集打断执行或关闭历史回放。
	if len(t.Datasets) != 0 {
		var err error
		data, err = t.serviceAssetGrants(kind, release, data)
		if err != nil {
			return nil, nil, nil, empty, err
		}
	}
	// Page tokens stay bound to the particular credential, even across rotation.
	return &caller{ID: k.ID, Status: "active", Services: map[string][]int{serviceKey: {versionNumber}}, Outputs: map[string][]serviceOutput{serviceKey: {output}}, Data: data}, service, release, cfg, nil
}

// serviceAssetGrants 按发布时固定的单元版本筛选派生授权，保留原有物理来源及其字段和行限制。
// 旧服务没有清单时按同一套发布逻辑解析引用。仅过滤副本，绝不修改机器账号或放大原有授权。
func (t *tenantState) serviceAssetGrants(kind string, release *version, grants map[string]grant) (map[string]grant, error) {
	manifest := release.Manifest
	if manifest == nil {
		var err error
		manifest, err = buildReleaseManifest(t, references(kind, release.Config))
		if err != nil {
			return nil, err
		}
	}
	ids := map[string]bool{}
	for _, dep := range manifest.Dependencies {
		if dep.Kind == kindDatasets {
			if a := t.datasetRevision(dep.Code, dep.Version); a != nil {
				t.markAssetLineage(ids, a.Table.ID)
			}
			continue
		}
		if dep.Kind != "scenes" {
			continue
		}
		unit := dep.storedSnapshot(t)
		if unit == nil {
			return nil, issue(409, "RELEASE_DEPENDENCY_UNAVAILABLE", "发布清单中的分析单元已不可用", "")
		}
		cfg, err := engine.DecodeConfig(unit.Config)
		if err != nil {
			return nil, err
		}
		for _, ds := range sceneDatasets(cfg) {
			t.markAssetLineage(ids, ds.TableID)
		}
	}
	filtered := maps.Clone(grants)
	for id := range filtered {
		if t.Datasets[id] != nil && !ids[id] {
			delete(filtered, id)
		}
	}
	return filtered, nil
}

// A fixed subscription may deliberately exclude the latest version. Discovery
// advertises the most recent accessible release in its explicit subscription.
func (k apiKey) discoverRelease(rq *request, t *tenantState, topic, kind string) (*version, serviceConfig, error) {
	_, _, release, cfg, err := k.access(rq, t, topic, kind, 0)
	if err == nil {
		return release, cfg, nil
	}
	binding := k.Bindings[topic]
	principal := t.Callers[binding.CallerID]
	if principal == nil || principal.Status != "active" {
		return nil, cfg, err
	}
	typ := objectTypes[kind]
	svc := binding.Services[availableOutputs(typ)[0]]
	versions := slices.Clone(principal.Services[typ+"/"+svc.Code])
	slices.Sort(versions)
	for _, n := range slices.Backward(versions) {
		_, _, candidate, selected, accessErr := k.access(rq, t, topic, kind, n)
		if accessErr == nil {
			return candidate, selected, nil
		}
	}
	return nil, cfg, err
}

// releasedTopic 读取发行版锁定的主题配置。
func releasedTopic(t *tenantState, cfg serviceConfig) (topicConfig, error) {
	var raw json.RawMessage
	if v := cfg.topicReference().storedSnapshot(t); v != nil {
		raw = v.Config
	}
	return configDecode[topicConfig](cfg.lockedTopicConfig(raw))
}

// releasedOutputs 返回一个发行版开放的接口；配置无法读取时只列结论。
func releasedOutputs(t *tenantState, cfg serviceConfig) []serviceOutput {
	if cfg.Dataset != nil {
		return []serviceOutput{outputData}
	}
	topic, err := releasedTopic(t, cfg)
	if err != nil {
		return []serviceOutput{outputConclusions}
	}
	return topic.outputs()
}

// discoverKeyTopics 列出凭据可调用的一类对象，kind 由请求路径决定。
func (s *Server) discoverKeyTopics(rq *request, k apiKey, kind string) (body, error) {
	items := []body{}
	codeField, _ := subjectFieldNames(kind)
	for _, code := range slices.Sorted(maps.Keys(k.Topics)) {
		target, plain := splitSubject(code)
		if target != kind {
			continue
		}
		t, err := s.store.load(rq.r.Context(), s.store.db, k.Topics[code], false)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		outputs, name := map[serviceOutput]int{}, ""
		for _, kind := range topicOutputKinds {
			release, cfg, err := k.discoverRelease(rq, t, code, kind)
			if err == nil {
				topic, _ := releasedTopic(t, cfg)
				name = cmp.Or(name, topic.Name)
				for _, output := range releasedOutputs(t, cfg) {
					outputs[output] = release.Version
				}
			}
		}
		if len(outputs) > 0 {
			items = append(items, body{codeField: plain, "name": cmp.Or(name, plain), "outputs": outputs, "openapi": subjectAPIPath(code) + "/openapi.json"})
		}
	}
	return body{"items": items}, nil
}
