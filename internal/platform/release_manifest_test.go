package platform

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestJSONDigestSurvivesPostgresNumberRepresentation(t *testing.T) {
	raw := json.RawMessage(`{"z":-0.0, "x":[1.230e2,9007199254740993123456]}`)
	fromDB := json.RawMessage(`{"x": [123.0, 9007199254740993123456], "z": 0.0}`)
	if jsonDigest(raw) != jsonDigest(fromDB) || jsonDigest(raw) == jsonDigest(json.RawMessage(`{"x":[123.0,9007199254740993123457],"z":0}`)) {
		t.Fatal("canonical JSON digest must preserve semantic numeric identity and significant digits")
	}
}

// roundTripReleaseState 在共享验收时直接查询 JSONB 转换，不创建或修改任何表。
func roundTripReleaseState(t *testing.T, raw []byte) []byte {
	t.Helper()
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") == "1" {
		db := testSharedPostgres(t, "")
		if err := db.QueryRow(t.Context(), "SELECT $1::jsonb", json.RawMessage(raw)).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	var value any
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	reordered, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return reordered
}
