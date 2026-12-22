package platform

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// credentialTx 只在内存中应答凭据的保存与读取，使测试经过真实的读取入口而不连接数据库。
type credentialTx struct {
	pgx.Tx
	sealed []byte
}

// Exec 记下加密后的凭据。
func (tx *credentialTx) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	tx.sealed = args[2].([]byte)
	return pgconn.CommandTag{}, nil
}

// QueryRow 返回自身，由 Scan 写回凭据。
func (tx *credentialTx) QueryRow(context.Context, string, ...any) pgx.Row { return tx }

// Scan 对应凭据查询的唯一一列。
func (tx *credentialTx) Scan(dest ...any) error {
	*dest[0].(*[]byte) = tx.sealed
	return nil
}

// treeFixture 登记一个树形接口，response 可在测试中替换；请求体供登记接口解析。
func treeFixture(t *testing.T, response *string, nullable bool, payload string) (*Server, *request, engine.Table) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, *response) }))
	t.Cleanup(server.Close)
	table := engine.Table{ID: "tbl_tree", SourceID: "src_tree", Name: "树形收入", Kind: "apiResult", MetadataRevision: 1, SortKeyFieldIDs: []string{"entity"}, Fields: []engine.Field{
		{ID: "entity", ColumnName: "entity", Alias: "entity", Type: "string"},
		{ID: "parent", ColumnName: "_parentId", Alias: "parentId", Type: "string", Nullable: nullable},
	}}
	s := &Server{apiTester: apiconnection.NewTester(true)}
	var err error
	if s.credentials, err = newConnectionCredentials(make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	tenant := apiInputTenant(table)
	settings := apiconnection.Config{BaseURL: server.URL}
	tenant.Sources[table.SourceID] = sourceRegistration{ID: table.SourceID, API: &settings}
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(payload))
	r.Header.Set("Content-Type", "application/json")
	rq := &request{r: r, w: httptest.NewRecorder(), tenant: tenant, tx: &credentialTx{}, ownerMode: true, account: session{user: "author", platformAdmin: true}}
	secret, _ := json.Marshal(apiconnection.Credentials{})
	if err = s.credentials.put(r.Context(), rq.tx, tenant.ID, table.SourceID, string(secret)); err != nil {
		t.Fatal(err)
	}
	return s, rq, table
}

