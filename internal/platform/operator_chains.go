package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// 算子链路独立于分析单元编号：单元版本保存数据范围、参数、规则与设计思路，链路版本保存据此编排出的加工步骤，
// 并记录所依据的单元版本。主题引用两者的最新版本；对外的 Release 分别锁定版本号。

// chainKind 是链路在发布清单中的类别，编码与所属分析单元相同。
const chainKind = "operator-chains"

// operatorChain 是一个算子链路版本，发布后不再修改。
type operatorChain struct {
	Version int `json:"version"`
	// UnitVersion 是编排时依据的单元版本。
	UnitVersion int `json:"unitVersion"`
	// ConfigDigest 是影响链路的单元配置摘要（见 chainDigest）。单元后续版本的摘要相同时，链路仍然适用；
	// 旧版人工编制的计算包与单元版本一一对应，留空。
	ConfigDigest string          `json:"configDigest,omitempty"`
	Package      json.RawMessage `json:"package"`
	// Review 是旧版计算包执行时需要的规则口径清单。
	Review *ruleReview `json:"review,omitempty"`
	// Checked 表示发布链路时已记录核验结果，Unverified 是据以发布的单元结论没有通过的核验。
	// 单元与链路照常可以发布，但有未通过项时主题不能发版。
	Checked    bool      `json:"checked,omitempty"`
	Unverified []string  `json:"unverified,omitempty"`
	ChangeNote string    `json:"changeNote,omitempty"`
	By         string    `json:"publishedBy,omitempty"`
	ByAccount  string    `json:"publishedByAccount,omitempty"`
	ByName     string    `json:"publishedByName,omitempty"`
	At         time.Time `json:"publishedAt"`
}

// fits 判断链路是否适用于单元的某个版本。
func (c *operatorChain) fits(v *version) bool {
	return c.UnitVersion == v.Version || c.ConfigDigest != "" && c.ConfigDigest == v.ChainDigest
}

// chainNumbers 返回全部链路版本号，从新到旧。
func (o *object) chainNumbers() []int {
	numbers := make([]int, 0, len(o.Chains))
	for n := range o.Chains {
		numbers = append(numbers, n)
	}
	slices.Sort(numbers)
	slices.Reverse(numbers)
	return numbers
}

// latestChain 返回最新的链路版本，没有时为 nil。
func (o *object) latestChain() *operatorChain {
	if numbers := o.chainNumbers(); len(numbers) > 0 {
		return o.Chains[numbers[0]]
	}
	return nil
}

// chainFor 返回适用于单元版本 v 的最新链路，没有时为 nil。
func (o *object) chainFor(v *version) *operatorChain {
	for _, n := range o.chainNumbers() {
		if o.Chains[n].fits(v) {
			return o.Chains[n]
		}
	}
	return nil
}

// withChain 返回附上链路计算包的单元版本副本，存储的版本不变。
func (v *version) withChain(c *operatorChain) *version {
	if c == nil {
		return v
	}
	out := *v
	out.RulePackage, out.chain = c.Package, c.Version
	if out.RuleReview == nil {
		out.RuleReview = c.Review
	}
	return &out
}

// unitSnapshot 为单元版本附上应使用的链路：Release 中为锁定的链路，其余为适用的最新链路。
// 旧 Release 没有锁定链路，使用当时随单元版本保存的计算包。
func (t *tenantState) unitSnapshot(o *object, v *version) *version {
	if t.release != nil {
		return v.withChain(o.Chains[t.release.Current[chainKind+"/"+o.Code]])
	}
	return v.withChain(o.chainFor(v))
}

// effectiveUnitVersion 返回主题实际使用的单元版本号。最新版本还没有对应链路时，
// 使用最新链路所依据的版本，避免规则与加工步骤对不上。
func (o *object) effectiveUnitVersion() int {
	if o.CurrentVersion == nil {
		return 0
	}
	current := o.Versions[*o.CurrentVersion]
	if current == nil || current.ChainDigest == "" || o.chainFor(current) != nil {
		return *o.CurrentVersion
	}
	chain := o.latestChain()
	if chain == nil {
		return *o.CurrentVersion
	}
	best := 0
	for n, v := range o.Versions {
		if !v.Retired && chain.fits(v) && n > best {
			best = n
		}
	}
	if best == 0 {
		return *o.CurrentVersion
	}
	return best
}

