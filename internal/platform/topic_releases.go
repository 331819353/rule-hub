package platform

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// Release 是主题对外提供服务的版本：发布时锁定当时的主题版本、各分析单元版本与算子链路版本，连同它们用到的数据集与算子版本，之后上游再发布也不受影响，
// 直到再次发布或切回旧 Release。它保存为主题受管结论服务的版本，接口地址与 API Key 授权保持不变。

// releaseUnit 是 Release 锁定的一个分析单元及其链路版本。
type releaseUnit struct {
	SectionCode string `json:"sectionCode"`
	Title       string `json:"title"`
	Code        string `json:"code"`
	Name        string `json:"name"`
	Version     int    `json:"version"`
	// Chain 为 0 表示该单元没有规则，不需要链路。
	Chain int `json:"chainVersion,omitempty"`
	// Latest 是单元的最新版本，State 说明链路是否跟上；只用于待发布的内容。
	Latest int    `json:"latestVersion,omitempty"`
	State  string `json:"chainState,omitempty"`
}

// releaseCandidate 是下一次发布将锁定的内容。Problems 非空时不能发布。
type releaseCandidate struct {
	TopicVersion int           `json:"topicVersion"`
	Units        []releaseUnit `json:"units"`
	// Assets 是各单元与链路用到的数据集和算子版本。
	Assets   []releaseAsset `json:"assets"`
	Problems []string       `json:"problems,omitempty"`
	// Dataset 是数据集单独对外时可公开的字段与默认选择。
	Dataset *datasetContract `json:"dataset,omitempty"`
	// Changed 为假表示与当前 Release 锁定的版本完全相同。
	Changed bool   `json:"changed"`
	Digest  string `json:"digest"`

	locked json.RawMessage
}

// lockedTopicConfig 返回服务版本实际使用的主题配置：Release 使用锁定的配置，旧服务使用主题版本自身的配置。
func (cfg serviceConfig) lockedTopicConfig(raw json.RawMessage) json.RawMessage {
	if len(cfg.LockedTopic) > 0 {
		return cfg.LockedTopic
	}
	return raw
}

// managedService 返回主题的受管结论服务，没有或被同名服务占用时为 nil。
func managedService(t *tenantState, topicCode string) *object {
	if o := t.Resources["conclusion-services"][topicCode]; o != nil && o.ManagedTopic == topicCode && o.DeletedAt == nil {
		return o
	}
	return nil
}

