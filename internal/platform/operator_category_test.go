package platform

import (
	"testing"

	"rulehub/internal/engine"
)

// TestEveryOperatorHasCategory 确保每个内置算子都归入一个已定义的类别，
// 新增算子漏填类别时测试失败；同时确认每个类别都至少有一个算子。
func TestEveryOperatorHasCategory(t *testing.T) {
	used := map[string]int{}
	for _, e := range operatorCatalog(nil).cards(false) {
		if categoryName(e.Category) == "" {
			t.Errorf("operator %s has no valid category (%q)", e.Method, e.Category)
		}
		used[e.Category]++
	}
	for _, c := range operatorCategories {
		if used[c.Key] == 0 {
			t.Errorf("category %s has no operator", c.Key)
		}
	}
	for method := range operatorCategoryOf {
		found := false
		for _, e := range operatorLibrary {
			found = found || e.Method == method
		}
		if !found {
			t.Errorf("operatorCategoryOf lists unknown method %s", method)
		}
	}
}

// TestSearchOperatorsByCategoryAndKeyword 检查按类别键、中文类别名和多个关键词的检索，
// 以及已发布组合算子按首步推导出的类别。
func TestSearchOperatorsByCategoryAndKeyword(t *testing.T) {
	custom := operatorCatalog{{Code: "top_five", Name: "前五名", Version: 1, Steps: []engine.OperatorStep{{Op: "sort", Order: "desc"}, {Op: "limit", N: 5}}}}
	cards := custom.cards(false)
	if got := searchOperators(cards, "time", ""); len(got) != 6 {
		t.Fatalf("time category should list 6 operators, got %d", len(got))
	}
	if got := searchOperators(cards, "筛选过滤", "区间"); len(got) != 2 || got[0].Method != "between" || got[1].Method != "notBetween" {
		t.Fatalf("filter + 区间 should find between/notBetween, got %+v", got)
	}
	if got := searchOperators(cards, "", "上年 同月"); len(got) != 1 || got[0].Method != "yoy" {
		t.Fatalf("every term must match, got %+v", got)
	}
	var top *operatorEntry
	for _, e := range searchOperators(cards, "order", "前五名") {
		top = &e
	}
	if top == nil || top.Stage != "custom" {
		t.Fatalf("published sort→limit composition must be categorised as order")
	}
	if got := searchOperators(cards, "nope", ""); len(got) != 0 {
		t.Fatalf("unknown category must match nothing, got %d", len(got))
	}
}