const (
	chainReady   = "ready"
	chainStale   = "stale"
	chainMissing = "missing"
	chainNone    = "none"
)

// unitChainState 说明单元最新版本与链路的关系：已就绪、待更新、尚无链路，或没有规则而不需要链路。
func (o *object) unitChainState() (state string, unitVersion int, chain *operatorChain) {
	unitVersion = o.effectiveUnitVersion()
	if unitVersion == 0 {
		return chainMissing, 0, nil
	}
	current := o.Versions[*o.CurrentVersion]
	if current == nil {
		return chainMissing, 0, nil
	}
	if chain = o.chainFor(current); chain != nil {
		return chainReady, unitVersion, chain
	}
	if current.ChainDigest == "" && !sceneHasRules(current.Config) {
		return chainNone, unitVersion, nil
	}
	if unitVersion == *o.CurrentVersion {
		return chainMissing, unitVersion, nil
	}
	return chainStale, unitVersion, o.latestChain()
}

// chainStateView 是分析单元的链路状态，供单元页、主题页与 Release 页展示。
func (o *object) chainStateView() body {
	state, unitVersion, chain := o.unitChainState()
	out := body{"state": state, "unitVersion": unitVersion}
	if chain != nil {
		out["version"] = chain.Version
	}
	return out
}

// sameChainSteps 判断两个预览链路的输入与加工步骤是否相同，生成时间不计。
func sameChainSteps(raw json.RawMessage, chain *previewChain) bool {
	var stored executionPackage
	return json.Unmarshal(raw, &stored) == nil && stored.Chain != nil &&
		jsonFingerprint([]any{stored.Chain.Inputs, stored.Chain.Calls}) == jsonFingerprint([]any{chain.Inputs, chain.Calls})
}

// chainBlockers 返回一个链路妨碍发版的核验问题。早期链路没有记录核验结果，取发布时另存的单元结论判断；
// 两处都没有记录的无从判断，不拦截。
func (s *Server) chainBlockers(rq *request, code string, c *operatorChain) ([]string, error) {
	if c.Checked {
		return releaseBlockers(c.Unverified), nil
	}
	var p executionPackage
	if rq.tx == nil || json.Unmarshal(c.Package, &p) != nil || p.Chain == nil {
		return nil, nil
	}
	rows, err := rq.tx.Query(rq.r.Context(), `SELECT generated_at, COALESCE(result->'unitConclusion'->'unverified','[]'::jsonb)
		FROM rulehub_effect_preview_history WHERE tenant_id=$1 AND kind=$2 AND object_code=$3`,
		rq.tenant.ID, versionConclusionKind, versionConclusionKey(code, c.UnitVersion))
	if err != nil {
		return nil, err
	}
	var out []string
	var at time.Time
	var reasons []string
	_, err = pgx.ForEachRow(rows, []any{&at, &reasons}, func() error {
		if at.Truncate(time.Microsecond).Equal(p.Chain.At.Truncate(time.Microsecond)) {
			out = releaseBlockers(reasons)
		}
		return nil
	})
	return out, err
}

// chainSettled 判断最近一次编排不需要产生新的链路版本：步骤与现有链路相同，且没有带来更好的核验结果。
// 现有链路未通过核验而这次通过时，即使步骤相同也要发布新版本，否则主题会一直不能发版。
func (s *Server) chainSettled(rq *request, code string, existing *operatorChain, steps *previewChain, unverified []string) (bool, error) {
	if existing == nil || !sameChainSteps(existing.Package, steps) {
		return false, nil
	}
	if len(releaseBlockers(unverified)) > 0 {
		return true, nil
	}
	blockers, err := s.chainBlockers(rq, code, existing)
	return len(blockers) == 0, err
}

