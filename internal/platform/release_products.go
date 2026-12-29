package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// 发行版的结论成品。Release 只锁定配置时，每次对外调用都要由模型重新撰写，延迟与成败取决于模型当次的表现。
// 这里把撰写好的结论按「发行版 + 参数 + 数据授权」保存：
//   - 发版后由后台任务按常用参数生成，之后的调用直接读取；
//   - 超过 productFreshWindow 没有核对数据时，先重放算子链路（不调用模型），加工结果没有变化就沿用成品，有变化才重新撰写；
//   - 近期用到的成品由后台定时核对，调用方通常不需要等待。

const (
	// productFormat 参与成品编号，保存内容的含义变化时修改它，旧成品不再命中。
	productFormat = "release-product/v1"
	// productFreshWindow 内核对过数据的成品直接返回，不读取数据源。
	productFreshWindow = time.Hour
	// productRefreshAge 是后台开始核对的间隔，短于 productFreshWindow，使成品在过期前完成核对。
	productRefreshAge = 40 * time.Minute
	// productActiveSpan 内被调用过的成品才由后台核对，避免为不再使用的参数持续读取数据源。
	productActiveSpan = 24 * time.Hour
	// productFallbackAge 是数据源暂时不可用时，仍可使用已有成品的最长时间（从上次核对算起）。
	productFallbackAge = 24 * time.Hour
	// productWarmLimit 是一次发版为每组数据授权预先生成的参数组合上限。
	productWarmLimit = 20

	// jobPurposeCall 与 jobPurposeProduct 是任务的来源：调用方提交，或平台生成成品。
	jobPurposeCall    = "call"
	jobPurposeProduct = "product"

	// productTimeHeader 告诉调用方结论依据的数据最近一次核对的时间，只在直接读取成品时提供。
	productTimeHeader = "X-RuleHub-Data-Verified-At"
)

// productRef 指明一份成品。Request 是调用方传入的参数与章节，后台据此重新生成。
type productRef struct {
	tenant, service, topic, keyID string
	version                       int
	key                           string
	request                       conclusionQuery
}

// releaseProduct 是已保存的成品。
type releaseProduct struct {
	payload     conclusionPayload
	digest      string
	degraded    string
	generatedAt time.Time
	verifiedAt  time.Time
}

// productKey 计算成品编号。参数取归一化并补上默认值之后的结果，省略参数与传入默认值因此命中同一份；
// 各数据集实际使用的查询条件一并计入，随日期变化的自动参数在换日后得到新的编号。
func productKey(plan *conclusionPlan, grantScope string, input conclusionQuery) string {
	inputs := []any{productFormat, plan.params, grantScope, input.SectionCode, input.DatasetID}
	for _, section := range plan.sections {
		for _, ds := range section.datasets {
			inputs = append(inputs, section.entry.Code, ds.dataset.DatasetID, ds.applied, ds.datasetConfig.APIParameterValues)
		}
	}
	return jsonFingerprint(inputs)
}

// proofs 列出计划涉及的数据授权，直接读取成品时也据此复核权限。
func (plan *conclusionPlan) proofs(rq *request, c *caller) []resultDatasetProof {
	var out []resultDatasetProof
	for _, section := range plan.sections {
		for _, ds := range section.datasets {
			if ds.unavailable == nil {
				out = append(out, resultDatasetProof{ds.binding.Table.ID, sourceEffectScope(rq, ds.binding, c.Data[ds.binding.Table.ID])})
			}
		}
	}
	return out
}

// productDigest 汇总撰写结论所依据的内容：各单元的加工结果、完整性与设计思路。须在撰写之前计算，撰写会替换单元报告。
func productDigest(units []topicUnitConclusion, design string) string {
	inputs := []any{design}
	for _, unit := range units {
		inputs = append(inputs, unit.SectionCode, unit.Unit, unit.Status, unit.design, unit.Report, unit.facts)
		if unit.material != nil {
			for _, in := range unit.material.inputs {
				inputs = append(inputs, in.ID, in.Name, in.Rows)
			}
		}
	}
	return jsonFingerprint(inputs)
}

