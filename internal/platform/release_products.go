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
// 每组数据授权只生成一次；参数不完整或凭据未授权该发行版的组合跳过，由首次调用生成。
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
			if err := enqueueProductJob(ctx, rq.tx, rq.tenant.ID, topicCode, service.Code, key.ID, release.Version, input); err != nil {
				return err
			}
		}
	}
	return nil
}

// jobWriter 是登记任务所需的数据库接口，事务与连接池都满足。
type jobWriter interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// enqueueProductJob 登记一个生成或核对成品的任务。refresh 使任务不直接读取已有成品；
// 任务来源为 jobPurposeProduct，数据没有变化时仍沿用成品，不重新撰写。
func enqueueProductJob(ctx context.Context, db jobWriter, tenant, topic, service, keyID string, release int, input conclusionQuery) error {
	payload, err := json.Marshal(body{"params": input.Params, "sectionCode": input.SectionCode, "datasetId": input.DatasetID, "refresh": true})
	if err != nil {
		return err
	}
	var id string
	return db.QueryRow(ctx, `INSERT INTO rulehub_agent_jobs(job_id,key_id,scope_id,topic_code,operation,service_code,service_version,payload,payload_digest,purpose)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING job_id`, "job_"+randomToken(), keyID, tenant, topic, string(outputConclusions), service, release,
		json.RawMessage(payload), jsonDigest(payload), jobPurposeProduct).Scan(&id)
}

// refreshProducts 为近期用到、即将超过直接读取期限的成品登记核对任务。refresh_at 防止多个实例重复登记，
// 也使失败的核对间隔一段时间后才再次尝试。
func (s *Server) refreshProducts(ctx context.Context) error {
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `UPDATE rulehub_release_products p SET refresh_at=now() WHERE (tenant_id,service_code,release_version,product_key) IN (
		SELECT tenant_id,service_code,release_version,product_key FROM rulehub_release_products
		WHERE last_used_at>now()-$1::interval AND verified_at<now()-$2::interval AND (refresh_at IS NULL OR refresh_at<now()-$2::interval)
			AND EXISTS (SELECT 1 FROM rulehub_api_keys k WHERE k.key_id=rulehub_release_products.key_id AND k.revoked_at IS NULL)
		ORDER BY verified_at LIMIT 50 FOR UPDATE SKIP LOCKED)
		RETURNING tenant_id,topic_code,service_code,key_id,release_version,request`, productActiveSpan, productRefreshAge)
	if err != nil {
		return err
	}
	type due struct {
		tenant, topic, service, key string
		release                     int
		request                     json.RawMessage
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (due, error) {
		var d due
		err := row.Scan(&d.tenant, &d.topic, &d.service, &d.key, &d.release, &d.request)
		return d, err
	})
	if err != nil {
		return err
	}
	for _, d := range items {
		var input conclusionQuery
		if json.Unmarshal(d.request, &input) != nil {
			continue
		}
		if err := enqueueProductJob(ctx, tx, d.tenant, d.topic, d.service, d.key, d.release, input); err != nil {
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
	rows, err = rq.tx.Query(ctx, `SELECT service_version,CASE WHEN status='failed' THEN 'failed' ELSE 'pending' END,count(*) FROM rulehub_agent_jobs
		WHERE scope_id=$1 AND topic_code=$2 AND service_code=$3 AND purpose=$4 AND status<>'succeeded' AND expires_at>now() GROUP BY 1,2`,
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