// addChain 为单元版本 v 新增一个链路版本。
func (o *object) addChain(rq *request, v *version, raw json.RawMessage, review *ruleReview, note string) *operatorChain {
	next := &operatorChain{Version: 1, UnitVersion: v.Version, Package: raw, Review: review, ChangeNote: note,
		By: rq.account.user, ByAccount: rq.account.subject, ByName: rq.account.displayName, At: time.Now().UTC()}
	if latest := o.latestChain(); latest != nil {
		next.Version = latest.Version + 1
	}
	if review == nil {
		next.ConfigDigest = v.ChainDigest
	}
	if o.Chains == nil {
		o.Chains = map[int]*operatorChain{}
	}
	o.Chains[next.Version] = next
	return next
}

// publishPreviewChain 把当前操作人最近一次编排发布为单元版本 v 的链路。预览不可用时返回原因；
// 步骤与适用的最新链路相同时不产生新版本，见 chainSettled。
func (s *Server) publishPreviewChain(rq *request, o *object, v *version, note string) (*operatorChain, string, error) {
	state, steps, err := s.previewReleaseState(rq, &object{Code: o.Code, Config: v.Config})
	if err != nil {
		return nil, "", err
	}
	if !state.Ready {
		return nil, state.Reason, nil
	}
	if settled, err := s.chainSettled(rq, o.Code, o.chainFor(v), steps, state.Notes); err != nil || settled {
		return nil, "", err
	}
	raw, err := json.Marshal(executionPackage{Chain: steps})
	if err != nil {
		return nil, "", err
	}
	if err := saveVersionConclusion(rq, o.Code, v.Version, *state.GeneratedAt); err != nil {
		return nil, "", err
	}
	chain := o.addChain(rq, v, raw, nil, note)
	chain.Checked, chain.Unverified = true, state.Notes
	return chain, "", nil
}

// chainAwaiting 返回正等待这次编排的单元版本：最新版本还没有适用的链路，且编排所依据的配置与它一致。
// 链路已就绪、不需要链路，或编排的是尚未发布的改动时返回 nil。
func (o *object) chainAwaiting(digest string) *version {
	if o == nil || digest == "" || o.CurrentVersion == nil {
		return nil
	}
	if state, _, _ := o.unitChainState(); state != chainStale && state != chainMissing {
		return nil
	}
	if v := o.Versions[*o.CurrentVersion]; v != nil && v.ChainDigest == digest {
		return v
	}
	return nil
}

// followPreviewChain 在编排完成后补上单元最新版本缺少的链路。单元先发布、后编排时，发布那一刻没有可用的编排，
// 若不在此补上，主题会一直停在旧的单元与链路组合。须在编排结果写入历史预览之后调用。
//
// 只处理确实缺少链路的版本；链路已就绪时，是否换成新的编排仍由作者在「链路版本」中决定。结论有未通过的核验、
// 操作人没有发布权限时同样留给人工处理。补发失败不影响编排结果，只记录日志。没有补发时返回 nil。
func (s *Server) followPreviewChain(rq *request, code string, config json.RawMessage, report *topicConclusionReport) body {
	digest := chainDigest(config)
	if s.store.db == nil || report == nil || len(report.Unverified) > 0 || rq.tenant.Resources["scenes"][code].chainAwaiting(digest) == nil {
		return nil
	}
	published, err := s.publishAwaitingChain(rq, code, digest)
	if err != nil {
		slog.WarnContext(rq.r.Context(), "publish chain after orchestration", "request_id", rq.id, "code", code, "error", err)
		return nil
	}
	return published
}

// publishAwaitingChain 是 followPreviewChain 的写入部分。编排期间不持有事务，因此在短事务内锁定并重读最新状态，
// 重新核对权限与版本后再发布，不覆盖期间的其他修改。
func (s *Server) publishAwaitingChain(rq *request, code, digest string) (body, error) {
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	tenant, err := s.store.load(ctx, tx, rq.tenant.ID, true)
	if err != nil {
		return nil, err
	}
	latest := *rq
	latest.tx, latest.tenant = tx, tenant
	o := tenant.Resources["scenes"][code]
	v := o.chainAwaiting(digest)
	if v == nil || o.DeletedAt != nil || !latest.canOpenScope(tenant) || !latest.canManageObject("scenes", o) || !s.editableConfig(&latest, "scenes", o.Config) {
		return nil, nil
	}
	chain, reason, err := s.publishPreviewChain(&latest, o, v, "编排完成后自动发布")
	if err != nil || chain == nil {
		if reason != "" {
			slog.InfoContext(ctx, "chain not published after orchestration", "request_id", rq.id, "code", code, "reason", reason)
		}
		return nil, err
	}
	tenant.ReleaseRevision++
	latest.audit("scene.chain.publish", code)
	if err := s.store.save(ctx, tx, tenant); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return body{"version": chain.Version, "unitVersion": chain.UnitVersion}, nil
}