// loadProduct 读取一份成品，没有时返回 nil。
func (s *Server) loadProduct(ctx context.Context, ref productRef) (*releaseProduct, error) {
	var raw json.RawMessage
	var degraded *string
	p := &releaseProduct{}
	err := s.store.db.QueryRow(ctx, `SELECT payload,data_digest,degraded,generated_at,verified_at FROM rulehub_release_products
		WHERE tenant_id=$1 AND service_code=$2 AND release_version=$3 AND product_key=$4`, ref.tenant, ref.service, ref.version, ref.key).
		Scan(&raw, &p.digest, &degraded, &p.generatedAt, &p.verifiedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	payload, ok := extractConclusionPayload(raw)
	if !ok {
		return nil, nil
	}
	if degraded != nil {
		p.degraded = *degraded
	}
	p.payload = payload
	return p, nil
}

// saveProduct 保存新撰写的成品。warm 为真表示后台生成，不算作一次使用，也不改动已记录的 Key。保存失败不影响本次交付。
func (s *Server) saveProduct(ctx context.Context, ref productRef, payload conclusionPayload, digest string, degraded any, warm bool) {
	request, _ := json.Marshal(body{"params": ref.request.Params, "sectionCode": ref.request.SectionCode, "datasetId": ref.request.DatasetID})
	_, err := s.store.db.Exec(ctx, `INSERT INTO rulehub_release_products
		(tenant_id,service_code,release_version,product_key,topic_code,key_id,request,payload,data_digest,degraded)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		ON CONFLICT (tenant_id,service_code,release_version,product_key) DO UPDATE SET
			key_id=CASE WHEN $11 THEN rulehub_release_products.key_id ELSE EXCLUDED.key_id END,request=EXCLUDED.request,payload=EXCLUDED.payload,data_digest=EXCLUDED.data_digest,degraded=EXCLUDED.degraded,
			generated_at=now(),verified_at=now(),refresh_at=NULL,
			last_used_at=CASE WHEN $11 THEN rulehub_release_products.last_used_at ELSE now() END`,
		ref.tenant, ref.service, ref.version, ref.key, ref.topic, ref.keyID, json.RawMessage(request), payload.asBody(), digest, degraded, warm)
	if err != nil {
		slog.WarnContext(ctx, "release product not saved", "topic", ref.topic, "release", ref.version, "error", err)
	}
}

// touchProduct 更新成品的使用与核对时间。verified 表示已确认加工结果没有变化；used 表示由调用方使用，
// 此时一并改记这次调用的 Key：后台核对以它的身份执行，生成成品的 Key 撤销后仍能继续核对。
func (s *Server) touchProduct(ctx context.Context, ref productRef, verified, used bool) {
	if _, err := s.store.db.Exec(ctx, `UPDATE rulehub_release_products SET
		verified_at=CASE WHEN $5 THEN now() ELSE verified_at END,
		refresh_at=CASE WHEN $5 THEN NULL ELSE refresh_at END,
		last_used_at=CASE WHEN $6 THEN now() ELSE last_used_at END,
		key_id=CASE WHEN $6 THEN $7 ELSE key_id END
		WHERE tenant_id=$1 AND service_code=$2 AND release_version=$3 AND product_key=$4`,
		ref.tenant, ref.service, ref.version, ref.key, verified, used, ref.keyID); err != nil {
		slog.WarnContext(ctx, "release product not updated", "topic", ref.topic, "release", ref.version, "error", err)
	}
}

// fresh 判断成品能否不核对数据直接返回。
func (p *releaseProduct) fresh(now time.Time) bool {
	return p != nil && now.Sub(p.verifiedAt) < productFreshWindow
}

// reusable 判断加工结果与撰写时相同，可以沿用。使用过备用结论的成品在核对时重新撰写，争取恢复为完整结论。
// rewrite 表示调用方主动要求重新生成：即使数据没有变化也不沿用，否则每次得到的都是同一份结论。
// 后台核对同样带 refresh，但只在数据有变化时重写，由调用处按任务来源区分。
func (p *releaseProduct) reusable(digest string, rewrite bool) bool {
	return !rewrite && p != nil && p.degraded == "" && p.digest == digest
}

// fallback 在数据源暂时不可用时给出已有成品，并在末尾写明依据的数据时间；成品过旧或错误与数据源无关时返回假。
func (p *releaseProduct) fallback(ctx context.Context, err error, now time.Time) (conclusionPayload, bool) {
	if p == nil || now.Sub(p.verifiedAt) > productFallbackAge || !degradableDatasetError(ctx, err) {
		return conclusionPayload{}, false
	}
	payload := p.payload
	at := p.verifiedAt.In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04")
	payload.Sections = append(slices.Clone(payload.Sections), topicConclusionBlock{Heading: "数据时间", Layout: "paragraphs",
		Items: []string{fmt.Sprintf("数据源暂时无法读取，以上结论依据 %s 核对过的数据。", at)}})
	return payload, true
}

// warmRelease 在发布事务中登记生成成品的任务，提交后由后台执行：默认参数，加上旧发行版近期用到的参数组合。
// 同一主题一次只执行一个任务，其余组合依次接续。每组数据授权只生成一次；参数不完整或凭据未授权该发行版的组合跳过，由首次调用生成。
func (s *Server) warmRelease(rq *request, topicCode string, service *object, release *version) error {
	ctx := rq.r.Context()
	if s.skillAgent() == nil || s.store.db == nil || rq.tx == nil {
		return nil
	}
	cfg, err := configDecode[serviceConfig](release.Config)
	if err != nil {
		return err
	}
	requests := []json.RawMessage{json.RawMessage(`{"params":{}}`)}
	rows, err := rq.tx.Query(ctx, `SELECT request FROM rulehub_release_products WHERE tenant_id=$1 AND service_code=$2 AND last_used_at>now()-interval '7 days'
		GROUP BY request ORDER BY max(last_used_at) DESC LIMIT $3`, rq.tenant.ID, service.Code, productWarmLimit)
	if err != nil {
		return err
	}
	recent, err := pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
	if err != nil {
		return err
	}
	requests = append(requests, recent...)
	rows, err = rq.tx.Query(ctx, "SELECT "+apiKeyColumns+" FROM rulehub_api_keys WHERE revoked_at IS NULL AND topic_scopes->>$1::text=$2 ORDER BY key_id", topicCode, rq.tenant.ID)
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (apiKey, error) { return scanAPIKey(row) })
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	var tasks []productTask
	for _, key := range keys {
		access, _, granted, _, err := key.access(rq, rq.tenant, topicCode, "conclusion-services", release.Version)
		if err != nil || granted.Version != release.Version {
			continue
		}
		view := *rq
		if view.useReleaseManifest(release) != nil {
			continue
		}
		topicVersion := cfg.topicReference().storedSnapshot(view.tenant)
		if topicVersion == nil {
			continue
		}
		for _, raw := range requests {
			var input conclusionQuery
			if json.Unmarshal(raw, &input) != nil || input.Params == nil {
				continue
			}
			input = input.forSubject(topicCode)
			plan, err := s.planConclusion(&view, access, cfg, topicVersion, input)
			if err != nil {
				slog.InfoContext(ctx, "release product skipped", "topic", topicCode, "release", release.Version, "reason", asProblem(err).Message)
				continue
			}
			id := productKey(plan, s.dataGrantScope(rq.tenant, access.Data), input)
			if seen[id] {
				continue
			}
			seen[id] = true
			task, err := newProductTask(key.ID, release.Version, input)
			if err != nil {
				return err
			}
			tasks = append(tasks, task)
		}
	}
	return replaceProductJobs(ctx, rq.tx, rq.tenant.ID, topicCode, service.Code, tasks)
}

