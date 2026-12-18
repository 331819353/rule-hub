package platform

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"rulehub/internal/engine"
)

// 算子的向量检索：发布算子时在后台把名称、描述、输出与参数说明转成向量存入 pgvector，检索时只需计算一次查询向量，
// 再按余弦相似度排序。向量模型单条约需数秒，因此从不在检索途中补算算子向量；缺少向量的算子仍按关键词参与。

const (
	// operatorQueryTimeout 是一次检索等待查询向量的时限，等不到时本次只用关键词。
	operatorQueryTimeout = 8 * time.Second
	// operatorQueryTTL 是查询向量在 Redis 中的保留时间。
	operatorQueryTTL = 7 * 24 * time.Hour
	// operatorIndexTimeout 与 operatorIndexWorkers 限制后台计算单个算子向量的时长与并发。
	operatorIndexTimeout = 60 * time.Second
	operatorIndexWorkers = 4
	// 余弦相似度换算为 0 至 1 的相关度：以 Qwen3-Embedding-4B 实测，无关的处理不超过约 0.52，对应的处理为 0.55 至 0.75。
	operatorSimilarityFloor = 0.45
	operatorSimilarityFull  = 0.75
	// operatorQueryInstruction 是查询侧的任务说明，能拉开相关与无关算子的差距；算子侧不加。
	operatorQueryInstruction = "Instruct: 根据要做的数据处理，检索能完成它的算子说明\nQuery: "
)

// operatorVectors 计算并保存算子向量。busy 记录正在计算的版本，避免同时重复请求。
type operatorVectors struct {
	model *sceneSearch
	busy  sync.Map
	// queries 是正在计算的查询向量。
	queries sync.Map
	slots   chan struct{}
}

// ConfigureOperatorSearch 启用算子的向量检索；model 为空时只用关键词。
func (s *Server) ConfigureOperatorSearch(endpoint, model, apiKey string) error {
	if strings.TrimSpace(model) == "" {
		return nil
	}
	search, err := newSceneSearch(endpoint, model, apiKey)
	if err != nil {
		return err
	}
	s.operatorVectors = &operatorVectors{model: search, slots: make(chan struct{}, operatorIndexWorkers)}
	return nil
}

// index 在后台为还没有向量的算子版本计算向量。不等待完成，失败时留待下次编排或发布再补。
func (v *operatorVectors) index(s *Server, tenantID, owner string, list []engine.CustomOperator) {
	if v == nil || s.store.db == nil || len(list) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		codes, versions := make([]string, len(list)), make([]int32, len(list))
		for i, d := range list {
			codes[i], versions[i] = d.Code, int32(d.Version)
		}
		rows, err := s.store.db.Query(ctx, `SELECT c.code,c.version FROM unnest($3::text[],$4::integer[]) c(code,version)
			WHERE NOT EXISTS(SELECT 1 FROM rulehub_operator_embeddings e WHERE e.tenant_id=$1 AND e.owner_id=$2 AND e.code=c.code AND e.version=c.version AND e.model=$5)`,
			tenantID, owner, codes, versions, v.model.cacheModel)
		if err != nil {
			slog.Warn("operator vectors unavailable", "error", err)
			return
		}
		missing := map[operatorRef]bool{}
		for rows.Next() {
			var ref operatorRef
			if rows.Scan(&ref.Code, &ref.Version) == nil {
				missing[ref] = true
			}
		}
		rows.Close()
		var group sync.WaitGroup
		for _, d := range list {
			ref := operatorRef{d.Code, d.Version}
			key := tenantID + "/" + owner + "/" + customOperatorID(d)
			if !missing[ref] {
				continue
			}
			if _, running := v.busy.LoadOrStore(key, true); running {
				continue
			}
			group.Add(1)
			go func() {
				defer group.Done()
				defer v.busy.Delete(key)
				v.slots <- struct{}{}
				defer func() { <-v.slots }()
				one, cancel := context.WithTimeout(ctx, operatorIndexTimeout)
				defer cancel()
				title, rest := operatorText(d)
				vectors := v.model.embed(one, []string{sceneEmbeddingText(title + "。" + rest)})
				if len(vectors) == 0 {
					slog.Warn("operator vector not created", "operator", d.Code, "version", d.Version)
					return
				}
				if _, err := s.store.db.Exec(one, `INSERT INTO rulehub_operator_embeddings(tenant_id,owner_id,code,version,model,embedding)
					VALUES($1,$2,$3,$4,$5,$6::text::vector) ON CONFLICT (tenant_id,owner_id,code,version,model) DO UPDATE SET embedding=EXCLUDED.embedding`,
					tenantID, owner, d.Code, d.Version, v.model.cacheModel, vectorText(vectors[0])); err != nil {
					slog.Warn("save operator vector", "operator", d.Code, "error", err)
				}
			}()
		}
		group.Wait()
	}()
}

