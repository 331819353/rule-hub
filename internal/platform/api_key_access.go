package platform

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"rulehub/internal/engine"
)

type keyTopicRequest struct {
	Code     string          `json:"code"`
	Scope    string          `json:"scope"`
	CallerID string          `json:"callerId,omitempty"`
	Outputs  []serviceOutput `json:"outputTypes,omitempty"`
}

type keyBinding struct {
	CallerID    string                       `json:"callerId,omitempty"`
	Provisioned bool                         `json:"provisioned,omitempty"`
	Services    map[serviceOutput]keyService `json:"services"`
}

type keyService struct {
	Code        string `json:"code"`
	FromVersion int    `json:"fromVersion"`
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
		ref.Version = service.Manifest.Current["topics/"+cfg.Topic]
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
			topic := t.Resources["topics"][code]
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
			services[availableOutputs(objectTypes[kind])[0]] = keyService{service.Code, release.Version}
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
			if len(versions) > 0 {
				service.FromVersion = slices.Min(versions)
				binding.Services[output] = service
			}
		}
		return binding, nil
	}
	principal := &caller{ID: "caller_" + randomToken()[:16], Name: name + " · " + topic.Code, Status: "active", Services: map[string][]int{}, Outputs: map[string][]serviceOutput{}, Data: map[string]grant{}}
	for output, svc := range binding.Services {
		key := objectTypes[kindForOutput(output)] + "/" + svc.Code
		principal.Services[key] = nil
		principal.Outputs[key] = []serviceOutput{output}
	}
	view := *rq
	view.tenant, view.ownerMode = t, true
	source := view.dataGrantsFor(topic.OwnerID, false)
	ids := map[string]bool{}
	release := (reference{"topics", topic.Code, 0}).storedSnapshot(t)
	units := references("topics", release.Config)
	lockedView := t
	if _, published, cfg := currentTopicService(t, topic, "conclusion-services"); published != nil && len(cfg.LockedTopic) > 0 {
		// 授权以对外生效的 Release 为准，主题的内部版本可能已增减单元。
		locked := *t
		locked.release = published.Manifest
		lockedView, units = &locked, references("topics", cfg.LockedTopic)
	}
	for _, ref := range units {
		unit := ref.snapshot(lockedView)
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
			bindings[topicCode] = keyBinding{Services: topicServiceBindings(t, t.Resources["topics"][topicCode])}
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
	topic := t.Resources["topics"][topicCode]
	if t.Status == "frozen" || topic == nil || topic.Disabled || (reference{"topics", topicCode, 0}).storedSnapshot(t) == nil {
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
		versionNumber = release.Version
	} else {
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
	} else if versionNumber < sub.FromVersion {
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

func (s *Server) discoverKeyTopics(rq *request, k apiKey) (body, error) {
	items := []body{}
	for _, code := range slices.Sorted(maps.Keys(k.Topics)) {
		t, err := s.store.load(rq.r.Context(), s.store.db, k.Topics[code], false)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		outputs := map[serviceOutput]int{}
		for _, kind := range topicOutputKinds {
			release, _, err := k.discoverRelease(rq, t, code, kind)
			if err == nil {
				outputs[availableOutputs(objectTypes[kind])[0]] = release.Version
			}
		}
		if len(outputs) > 0 {
			items = append(items, body{"topicCode": code, "outputs": outputs, "openapi": topicAPIPath(code) + "/openapi.json"})
		}
	}
	return body{"items": items}, nil
}