// productTask 是一份待生成或核对的成品：以哪个 Key 的身份、对哪个发行版、按什么参数执行。
type productTask struct {
	KeyID   string          `json:"keyId"`
	Release int             `json:"release"`
	Payload json.RawMessage `json:"payload"`
}

// newProductTask 组成一份成品任务。refresh 使任务不直接读取已有成品；
// 任务来源为 jobPurposeProduct，数据没有变化时仍沿用成品，不重新撰写。
func newProductTask(keyID string, release int, input conclusionQuery) (productTask, error) {
	payload, err := json.Marshal(body{"params": input.Params, "sectionCode": input.SectionCode, "datasetId": input.DatasetID, "refresh": true})
	return productTask{KeyID: keyID, Release: release, Payload: payload}, err
}

// productQueueLock 是登记成品任务的事务级咨询锁编号。发版与后台登记都先取得它，
// 多个实例同时登记时也不会为同一主题各建一个任务。
const productQueueLock = 7230418851

// insertProductJob 登记一个成品任务，其余任务记在 followups 中，由 refreshProducts 在它结束后逐个接续。
// 调用方须已持有 productQueueLock，并确认该主题没有未结束的成品任务。
func insertProductJob(ctx context.Context, tx pgx.Tx, tenant, topic, service string, tasks []productTask) error {
	if len(tasks) == 0 {
		return nil
	}
	rest, err := json.Marshal(append([]productTask{}, tasks[1:]...))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO rulehub_agent_jobs(job_id,key_id,scope_id,topic_code,operation,service_code,service_version,payload,payload_digest,purpose,followups)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, "job_"+randomToken(), tasks[0].KeyID, tenant, topic, string(outputConclusions), service, tasks[0].Release,
		tasks[0].Payload, jsonDigest(tasks[0].Payload), jobPurposeProduct, json.RawMessage(rest))
	return err
}