// releaseCandidate 汇总主题最新版本及其单元、链路的最新版本，并列出不能发布的原因。
func (s *Server) releaseCandidate(rq *request, o *object, types []string) (releaseCandidate, error) {
	out := releaseCandidate{Units: []releaseUnit{}, Assets: []releaseAsset{}}
	kind, code := splitSubject(o.Code)
	if kind == subjectDataset {
		return s.datasetCandidate(rq, code)
	}
	topic, number, problem, err := releaseTopic(rq.tenant, o)
	if err != nil {
		return out, err
	}
	if problem != "" {
		out.Problems = append(out.Problems, problem)
		return out, nil
	}
	out.TopicVersion = number
	for _, section := range topic.Sections {
		unit := releaseUnit{SectionCode: section.Code, Title: section.Title, Code: section.Scene}
		source := rq.tenant.Resources["scenes"][section.Scene]
		if source == nil || source.DeletedAt != nil || source.Disabled || source.CurrentVersion == nil {
			out.Problems = append(out.Problems, "「"+section.Title+"」引用的分析单元已停用、删除或尚未发布。")
			out.Units = append(out.Units, unit)
			continue
		}
		unit.Name, unit.Latest = nameOf(source.Config), *source.CurrentVersion
		var chain *operatorChain
		unit.State, unit.Version, chain = source.unitChainState()
		if chain != nil {
			unit.Chain = chain.Version
		}
		switch unit.State {
		case chainStale:
			out.Problems = append(out.Problems, "「"+section.Title+"」的单元已更新到 v"+strconv.Itoa(unit.Latest)+"，算子链路仍按 v"+strconv.Itoa(unit.Version)+" 编排，请在单元中重新编排并发布链路。")
		case chainMissing:
			out.Problems = append(out.Problems, "「"+section.Title+"」还没有算子链路，请在单元中编排并发布链路。")
		}
		if unit.State == chainReady && chain != nil {
			blockers, err := s.chainBlockers(rq, section.Scene, chain)
			if err != nil {
				return out, err
			}
			if len(blockers) > 0 {
				out.Problems = append(out.Problems, "「"+section.Title+"」的单元结论没有通过核验（"+strings.Join(blockers, "；")+"）。请按提示修正规则并重新编排，核验通过后在单元的「链路版本」中发布，再发版。")
			}
		}
		out.Units = append(out.Units, unit)
	}
	if kind == subjectTopic {
		check, err := topic.checkUnitGates(rq.tenant)
		if err != nil && asProblem(err).Status >= 500 {
			return out, err
		}
		// 引用或参数本身的问题由下面的编制步骤给出，这里只补充互斥单元的问题。
		if check.conflict != "" {
			out.Problems = append(out.Problems, check.conflict)
		}
	}
	out.Assets = s.releaseAssets(rq, out.Units)
	if len(out.Problems) > 0 {
		return out, nil
	}
	if types == nil {
		types = resultTypes
	}
	topic.Outputs = &topicOutputs{Conclusions: true, Types: types}
	topic.ExecutionMode = topicModeDeep
	raw, err := json.Marshal(topic)
	if err == nil {
		raw, err = topic.releaseConfig(rq.tenant, raw)
	}
	if err == nil {
		raw, _, err = s.compileTopic(rq, o, raw)
	}
	if err != nil {
		if p := asProblem(err); p.Status < 500 {
			out.Problems = append(out.Problems, p.Message)
			return out, nil
		}
		return out, err
	}
	blank, err := s.blankAPIInputs(rq, raw)
	if err != nil {
		return out, err
	}
	if len(blank) > 0 {
		out.Problems = append(out.Problems, blank...)
		return out, nil
	}
	// 计划由设计思路与单元版本推出，不另外要求确认，因此不计入摘要。
	// 单元单独对外时直接返回单元自己的结果，没有主题综合，也就没有输出计划。
	locked, planned := raw, true
	if kind == subjectTopic {
		locked, planned = s.freezeOutputPlan(rq, o.Code, raw)
	}
	if !planned {
		out.Problems = append(out.Problems, "主题还没有与当前设计思路和单元版本对应的输出计划，请在主题页重新编排一次结论，完成后即可发布。")
		return out, nil
	}
	out.locked = locked
	out.Digest = jsonFingerprint([]any{rq.tenant.ID, o.Code, out.TopicVersion, out.Units, out.Assets, jsonDigest(raw)})
	out.Changed = true
	if service := managedService(rq.tenant, o.Code); service != nil && service.CurrentVersion != nil {
		live := service.Versions[*service.CurrentVersion]
		topicNumber, units := lockedVersions(rq.tenant, o.Code, live)
		out.Changed = !sameAssets(s.lockedAssets(rq, live, units), out.Assets) || topicNumber != out.TopicVersion || !slices.EqualFunc(units, out.Units, func(a, b releaseUnit) bool {
			return a.SectionCode == b.SectionCode && a.Code == b.Code && a.Version == b.Version && a.Chain == b.Chain
		})
	}
	return out, nil
}

