package platform

import (
	"cmp"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// 发行版的对象。分析主题、分析单元与数据集都能单独对外提供，共用发行版、授权、成品与执行记录：
// 每个对象有一个标识，主题沿用自身编码，单元与数据集加前缀。编码规则不含冒号，三者同名也不会混淆，
// 因此授权、任务与调用记录中原来保存主题编码的位置可以直接保存标识，主题的已有数据不变。

const (
	subjectTopic   = "topic"
	subjectUnit    = "unit"
	subjectDataset = "dataset"

	unitAPI    = "/api/v1/units"
	datasetAPI = "/api/v1/datasets"

	// kindDatasets 是数据集在版本引用中的类别，版本号为数据集修订号。
	kindDatasets = "datasets"
)

// subjectAPIs 是各类对象的对外接口前缀。
var subjectAPIs = map[string]string{subjectTopic: topicAPI, subjectUnit: unitAPI, subjectDataset: datasetAPI}

// subjectNames 是各类对象的中文名称，用于提示信息。
var subjectNames = map[string]string{subjectTopic: "分析主题", subjectUnit: "分析单元", subjectDataset: "数据集"}

// subjectKey 组成对象标识。
func subjectKey(kind, code string) string {
	if kind == subjectTopic || kind == "" {
		return code
	}
	return kind + ":" + code
}

// splitSubject 把标识拆回类别与编码；没有前缀的是主题。
func splitSubject(key string) (kind, code string) {
	if kind, code, ok := strings.Cut(key, ":"); ok && (kind == subjectUnit || kind == subjectDataset) {
		return kind, code
	}
	return subjectTopic, key
}

// resourceSubject 返回资源对应的对象标识；不能单独对外的资源返回空。
func resourceSubject(kind, code string) string {
	switch kind {
	case "topics":
		return code
	case "scenes":
		return subjectKey(subjectUnit, code)
	case kindDatasets:
		return subjectKey(subjectDataset, code)
	}
	return ""
}

// subjectReference 返回标识指向的版本引用，version 为 0 表示当前版本。
func subjectReference(key string, version int) reference {
	switch kind, code := splitSubject(key); kind {
	case subjectUnit:
		return reference{"scenes", code, version}
	case subjectDataset:
		return reference{kindDatasets, code, version}
	default:
		return reference{"topics", code, version}
	}
}

// subject 返回标识对应的对象，不存在时为 nil。单元与数据集返回以标识为编码的只读副本，
// 只含负责人、授权与启停状态；需要保存的内容（幂等记录、文档分享）写入受管服务。
func (t *tenantState) subject(key string) *object {
	kind, code := splitSubject(key)
	switch kind {
	case subjectUnit:
		if o := t.Resources["scenes"][code]; o != nil {
			return &object{Code: key, OwnerID: o.OwnerID, Grants: o.Grants, Disabled: o.Disabled, DeletedAt: o.DeletedAt, DraftRevision: o.DraftRevision, CurrentVersion: o.CurrentVersion, Config: o.Config}
		}
		return nil
	case subjectDataset:
		if a := t.latestDataset(code); a != nil {
			return &object{Code: key, OwnerID: a.Owner}
		}
		return nil
	}
	return t.Resources["topics"][code]
}

// latestDataset 返回数据集的最新修订。
func (t *tenantState) latestDataset(code string) *businessAsset {
	var latest *businessAsset
	for _, a := range t.Datasets {
		if a.Code == code && (latest == nil || a.Revision > latest.Revision) {
			latest = a
		}
	}
	return latest
}

// datasetRevision 返回数据集的指定修订。
func (t *tenantState) datasetRevision(code string, revision int) *businessAsset {
	for _, a := range t.Datasets {
		if a.Code == code && a.Revision == revision {
			return a
		}
	}
	return nil
}

// datasetSnapshot 以版本的形式表示一次数据集修订，配置只含定义摘要，使发行版清单能像核对单元一样核对数据集。
func (t *tenantState) datasetSnapshot(code string, revision int) *version {
	a := t.datasetRevision(code, revision)
	if a == nil {
		return nil
	}
	// 名称可以就地修改，不能让改名使已发布的发行版失效，因此只取标识与定义。
	raw, _ := json.Marshal(body{"tableId": a.Table.ID, "digest": a.definitionDigest()})
	return &version{Version: revision, Config: raw}
}

// subjectLedger 返回保存幂等记录与文档分享标识的对象：主题保存在主题上，其他保存在受管服务上，尚未发布时为 nil。
func subjectLedger(t *tenantState, o *object) *object {
	if kind, _ := splitSubject(o.Code); kind == subjectTopic {
		return o
	}
	return managedService(t, o.Code)
}

// subjectAPIPath 返回对象的对外接口路径。
func subjectAPIPath(key string) string {
	kind, code := splitSubject(key)
	return subjectAPIs[kind] + "/" + url.PathEscape(code)
}

// parseSubjectPath 识别对外接口路径，返回对象类别与前缀之后的各段；不属于对外接口时 ok 为假。
func parseSubjectPath(path string) (kind string, parts []string, ok bool) {
	for kind, prefix := range subjectAPIs {
		if rest, found := strings.CutPrefix(path, prefix); found && (rest == "" || rest[0] == '/') {
			return kind, strings.Split(strings.TrimPrefix(rest, "/"), "/"), true
		}
	}
	return "", nil, false
}

// subjectFieldNames 是响应中编码与版本字段的名称。
func subjectFieldNames(kind string) (code, version string) { return kind + "Code", kind + "Version" }

// nameSubjectFields 把单元与数据集响应中的主题字段换成各自的名称，编码去掉前缀。主题的响应不变。
func nameSubjectFields(path string, result body) {
	kind, _, ok := parseSubjectPath(path)
	if !ok || kind == subjectTopic || result == nil {
		return
	}
	codeField, versionField := subjectFieldNames(kind)
	if key, found := result["topicCode"].(string); found {
		delete(result, "topicCode")
		_, result[codeField] = splitSubject(key)
	}
	if number, found := result["topicVersion"]; found {
		delete(result, "topicVersion")
		result[versionField] = number
	}
}

// releaseTopic 返回发行版要锁定的主题配置与对象版本。单元单独对外时视为只有一个章节的主题，章节编码即单元编码，
// 沿用主题的参数解析、加工与交付过程；problem 说明暂时不能发布的原因。
func releaseTopic(t *tenantState, o *object) (topic topicConfig, number int, problem string, err error) {
	kind, code := splitSubject(o.Code)
	current := subjectReference(o.Code, 0).storedSnapshot(t)
	if current == nil {
		where := "请先在主题页发布。"
		if kind == subjectUnit {
			where = "请先在单元页发布。"
		}
		return topic, 0, subjectNames[kind] + "还没有发布版本，" + where, nil
	}
	if kind == subjectUnit {
		cfg, err := engine.DecodeConfig(current.Config)
		if err != nil {
			return topic, 0, "", err
		}
		name := cmp.Or(cfg.Name, code)
		return topicConfig{Name: name, Description: cfg.Description, Sections: []section{{Code: code, Title: name, Scene: code, FollowCurrent: true}}}, current.Version, "", nil
	}
	draft, err := topicDraftConfig(current.Config)
	if err != nil {
		return topic, 0, "", err
	}
	topic, err = configDecode[topicConfig](draft)
	topic.followLatest()
	return topic, current.Version, "", err
}

// subjectSubscribed 判断是否仍有有效凭据授权了该对象的发行版。
func (t *tenantState) subjectSubscribed(key string) bool {
	return managedService(t, key) != nil && topicOutputSubscribed(t, "conclusion-services", key)
}

// retireSubject 在单元或数据集删除时一并移除它的受管服务。
func (t *tenantState) retireSubject(key string) {
	if service := managedService(t, key); service != nil {
		now := time.Now().UTC()
		service.DeletedAt = &now
	}
}

// catalogSubject 为目录条目标注对外状态；发行版与授权信息只给管理员。
func (rq *request) catalogSubject(t *tenantState, key string, entry body) {
	o := t.subject(key)
	outputs := topicServiceBindings(t, o)
	entry["apiCallable"] = len(outputs) > 0
	if rq.admin() {
		entry["apiOutputs"] = outputs
		entry["releases"] = topicReleaseOptions(t, o)
	}
}