// replaceProductJobs 在发版时登记该主题的成品任务，取代旧发行版尚未开始的任务。
// 正在执行的任务不中断，新任务接在它之后，因此同一主题始终只有一个未结束的任务。
func replaceProductJobs(ctx context.Context, tx pgx.Tx, tenant, topic, service string, tasks []productTask) error {
	if len(tasks) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", productQueueLock); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM rulehub_agent_jobs WHERE scope_id=$1 AND topic_code=$2 AND purpose=$3 AND status='queued'", tenant, topic, jobPurposeProduct); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE rulehub_agent_jobs SET followups='[]' WHERE scope_id=$1 AND topic_code=$2 AND purpose=$3 AND followups<>'[]'", tenant, topic, jobPurposeProduct); err != nil {
		return err
	}
	all, err := json.Marshal(tasks)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE rulehub_agent_jobs SET followups=$4 WHERE job_id=(SELECT job_id FROM rulehub_agent_jobs
		WHERE scope_id=$1 AND topic_code=$2 AND purpose=$3 AND status='running' AND expires_at>now() ORDER BY available_at DESC LIMIT 1) AND status='running'`,
		tenant, topic, jobPurposeProduct, json.RawMessage(all))
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	return insertProductJob(ctx, tx, tenant, topic, service, tasks)
}

// refreshProducts 为没有未结束任务的主题登记下一个成品任务，每个主题一次只登记一个：
// 先接续发版时留下的参数组合，再选近期用到、最久没有核对且即将超过直接读取期限的成品。
// 每分钟以及每个成品任务结束后执行。refresh_at 使失败的核对间隔一段时间后才再次尝试，期间先处理其他成品。
func (s *Server) refreshProducts(ctx context.Context) error {
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// 其他实例或发版正在登记时直接结束，下一次再处理。
	var locked bool
	if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", productQueueLock).Scan(&locked); err != nil || !locked {
		return err
	}
	// 旧版本会为同一主题重复登记，只留最早的一个；被移除的成品到期后会重新选中。
	tag, err := tx.Exec(ctx, `DELETE FROM rulehub_agent_jobs j WHERE purpose=$1 AND status='queued' AND EXISTS (SELECT 1 FROM rulehub_agent_jobs o
		WHERE o.scope_id=j.scope_id AND o.topic_code=j.topic_code AND o.purpose=$1 AND o.expires_at>now()
			AND (o.status='running' OR o.status='queued' AND (o.available_at,o.job_id)<(j.available_at,j.job_id)))`, jobPurposeProduct)
	if err != nil {
		return err
	}
	if n := tag.RowsAffected(); n > 0 {
		slog.InfoContext(ctx, "duplicate product jobs removed", "count", n)
	}
	type due struct {
		tenant, topic, service string
		tasks                  []productTask
	}
	rows, err := tx.Query(ctx, `UPDATE rulehub_agent_jobs j SET followups='[]' FROM (
		SELECT DISTINCT ON (scope_id,topic_code) job_id,followups FROM rulehub_agent_jobs d
		WHERE purpose=$1 AND status IN ('succeeded','failed') AND followups<>'[]' AND NOT EXISTS (SELECT 1 FROM rulehub_agent_jobs o
			WHERE o.scope_id=d.scope_id AND o.topic_code=d.topic_code AND o.purpose=$1 AND o.status IN ('queued','running') AND o.expires_at>now())
		ORDER BY scope_id,topic_code,expires_at DESC) d WHERE j.job_id=d.job_id
		RETURNING j.scope_id,j.topic_code,j.service_code,d.followups`, jobPurposeProduct)
	if err != nil {
		return err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (due, error) {
		var d due
		var raw json.RawMessage
		if err := row.Scan(&d.tenant, &d.topic, &d.service, &raw); err != nil {
			return d, err
		}
		return d, json.Unmarshal(raw, &d.tasks)
	})
	if err != nil {
		return err
	}
	for _, d := range items {
		// 登记之后被删除的 Key 不再有对应记录，跳过它的任务。
		var keys []string
		if err := tx.QueryRow(ctx, "SELECT coalesce(array_agg(key_id),'{}') FROM rulehub_api_keys WHERE revoked_at IS NULL").Scan(&keys); err != nil {
			return err
		}
		tasks := slices.DeleteFunc(d.tasks, func(t productTask) bool { return !slices.Contains(keys, t.KeyID) })
		if err := insertProductJob(ctx, tx, d.tenant, d.topic, d.service, tasks); err != nil {
			return err
		}
	}
	rows, err = tx.Query(ctx, `UPDATE rulehub_release_products SET refresh_at=now() WHERE (tenant_id,service_code,release_version,product_key) IN (
		SELECT tenant_id,service_code,release_version,product_key FROM (
			SELECT DISTINCT ON (tenant_id,topic_code) tenant_id,service_code,release_version,product_key,verified_at FROM rulehub_release_products p
			WHERE last_used_at>now()-$1::interval AND verified_at<now()-$2::interval AND (refresh_at IS NULL OR refresh_at<now()-$2::interval)
				AND EXISTS (SELECT 1 FROM rulehub_api_keys k WHERE k.key_id=p.key_id AND k.revoked_at IS NULL)
				AND NOT EXISTS (SELECT 1 FROM rulehub_agent_jobs o WHERE o.scope_id=p.tenant_id AND o.topic_code=p.topic_code AND o.purpose=$3
					AND o.status IN ('queued','running') AND o.expires_at>now())
			ORDER BY tenant_id,topic_code,verified_at) d ORDER BY verified_at LIMIT 50)
		RETURNING tenant_id,topic_code,service_code,key_id,release_version,request`, productActiveSpan, productRefreshAge, jobPurposeProduct)
	if err != nil {
		return err
	}
	items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (due, error) {
		var d due
		var key string
		var release int
		var request json.RawMessage
		if err := row.Scan(&d.tenant, &d.topic, &d.service, &key, &release, &request); err != nil {
			return d, err
		}
		var input conclusionQuery
		if json.Unmarshal(request, &input) != nil {
			return d, nil
		}
		task, err := newProductTask(key, release, input)
		d.tasks = []productTask{task}
		return d, err
	})
	if err != nil {
		return err
	}
	for _, d := range items {
		if err := insertProductJob(ctx, tx, d.tenant, d.topic, d.service, d.tasks); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// productStatus 汇总一个主题各发行版的成品情况，供发行版页面显示：已生成、正在生成与失败的数量。
func (s *Server) productStatus(rq *request, topicCode, serviceCode string) (map[int]body, error) {
	ctx, out := rq.r.Context(), map[int]body{}
	if rq.tx == nil {
		return out, nil
	}
	entry := func(version int) body {
		if out[version] == nil {
			out[version] = body{"ready": 0, "pending": 0, "failed": 0}
		}
		return out[version]
	}
	var version, count int
	var at time.Time
	rows, err := rq.tx.Query(ctx, `SELECT release_version,count(*),max(verified_at) FROM rulehub_release_products
		WHERE tenant_id=$1 AND service_code=$2 GROUP BY release_version`, rq.tenant.ID, serviceCode)
	if err != nil {
		return nil, err
	}
	if _, err = pgx.ForEachRow(rows, []any{&version, &count, &at}, func() error {
		e := entry(version)
		e["ready"], e["verifiedAt"] = count, at
		return nil
	}); err != nil {
		return nil, err
	}
	var status string
	// 尚未轮到的参数组合记在 followups 中，同样计入正在生成的数量。
	rows, err = rq.tx.Query(ctx, `WITH jobs AS (SELECT service_version,status,followups FROM rulehub_agent_jobs
		WHERE scope_id=$1 AND topic_code=$2 AND service_code=$3 AND purpose=$4 AND expires_at>now())
		SELECT version,state,count(*) FROM (
			SELECT service_version AS version,CASE WHEN status='failed' THEN 'failed' ELSE 'pending' END AS state FROM jobs WHERE status<>'succeeded'
			UNION ALL SELECT (f->>'release')::int,'pending' FROM jobs CROSS JOIN LATERAL jsonb_array_elements(followups) f) items GROUP BY 1,2`,
		rq.tenant.ID, topicCode, serviceCode, jobPurposeProduct)
	if err != nil {
		return nil, err
	}
	_, err = pgx.ForEachRow(rows, []any{&version, &status, &count}, func() error {
		entry(version)[status] = count
		return nil
	})
	return out, err
}

// deliverProduct 直接交付成品：复核凭据、订阅与数据授权后保存执行记录并返回，不读取数据源，也不调用模型。
func (s *Server) deliverProduct(rq *request, product *releaseProduct, ref productRef, deliver func(*request, conclusionPayload) error) error {
	rq.w.Header().Set(productTimeHeader, product.verifiedAt.UTC().Format(time.RFC3339))
	if product.degraded != "" {
		rq.degraded = &degradation{items: []string{product.degraded}}
	}
	var sse *conclusionSSEStream
	if rq.agentJob == nil {
		sse = newConclusionSSEStream(rq.w)
		sse.start(deliveryBudget + 15*time.Second)
		rq.sseStarted = true
	}
	work := *rq
	if err := deliver(&work, product.payload); err != nil {
		if sse != nil {
			sse.finishError(err)
		}
		return err
	}
	rq.tenant, rq.executionRecorded = work.tenant, true
	s.touchProduct(context.WithoutCancel(rq.r.Context()), ref, false, true)
	if sse != nil {
		_ = sse.finishConclusion(product.payload)
	}
	return nil
}