// lockedVersions 读取一个 Release 锁定的主题版本与各单元、链路版本。旧 Release 没有记录链路号时，
// 以单元版本对应的链路补上，只用于展示。
func lockedVersions(t *tenantState, topicCode string, release *version) (int, []releaseUnit) {
	units := []releaseUnit{}
	cfg, err := configDecode[serviceConfig](release.Config)
	if err != nil {
		return 0, units
	}
	number := cfg.Version
	if number == 0 && release.Manifest != nil {
		number = release.Manifest.Current[subjectReference(topicCode, 0).Kind+"/"+subjectReference(topicCode, 0).Code]
	}
	var raw json.RawMessage
	if stored := t.Resources["topics"][topicCode]; stored != nil && stored.Versions[number] != nil {
		raw = stored.Versions[number].Config
	}
	topic, err := configDecode[topicConfig](cfg.lockedTopicConfig(raw))
	if err != nil {
		return number, units
	}
	for _, section := range topic.Sections {
		unit := releaseUnit{SectionCode: section.Code, Title: section.Title, Code: section.Scene, Version: section.Version}
		if section.FollowCurrent && release.Manifest != nil {
			unit.Version = release.Manifest.Current["scenes/"+section.Scene]
		}
		if release.Manifest != nil {
			unit.Chain = release.Manifest.Current[chainKind+"/"+section.Scene]
		}
		if source := t.Resources["scenes"][section.Scene]; source != nil {
			unit.Name = nameOf(source.Config)
			if v := source.Versions[unit.Version]; unit.Chain == 0 && v != nil && hasRulePackage(v) {
				for _, n := range source.chainNumbers() {
					if source.Chains[n].UnitVersion == unit.Version {
						unit.Chain = n
					}
				}
			}
		}
		units = append(units, unit)
	}
	return number, units
}

// releaseView 是一个 Release 的公开信息。
func releaseView(t *tenantState, topicCode string, service *object, v *version) body {
	number, units := lockedVersions(t, topicCode, v)
	out := body{"version": v.Version, "topicVersion": number, "units": units, "changeNote": v.ChangeNote, "publishedAt": v.At, "publishedBy": v.By,
		"current": service.CurrentVersion != nil && *service.CurrentVersion == v.Version, "outputTypes": []string{resultConclusion}}
	if v.ByName != "" {
		out["publishedByName"] = v.ByName
	}
	if cfg, err := configDecode[serviceConfig](v.Config); err == nil {
		var raw json.RawMessage
		if stored := t.Resources["topics"][topicCode]; stored != nil && stored.Versions[number] != nil {
			raw = stored.Versions[number].Config
		}
		if cfg.Dataset != nil {
			out["outputTypes"], out["dataset"] = []string{resultData}, cfg.Dataset
		} else if topic, err := configDecode[topicConfig](cfg.lockedTopicConfig(raw)); err == nil && topic.Compiled != nil {
			out["outputTypes"] = topic.Outputs.allowed()
		}
	}
	return out
}

// buildRelease 用锁定的主题配置生成受管结论服务的一个版本，并在副本中按正式调用的规则校验。
func (s *Server) buildRelease(rq *request, o *object, candidate releaseCandidate, number int) (*version, error) {
	topicRef := subjectReference(o.Code, candidate.TopicVersion)
	topicVersion := topicRef.storedSnapshot(rq.tenant)
	topic, err := configDecode[topicConfig](candidate.locked)
	if err != nil || topicVersion == nil {
		return nil, missing()
	}
	manifest := &releaseManifest{Current: map[string]int{topicRef.Kind + "/" + topicRef.Code: candidate.TopicVersion}, Assets: candidate.Assets}
	// 单元单独对外时它自身就是下面加入的单元依赖。
	if topicRef.Kind != "scenes" {
		manifest.Dependencies = append(manifest.Dependencies, dependencyAt(topicRef, topicVersion))
	}
	for _, unit := range candidate.Units {
		manifest.Current["scenes/"+unit.Code] = unit.Version
		if unit.Chain > 0 {
			manifest.Current[chainKind+"/"+unit.Code] = unit.Chain
		}
	}
	view := *rq.tenant
	view.release = manifest
	for _, unit := range candidate.Units {
		ref := reference{"scenes", unit.Code, unit.Version}
		v := ref.storedSnapshot(&view)
		if v == nil {
			return nil, sectionError(badConfig("/config/sections", "引用的分析单元版本不可用"), unit.SectionCode, false)
		}
		if dep := dependencyAt(ref, v); !slices.Contains(manifest.Dependencies, dep) {
			manifest.Dependencies = append(manifest.Dependencies, dep)
		}
	}
	public, err := s.publicSections(&view, topic)
	if err != nil {
		return nil, err
	}
	cfg := serviceConfig{Name: topic.Name + " · " + topicOutputLabel("conclusion-services"), Description: topic.Description, Topic: o.Code,
		Version: candidate.TopicVersion, ManagedByTopic: true, Sections: public, LockedTopic: candidate.locked}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	checked := *rq
	checked.tenant = &view
	if err := s.validate(&checked, "conclusion-services", raw); err != nil {
		return nil, err
	}
	return &version{Version: number, Config: raw, Manifest: manifest, By: rq.account.user, ByAccount: rq.account.subject, ByName: rq.account.displayName, At: time.Now().UTC()}, nil
}