// draftAheadReason 说明草稿在发布后又有影响链路的修改。编排按草稿进行，结果不能用于已发布的版本 v，
// 此时再次编排没有作用，应发布单元。草稿与 v 一致时返回空。
func (o *object) draftAheadReason(v *version) string {
	if v.ChainDigest == "" || chainDigest(o.Config) == v.ChainDigest {
		return ""
	}
	return fmt.Sprintf("草稿在单元 v%d 发布后又有修改，编排按草稿进行，不能用于 v%d。请先编排当前草稿，再发布分析单元，链路会随单元一并发布。", v.Version, v.Version)
}

// chainView 是链路版本的概要，步骤另由 chainFlow 给出。
func (c *operatorChain) chainView() body {
	out := body{"version": c.Version, "unitVersion": c.UnitVersion, "changeNote": c.ChangeNote, "publishedAt": c.At, "publishedBy": c.By}
	if c.ByName != "" {
		out["publishedByName"] = c.ByName
	}
	if len(c.Unverified) > 0 {
		out["unverified"] = c.Unverified
	}
	var p executionPackage
	if json.Unmarshal(c.Package, &p) == nil && p.Chain != nil {
		out["steps"] = len(p.Chain.Calls)
	}
	return out
}

// chainCatalog 列出当前账号可见的算子链路：每个已发布单元使用中的链路版本、所属单元、发布时间与完整步骤。
// 还没有链路或不需要链路的单元不在清单中，其状态在单元页查看。
func (s *Server) chainCatalog(rq *request) body {
	items := []body{}
	for code, o := range rq.tenant.Resources["scenes"] {
		if rq.objectAccess(o) == "" || o.CurrentVersion == nil {
			continue
		}
		state, _, chain := o.unitChainState()
		if chain == nil {
			continue
		}
		item := chain.chainView()
		item["code"], item["name"], item["currentVersion"], item["state"] = code, nameOf(o.Config), *o.CurrentVersion, state
		item["flow"] = s.chainFlow(rq, o, chain)
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b body) int {
		return cmp.Or(b["publishedAt"].(time.Time).Compare(a["publishedAt"].(time.Time)), strings.Compare(a["code"].(string), b["code"].(string)))
	})
	return listing(items)
}