// pendingVector 是一次查询向量的计算；done 关闭后 vector 可读，失败时为空。
type pendingVector struct {
	done   chan struct{}
	vector []float32
}

// query 返回查询向量的计算，相同查询只算一次。计算在后台进行，调用方等不到时先用关键词，稍后的检索仍可用上结果。
// 算过的向量存入 Redis，规则没有改动时后续编排直接使用。
func (v *operatorVectors) query(cache *redis.Client, text string) *pendingVector {
	key := "rulehub:local:operator-query:v1:" + fingerprint([]string{v.model.cacheModel, text})
	item := &pendingVector{done: make(chan struct{})}
	if running, loaded := v.queries.LoadOrStore(key, item); loaded {
		return running.(*pendingVector)
	}
	go func() {
		defer v.queries.Delete(key)
		defer close(item.done)
		ctx, cancel := context.WithTimeout(context.Background(), operatorIndexTimeout)
		defer cancel()
		if cache != nil {
			if raw, err := cache.Get(ctx, key).Bytes(); err == nil && json.Unmarshal(raw, &item.vector) == nil && len(item.vector) > 0 {
				return
			}
		}
		v.slots <- struct{}{}
		defer func() { <-v.slots }()
		vectors := v.model.embed(ctx, []string{operatorQueryInstruction + text})
		if len(vectors) == 0 {
			return
		}
		item.vector = vectors[0]
		if raw, err := json.Marshal(item.vector); err == nil && cache != nil {
			_ = cache.Set(ctx, key, raw, operatorQueryTTL).Err()
		}
	}()
	return item
}

// operatorSimilarity 返回一次编排使用的语义检索方法；没有配置向量模型时为 nil。
func (s *Server) operatorSimilarity(ctx context.Context, tenantID, owner string) func([]engine.CustomOperator, string) map[string]float64 {
	v := s.operatorVectors
	if v == nil || s.store.db == nil {
		return nil
	}
	return func(list []engine.CustomOperator, query string) map[string]float64 {
		if len(list) == 0 {
			return nil
		}
		started := time.Now()
		pending := v.query(s.dailyCache, query)
		timer := time.NewTimer(operatorQueryTimeout)
		defer timer.Stop()
		select {
		case <-pending.done:
		case <-timer.C:
		case <-ctx.Done():
			return nil
		}
		select {
		case <-pending.done:
		default:
			slog.Warn("operator search fell back to keywords", "reason", "query vector still pending")
			return nil
		}
		vector := pending.vector
		if len(vector) == 0 {
			slog.Warn("operator search fell back to keywords", "reason", "query vector failed", "duration_ms", time.Since(started).Milliseconds())
			return nil
		}
		codes, versions := make([]string, len(list)), make([]int32, len(list))
		for i, d := range list {
			codes[i], versions[i] = d.Code, int32(d.Version)
		}
		rows, err := s.store.db.Query(ctx, `SELECT e.code,1-(e.embedding <=> $6::text::vector) FROM rulehub_operator_embeddings e
			JOIN unnest($3::text[],$4::integer[]) c(code,version) ON c.code=e.code AND c.version=e.version
			WHERE e.tenant_id=$1 AND e.owner_id=$2 AND e.model=$5 AND vector_dims(e.embedding)=$7`,
			tenantID, owner, codes, versions, v.model.cacheModel, vectorText(vector), len(vector))
		if err != nil {
			slog.Warn("operator vector search", "error", err)
			return nil
		}
		defer rows.Close()
		out := map[string]float64{}
		for rows.Next() {
			var code string
			var similarity float64
			if rows.Scan(&code, &similarity) == nil {
				out[code] = similarity
			}
		}
		slog.Info("operator vector search", "candidates", len(list), "scored", len(out), "duration_ms", time.Since(started).Milliseconds())
		return out
	}
}

// prepareOperatorQueries 在编排开始时提前计算各条规则的查询向量，只在算子多到需要检索时进行。
func (s *Server) prepareOperatorQueries(job *unitAnalysisJob) {
	if s.operatorVectors == nil || len(job.scripts.all()) <= operatorInlineLimit {
		return
	}
	for _, text := range job.operatorQueries() {
		s.operatorVectors.query(s.dailyCache, text)
	}
}

// parallelRank 同时检索多条查询，向量请求因此并行，整体等待接近一次查询的时长。
func parallelRank(list []engine.CustomOperator, queries []string, semantic func([]engine.CustomOperator, string) map[string]float64, limit int) [][]operatorMatch {
	out := make([][]operatorMatch, len(queries))
	slots := make(chan struct{}, 8)
	var group sync.WaitGroup
	for i, query := range queries {
		group.Add(1)
		go func() {
			defer group.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			out[i] = rankOperators(slices.Clone(list), query, "", semantic, limit)
		}()
	}
	group.Wait()
	return out
}
