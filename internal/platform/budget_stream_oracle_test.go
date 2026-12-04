package platform

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	goora "github.com/sijms/go-ora/v2"
	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// Runs the normal published-budget query against scripts/oracle-operations.sql,
// a real Pi service and a PostgreSQL connection-local credentials table.
// Oracle is read-only. The independent SQL query aggregates the whole scope at once.
func TestOraclePublishedBudgetStream(t *testing.T) {
	raw := os.Getenv("RULEHUB_TEST_BUDGET_ORACLE")
	if raw == "" {
		t.Skip("set RULEHUB_TEST_BUDGET_ORACLE for the read-only Oracle and Pi integration test")
	}
	var conn dbconnection.Config
	if err := json.Unmarshal([]byte(raw), &conn); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	password := os.Getenv("RULEHUB_TEST_BUDGET_PASSWORD")
	source, err := os.ReadFile(os.Getenv("RULEHUB_TEST_BUDGET_SCRIPT"))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{}
	s.credentials, err = newConnectionCredentials(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ConfigurePiAgent(os.Getenv("RULEHUB_TEST_BUDGET_PI"), os.Getenv("RULEHUB_TEST_BUDGET_PI_TOKEN")); err != nil {
		t.Fatal(err)
	}
	target, err := dbconnection.NewResultTarget(conn)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := target.Describe(ctx, password, dbconnection.Relation{Schema: conn.Schema, Table: "OP_SALES_DETAIL_WIDE"})
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"STAT_DATE", "ORGANIZATION_ID", "CHANNEL_CODE", "CATEGORY_CODE", "CHANNEL_NAME", "NET_REVENUE", "BUDGET_REVENUE"}
	var fields []resultFieldInput
	for _, name := range names {
		fields = append(fields, resultFieldInput{ColumnName: name, Alias: strings.ToLower(name)})
	}
	table, err := registrationMetadata("oracle", "预算明细", descriptor, fields, "ORGANIZATION_ID")
	if err != nil {
		t.Fatal(err)
	}
	entry := resultRegistration{Table: table, Relation: descriptor, Organizations: []string{"EAST", "SOUTH"}}
	scope := &tenantState{ID: "integration", Sources: map[string]sourceRegistration{"oracle": {ID: "oracle", Connection: &conn}}, ResultRegistrations: map[string]resultRegistration{table.ID: entry}}
	pg, err := pgx.Connect(ctx, os.Getenv("RULEHUB_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("could not connect to test PostgreSQL")
	}
	defer pg.Close(ctx)
	tx, err := pg.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "CREATE TEMP TABLE rulehub_connection_credentials(tenant_id text,source_id text,sealed_password bytea,PRIMARY KEY(tenant_id,source_id)) ON COMMIT DROP"); err != nil {
		t.Fatal(err)
	}
	if err := s.credentials.put(ctx, tx, scope.ID, "oracle", password); err != nil {
		t.Fatal(err)
	}
	rq := &request{w: httptest.NewRecorder(), r: httptest.NewRequest("POST", "/api/v1/topics/budget/data", nil).WithContext(ctx), tenant: scope, tx: tx}
	binding, _ := s.resolveTable(scope, table.ID)
	cfg := engine.Config{Name: "Budget", DataScope: engine.Scope{TableID: table.ID}}
	var allowed, shown []string
	for _, f := range table.Fields {
		allowed = append(allowed, f.ID)
		if slices.Contains([]string{"STAT_DATE", "CHANNEL_NAME", "NET_REVENUE", "BUDGET_REVENUE"}, f.ColumnName) {
			shown = append(shown, f.ID)
			cfg.Columns = append(cfg.Columns, engine.ConfigColumn{FieldID: f.ID, Label: f.Alias, Visible: true})
		}
	}
	slices.Sort(shown)
	principal := &caller{Data: map[string]grant{table.ID: {Organizations: entry.Organizations, Usable: allowed, Readable: allowed}}}
	script := publishedRuleScript{packageSource: packageSource{DatasetID: "budget", Source: string(source)}, SHA256: scriptDigest(string(source)), Grain: "day", FieldIDs: shown, Views: []string{"overview", "periods", "channels"}}
	snapshot, _, err := s.publishedDatasetSnapshot(rq, time.Now(), principal, reference{}, cfg, binding, "预算", publicDataset{DatasetID: "budget", Fields: shown}, script, "budget", nil)
	if err != nil {
		t.Fatal(err)
	}
	actual := snapshot.output("")
	count, got := snapshot.Count, snapshot.Groups
	db, err := sql.Open("oracle", goora.BuildUrl(conn.Host, conn.Port, conn.Database, conn.Username, password, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Match the registered fixture schema and avoid interpolating configuration as SQL.
	expect, err := db.QueryContext(ctx, `SELECT TO_CHAR(stat_date,'YYYY-MM-DD'),channel_name,COUNT(*),
		TO_CHAR(SUM(net_revenue)*100,'TM9'),TO_CHAR(SUM(budget_revenue)*100,'TM9'),
		TO_CHAR(SUM(net_revenue-budget_revenue)*100,'TM9'),
		TO_CHAR(ROUND(SUM(net_revenue)*10000/NULLIF(SUM(budget_revenue),0)),'TM9')
		FROM OPS_DEMO.OP_SALES_DETAIL_WIDE WHERE organization_id IN ('EAST','SOUTH')
		GROUP BY GROUPING SETS ((),(stat_date),(stat_date,channel_name))`)
	if err != nil {
		t.Fatal(err)
	}
	defer expect.Close()
	var want []dbconnection.BudgetAggregate
	for expect.Next() {
		var group dbconnection.BudgetAggregate
		var period, channel sql.NullString
		if err := expect.Scan(&period, &channel, &group.Rows, &group.Actual, &group.Budget, &group.Gap, &group.Attainment); err != nil {
			t.Fatal(err)
		}
		group.Period, group.Channel = period.String, channel.String
		want = append(want, group)
	}
	if err := expect.Err(); err != nil {
		t.Fatal(err)
	}
	if count <= 1000 || len(got) == 0 || got[0].Rows != count || actual["resultRowCount"] != count || actual["verification"] != "oracle_verified" || !sameBudgetGroups(got, want) {
		t.Fatalf("Oracle comparison failed, rows=%d groups=%d expected=%d", count, len(got), len(want))
	}
	conclusions := actual["conclusions"].([]body)
	if len(conclusions) != 1 || conclusions[0]["kind"] != "budgetStatus" || conclusions[0]["status"] != "below" ||
		conclusions[0]["evidence"].(dbconnection.BudgetAggregate).Gap != "-665498352" {
		t.Fatalf("incorrect budget conclusion from the authorized totals: %+v", conclusions)
	}
	// Offset two same-period, same-channel observations by one cent in opposite
	// directions. Group evidence stays identical, but the source key/value
	// tuples no longer match the independent Oracle records.
	stop := errors.New("sample captured")
	err = s.walkCompleteDataset(rq, cfg, "budget", principal.Data, nil, engine.Options{PublicFieldIDs: shown, IncludeSourceKeys: true}, func(page engine.Result) error {
		sample := effectSample{Result: page, budget: &budgetProfile{period: "stat_date", channel: "channel_name", actual: "net_revenue", budget: "budget_revenue"}}
		input, keys, err := budgetScriptInput(sample, "budget")
		if err != nil {
			return err
		}
		for i, row := range input.Rows[1:] {
			if row.Channel != input.Rows[0].Channel || row.Period != input.Rows[0].Period {
				continue
			}
			observed := []budgetScriptRow{input.Rows[0], row}
			before := referenceBudgetFixture(observed)
			a, _ := new(big.Int).SetString(observed[0].Actual, 10)
			b, _ := new(big.Int).SetString(observed[1].Actual, 10)
			observed[0].Actual = a.Add(a, big.NewInt(1)).String()
			observed[1].Actual = b.Sub(b, big.NewInt(1)).String()
			if !sameBudgetGroups(before, referenceBudgetFixture(observed)) {
				t.Fatal("invalid compensating-change fixture")
			}
			err = target.RecalculateOracleBudgetBatches(ctx, password, descriptor, table, entry.Organizations, dbconnection.OracleBudgetColumns{Period: "STAT_DATE", Channel: "CHANNEL_NAME", Actual: "NET_REVENUE", Budget: "BUDGET_REVENUE"}, [][]any{keys[0], keys[i+1]}, observed, func([]dbconnection.BudgetAggregate) error { return nil })
			if !errors.Is(err, dbconnection.ErrOracleBudgetSample) {
				t.Fatalf("compensating changes were accepted: %v", err)
			}
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatalf("could not verify compensating changes: %v", err)
	}
	t.Logf("Oracle and Pi matched all %d groups, %d rows, actual cents=%s, budget cents=%s, attainment bps=%s", len(got), count, got[0].Actual, got[0].Budget, *got[0].Attainment)
}
