package platform

import (
	"fmt"
	"rulehub/internal/datafusion"
	"strings"
)

// operatorEntry 是人工配置和 Agent 共用的调用契约。示例就是解析器实际接受的写法。
// signature 只供服务端核对参数，s 表示 JSON 字符串，n 表示正整数，b 表示布尔值，i 表示另一条输入链。
type operatorEntry struct {
	Engine      string `json:"engine,omitempty"`
	Method      string `json:"method"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  string `json:"parameters"`
	Application string `json:"application"`
	Stage       string `json:"stage"`
	signature   string
	Execution   executionProfile `json:"execution"`
	// Category 是算子的业务用途类别（见 operatorCategories）。清单中留空，
	// 由 cards 按 operatorCategoryOf 填写，避免与清单逐行重复维护。
	Category string `json:"category"`
}

// operatorLibrary 由内嵌 YAML 生成，编辑器、智能体、参数检查共用，不接受请求覆盖。
var operatorLibrary = builtinOperators()

// builtinOperators 将启动时已校验的调用契约投影成可见卡片。
func builtinOperators() []operatorEntry {
	var entries []operatorEntry
	for _, m := range datafusion.Methods() {
		entries = append(entries, operatorEntry{Engine: datafusion.Engine(), Method: m.Method, Name: m.Name, Description: m.Description, Parameters: m.Parameters, Application: m.Application, Stage: m.Stage, signature: m.Signature})
	}
	return entries
}

// cards 用已发布的精确版本生成调用样式，描述取自已核验的步骤。自定义算子设计只开放可组合的内置结果步骤。
func (list operatorCatalog) cards(resultsOnly bool) []operatorEntry {
	cards := make([]operatorEntry, 0, len(operatorLibrary)+len(list))
	for _, e := range operatorLibrary {
		if !resultsOnly || e.Stage == "result" {
			e.Execution = executionFor(e.Method)
			e.Category = operatorCategoryOf[e.Method]
			cards = append(cards, e)
		}
	}
	if !resultsOnly {
		for _, d := range list {
			steps := make([]string, 0, len(d.Steps))
			ops := make([]string, 0, len(d.Steps))
			execution := executionFor("compute")
			for _, s := range d.Steps {
				ops = append(ops, s.Op)
				steps = append(steps, describeStep(s))
				p := executionFor(s.Op)
				if p.Global || p.Ordered && !execution.Global {
					execution = p
				}
			}
			unit := d.Unit
			if unit == "" {
				unit = "无单位"
			}
			description := strings.Join(steps, " → ")
			if d.Description != "" {
				description = d.Description + " · " + description
			}
			cards = append(cards, operatorEntry{Method: "use", Execution: execution, Name: d.Name, Stage: "custom", Category: customCategory(ops), Description: description,
				Parameters:  fmt.Sprintf("算子编号、发布版本。输入为上一步的数值，单位为%s。%s", unit, customParameterText(d)),
				Application: customApplication(d), signature: "sn|sno"})
		}
	}
	return cards
}

// chainField 是名称和逻辑 ID 的对应关系，既不包含物理列名，也不包含任何来源明细。
type chainField struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// chainDictionary 由当前用户的权限投影建立。模型、配置编辑器、解析器使用同一份字典。
type chainDictionary struct {
	Parameters map[string]chainParameter `json:"parameters,omitempty"`
	APIInputs  map[string][]string       `json:"apiInputs,omitempty"`
	formal     bool
	Datasets   map[string]string `json:"datasets"`
	// DatasetNames 为逻辑编号到展示名称的映射，datasource(...) 可用编码或名称引用数据集。
	DatasetNames map[string]string       `json:"datasetNames,omitempty"`
	Fields       map[string][]chainField `json:"fields"`
	Months       map[string][]string     `json:"apiMonthInputs,omitempty"`
	Library      []operatorEntry         `json:"operators"`
	catalog      operatorCatalog
	types        map[string]map[string]string
}

// executionProfile 描述步骤对输入顺序和状态的要求。只用于选型和解释，不能覆盖封存算子的真实执行逻辑。
type executionProfile struct {
	Strategy string `json:"strategy"`
	Global   bool   `json:"global,omitempty"`
	Ordered  bool   `json:"ordered,omitempty"`
	Key      string `json:"key,omitempty"`
	Spill    bool   `json:"spill,omitempty"`
}

// executionFor 用固定白名单标注跨批状态。具体分区列按用户调用参数和已授权字段绑定。
func executionFor(method string) executionProfile {
	switch method {
	case "datasource", "splitMonth", "input":
		return executionProfile{"分批读取", false, true, "来源稳定键", true}
	case "group", "sum", "count", "avg", "max", "min", "unique", "aggregate", "rollup", "cube", "groupingSets", "pivot", "countDistinct":
		return executionProfile{"全量分组", true, false, "分组列与期间", true}
	case "distinct", "distinctRows", "union", "unionRows", "intersect", "intersectAll", "except", "exceptAll":
		return executionProfile{"全量去重与计数", true, true, "指定列或完整行", true}
	case "unionAll", "unionAllRows":
		return executionProfile{"顺序合并", false, true, "", true}
	case "sort", "rank", "denseRank", "rowNumber", "orderBy":
		return executionProfile{"全局排序", true, true, "排序列", true}
	case "lag", "lead", "mom", "yoy", "latest", "window":
		return executionProfile{"分区窗口", true, true, "期间或分区列", true}
	case "joinOn", "crossJoin":
		return executionProfile{"分块比对", true, true, "", true}
	case "join", "semiJoin", "antiJoin", "ratio", "percent", "profitPercent", "add", "difference":
		return executionProfile{"有序归并", true, true, "关联列", true}
	case "with":
		return executionProfile{"只读复用", true, true, "", true}
	case "limit", "offset", "limitRows":
		return executionProfile{"按序截取", false, true, "", true}
	default:
		return executionProfile{Strategy: "逐批计算"}
	}
}