// publicSections 列出各章节对外可读的数据集与字段。
func (s *Server) publicSections(t *tenantState, topic topicConfig) ([]publicSection, error) {
	public := make([]publicSection, 0, len(topic.Sections))
	for _, unit := range topic.Sections {
		v := unit.reference().snapshot(t)
		if v == nil {
			return nil, sectionError(badConfig("/config/outputs", "主题内的单元没有可用的已发布版本"), unit.Code, false)
		}
		scene, err := engine.DecodeConfig(v.Config)
		if err != nil {
			return nil, sectionError(err, unit.Code, false)
		}
		datasets := sceneDatasets(scene)
		if len(datasets) == 0 {
			return nil, sectionError(badConfig("/config/outputs", "单元没有配置数据集，无法对外提供"), unit.Code, false)
		}
		entry := publicSection{Code: unit.Code, Datasets: make([]publicDataset, 0, len(datasets))}
		for _, ds := range datasets {
			selected, ok := scene.ForDataset(ds.DatasetID)
			if !ok {
				return nil, sectionError(badConfig("/config/outputs", "单元数据集配置无效"), unit.Code, false)
			}
			binding, found := s.resolveTable(t, selected.DataScope.TableID)
			if !found || binding.Disabled {
				return nil, sectionError(badConfig("/config/outputs", "单元引用的结果表不可用"), unit.Code, false)
			}
			columns, err := engine.ProjectColumns(selected, binding.Table, engine.Options{})
			if err != nil {
				return nil, sectionError(err, unit.Code, false)
			}
			fields := make([]string, 0, len(columns))
			for _, col := range columns {
				if !slices.Contains(fields, col.FieldID) {
					fields = append(fields, col.FieldID)
				}
			}
			if len(fields) == 0 {
				return nil, sectionError(badConfig("/config/outputs", "单元数据集没有可公开的可见字段"), unit.Code, false)
			}
			entry.Datasets = append(entry.Datasets, publicDataset{DatasetID: ds.DatasetID, Fields: fields})
		}
		public = append(public, entry)
	}
	return public, nil
}

