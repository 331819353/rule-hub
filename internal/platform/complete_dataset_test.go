package platform

import (
	"context"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

func TestReleaseSampleOverInteractiveScanWindow(t *testing.T) {
	dsn := os.Getenv("RULEHUB_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx := t.Context()
	pg, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("could not connect to test PostgreSQL")
	}
	defer pg.Close(context.Background())
	name := "rulehub_sample_" + digest(randomToken())[:12]
	relation := pgx.Identifier{"public", name}.Sanitize()
	if _, err = pg.Exec(ctx, "CREATE TABLE "+relation+"(id integer PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	defer pg.Exec(context.Background(), "DROP TABLE "+relation)
	if _, err = pg.Exec(ctx, "INSERT INTO "+relation+" SELECT generate_series(1, 10003)"); err != nil {
		t.Fatal(err)
	}
	c := pg.Config()
	conn := dbconnection.Config{ConnectorType: "postgresql", Host: c.Host, Port: int(c.Port), Username: c.User, Database: c.Database}
	s := &Server{}
	s.prober, err = dbconnection.NewProber("")
	if err != nil {
		t.Fatal(err)
	}
	target, err := s.prober.ResultTarget(conn)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := target.Describe(ctx, c.Password, dbconnection.Relation{Schema: "public", Table: name})
	if err != nil {
		t.Fatal(err)
	}
	table, err := registrationMetadata("source", "Sample", descriptor, []resultFieldInput{{ColumnName: "id", Alias: "id"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	grantSet := map[string]grant{table.ID: {}}
	scope := &tenantState{ID: "test", Sources: map[string]sourceRegistration{"source": {ID: "source", Connection: &conn}},
		ResultRegistrations: map[string]resultRegistration{table.ID: {Table: table, Relation: descriptor}},
		MemberGrants:        map[string]map[string]grant{"reader": grantSet},
	}
	tx, err := pg.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "CREATE TEMP TABLE rulehub_connection_credentials(tenant_id text,source_id text,sealed_password bytea,PRIMARY KEY(tenant_id,source_id))"); err != nil {
		t.Fatal(err)
	}
	s.credentials, err = newConnectionCredentials(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.credentials.put(ctx, tx, scope.ID, "source", c.Password); err != nil {
		t.Fatal(err)
	}
	rq := &request{r: httptest.NewRequest("POST", "/", nil).WithContext(ctx), tx: tx, tenant: scope, account: session{user: "reader"}}
	id := table.Fields[0].ID
	cfg := engine.Config{Name: "Sample", DataScope: engine.Scope{TableID: table.ID}, Columns: []engine.ConfigColumn{{FieldID: id, Label: "ID", Visible: true}}}
	sample, err := s.collectEffectSample(rq, cfg, "", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(sample.Rows) != 3 || sample.Rows[0].Data["id"] != int64(1) || sample.Rows[2].Data["id"] != int64(3) || !sample.Truncated || sample.ScanLimited {
		t.Fatalf("unexpected large-table release sample %+v", sample.Result)
	}
	cfg.LogicRules = []engine.Rule{{RuleID: "skip", Name: "Skip", Enabled: true, Order: 1, Condition: engine.Condition{FieldID: id, Operator: "lte", Value: 10000}, Action: engine.Action{Type: "dropRow"}}}
	sample, err = s.collectEffectSample(rq, cfg, "", 3)
	if err != nil || len(sample.Rows) != 0 || !sample.Truncated || !sample.ScanLimited {
		t.Fatalf("sample scan limit lost: rows %d, truncated %t, scanLimited %t, err %v", len(sample.Rows), sample.Truncated, sample.ScanLimited, err)
	}
}
