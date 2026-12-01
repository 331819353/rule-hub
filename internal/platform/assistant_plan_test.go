package platform

import "testing"

func TestTopicHintsAreBoundedExcerpts(t *testing.T) {
	prompt := "先订单再库存，最后看履约"
	for _, tc := range []struct {
		hints []string
		ok    bool
	}{{nil, true}, {[]string{"订单", "库存"}, true}, {[]string{""}, false}, {[]string{" 订单"}, false}, {[]string{"利润"}, false}, {[]string{"订单", "订单"}, false}, {make([]string, 9), false}} {
		if validTopicHints(prompt, tc.hints) != tc.ok {
			t.Errorf("unexpected validation for %v", tc.hints)
		}
	}
}
