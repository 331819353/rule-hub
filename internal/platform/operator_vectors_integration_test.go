//go:build rulehub_integration

package platform

import (
	"context"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"rulehub/internal/engine"
	"rulehub/internal/sharedservices"
)

// TestOperatorVectorSearch 用部署环境的向量模型与 pgvector 走完发布、计算向量、检索与停用：用词完全不同的说法须找到对应算子，
// 无关需求不得达到查重门槛，重名时自动加序号，没有用到的算子停用。数据写在临时账号名下，结束时全部删除。
func TestOperatorVectorSearch(t *testing.T) {
	model := os.Getenv("RULEHUB_OPERATOR_EMBEDDING_MODEL")
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" || model == "" {
		t.Skip("requires the configured embedding model and project PostgreSQL")
	}
	ctx := t.Context()
	db, err := sharedservices.OpenPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	key := os.Getenv("RULEHUB_PI_MODEL_API_KEY")
	if path := os.Getenv("RULEHUB_PI_MODEL_API_KEY_FILE"); key == "" && path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		key = strings.TrimSpace(string(raw))
	}
	options, err := sharedservices.RedisOptions()
	if err != nil {
		t.Fatal(err)
	}
	cache := redis.NewClient(options)
	defer cache.Close()
	s := &Server{store: store{db}, dailyCache: cache}
	if err = s.ConfigureOperatorSearch(strings.TrimSuffix(os.Getenv("RULEHUB_PI_MODEL_URL"), "/")+"/embeddings", model, key); err != nil {
		t.Fatal(err)
	}
	owner := "rulehub_check_" + randomToken()[:12]
	defer func() {
		for _, table := range []string{"rulehub_operator_embeddings", "rulehub_operator_versions", "rulehub_script_drafts"} {
			if _, err := db.Exec(context.WithoutCancel(ctx), "DELETE FROM "+table+" WHERE owner_id=$1", owner); err != nil {
				t.Error(table, err)
			}
		}
	}()
	rq := &request{tenant: &tenantState{ID: defaultContentScope}, r: httptest.NewRequestWithContext(ctx, "POST", "/", nil)}
	rq.account.user = owner
	list := append(searchCatalog(), engine.CustomOperator{Code: "bin_pack", Name: "按容量顺序装箱分批", Category: "annotate", Version: 1, Script: "x", Output: "行数不变，新增批次号",
		Description: "按排序字段升序，依序把每行数值累加装入批次，累计超过容量上限时另起新批次"})
	var developed []developedOperator
	for i, d := range append(list, list[0]) {
		d.Version, d.Origin, d.Source = 0, "agent", "编排「核对」时自动开发"
		saved, err := s.publishDeveloped(ctx, rq, scriptAuthorOutcome{Definition: d, Summary: "核对"}, operatorDemand{Purpose: d.Description})
		if err != nil {
			t.Fatal(err)
		}
		if i == len(list) && saved.Code != "abc_grade_2" {
			t.Fatal("a taken code must get a suffix", saved.Code)
		}
		developed = append(developed, developedOperator{Code: saved.Code, Version: saved.Version, Name: saved.Name})
	}
	for wait, ready := time.Now(), 0; ready < len(list); time.Sleep(time.Second) {
		if err = db.QueryRow(ctx, "SELECT count(*) FROM rulehub_operator_embeddings WHERE owner_id=$1", owner).Scan(&ready); err != nil || time.Since(wait) > 50*time.Second {
			t.Fatal("vectors not created", ready, err)
		}
	}
	started := time.Now()
	queries := []string{"帕累托二八法则划分重点客户", "货物依次装车，装满就换下一辆", "把标签列里逗号隔开的内容分行", "取销售额最高的十家店", "预测下个月的销量"}
	semantic := s.operatorSimilarity(ctx, rq.tenant.ID, owner)
	first := parallelRank(list, queries, semantic, 2)
	t.Log("first round of", len(queries), "queries in", time.Since(started).Round(time.Millisecond), "matched", len(slices.DeleteFunc(first, func(m []operatorMatch) bool { return len(m) == 0 })))
	// 首轮没等到的向量在后台算完并存入 Redis，之后的检索不再请求模型。
	for _, query := range queries {
		<-s.operatorVectors.query(s.dailyCache, query).done
	}
	started = time.Now()
	results := parallelRank(list, queries, semantic, 2)
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("cached queries took %v", elapsed)
	} else {
		t.Log("cached round in", elapsed.Round(time.Millisecond))
	}
	for i, want := range []string{"abc_grade", "bin_pack", "text_split", "top_rows", ""} {
		keywords := rankOperators(list, queries[i], "", nil, 1)
		t.Log(queries[i], results[i], "keywords only:", len(keywords))
		if want != "" && (len(results[i]) == 0 || results[i][0].definition.Code != want) || want == "" && len(results[i]) > 0 && results[i][0].score >= operatorNearScore {
			t.Errorf("%s: %+v", queries[i], results[i])
		}
	}
	settled := s.settleDeveloped(rq, developed, []engine.CustomOperator{{Code: "abc_grade", Version: 1}})
	var active int
	if err = db.QueryRow(ctx, "SELECT count(*) FROM rulehub_operator_versions WHERE owner_id=$1 AND retired_at IS NULL", owner).Scan(&active); err != nil || active != 1 || !settled[0].Used || settled[1].Used {
		t.Fatal(active, settled, err)
	}
}
