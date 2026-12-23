package platform

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// releaseFixture 是一个已发布的单元 stock（v1，链路 v1）与引用它的主题 inventory，供版本与 Release 流程测试。
type releaseFixture struct {
	t      *testing.T
	server *Server
	tenant *tenantState
	unit   *object
	topic  *object
}

func newReleaseFixture(t *testing.T) *releaseFixture {
	t.Helper()
	tenant := newTenant("workspace", "工作区", "formal", "owner", map[string]grant{"inventory": {Usable: []string{"amount"}, Readable: []string{"amount"}}})
	f := &releaseFixture{t: t, server: &Server{deerflow: &agentClient{}}, tenant: &tenant,
		unit:  &object{Code: "stock", OwnerID: "owner", DraftRevision: 1, Versions: map[int]*version{}, Publications: map[string]publication{}},
		topic: &object{Code: "inventory", OwnerID: "owner", DraftRevision: 1, Config: json.RawMessage(`{"name":"库存主题","executionMode":"deep","sections":[{"sectionCode":"main","title":"库存","sceneCode":"stock","sceneVersion":1}]}`), Versions: map[int]*version{}, Publications: map[string]publication{}}}
	tenant.Resources["scenes"] = map[string]*object{"stock": f.unit}
	tenant.Resources["topics"] = map[string]*object{"inventory": f.topic}
	tenant.Sources = map[string]sourceRegistration{"src": {ID: "src"}}
	f.server.tables = map[string]engine.Table{"inventory": {ID: "inventory", SourceID: "src", Fields: []engine.Field{{ID: "amount", Alias: "amount", Type: "integer"}}}}
	return f
}

