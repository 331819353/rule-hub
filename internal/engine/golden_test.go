package engine

import (
	"crypto/sha256"
	_ "embed"
	"fmt"
	"strings"
	"testing"
)

//go:embed testdata/datafusion.golden
var baseline string

// checkSnapshot 核对切换前逐例保存的结果摘要（SHA-256 前 16 字节），避免在产品或测试中维护第二套执行器。
func checkSnapshot(t *testing.T, index int, name, value string) {
	t.Helper()
	expected := strings.Fields(baseline)
	if index >= len(expected) || expected[index] != fmt.Sprintf("%x", sha256.Sum256([]byte(value)))[:32] {
		t.Errorf("用例 %d %s 与切换前的结果不同，实际 %.200s", index, name, value)
	}
}