// topicReleases 处理主题、单元或数据集的 Release：GET 列出历史与待发布内容；POST 发布；POST {n}/activate 切换生效版本；POST deactivate 停止对外。
func (s *Server) topicReleases(rq *request, o *object, parts []string) (any, int, error) {
	service := managedService(rq.tenant, o.Code)
	if len(parts) == 0 && rq.r.Method == http.MethodGet {
		items := []body{}
		out := body{"items": items, "currentVersion": nil}
		if service != nil {
			numbers := slices.Sorted(maps.Keys(service.Versions))
			slices.Reverse(numbers)
			for _, n := range numbers {
				if !service.Versions[n].Retired {
					item := releaseView(rq.tenant, o.Code, service, service.Versions[n])
					_, units := lockedVersions(rq.tenant, o.Code, service.Versions[n])
					item["assets"] = s.lockedAssets(rq, service.Versions[n], units)
					items = append(items, item)
				}
			}
			products, err := s.productStatus(rq, o.Code, service.Code)
			if err != nil {
				return nil, 0, err
			}
			for _, item := range items {
				if status := products[item["version"].(int)]; status != nil {
					item["products"] = status
				}
			}
			out["items"], out["currentVersion"] = items, service.CurrentVersion
		}
		candidate, err := s.releaseCandidate(rq, o, nil)
		if err != nil {
			return nil, 0, err
		}
		candidate.Assets = withLatest(rq.tenant, candidate.Assets)
		out["candidate"], out["canPublish"] = candidate, rq.canManageObject("topics", o)
		return out, 200, nil
	}
	if rq.r.Method != http.MethodPost || len(parts) > 2 {
		return nil, 0, missing()
	}
	if !rq.canManageObject("topics", o) {
		return nil, 0, denied()
	}
	if rq.tenant.Status != "formal" && !rq.ownerMode {
		return nil, 0, formalRequired()
	}
	var input struct {
		Expected    *int     `json:"expectedCurrentVersion"`
		Digest      string   `json:"digest"`
		OutputTypes []string `json:"outputTypes"`
		ChangeNote  string   `json:"changeNote"`
		// Dataset 是数据集公开的字段与可筛选的字段，其他对象不能传入。
		Dataset *datasetSelection `json:"dataset,omitempty"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	remember := topicKeyBaselineRecorder(rq.tenant, "topics", o)
	remember()
	defer remember()
	key := rq.r.Header.Get("Idempotency-Key")
	scope := "release:" + rq.account.user + ":" + key
	hash := jsonFingerprint(input)
	if len(parts) == 0 {
		if len(key) == 0 || len(key) > 128 {
			return nil, 0, invalid("发布需要有效的 Idempotency-Key", "")
		}
		ledger := subjectLedger(rq.tenant, o)
		if ledger == nil {
			ledger = &object{}
		}
		if done, ok := ledger.Publications[scope]; ok {
			if done.Fingerprint != hash {
				return nil, 0, issue(409, "IDEMPOTENCY_CONFLICT", "幂等键已用于其他发布内容", "")
			}
			return body{"version": done.Version, "currentVersion": service.CurrentVersion}, 200, nil
		}
	}
	var current *int
	if service != nil {
		current = service.CurrentVersion
	}
	if (input.Expected == nil) != (current == nil) || current != nil && *input.Expected != *current {
		return nil, 0, issue(409, "VERSION_CONFLICT", "当前发行版已变化，请刷新后重试", "/expectedCurrentVersion")
	}
	if len(parts) == 1 && parts[0] == "deactivate" {
		if current == nil {
			return nil, 0, missing()
		}
		service.CurrentVersion = nil
		rq.tenant.ReleaseRevision++
		rq.audit("topic.release.deactivate", o.Code)
		return body{"currentVersion": nil}, 200, nil
	}
	if len(parts) == 2 && parts[1] == "activate" {
		number, ok := positive(parts[0])
		if !ok || service == nil || service.Versions[number] == nil || service.Versions[number].Retired {
			return nil, 0, missing()
		}
		target := service.Versions[number]
		// 锁定的版本必须仍可读取且内容未变，才能重新对外提供。
		view := *rq
		if err := view.useReleaseManifest(target); err != nil {
			return nil, 0, err
		}
		service.CurrentVersion, service.Config = &target.Version, target.Config
		service.DraftRevision++
		rq.tenant.ReleaseRevision++
		rq.audit("topic.release.activate", o.Code)
		return body{"currentVersion": number}, 200, nil
	}
	if len(parts) != 0 {
		return nil, 0, missing()
	}
	for _, kind := range input.OutputTypes {
		if !slices.Contains(resultTypes, kind) {
			return nil, 0, invalid("输出类型仅支持结论、数据与图形卡片", "/outputTypes")
		}
	}
	if occupied := rq.tenant.Resources["conclusion-services"][o.Code]; occupied != nil && service == nil && occupied.DeletedAt == nil {
		return nil, 0, issue(409, "TOPIC_OUTPUT_CODE_CONFLICT", "编码与已有结论服务重名，请使用其他编码", "")
	}
	isDataset := subjectReference(o.Code, 0).Kind == kindDatasets
	if input.Dataset != nil && !isDataset {
		return nil, 0, invalid("只有数据集可以选择公开字段", "/dataset")
	}
	types := (&topicOutputs{Types: input.OutputTypes}).allowed()
	// 待发布内容以默认类型计算摘要供确认，所选类型只影响锁定的配置。
	shown, err := s.releaseCandidate(rq, o, nil)
	if err != nil {
		return nil, 0, err
	}
	if len(shown.Problems) > 0 {
		p := issue(422, "RELEASE_BLOCKED", shown.Problems[0], "")
		p.Details = body{"problems": shown.Problems}
		return nil, 0, p
	}
	if shown.Digest != input.Digest {
		return nil, 0, issue(409, "RELEASE_CHANGED", "将要锁定的版本已变化，请重新核对后发布", "/digest")
	}
	candidate := shown
	if !isDataset {
		if candidate, err = s.releaseCandidate(rq, o, types); err != nil {
			return nil, 0, err
		}
	}
	number := 1
	if service != nil {
		for n := range service.Versions {
			number = max(number, n+1)
		}
	}
	var release *version
	if isDataset {
		release, err = s.buildDatasetRelease(rq, o, candidate, input.Dataset, number)
	} else {
		release, err = s.buildRelease(rq, o, candidate, number)
	}
	if err != nil {
		return nil, 0, err
	}
	release.ChangeNote = input.ChangeNote
	if service == nil {
		service = &object{Code: o.Code, ManagedTopic: o.Code, Versions: map[int]*version{}}
		if old := rq.tenant.Resources["conclusion-services"][o.Code]; old != nil && old.ManagedTopic == o.Code {
			service = old
			service.DeletedAt = nil
		}
		if rq.tenant.Resources["conclusion-services"] == nil {
			rq.tenant.Resources["conclusion-services"] = map[string]*object{}
		}
		rq.tenant.Resources["conclusion-services"][o.Code] = service
	}
	service.OwnerID, service.Versions[number] = o.OwnerID, release
	service.CurrentVersion, service.Config = &release.Version, release.Config
	service.DraftRevision++
	ledger := subjectLedger(rq.tenant, o)
	if ledger.Publications == nil {
		ledger.Publications = map[string]publication{}
	}
	ledger.Publications[scope] = publication{Fingerprint: hash, Version: number}
	rq.tenant.ReleaseRevision++
	rq.audit("topic.release.publish", o.Code)
	// 数据集没有结论，不需要预先生成成品。
	if !isDataset {
		if err := s.warmRelease(rq, o.Code, service, release); err != nil {
			return nil, 0, err
		}
	}
	return body{"version": number, "currentVersion": number}, 200, nil
}

// releasesLocking 返回仍可用且锁定了指定版本的 Release，用于阻止下线被锁定的版本。
func releasesLocking(t *tenantState, kind, code string, number int) []reference {
	var out []reference
	for _, service := range t.Resources["conclusion-services"] {
		if service.DeletedAt != nil {
			continue
		}
		for n, v := range service.Versions {
			if v.Retired || v.Manifest == nil {
				continue
			}
			if slices.ContainsFunc(v.Manifest.Dependencies, func(dep releaseDependency) bool {
				return dep.Kind == kind && dep.Code == code && dep.Version == number
			}) {
				out = append(out, reference{"conclusion-services", service.Code, n})
			}
		}
	}
	return out
}
