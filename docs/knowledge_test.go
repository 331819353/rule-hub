package knowledge

import (
	"strings"
	"testing"
)

func TestVersionedSearch(t *testing.T) {
	p := Search("分析单元发布版本")
	if len(p) == 0 || len(p) > 4 {
		t.Fatal(p)
	}
	for _, v := range p {
		if !strings.HasPrefix(v.ID, "docs/") || v.Text == "" {
			t.Fatal(v)
		}
	}
	if len(Search("!")) != 0 {
		t.Fatal("unsupported query should not invent evidence")
	}
}
