package platform

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

func TestExtractDesignSections(t *testing.T) {
	unitDesign := `## 分析目标
打通供应链库存健康度与终端售后服务质量数据，及早发现断货风险、滞销积压及高严重度质量投诉隐患。

## 核心分析维度
1. **库存周转健康度**：按大区、仓配渠道与品类评估期初/期末库存、周转天数及滞销金额。
2. **售后履约与质量缺陷**：结合宽表维修工单、24小时及时率与投诉率定位薄弱服务大区。
3. **供应链与品控建议**：提出补货调拨、滞销去化与重点品类品控整改建议。`
	wantUnit := []string{"库存周转健康度", "售后履约与质量缺陷", "供应链与品控建议"}
	if got := extractDesignSections(unitDesign); !slices.Equal(got, wantUnit) {
		t.Fatalf("unit sections = %v, want %v", got, wantUnit)
	}

	topicDesign := `# 家电领域经营分析报告设计思路

## 报告定位
面向家电事业部管理层的周期性综合经营分析报告。

## 综合结构与分析重点
1. **执行摘要与整体经营判定**：汇总核心指标。
2. **跨单元归因联动**：打通因果链路。
3. **分域诊断要点**：提炼关键结论。
4. **分层级行动建议**：给出 P0/P1/P2 方案。`
	wantTopic := []string{"执行摘要与整体经营判定", "跨单元归因联动", "分域诊断要点", "分层级行动建议"}
	if got := extractDesignSections(topicDesign); !slices.Equal(got, wantTopic) {
		t.Fatalf("topic sections = %v, want %v", got, wantTopic)
	}

	mdHeadingsWithSublist := `## 一、销售表现
1. 华东地区表现：重点关注增速。
2. 华北地区表现：重点关注缺口。

## 二、库存健康度
1. 周转率：低于 7 天预警。
2. 滞销额：高于 60 天预警。`
	// Bare Markdown headings are analysis requirements, not output titles.
	if got := extractDesignSections(mdHeadingsWithSublist); len(got) != 0 {
		t.Fatalf("instruction headings must not define sections, got %v", got)
	}

	declaredHeadings := `## 展示标题
### 一、销售表现
1. 华东地区表现：重点关注增速。

### 二、库存健康度
1. 周转率：低于 7 天预警。`
	wantMD := []string{"销售表现", "库存健康度"}
	if got := extractDesignSections(declaredHeadings); !slices.Equal(got, wantMD) {
		t.Fatalf("declared markdown headings = %v, want %v", got, wantMD)
	}

	plainNumbered := "1. 经营概况：汇总总量。\n2. 区域对比：比较四大区。"
	wantPlain := []string{"经营概况", "区域对比"}
	if got := extractDesignSections(plainNumbered); !slices.Equal(got, wantPlain) {
		t.Fatalf("plain numbered = %v, want %v", got, wantPlain)
	}

	if got := extractDesignSections("按渠道分析销售额并标出异常"); len(got) != 0 {
		t.Fatalf("free-form design should yield no fixed sections, got %v", got)
	}

	// Single-section designs in various formats must extract exactly 1 section.
	for name, tc := range map[string]struct {
		design string
		want   []string
	}{
		"single container item": {
			design: "# 销售分析设计思路\n## 综合结构\n1. **核心经营结论**：汇总各区域收入与达标率。",
			want:   []string{"核心经营结论"},
		},
		"single top-level numbered": {
			design: "1. 销售达成汇总：只汇报四大区营收与达成率。",
			want:   []string{"销售达成汇总"},
		},
		"single h1 section": {
			design: "## 展示标题\n# 销售达成汇总\n只汇报四大区营收与达成率。",
			want:   []string{"销售达成汇总"},
		},
		"inline title label": {
			design: "## 输出标题：经营概况\n汇总各区域收入与达标率。\n\n## 输出标题：区域对比\n比较四大区。",
			want:   []string{"经营概况", "区域对比"},
		},
		"plain title labels": {
			design: "展示标题：经营概况\n汇总总量。\n展示标题：区域对比\n比较四大区。",
			want:   []string{"经营概况", "区域对比"},
		},
		"two bulleted items under container": {
			design: "## 输出板块\n- 营收表现：对比四大区营收\n- 库存预警：列出异常周转组合",
			want:   []string{"营收表现", "库存预警"},
		},
		"explicit block labels": {
			design: "板块1：营收表现\n板块2：库存预警",
			want:   []string{"营收表现", "库存预警"},
		},
	} {
		if got := extractDesignSections(tc.design); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}

	if got := extractExplicitSectionCount("只输出一个板块，总结各区域营收与达成率"); got != 1 {
		t.Fatalf("explicit count 1 = %d", got)
	}
	if got := extractExplicitSectionCount("配置两个板块，分别讲销售与库存"); got != 2 {
		t.Fatalf("explicit count 2 = %d", got)
	}
	if got := extractExplicitSectionCount("分析各区域销售表现"); got != 0 {
		t.Fatalf("expected 0 explicit count, got %d", got)
	}

	// A section count in prose is guidance for the agent, not a hard rule.
	req, _, _ := designStructureRequirement("只输出一个板块，总结各区域营收与达成率")
	if !strings.Contains(req, "1 个板块") {
		t.Fatalf("expected section count to be passed as guidance, got %s", req)
	}
}