// TestAbsentFilterColumnReachesEveryReader 验证数据集自身过滤、临时筛选和算子链筛选都把过滤列传到物理接口。
func TestAbsentFilterColumnReachesEveryReader(t *testing.T) {
	const tree = `[{"entity":"A"},{"entity":"B","_parentId":"A"}]`
	const renamed = `[{"entity":"A"},{"entity":"B","parent_id":"A"}]`
	response := tree
	s, rq, table := treeFixture(t, &response, true, "{}")
	fields := []assetField{{ID: "entity"}, {ID: "parent"}}
	isNull := &engine.Condition{FieldID: "parent", Operator: "isNull"}
	base, err := s.newBusinessAsset(rq, assetSpec{Code: "tree", Name: "树形", Kind: "base", Parent: table.ID, Fields: fields}, "")
	if err != nil {
		t.Fatal(err)
	}
	roots, err := s.newBusinessAsset(rq, assetSpec{Code: "roots", Name: "根节点", Kind: "filtered", Parent: base.Table.ID, Fields: fields, Filter: isNull}, "")
	if err != nil {
		t.Fatal(err)
	}
	grants := rq.userDataGrants()
	filtered := assetQuery(base.Table)
	filtered.DataScope.FixedFilter = &engine.Condition{All: []engine.Condition{*isNull}}
	direct := assetQuery(table)
	direct.DataScope.FixedFilter = filtered.DataScope.FixedFilter
	columns := []engine.RelColumn{}
	for _, f := range base.Table.Fields {
		columns = append(columns, engine.RelColumn{ID: f.ID, Name: f.Alias, Type: f.Type})
	}
	parentAlias := base.Table.Fields[1].Alias
	chain := engine.Measure{Formula: "value", Left: engine.MeasureInput{Dataset: base.Table.ID, Op: "rows", Relation: &engine.Relation{
		Version: 1, Dataset: base.Table.ID, Fields: columns, Steps: []engine.RelStep{{Op: "isNull", Args: []string{parentAlias}}}}}}

	// 每个读取入口返回命中的行数。
	readers := map[string]func(filter bool) (int, error){
		"filtered dataset": func(filter bool) (int, error) {
			asset, n := roots, 0
			if !filter {
				asset = base
			}
			err := s.walkAssetResults(rq, asset, grants, nil, nil, nil, func(r engine.Result) error { n += len(r.Rows); return nil })
			return n, err
		},
		"temporary filter": func(filter bool) (int, error) {
			cfg, n := filtered, 0
			if !filter {
				cfg = assetQuery(base.Table)
			}
			err := s.walkAssetQuery(rq, base, grants, nil, nil, nil, cfg, func(r engine.Result) error { n += len(r.Rows); return nil })
			return n, err
		},
		"complete dataset": func(filter bool) (int, error) {
			cfg, n := filtered, 0
			if !filter {
				cfg = assetQuery(base.Table)
			}
			err := s.walkCompleteDataset(rq, cfg, "", grants, nil, engine.Options{}, func(r engine.Result) error { n += len(r.Rows); return nil })
			return n, err
		},
		"registered table page": func(filter bool) (int, error) {
			cfg := direct
			if !filter {
				cfg = assetQuery(table)
			}
			r, err := s.executeDatasetQuery(rq, cfg, "", grants, nil, engine.Options{}, false)
			return len(r.Rows), err
		},
		"dataset page": func(filter bool) (int, error) {
			cfg := filtered
			if !filter {
				cfg = assetQuery(base.Table)
			}
			r, err := s.executeDatasetQuery(rq, cfg, "", grants, nil, engine.Options{}, false)
			return len(r.Rows), err
		},
		"operator chain": func(filter bool) (int, error) {
			m, n := chain, 0
			if !filter {
				relation := *chain.Left.Relation
				relation.Steps = nil
				m.Left.Relation = &relation
			}
			_, err := s.walkTable(rq, m, grants, nil, nil, func(out relationOutput) error { n += len(out.Rows); return nil })
			return n, err
		},
	}
	for name, read := range readers {
		t.Run(name, func(t *testing.T) {
			response = tree
			if n, err := read(true); err != nil || n != 1 {
				t.Fatalf("a root without the key must match isNull: %d %v", n, err)
			}
			response = renamed
			if n, err := read(true); err == nil || asProblem(err).Code != "CONFIGURATION_UNAVAILABLE" || !strings.Contains(asProblem(err).Message, "「_parentId」") {
				t.Fatalf("a vanished filter column must fail and be named: %d %v", n, err)
			}
			if n, err := read(false); err != nil || n != 2 {
				t.Fatalf("an unfiltered column may be absent: %d %v", n, err)
			}
		})
	}
}

// TestReinferNullableKeepsDatasetsAvailable 验证应用「非空改可空」后登记已保存，下游数据集不会因依赖摘要变化而停用。
func TestReinferNullableKeepsDatasetsAvailable(t *testing.T) {
	response := `[{"entity":"A"},{"entity":"B","_parentId":"A"}]`
	s, rq, table := treeFixture(t, &response, false, `{"metadataRevision":1,"apply":true}`)
	base, err := s.newBusinessAsset(rq, assetSpec{Code: "tree", Name: "树形", Kind: "base", Parent: table.ID, Fields: []assetField{{ID: "entity"}, {ID: "parent"}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	read := func() error {
		return s.walkAssetResults(rq, base, rq.userDataGrants(), nil, nil, nil, func(engine.Result) error { return nil })
	}
	if err := read(); err == nil || !strings.Contains(asProblem(err).Message, "缺少计算所需字段") {
		t.Fatalf("a non-null column with a missing key must fail before the update: %v", err)
	}
	view, _, err := s.reinferResultTable(rq, rq.tenant.ResultRegistrations[table.ID])
	if err != nil {
		t.Fatal(err)
	}
	changes := view.(body)["appliedChanges"].([]reinferChange)
	stored := rq.tenant.ResultRegistrations[table.ID].Table
	if len(changes) != 1 || changes[0].Kind != "nullable" || stored.MetadataRevision != 2 || !slices.ContainsFunc(stored.Fields, func(f engine.Field) bool { return f.ID == "parent" && f.Nullable }) {
		t.Fatalf("unexpected update: %+v %+v", changes, stored)
	}
	if rq.tenant.assetBinding(base).Disabled {
		t.Fatal("relaxing nullability must not disable dependent datasets")
	}
	if err := read(); err != nil {
		t.Fatalf("the dataset must read after the update: %v", err)
	}
}
