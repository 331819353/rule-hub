package platform

import (
	"encoding/json"
	"net/url"
	"slices"
	"testing"

	"rulehub/internal/apiconnection"
	"rulehub/internal/dbconnection"
)

func TestLegacyIAMSourceDoesNotExposeSharedAuthorization(t *testing.T) {
	registration := sourceRegistration{
		ID: "src_iam", TokenConfigured: true, HeadersConfigured: true,
		API: &apiconnection.Config{BaseURL: "https://api.example.com", AuthType: "haier_iam", AuthHeader: "X-Legacy-Token", AuthPrefix: "Bearer"},
	}
	rq := &request{account: session{user: "admin"}, tenant: &tenantState{
		Members: map[string]string{"admin": "tenant_admin"}, Status: "formal",
		SourceChecks: map[string]sourceCheck{registration.ID: {Status: "passed"}},
	}}
	summary := (&Server{}).sourceSummary(rq, registration, sourceConnection{API: registration.API})
	for _, key := range []string{"authHeader", "authPrefix", "lastTest"} {
		if _, ok := summary[key]; ok {
			t.Errorf("the IAM summary still includes %s from the old credential mode", key)
		}
	}
	if summary["credentialConfigured"] != false || summary["headersConfigured"] != true || summary["authType"] != "haier_iam" {
		t.Errorf("unexpected IAM summary: %#v", summary)
	}
	standard := "standard"
	settings, _, err := (sourceInput{AuthType: &standard}).apiSettings(*registration.API)
	if err != nil || settings.AuthHeader != "Authorization" || settings.AuthPrefix != "" {
		t.Errorf("switching to standard authentication reused the old IAM header or prefix: %+v, %v", settings, err)
	}
}

func TestAPIFixedQueryInput(t *testing.T) {
	const base = "https://reports.example/monthly"
	const raw = "paramCollection=%7B%22region%22%3A%22华东%22%7D&label=A%2BB&label=A%26B&empty="
	for _, input := range []sourceInput{
		{BaseURL: new(base + "?" + raw)},
		{BaseURL: new(base), QueryParams: new("?" + raw)},
	} {
		input.ConnectorType = new("api")
		input.QueryInputs = new([]string{"/empty", "/paramCollection/region"})
		settings, _, credentials, err := input.newConnection()
		if err != nil {
			t.Fatal(err)
		}
		values, err := url.ParseQuery(credentials.QueryParams)
		if err != nil {
			t.Fatal(err)
		}
		if settings.API.BaseURL != base || values.Get("paramCollection") != `{"region":"华东"}` ||
			!slices.Equal(values["label"], []string{"A+B", "A&B"}) || !values.Has("empty") {
			t.Fatalf("query input did not round-trip: base=%s query=%v", settings.API.BaseURL, values)
		}
	}
	for _, tc := range []struct {
		input sourceInput
		field string
	}{
		{sourceInput{BaseURL: new(base + "?q=x#fragment")}, "/baseUrl"},
		{sourceInput{BaseURL: new(base + "?q=x"), QueryParams: new("q=y")}, "/queryParams"},
		{sourceInput{BaseURL: new(base), QueryParams: new("q=%zz")}, "/queryParams"},
		{sourceInput{BaseURL: new(base), QueryParams: new("=x")}, "/queryParams"},
		{sourceInput{BaseURL: new(base + "?year="), QueryInputs: new([]string{"/absent"})}, "/queryInputs"},
		{sourceInput{BaseURL: new(base + "?q=x"), AuthType: new("haier_iam")}, "/queryParams"},
	} {
		input := tc.input
		input.ConnectorType = new("api")
		_, _, _, err := input.newConnection()
		if p, ok := err.(*problem); !ok || p.Field != tc.field {
			t.Errorf("got %v, want validation error for %s", err, tc.field)
		}
	}
}

func TestEditAPIInputWithoutLegacyDefault(t *testing.T) {
	previous, err := apiconnection.Normalize(apiconnection.Config{BaseURL: "https://reports.example", QueryInputs: []string{"/legacy"}})
	if err != nil {
		t.Fatal(err)
	}
	// 仅校验编辑逻辑，不发请求。地址不设白名单，校验通过后进入参数检查。
	tester := apiconnection.NewTester(false)
	s := &Server{apiTester: tester}
	rq := &request{tenant: &tenantState{}}
	for _, tc := range []struct {
		name  string
		input sourceInput
		valid bool
	}{
		{"same template", sourceInput{RecordsPath: new("rows")}, true},
		{"new selection", sourceInput{QueryInputs: new([]string{"/legacy", "/unknown"})}, false},
		{"replaced template", sourceInput{QueryParams: new("other=x")}, false},
		{"changed address", sourceInput{BaseURL: new("https://other.example"), QueryInputs: new([]string{"/legacy"})}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := sourceRegistration{API: &previous}
			_, err := s.editAPIConnection(rq, &source, tc.input)
			if tc.valid {
				if err != nil || !slices.Equal(source.API.QueryInputs, previous.QueryInputs) {
					t.Fatalf("lost existing selection: %v, %v", source.API.QueryInputs, err)
				}
			} else if p, ok := err.(*problem); !ok || p.Field != "/queryInputs" {
				t.Fatalf("expected queryInputs rejection, got %v", err)
			}
		})
	}
}

