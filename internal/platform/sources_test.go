package platform

import (
	"encoding/json"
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
	settings, err := (sourceInput{AuthType: &standard}).apiSettings(*registration.API)
	if err != nil || settings.AuthHeader != "Authorization" || settings.AuthPrefix != "" {
		t.Errorf("switching to standard authentication reused the old IAM header or prefix: %+v, %v", settings, err)
	}
}

func TestEditOracleProtocol(t *testing.T) {
	previous := dbconnection.Config{ConnectorType: "oracle", Host: "warehouse", Port: 1521, Database: "reports", Username: "reader", OracleProtocol: "tcp"}
	for _, tc := range []struct {
		name  string
		input sourceInput
		want  string
	}{
		{"omitted", sourceInput{}, "tcp"},
		{"explicit", sourceInput{OracleProtocol: new("TCPS")}, "tcps"},
		{"reset to default", sourceInput{OracleProtocol: new("")}, ""},
		{"switch connector", sourceInput{ConnectorType: new("mysql")}, ""},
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