func TestRuleConfigMCPAcceptsSubmissionWithoutDesignChecksAndKeepsMissingDatasetNotice(t *testing.T) {
	design := `## 核心分析维度
1. **库存周转健康度**：评估周转天数。
2. **售后履约与质量缺陷**：评估维修与投诉。
3. **供应链与品控建议**：提出补货与去化建议。`
	job := &unitAnalysisJob{
		title:   "库存与售后分析",
		design:  design,
		missing: []string{"「售后API」（读取失败）"},
	}
	job.add("s1", "库存与售后分析", "inv", "库存宽表", effectSample{Result: engine.Result{
		Columns: []engine.Column{{Field: "org", Label: "大区", Type: "string"}, {Field: "days", Label: "周转天数", Type: "decimal"}},
		Rows:    []engine.Row{{Data: map[string]any{"org": "NORTH", "days": json.Number("78.8")}}},
	}})
	handler := newRuleConfigMCPHandler(job)

	ctxBody := handler.call(t.Context(), "get_unit_context", nil).StructuredContent.(body)
	if strings.Contains(ctxBody["designMarkdown"].(string), "请在开头说明") {
		t.Fatalf("designMarkdown must not inject opening-section instruction: %s", ctxBody["designMarkdown"])
	}
	if ctxBody["missingDatasetNotice"] == nil || ctxBody["structureRequirement"] == nil {
		t.Fatalf("expected missingDatasetNotice and structureRequirement in unit context, got %+v", ctxBody)
	}
	expected, _ := ctxBody["expectedSections"].([]string)
	if len(expected) != 3 {
		t.Fatalf("expected 3 expectedSections, got %+v", ctxBody["expectedSections"])
	}

	// Business checks are gone: missing a declared title is still accepted.
	badArgs, _ := json.Marshal(body{
		"title": "库存与售后结论",
		"sections": []body{
			{"heading": "库存周转健康度", "layout": "bullets", "items": []string{"NORTH 周转 78.8 天"}},
			{"heading": "售后履约与质量缺陷", "layout": "bullets", "items": []string{"售后API缺失，仅看宽表"}},
		},
		"references": []body{{"dataset": "d1", "row": 1}},
	})
	if res := handler.call(t.Context(), "submit_unit_conclusion", badArgs); res.IsError || handler.acceptedReport() == nil {
		t.Fatalf("expected unit submission missing a declared title to be accepted, got %+v", res)
	}

	// A submission with no renderable section is still refused: nothing to deliver.
	emptyArgs, _ := json.Marshal(body{"title": "库存与售后结论", "sections": []body{}})
	if res := handler.call(t.Context(), "submit_unit_conclusion", emptyArgs); !res.IsError {
		t.Fatalf("expected empty unit submission to be refused")
	}

	// Invalid evidence references are dropped instead of rejecting the submission.
	okArgs, _ := json.Marshal(body{
		"title": "库存与售后结论",
		"sections": []body{
			{"heading": "库存周转健康度", "layout": "bullets", "items": []string{"NORTH 周转 78.8 天"}},
			{"heading": "售后履约与质量缺陷", "layout": "bullets", "items": []string{"售后API读取失败暂缺明细，仅看宽表"}},
			{"heading": "供应链与品控建议", "layout": "bullets", "items": []string{"NORTH 停止补货"}},
		},
		"references": []body{{"dataset": "d1", "row": 1}, {"dataset": "d9", "row": 99}},
	})
	if res := handler.call(t.Context(), "submit_unit_conclusion", okArgs); res.IsError || handler.acceptedReport() == nil {
		t.Fatalf("expected unit submission with an unknown reference to succeed, got %+v", res)
	}
}

