package platform

import (
	"encoding/json"
	"encoding/xml"
	"html"
	"io"
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// rulePreviewDefaultParameters allows unbound legacy inputs to be omitted, but
// a parameter referenced by the dataset filter must resolve to a sample value.
func rulePreviewDefaultParameters(cfg engine.Config, params map[string]any) (engine.Config, error) {
	var usesParameter func(*engine.Condition, string) bool
	usesParameter = func(condition *engine.Condition, name string) bool {
		if condition == nil {
			return false
		}
		if condition.Parameter == name {
			return true
		}
		uses := func(child engine.Condition) bool { return usesParameter(&child, name) }
		return slices.ContainsFunc(condition.All, uses) || slices.ContainsFunc(condition.Any, uses)
	}

	cfg.ParameterBindings = slices.Clone(cfg.ParameterBindings)
	for i := range cfg.ParameterBindings {
		binding := &cfg.ParameterBindings[i]
		if _, supplied := params[binding.Name]; binding.Default == nil && !supplied {
			if usesParameter(cfg.DataScope.FixedFilter, binding.Name) {
				return cfg, issue(422, "PREVIEW_PARAMETER_DEFAULT_REQUIRED",
					"分析单元筛选条件引用的参数「"+binding.Name+"」需要默认值才能生成预览", "/config/dataScope/fixedFilter")
			}
			binding.Required = false
		}
	}
	return cfg, nil
}

func rulePreviewAnalysis(cfg engine.Config, raw json.RawMessage) string {
	var current struct {
		Markdown *string `json:"analysisMarkdown"`
	}
	_ = json.Unmarshal(raw, &current)
	if current.Markdown != nil {
		return *current.Markdown
	}
	parts := make([]string, 0, len(cfg.AnalysisNotes)*2)
	for _, note := range cfg.AnalysisNotes {
		if note.Title != "" {
			parts = append(parts, "## "+note.Title)
		}
		if note.Description != "" {
			parts = append(parts, note.Description)
		}
	}
	return strings.Join(parts, "\n\n")
}

var previewColor = regexp.MustCompile(`^(#[0-9a-fA-F]{3}|#[0-9a-fA-F]{6}|black|white|red|green|blue|orange|gray|purple)$`)
var previewImplementationNote = regexp.MustCompile(`(?i)\b(rule\.(logic|style|summary)|analysisMarkdown|designMarkdown|datasetId|sceneCode|logicCards|styleCards|sourceRuleIds|sampleRows)\b`)

// Rebuilds the model's span fragment with only the inline formatting used by the
// preview. Treat the data and the model response as untrusted.
func sanitizeRulePreviewHTML(input string) (string, bool) {
	if len(input) == 0 || len(input) > 48<<10 {
		return "", false
	}
	decoder := xml.NewDecoder(strings.NewReader(input))
	decoder.Entity = map[string]string{"nbsp": "\u00a0"}
	var out strings.Builder
	depth := 0
	hasText := false
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return out.String(), hasText && depth == 0
		}
		if err != nil {
			return "", false
		}
		switch node := token.(type) {
		case xml.StartElement:
			if node.Name.Space != "" || node.Name.Local != "span" || depth >= 12 {
				return "", false
			}
			depth++
			out.WriteString("<span")
			for _, attr := range node.Attr {
				if attr.Name.Space != "" {
					return "", false
				}
				value, ok := previewSpanAttribute(attr.Name.Local, attr.Value)
				if !ok {
					return "", false
				}
				out.WriteString(" " + attr.Name.Local + "=\"" + html.EscapeString(value) + "\"")
			}
			out.WriteByte('>')
		case xml.EndElement:
			depth--
			out.WriteString("</span>")
		case xml.CharData:
			content := string(node)
			hasContent := strings.TrimSpace(content) != ""
			if depth == 0 && hasContent {
				return "", false
			}
			hasText = hasText || hasContent
			out.WriteString(html.EscapeString(content))
		default:
			return "", false
		}
	}
}

func previewSpanAttribute(name, value string) (string, bool) {
	switch name {
	case "class":
		classes := strings.Fields(value)
		for _, class := range classes {
			if !includes([]string{"line", "heading", "emphasis", "muted", "info", "warning", "critical"}, class) {
				return "", false
			}
		}
		return strings.Join(classes, " "), true
	case "style":
		var styles []string
		for _, declaration := range strings.Split(value, ";") {
			if strings.TrimSpace(declaration) == "" {
				continue
			}
			property, val, ok := strings.Cut(declaration, ":")
			property, val = strings.TrimSpace(property), strings.TrimSpace(val)
			if !ok || !previewSpanStyle(property, val) {
				return "", false
			}
			styles = append(styles, property+":"+val)
		}
		return strings.Join(styles, ";"), true
	}
	return "", false
}

func previewSpanStyle(property, value string) bool {
	switch property {
	case "color", "background-color":
		return previewColor.MatchString(value)
	case "font-weight":
		return includes([]string{"normal", "bold", "400", "500", "600", "700"}, value)
	case "font-style":
		return value == "normal" || value == "italic"
	case "text-decoration":
		return includes([]string{"none", "underline", "line-through"}, value)
	}
	return false
}