// operatorChains 处理分析单元的链路版本：GET 返回版本列表、当前状态以及能否发布；POST 把最近一次编排单独发布为新版本。
func (s *Server) operatorChains(rq *request, o *object) (any, int, error) {
	if rq.r.Method == http.MethodGet {
		items := []body{}
		for _, n := range o.chainNumbers() {
			items = append(items, o.Chains[n].chainView())
		}
		out := body{"items": items, "chain": o.chainStateView()}
		if o.CurrentVersion != nil && rq.objectAccess(o) == "edit" {
			v := o.Versions[*o.CurrentVersion]
			state, steps, err := s.previewReleaseState(rq, &object{Code: o.Code, Config: v.Config})
			if err != nil {
				return nil, 0, err
			}
			if state.Ready {
				settled, err := s.chainSettled(rq, o.Code, o.chainFor(v), steps, state.Notes)
				if err != nil {
					return nil, 0, err
				}
				if settled {
					state.Ready, state.Reason = false, "最近一次编排与当前链路版本相同。"
				}
			}
			if reason := o.draftAheadReason(v); reason != "" && !state.Ready && o.chainFor(v) == nil {
				state.Reason, out["draftAhead"] = reason, true
			}
			out["publishable"] = state
		}
		return out, 200, nil
	}
	if rq.r.Method != http.MethodPost {
		return nil, 0, missing()
	}
	if !rq.canManageObject("scenes", o) || !s.editableConfig(rq, "scenes", o.Config) {
		return nil, 0, denied()
	}
	var input struct {
		ExpectedChain int    `json:"expectedChainVersion"`
		ChangeNote    string `json:"changeNote"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	if o.CurrentVersion == nil {
		return nil, 0, issue(409, "UNIT_NOT_PUBLISHED", "请先发布分析单元，再发布算子链路", "")
	}
	latest := 0
	if chain := o.latestChain(); chain != nil {
		latest = chain.Version
	}
	if input.ExpectedChain != latest {
		return nil, 0, issue(409, "VERSION_CONFLICT", "算子链路已有新版本，请刷新后重试", "/expectedChainVersion")
	}
	current := o.Versions[*o.CurrentVersion]
	chain, reason, err := s.publishPreviewChain(rq, o, current, input.ChangeNote)
	if err != nil {
		return nil, 0, err
	}
	if reason != "" {
		reason = cmp.Or(o.draftAheadReason(current), reason)
		return nil, 0, issue(422, "PREVIEW_REQUIRED", reason, "")
	}
	if chain == nil {
		return nil, 0, issue(409, "CHAIN_UNCHANGED", "最近一次编排与当前链路版本相同，无需发布", "")
	}
	rq.tenant.ReleaseRevision++
	rq.audit("scene.chain.publish", o.Code)
	return chain.chainView(), 200, nil
}

// migrateOperatorChains 把旧单元版本中封存的计算包转为独立的链路版本，并让主题草稿改为跟随最新版本。
// 原版本中的计算包保留，已上线的旧 Release 继续按它执行。每个租户只处理一次。
func migrateOperatorChains(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT state FROM rulehub_tenants WHERE NOT (state ? 'chainPolicy') FOR UPDATE`)
	if err != nil {
		return err
	}
	tenants, err := pgx.CollectRows(rows, pgx.RowTo[tenantState])
	if err != nil {
		return err
	}
	for i := range tenants {
		tenants[i].splitOperatorChains()
		if err := (store{}).save(ctx, tx, &tenants[i]); err != nil {
			return err
		}
	}
	return nil
}

// splitOperatorChains 是 migrateOperatorChains 对一个租户的处理。
func (t *tenantState) splitOperatorChains() {
	for _, o := range t.Resources["scenes"] {
		numbers := make([]int, 0, len(o.Versions))
		for n := range o.Versions {
			numbers = append(numbers, n)
		}
		slices.Sort(numbers)
		for _, n := range numbers {
			v := o.Versions[n]
			if sceneHasRules(v.Config) {
				v.ChainDigest = chainDigest(v.Config)
			}
			if !hasRulePackage(v) {
				continue
			}
			next := &operatorChain{Version: len(o.Chains) + 1, UnitVersion: n, Package: v.RulePackage, Review: v.RuleReview,
				ChangeNote: v.ChangeNote, By: v.By, ByAccount: v.ByAccount, ByName: v.ByName, At: v.At}
			var p executionPackage
			if json.Unmarshal(v.RulePackage, &p) == nil && p.Chain != nil {
				next.ConfigDigest, next.Review = v.ChainDigest, nil
			}
			if o.Chains == nil {
				o.Chains = map[int]*operatorChain{}
			}
			o.Chains[next.Version] = next
		}
	}
	for _, o := range t.Resources["topics"] {
		if raw, err := followLatestUnits(o.Config); err == nil {
			o.Config = raw
		}
	}
	t.ChainPolicy = 1
}

// followLatestUnits 让主题配置中的每个单元跟随最新版本；没有变化时原样返回。
func followLatestUnits(raw json.RawMessage) (json.RawMessage, error) {
	topic, err := configDecode[topicConfig](raw)
	if err != nil || !topic.followLatest() {
		return raw, err
	}
	return json.Marshal(topic)
}

// followLatest 把全部章节改为跟随最新版本，返回是否有变化。
func (topic *topicConfig) followLatest() bool {
	changed := false
	topic.Sections = slices.Clone(topic.Sections)
	for i := range topic.Sections {
		unit := &topic.Sections[i]
		if !unit.FollowCurrent || unit.Version != 0 {
			unit.FollowCurrent, unit.Version = true, 0
			changed = true
		}
	}
	return changed
}