// realTopicDesign mirrors the 家电领域经营分析报告 design whose conclusions came
// back with one-line sections that matched headings but skipped most of the
// required content.
const realTopicDesign = `# 家电领域经营分析报告设计思路

## 报告定位
面向家电事业部管理层的周期性综合经营分析报告。

## 综合结构与分析重点
1. **执行摘要与整体经营判定**：汇总营收/GMV、毛利率、预算达成率、促销ROI与供应链/售后健康度核心指标，一眼识别“增长引擎”与“头号短板”。
2. **跨单元归因联动**：重点打通同一风险区域与品类在三个单元间的因果链路。
3. **分域诊断要点**：提炼销售预算达成、全渠道促销ROI、库存与售后质量的关键数据结论，不遗漏任何低达成（<90%）、低ROI（<3.0）、断货（<7天）/滞销（>60天）或高严重度投诉预警。
4. **分层级行动建议**：按“立即止血（P0）— 经营提效（P1）— 长效机制（P2）”给出可落地的区域/渠道/品类/供应链整改方案。`

// TestExtractDesignSectionSpecsCapturesRequirements verifies each section keeps
// the requirement text that follows its heading, for list and heading outlines.
func TestExtractDesignSectionSpecsCapturesRequirements(t *testing.T) {
	specs := extractDesignSectionSpecs(realTopicDesign)
	if len(specs) != 4 {
		t.Fatalf("expected 4 specs, got %+v", specs)
	}
	if specs[0].Heading != "执行摘要与整体经营判定" || !strings.Contains(specs[0].Requirement, "头号短板") {
		t.Fatalf("spec[0] = %+v", specs[0])
	}
	if !strings.Contains(specs[3].Requirement, "P2") || strings.Contains(specs[3].Requirement, "**") {
		t.Fatalf("spec[3] requirement = %q", specs[3].Requirement)
	}

	md := extractDesignSectionSpecs("## 一、销售表现\n1. 华东：重点关注增速。\n\n## 二、库存健康度\n周转低于 7 天预警。")
	if len(md) != 0 {
		t.Fatalf("bare markdown headings must not define sections, got %+v", md)
	}

	declared := extractDesignSectionSpecs("## 展示标题\n### 一、销售表现\n1. 华东：重点关注增速。\n\n### 二、库存健康度\n周转低于 7 天预警。")
	if len(declared) != 2 || !strings.Contains(declared[0].Requirement, "华东") || strings.Contains(declared[0].Requirement, "库存") {
		t.Fatalf("declared markdown specs = %+v", declared)
	}
}

// TestExtractDesignSectionsIgnoresInstructionHeadings guards the real monthly
// operations designs: their Markdown headings are analysis instructions (output
// rules, format constraints, templates, examples), not display titles.
func TestExtractDesignSectionsIgnoresInstructionHeadings(t *testing.T) {
	unitDesign := `# 第一批分析单元（A0 / A1+A2 / C1+C2+C3）

## 输出方式
本单元按规则顺序依次输出结论。

## 对象行顺序（单元内）
【国内】→【海尔海外】

## 文案模板（逐字套用）
1. 【国内】{产业}国内收入{X}%

## 输出示例（仅此形态，一行一个对象）
【国内】国内收入+2%，利润-5%

## 金额格式
数值为万元。`
	if got := extractDesignSections(unitDesign); len(got) != 0 {
		t.Fatalf("unit instruction headings must not define sections, got %v", got)
	}

	topicDesign := `# 月度经营分析主题（单产业模式，最高约束）

## 〇、主题模式说明
一个主题实例只输出一个产业的结论。

## 一、结论生成方式（最高约束）
主题输出 = 各分析单元结论按固定顺序拼接。

## 二、对象行顺序（产业内部，每产业一致）
【国内】→【海尔海外】

## 三、格式约束
每对象行固定输出为一行。

## 四、边界
无规则命中时仅输出A0基础展示。

## 五、主题级职责声明
单元层只负责按规则依次输出结论。`
	if got := extractDesignSections(topicDesign); len(got) != 0 {
		t.Fatalf("topic instruction headings must not define sections, got %v", got)
	}
}
