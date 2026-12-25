package datafusion

import (
	"bytes"
	"testing"
)

// TestRegistry 要求同一份 YAML 同时提供全部入口，禁止未知字段、混入第二份配置及重复契约。
func TestRegistry(t *testing.T) {
	if Engine() != "datafusion" || len(Methods()) != 75 || len(Nodes()) != 25 || len(registered.Processing) != 10 || !HasQuery("query_dataset") || HasProcess("sql") || HasRelation("script") {
		t.Fatal("算子清单覆盖范围异常")
	}
	for _, test := range [][2]string{
		{"version: 1", "version: 2"}, {"engine: datafusion", "engine: other"}, {"queries:", "unknown: 1\nqueries:"},
		{"[filter, derive", "[filter, filter"}, {"arity: 0", "arity: 3"}, {"method: like", "method: notLike"},
		{"stage: read", "stage: invalid"}, {"queries:", "queries: [x]\nqueries:"},
	} {
		raw := bytes.Replace(manifest, []byte(test[0]), []byte(test[1]), 1)
		if _, err := parseRegistry(raw); err == nil {
			t.Error("accepted", test)
		}
	}
	if _, err := parseRegistry(append(bytes.Clone(manifest), []byte("\n---\nversion: 1")...)); err == nil {
		t.Fatal("第二份配置未被拒绝")
	}
	first := Methods()[0].Method
	Methods()[0].Method = "changed"
	delete(Nodes(), "scan")
	if Methods()[0].Method != first || Nodes()["scan"].Version != 1 {
		t.Fatal("调用方修改了清单")
	}
}
