package apiconnection

import "testing"

// TestFixedInputBlank 覆盖普通参数与 JSON 参数内部位置的空值判断。
func TestFixedInputBlank(t *testing.T) {
	const fixed = `org=&year=2026&flag=0&list=%5B%5D&q=%5B%7B%22value%22%3A%22%22%7D%2C%7B%22value%22%3A%22A%22%7D%5D`
	for path, want := range map[string]bool{"/org": true, "/year": false, "/flag": false, "/list": true, "/none": true, "/q/0/value": true, "/q/1/value": false, "/q": false} {
		if got := FixedInputBlank(fixed, path); got != want {
			t.Errorf("%s: %t", path, got)
		}
	}
}