func TestEditOracleProtocol(t *testing.T) {
	previous := dbconnection.Config{ConnectorType: "oracle", Host: "mock-oracle", Port: 1521, Database: "FREEPDB1", Username: "MOCK_APP", OracleProtocol: "tcp"}
	for _, tc := range []struct {
		name  string
		input sourceInput
		want  string
	}{
		{"omitted", sourceInput{}, "tcp"},
		{"explicit", sourceInput{OracleProtocol: new("TCPS")}, "tcps"},
		{"reset to default", sourceInput{OracleProtocol: new("")}, ""},
		{"switch connector", sourceInput{ConnectorType: new("mysql"), Host: new("mock-mysql"), Port: new(3306), Database: new("mock_data"), Username: new("mock_app")}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.input.databaseSettings(previous)
			if err != nil || got.OracleProtocol != tc.want {
				t.Fatalf("oracleProtocol=%q, err=%v, want %q", got.OracleProtocol, err, tc.want)
			}
		})
	}
}

func TestSceneReferencesToTable(t *testing.T) {
	matching := json.RawMessage(`{"dataScope":{"tableId":"tbl_source"},"otherSetting":true}`)
	unrelated := json.RawMessage(`{"dataScope":{"tableId":"tbl_other"}}`)
	otherField := json.RawMessage(`{"description":"tbl_source"}`)
	multiple := json.RawMessage(`{"datasets":[{"tableId":"tbl_other"},{"tableId":"tbl_source"}]}`)
	cleared := json.RawMessage(`{"dataScope":{"tableId":"tbl_source"},"datasets":[]}`)
	scenes := map[string]*object{
		"draft":    {Config: matching},
		"history":  {Config: unrelated, Versions: map[int]*version{1: {Config: matching}, 2: {Config: matching}}},
		"retired":  {Config: unrelated, Versions: map[int]*version{1: {Config: matching, Retired: true}}},
		"other":    {Config: otherField, Versions: map[int]*version{1: {Config: unrelated}}},
		"empty":    {Config: json.RawMessage(`{}`)},
		"datasets": {Config: multiple},
		"cleared":  {Config: cleared},
	}
	if got := sceneReferencesToTable(scenes, "tbl_source"); !slices.Equal(got, []string{"datasets", "draft", "history", "retired"}) {
		t.Errorf("scene references = %v, want [datasets draft history retired]", got)
	}
	if got := sceneReferencesToTable(scenes, "tbl_unused"); len(got) != 0 {
		t.Errorf("unused table references = %v, want none", got)
	}
}

// TestDatabaseAddressUnrestricted 防止部署白名单被重新加入：主机、端口、服务名、账号和 Schema 都由用户填写。
// 数据库类型仍只接受三种业务来源。测试不发起连接。
func TestDatabaseAddressUnrestricted(t *testing.T) {
	for _, kind := range []string{"oracle", "mysql", "starrocks"} {
		input := sourceInput{ConnectorType: new(kind), Host: new("scan.db.example.invalid"), Port: new(15210), Database: new("edwsrv"),
			Username: new("DM_READER"), Password: new("fixture")}
		settings, _, _, err := input.newConnection()
		if err != nil || settings.Host != "scan.db.example.invalid" || settings.Port != 15210 || settings.Database != "edwsrv" {
			t.Fatal(kind, settings.Config, err)
		}
		previous := dbconnection.Config{ConnectorType: kind, Host: "mock-" + kind, Port: 1521, Database: "FREEPDB1", Username: "MOCK_APP"}
		if edited, err := input.databaseSettings(previous); err != nil || edited.Host != "scan.db.example.invalid" {
			t.Fatal("edit rejected", kind, err)
		}
	}
	input := sourceInput{ConnectorType: new("postgresql"), Host: new("db.example.invalid"), Port: new(5432), Database: new("app"), Username: new("app"), Password: new("fixture")}
	if _, _, _, err := input.newConnection(); err == nil || asProblem(err).Field != "/connectorType" {
		t.Fatal("platform database type accepted as a business source", err)
	}
}
