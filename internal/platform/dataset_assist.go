package platform

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"rulehub/internal/engine"
)

// datasetAssistBudget 是直取草稿等待 DeerFlow 补齐的上限。服务端会在此期限内完成一次重试。
const datasetAssistBudget = 100 * time.Second

// datasetAssist 记录本次自动补齐的结果，随草稿返回给页面。
// Status 取值：completed（已补齐）、partial（部分项留空）、failed（报错，需人工补全）、unavailable（未配置智能体）。
type datasetAssist struct {
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

// datasetDraftInput 是发给 dataset-draft 技能的结构上下文，只含名称、类型和注释，不含业务记录。
type datasetDraftInput struct {
	Source        string               `json:"source"`
	ConnectorType string               `json:"connectorType"`
	Object        datasetDraftObject   `json:"object"`
	Fields        []datasetDraftColumn `json:"fields"`
}

type datasetDraftObject struct {
	Name     string `json:"name"`
	Relation string `json:"relation"`
	Comment  string `json:"comment"`
}

type datasetDraftColumn struct {
	ID      string `json:"id"`
	Column  string `json:"column"`
	Alias   string `json:"alias"`
	Type    string `json:"type"`
	Comment string `json:"comment"`
}

// datasetDraftOutput 是 dataset-draft 技能返回的补齐结果，空字符串表示该项未补齐。
type datasetDraftOutput struct {
	Name        string       `json:"name"`
	Category    string       `json:"category"`
	Tags        string       `json:"tags"`
	Description string       `json:"description"`
	Fields      []assetField `json:"fields"`
}

// ConfigureAgent 登记 DeerFlow 智能体服务。与 pi 使用相同的内部契约，迁移完成的技能经由它执行。
func (s *Server) ConfigureAgent(endpoint, token string) error {
	// 地址为空表示不启用 DeerFlow（令牌文件可能仍在）：直取补齐交人工，分析结论报告服务未启用。
	if strings.TrimSpace(endpoint) == "" {
		return nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.TrimSpace(token) == "" {
		return errors.New("RULEHUB_AGENT_URL and RULEHUB_AGENT_TOKEN must identify the configured DeerFlow agent service")
	}
	s.deerflow = &agentClient{
		endpoint: strings.TrimRight(u.String(), "/"),
		token:    token,
		http: http.Client{
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	return nil
}

// assistDatasetDraft 用 DeerFlow 补齐直取草稿的业务资料。
//
// 草稿先去掉平台规则推断的分类、标签、说明、单位和字段说明，只保留来源自带的名称、列注释与结构编码；
// 智能体给出的非空项覆盖进去，未给出的保持空白，由人工在页面补全。智能体不可用或报错时同样返回空白项，
// 不退回规则推断。名称在补齐后按目录去重，字段业务名称为空或重复时保留来源名称。
func (s *Server) assistDatasetDraft(ctx context.Context, rq *request, spec assetSpec) (assetSpec, datasetAssist) {
	b, _ := s.resolveTable(rq.tenant, spec.Parent)
	comments, _ := s.draftComments(rq, b)
	spec.Category, spec.Tags, spec.Description = "", "", ""
	input := datasetDraftInput{Object: datasetDraftObject{Name: b.Table.Name, Comment: comments.Table}}
	if src, ok := rq.tenant.Sources[b.Table.SourceID]; ok {
		input.Source = src.Name
		if settings, ok := s.sourceSettings(src); ok {
			input.ConnectorType = settings.connectorType()
		}
	}
	if b.Registration != nil {
		input.Object.Relation = strings.Trim(b.Registration.Relation.Schema+"."+b.Registration.Relation.Table, ".")
	}
	byID := map[string]int{}
	for i, col := range spec.Fields {
		byID[col.ID] = i
		f := tableField(b.Table, col.ID)
		spec.Fields[i].Unit, spec.Fields[i].Description = "", comments.Columns[f.ColumnName]
		input.Fields = append(input.Fields, datasetDraftColumn{ID: col.ID, Column: f.ColumnName, Alias: col.Name, Type: f.Type, Comment: comments.Columns[f.ColumnName]})
	}
	if s.deerflow == nil {
		return spec, datasetAssist{Status: "unavailable", Message: "未配置 DeerFlow 智能体服务，请人工补全业务定义和字段资料。"}
	}
	var out datasetDraftOutput
	ctx, cancel := context.WithTimeout(ctx, datasetAssistBudget)
	defer cancel()
	encoded, err := json.Marshal(unifiedAgentRequest{Skill: "dataset-draft", Input: input})
	if err == nil {
		err = s.deerflow.runOnce(ctx, "", "", encoded, &out, nil, nil)
	}
	if err != nil {
		slog.WarnContext(ctx, "dataset draft assist failed", "parent", spec.Parent, "error", err)
		return spec, datasetAssist{Status: "failed", Message: "DeerFlow 补齐失败（" + assistFailure(err) + "），请人工补全空白项。"}
	}
	complete := out.Name != "" && out.Category != "" && out.Tags != "" && out.Description != ""
	if out.Name != "" {
		names := map[string]bool{}
		for _, a := range rq.tenant.Datasets {
			names[a.Name] = true
		}
		spec.Name = draftIdentifier(clip(out.Name, 40), 40, names)
	}
	spec.Category, spec.Tags, spec.Description = clip(out.Category, 40), clip(out.Tags, 80), clip(out.Description, 200)
	used := map[string]bool{"__rowKey": true}
	for _, col := range out.Fields {
		i, ok := byID[col.ID]
		if !ok {
			continue
		}
		if name := clip(col.Name, 80); name != "" && !used[name] {
			spec.Fields[i].Name = name
		}
		spec.Fields[i].Unit = clip(col.Unit, 20)
		if desc := clip(col.Description, 200); desc != "" {
			spec.Fields[i].Description = desc
		}
		complete = complete && spec.Fields[i].Description != ""
		used[spec.Fields[i].Name] = true
	}
	if len(out.Fields) < len(spec.Fields) {
		complete = false
	}
	if !complete {
		return spec, datasetAssist{Status: "partial", Message: "DeerFlow 已补齐大部分内容，空白项请人工补全。"}
	}
	return spec, datasetAssist{Status: "completed"}
}

// tableField 按标识取登记字段，找不到时返回只含标识的空字段。
func tableField(t engine.Table, id string) engine.Field {
	for _, f := range t.Fields {
		if f.ID == id {
			return f
		}
	}
	return engine.Field{ID: id}
}

// clip 去掉首尾空白并按字符数截断。
func clip(s string, limit int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit])
}

// assistFailure 把智能体失败转成简短的中文原因，不暴露内部错误细节。
func assistFailure(err error) string {
	var failure *problem
	if errors.As(err, &failure) {
		switch failure.Code {
		case "PI_TIMEOUT":
			return "超时"
		case "PI_NOT_CONFIGURED":
			return "模型未配置"
		case "INVALID_PI_OUTPUT":
			return "输出不合规"
		case "PI_UNAVAILABLE":
			return "服务不可用"
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "超时"
	}
	return "运行失败"
}

// skillAgent returns the DeerFlow agent service that runs the MCP skills
// (rule-configuration, analysis-topic, recompute, arbitration), or nil when
// RULEHUB_AGENT_URL is not configured.
func (s *Server) skillAgent() *agentClient {
	return s.deerflow
}