// call 以所有者身份调用一个资源接口；每次使用不同的幂等键。
func (f *releaseFixture) call(method string, parts []string, payload any) (body, error) {
	f.t.Helper()
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(method, "/"+strings.Join(parts, "/"), strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", fmt.Sprintf("key-%d", len(f.topic.Publications)+len(f.unit.Publications)))
	rq := &request{tenant: f.tenant, account: session{user: "owner", subject: "emp-42", displayName: "发布人"}, r: req, w: httptest.NewRecorder()}
	result, _, err := f.server.resources(rq, parts)
	out := body{}
	if err == nil {
		encoded, _ := json.Marshal(result)
		_ = json.Unmarshal(encoded, &out)
	}
	return out, err
}

// publish 发布单元或主题的当前草稿。
func (f *releaseFixture) publish(kind string, o *object) body {
	f.t.Helper()
	out, err := f.call("POST", []string{kind, o.Code, "publish"}, body{"draftRevision": o.DraftRevision, "expectedCurrentVersion": o.CurrentVersion})
	if err != nil {
		f.t.Fatal(err, asProblem(err).Issues)
	}
	return out
}

// publishUnit 修改规则与名称后发布单元；withChain 时按该版本补上链路。
func (f *releaseFixture) publishUnit(name, rule string, withChain bool) {
	f.t.Helper()
	f.unit.Config = json.RawMessage(fmt.Sprintf(`{"name":%q,"datasets":[{"datasetId":"stock","sourceId":"src","tableId":"inventory"}],"agentLogicRules":[{"ruleId":"level","name":"库存","type":"other","enabled":true,"instruction":%q}]}`, name, rule))
	f.publish("scenes", f.unit)
	if withChain {
		raw, _ := json.Marshal(executionPackage{Chain: &previewChain{Format: previewChainFormat, Inputs: map[string]string{"d1": "stock"}, Calls: []previewCall{{ID: "p1", Args: json.RawMessage(fmt.Sprintf(`{"name":%q}`, rule))}}}})
		f.unit.addChain(&request{}, f.unit.Versions[*f.unit.CurrentVersion], raw, nil, "")
	}
}

// releases 读取主题的 Release 列表与待发布内容。
func (f *releaseFixture) releases() body {
	f.t.Helper()
	out, err := f.call("GET", []string{"topics", "inventory", "releases"}, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

// release 按当前待发布内容发布一个 Release。
func (f *releaseFixture) release(types ...string) (body, error) {
	state := f.releases()
	return f.call("POST", []string{"topics", "inventory", "releases"}, body{"expectedCurrentVersion": state["currentVersion"], "digest": state["candidate"].(map[string]any)["digest"], "outputTypes": types})
}

// lockedUnit 返回指定 Release 对外调用时使用的单元与链路版本。
func (f *releaseFixture) lockedUnit(number int) (int, int) {
	f.t.Helper()
	service := managedService(f.tenant, "inventory")
	rq := &request{tenant: f.tenant}
	if err := rq.useReleaseManifest(service.Versions[number]); err != nil {
		f.t.Fatal(err)
	}
	cfg, err := configDecode[serviceConfig](service.Versions[number].Config)
	if err != nil {
		f.t.Fatal(err)
	}
	topic, err := cfg.serviceSearchTopic(rq.tenant, cfg.topicReference().storedSnapshot(rq.tenant).Config)
	if err != nil || topic.Compiled == nil {
		f.t.Fatal(topic, err)
	}
	v := topic.Sections[0].reference().snapshot(rq.tenant)
	if topic.Compiled.Bindings["main"] != jsonDigest(v.RulePackage) {
		f.t.Fatal("the locked plan must match the locked chain")
	}
	return v.Version, v.chain
}

// TestReleaseLocksVersions 走完整流程：单元、链路、主题各自编号，主题跟随最新版本；Release 锁定三者，
// 上游再发布不影响已发布的 Release，重新发布才更新，并可切回旧 Release。
func TestReleaseLocksVersions(t *testing.T) {
	f := newReleaseFixture(t)
	f.publishUnit("库存", "统计库存总量", true)
	f.publish("topics", f.topic)
	if managedService(f.tenant, "inventory") != nil {
		t.Fatal("publishing a topic must not open it to callers")
	}
	if _, err := f.release("data"); err != nil {
		t.Fatal(err)
	}
	if unit, chain := f.lockedUnit(1); unit != 1 || chain != 1 {
		t.Fatal(unit, chain)
	}
	first := f.releases()["items"].([]any)[0].(map[string]any)
	if fmt.Sprint(first["outputTypes"]) != "[conclusion data]" || first["topicVersion"] != 1.0 || first["publishedByName"] != "发布人" {
		t.Fatalf("%+v", first)
	}
	if f.releases()["candidate"].(map[string]any)["changed"] != false {
		t.Fatal("nothing changed since the release")
	}

	// 发行版记录单元用到的数据集；直接使用来源表的单元列出来源表。
	if assets := first["assets"].([]any); len(assets) != 1 || assets[0].(map[string]any)["kind"] != assetDataset || assets[0].(map[string]any)["id"] != "inventory" {
		t.Fatalf("%+v", first["assets"])
	}

	// 单元与链路各自前进：单元 v2 + 链路 v2，再单独发布链路 v3。
	f.publishUnit("库存", "只统计在库商品", true)
	extra, _ := json.Marshal(executionPackage{Chain: &previewChain{Format: previewChainFormat, Inputs: map[string]string{"d1": "stock"}, Calls: []previewCall{{ID: "p9"}}}})
	f.unit.addChain(&request{}, f.unit.Versions[2], extra, nil, "")
	if unit, chain := f.lockedUnit(1); unit != 1 || chain != 1 {
		t.Fatal("a published release must stay on its locked versions", unit, chain)
	}
	live := f.topic.Versions[1]
	topic, _ := configDecode[topicConfig](live.Config)
	if v := topic.Sections[0].reference().snapshot(f.tenant); v.Version != 2 || v.chain != 3 {
		t.Fatal("the topic must follow the latest unit and chain", v.Version, v.chain)
	}
	if _, err := f.release(); err != nil {
		t.Fatal(err)
	}
	if unit, chain := f.lockedUnit(2); unit != 2 || chain != 3 {
		t.Fatal(unit, chain)
	}

	// 链路清单给出使用中的版本与所属单元，按账号权限过滤。
	listed := f.server.chainCatalog(&request{tenant: f.tenant, account: session{user: "owner"}})["items"].([]body)
	if len(listed) != 1 || listed[0]["version"] != 3 || listed[0]["unitVersion"] != 2 || listed[0]["state"] != chainReady || listed[0]["code"] != "stock" {
		t.Fatalf("%+v", listed)
	}
	if hidden := f.server.chainCatalog(&request{tenant: f.tenant, ownerMode: true, account: session{user: "stranger"}})["items"].([]body); len(hidden) != 0 {
		t.Fatalf("%+v", hidden)
	}

	// 锁定的单元版本不能下线；切回旧 Release 后默认版本随之改变。
	if _, err := f.call("POST", []string{"scenes", "stock", "versions", "1", "retire"}, body{}); err == nil || !strings.Contains(asProblem(err).Message, "发行版") {
		t.Fatal(err)
	}
	if _, err := f.call("POST", []string{"topics", "inventory", "releases", "1", "activate"}, body{"expectedCurrentVersion": 2}); err != nil {
		t.Fatal(err)
	}
	if _, release, _ := currentTopicService(f.tenant, f.topic, "conclusion-services"); release == nil || release.Version != 1 {
		t.Fatal("switching back must change the served release")
	}
	if _, err := f.call("POST", []string{"topics", "inventory", "releases", "2", "activate"}, body{"expectedCurrentVersion": 2}); err == nil || asProblem(err).Code != "VERSION_CONFLICT" {
		t.Fatal("a stale switch must be refused", err)
	}
	doc, err := f.server.buildTopicAPIDocument(f.tenant, f.topic)
	if err != nil || len(doc.Operations) == 0 || doc.Operations[0].Path != "/api/v1/topics/inventory/conclusions" {
		t.Fatalf("%+v %v", doc, err)
	}
	if _, err := f.call("POST", []string{"topics", "inventory", "releases", "deactivate"}, body{"expectedCurrentVersion": 1}); err != nil {
		t.Fatal(err)
	}
	if _, release, _ := currentTopicService(f.tenant, f.topic, "conclusion-services"); release != nil {
		t.Fatal("a closed topic must not serve callers")
	}
}

// TestStaleChainBlocksRelease 确认单元更新而链路没跟上时，主题继续使用旧的单元与链路组合、不能发 Release；
// 只改名称或设计思路时链路仍适用。
func TestStaleChainBlocksRelease(t *testing.T) {
	f := newReleaseFixture(t)
	f.publishUnit("库存", "统计库存总量", false)
	f.publish("topics", f.topic)
	problem := func() string {
		list, _ := f.releases()["candidate"].(map[string]any)["problems"].([]any)
		return fmt.Sprint(list)
	}
	if !strings.Contains(problem(), "还没有算子链路") {
		t.Fatal(problem())
	}
	f.unit.addChain(&request{}, f.unit.Versions[1], json.RawMessage(`{"chain":{"format":"preview-chain/v1","inputs":{"d1":"stock"},"calls":[{"id":"p1"}]}}`), nil, "")
	f.publishUnit("库存改名", "统计库存总量", false)
	if state, unit, chain := f.unit.unitChainState(); state != chainReady || unit != 2 || chain.Version != 1 {
		t.Fatal("renaming must keep the chain", state, unit)
	}
	f.publishUnit("库存改名", "只统计在库商品", false)
	if state, unit, chain := f.unit.unitChainState(); state != chainStale || unit != 2 || chain.Version != 1 {
		t.Fatal(state, unit)
	}
	if v := (reference{"scenes", "stock", 0}).snapshot(f.tenant); v.Version != 2 || v.chain != 1 {
		t.Fatal("the topic must keep using the matching pair", v.Version, v.chain)
	}
	if !strings.Contains(problem(), "已更新到 v3") {
		t.Fatal(problem())
	}
	if _, err := f.release(); err == nil || asProblem(err).Code != "RELEASE_BLOCKED" {
		t.Fatal(err)
	}
}

// TestChainAwaiting 确认只有缺少链路的最新版本会接收编排结果：依据的配置须与该版本一致，链路就绪后不再自动发布；
// 草稿在发布后又有修改时，说明应发布单元而不是再次编排。
func TestChainAwaiting(t *testing.T) {
	f := newReleaseFixture(t)
	if f.unit.chainAwaiting("any") != nil || (*object)(nil).chainAwaiting("any") != nil {
		t.Fatal("an unpublished unit awaits nothing")
	}
	f.publishUnit("库存", "统计库存总量", false)
	if v := f.unit.chainAwaiting(chainDigest(f.unit.Config)); v == nil || v.Version != 1 {
		t.Fatal("a version without any chain must accept the orchestration", v)
	}
	f.unit.addChain(&request{}, f.unit.Versions[1], json.RawMessage(`{"chain":{"format":"preview-chain/v1","inputs":{"d1":"stock"},"calls":[{"id":"p1"}]}}`), nil, "")
	old := chainDigest(f.unit.Config)
	if f.unit.chainAwaiting(old) != nil {
		t.Fatal("a ready chain must not be replaced automatically")
	}
	f.publishUnit("库存", "只统计在库商品", false)
	current := f.unit.Versions[2]
	if v := f.unit.chainAwaiting(current.ChainDigest); v != current {
		t.Fatal("the stale version must accept its own orchestration", v)
	}
	if f.unit.chainAwaiting(old) != nil || f.unit.chainAwaiting("") != nil {
		t.Fatal("an orchestration of another configuration must be refused")
	}
	if reason := f.unit.draftAheadReason(current); reason != "" {
		t.Fatal(reason)
	}
	f.unit.Config = json.RawMessage(strings.Replace(string(f.unit.Config), "只统计在库商品", "只统计缺货商品", 1))
	if reason := f.unit.draftAheadReason(current); !strings.Contains(reason, "发布分析单元") {
		t.Fatal(reason)
	}
}

// TestSplitOperatorChains 确认旧数据转换：每个带计算包的单元版本得到对应链路，旧 Release 仍按自带的计算包核对，
// 主题草稿改为跟随最新版本；重复执行不产生新版本。
func TestSplitOperatorChains(t *testing.T) {
	rules := `"agentLogicRules":[{"ruleId":"a","enabled":true,"instruction":"统计"}]`
	one, two := 2, 1
	unit := &object{Code: "stock", CurrentVersion: &one, Versions: map[int]*version{
		1: {Version: 1, Config: json.RawMessage(`{"name":"一",` + rules + `}`), RulePackage: json.RawMessage(`{"verification":"x"}`), RuleReview: &ruleReview{}},
		2: {Version: 2, Config: json.RawMessage(`{"name":"二",` + rules + `}`), RulePackage: json.RawMessage(`{"chain":{"format":"preview-chain/v1"}}`)},
	}}
	topic := &object{Code: "t", CurrentVersion: &two, Config: json.RawMessage(`{"name":"主题","sections":[{"sectionCode":"a","title":"A","sceneCode":"stock","sceneVersion":1}]}`),
		Versions: map[int]*version{1: {Version: 1, Config: json.RawMessage(`{"name":"主题","sections":[{"sectionCode":"a","title":"A","sceneCode":"stock","sceneVersion":1}]}`)}}}
	tenant := &tenantState{Resources: map[string]map[string]*object{"scenes": {"stock": unit}, "topics": {"t": topic}}}
	manifest, err := buildReleaseManifest(tenant, []reference{{"topics", "t", 1}})
	if err != nil {
		t.Fatal(err)
	}
	tenant.splitOperatorChains()
	if len(unit.Chains) != 2 || unit.Chains[1].UnitVersion != 1 || unit.Chains[1].Review == nil || unit.Chains[1].ConfigDigest != "" || unit.Chains[2].ConfigDigest == "" {
		t.Fatalf("%+v", unit.Chains)
	}
	if err := (&request{tenant: tenant}).useReleaseManifest(&version{Manifest: manifest}); err != nil {
		t.Fatal("an existing release must keep working", err)
	}
	draft, _ := configDecode[topicConfig](topic.Config)
	if !draft.Sections[0].FollowCurrent || draft.Sections[0].Version != 0 {
		t.Fatal(string(topic.Config))
	}
	if v := draft.Sections[0].reference().snapshot(tenant); v.Version != 2 || v.chain != 2 {
		t.Fatal(v.Version, v.chain)
	}
}

// TestKeyAccessAcrossReleases 确认 API Key 按授权时的 Release 建立：默认调用生效版本，可指定之后的版本；
// 发布新 Release、切回或锁定的单元版本失效时，各版本互不影响。
func TestKeyAccessAcrossReleases(t *testing.T) {
	f := newReleaseFixture(t)
	f.publishUnit("库存", "统计库存总量", true)
	f.publish("topics", f.topic)
	if _, err := f.release("conclusion"); err != nil {
		t.Fatal(err)
	}
	binding, err := provisionKeyCaller(&request{}, f.tenant, f.topic, keyTopicRequest{Code: "inventory", Outputs: []serviceOutput{outputConclusions}}, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.tenant.Callers[binding.CallerID].Data["inventory"]; !ok {
		t.Fatal("the key must be granted the data locked by the release")
	}
	key := apiKey{ID: "agent", Topics: map[string]string{"inventory": f.tenant.ID}, Bindings: map[string]keyBinding{"inventory": binding}}
	f.publishUnit("库存", "只统计在库商品", true)
	if _, err := f.release("conclusion"); err != nil {
		t.Fatal(err)
	}
	served := func(number int) (body, error) {
		rq := &request{tenant: f.tenant, r: httptest.NewRequest("GET", "/api/v1/topics/inventory/conclusions/parameters", nil)}
		_, service, release, _, err := key.access(rq, f.tenant, "inventory", "conclusion-services", number)
		if err != nil {
			return nil, err
		}
		return f.server.serviceSearchContract(rq, service, []int{release.Version}, release.Version, "inventory")
	}
	for requested, want := range map[int]int{0: 2, 1: 1, 2: 2} {
		if out, err := served(requested); err != nil || out["serviceVersion"] != want {
			t.Fatal(requested, out, err)
		}
	}
	f.unit.Versions[1].Retired = true
	if _, err := served(1); err == nil || asProblem(err).Code != "RELEASE_DEPENDENCY_UNAVAILABLE" {
		t.Fatal(err)
	}
	if _, err := served(0); err != nil {
		t.Fatal("another release must stay available", err)
	}
}
