package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// unitAnalysisBudget bounds one rule-configuration conclusion preview: reading
// the scoped sample of every dataset, then one analysis run with a retry.
const unitAnalysisBudget = 2*piTopicReportBudget + 30*time.Second

// unitAnalysisDataset is one dataset's raw scoped rows as the analysis agent
// receives them. Nothing is aggregated or projected beyond the data scope.
type unitAnalysisDataset struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Columns []body `json:"columns"`
	Partial bool   `json:"partial,omitempty"`
	Rows    []body `json:"rows"`
}

// unitAnalysisRule is one enabled rule in the author's own words, with the
// datasets it applies to (empty means every dataset).
type unitAnalysisRule struct {
	Name        string   `json:"name,omitempty"`
	Instruction string   `json:"instruction"`
	Datasets    []string `json:"datasets,omitempty"`
}

// analysisRules keeps the enabled drafts as written. The polish result is a
// suggestion for the author and never rewrites what the analysis follows.
func analysisRules(drafts []engine.AgentRule, ids map[string]string) []unitAnalysisRule {
	out := []unitAnalysisRule{}
	for _, rule := range drafts {
		if !rule.Enabled || strings.TrimSpace(rule.Instruction) == "" {
			continue
		}
		item := unitAnalysisRule{Name: rule.Name, Instruction: rule.Instruction}
		bound, excluded := rule.BoundDatasetIDs(), rule.ExcludedDatasetIDs
		if len(bound) > 0 || len(excluded) > 0 {
			for scope, id := range ids {
				if rule.AppliesToDataset(scope) {
					item.Datasets = append(item.Datasets, id)
				}
			}
			if len(item.Datasets) == 0 {
				continue
			}
			slices.SortFunc(item.Datasets, func(a, b string) int { return cmp.Compare(datasetOrdinal(a), datasetOrdinal(b)) })
		}
		out = append(out, item)
	}
	return out
}

// datasetOrdinal reads the number of a dataset id such as d2.
func datasetOrdinal(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "d"))
	return n
}

// transportRow keeps numbers exact for JavaScript by sending them as decimal text.
func transportRow(data map[string]any) body {
	row := make(body, len(data))
	for k, v := range data {
		switch v.(type) {
		case json.Number, int, int32, int64, uint, uint64, float32, float64:
			row[k] = fmt.Sprint(v)
		default:
			row[k] = v
		}
	}
	return row
}

// unitAnalysisJob is everything one analysis-unit conclusion is written from:
// the unit's design, its rules as authored and the raw scoped rows of every
// dataset that could be read. Rule previews and topic previews both build one.
type unitAnalysisJob struct {
	title, design string
	logic, style  []engine.AgentRule
	datasets      []unitAnalysisDataset
	inputs        []conclusionDatasetInput
	// ids maps a dataset's rule scope to the id the agent sees (d1, d2, ...).
	ids map[string]string
	// missing names datasets left out of this unit, with the reason.
	missing []string
}

// add appends one dataset's raw sample. Values keep their exact form for the
// server-side evidence while the agent receives numbers as decimal text.
func (job *unitAnalysisJob) add(section, unit, scope, name string, sample effectSample) {
	if job.ids == nil {
		job.ids = map[string]string{}
	}
	id := "d" + strconv.Itoa(len(job.datasets)+1)
	job.ids[scope] = id
	d := unitAnalysisDataset{ID: id, Name: name, Partial: sample.Truncated || sample.ScanLimited, Rows: []body{}}
	in := conclusionDatasetInput{ID: id, Section: section, Unit: unit, Dataset: scope, Name: name,
		Columns: sample.Columns, Partial: d.Partial, Rows: []body{}}
	for _, c := range sample.Columns {
		d.Columns = append(d.Columns, body{"field": c.Field, "label": c.Label, "type": c.Type})
	}
	for _, row := range sample.Rows {
		d.Rows = append(d.Rows, transportRow(row.Data))
		in.Rows = append(in.Rows, row.Data)
	}
	job.datasets, job.inputs = append(job.datasets, d), append(job.inputs, in)
}

// hasRows reports whether any read dataset returned at least one row.
func (job *unitAnalysisJob) hasRows() bool {
	return slices.ContainsFunc(job.inputs, func(d conclusionDatasetInput) bool { return len(d.Rows) > 0 })
}

// runUnitAnalysis sends the job to the Pi unit-analysis agent and turns its
// answer into a report whose evidence points at the raw rows it cited.
func (s *Server) runUnitAnalysis(ctx context.Context, job *unitAnalysisJob) (*topicConclusionReport, error) {
	if s.piAgent == nil {
		return nil, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用综合结论服务", "")
	}
	effective := unitDesignOrDefault(job.design)
	if len(job.missing) > 0 {
		effective = strings.TrimSpace(effective + "\n\n本次未纳入的数据集：" + strings.Join(job.missing, "、") + "。结论只依据已纳入的数据集，请在开头说明缺少这些数据集，不推测其数据。")
	}
	payload := body{"title": job.title, "design": effective, "defaultDesign": strings.TrimSpace(job.design) == "", "datasets": job.datasets,
		"rules": body{"logic": analysisRules(job.logic, job.ids), "style": analysisRules(job.style, job.ids)}}
	var candidate processedReportCandidate
	var report *topicConclusionReport
	err := s.piAgent.run(ctx, "unit-analysis", payload, &candidate, func() error {
		var err error
		report, err = candidate.finish(job.inputs)
		return err
	})
	if err != nil {
		return nil, err
	}
	if report != nil {
		report.Method = "unit-analysis"
	}
	return report, nil
}

// analyzeUnitPreview writes a rule configuration's conclusion from the raw
// scoped data. Each dataset's bounded sample is read with its data scope,
// filters and parameters applied and nothing else; the analysis agent then
// receives the design, the rules as written and every row, queries the data
// with tools and writes the conclusion from the results it has seen. A
// dataset whose source fails is named in the conclusion instead of stopping
// it; a conclusion that cannot be written returns the reason with the
// dataset statuses.
func (s *Server) analyzeUnitPreview(rq *request, kind string, scene *object, cfg engine.Config, input ruleAgentInput) (any, int, error) {
	datasets := sceneDatasets(cfg)
	design := rulePreviewAnalysis(cfg, scene.Config)
	ctx := rq.r.Context()
	if err := rq.tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	defer requestDeadline(rq, unitAnalysisBudget)()
	ctx = rq.r.Context()
	originalScope := s.previewGrantScope(rq, datasets)
	if err := rulePreviewActivity(ctx, "executing", fmt.Sprintf("正在读取 %d 个数据集的原始数据（不做加工）。", len(datasets))); err != nil {
		return nil, 0, err
	}
	job := &unitAnalysisJob{title: cfg.Name, design: design, logic: input.Drafts.Logic, style: input.Drafts.Style}
	var (
		samples  []effectSample
		statuses = make([]body, 0, len(datasets))
		first    error
	)
	for i, ds := range datasets {
		binding, _ := s.resolveTable(rq.tenant, ds.TableID)
		name := effectDatasetName(ds, binding.Table.Name, i)
		scope := rulePreviewScope(cfg, ds.DatasetID)
		status := body{"id": scope, "name": name}
		statuses = append(statuses, status)
		if ds.TableID == "" {
			status["status"] = "unconfigured"
			job.missing = append(job.missing, "「"+name+"」（尚未配置结果表）")
			continue
		}
		sample, err := s.readAnalysisSample(rq, cfg, ds.DatasetID)
		if err != nil {
			if ctx.Err() != nil || asProblem(err).Status == 403 {
				return nil, 0, err
			}
			p := asProblem(err)
			status["status"], status["error"], status["errorStatus"], status["requestId"] = "failed", p, p.Status, rq.id
			job.missing = append(job.missing, "「"+name+"」（读取失败："+datasetFailureSummary(err)+"）")
			if first == nil {
				first = err
			}
			continue
		}
		job.add(scene.Code, cfg.Name, scope, name, sample)
		samples = append(samples, sample)
		status["status"], status["rows"] = "processed", len(sample.Rows)
	}
	if len(job.datasets) == 0 {
		if first != nil {
			return nil, 0, first
		}
		return nil, 0, invalid("没有已配置结果表的数据集，无法生成综合结论", "/datasets")
	}
	if !job.hasRows() {
		return body{"unitConclusion": nil, "datasets": statuses, "conclusionError": "当前数据范围和过滤条件下没有数据，无法生成结论。"}, 200, nil
	}
	if s.piAgent == nil {
		return nil, 0, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用综合结论服务", "")
	}
	if err := rulePreviewActivity(ctx, "executing", fmt.Sprintf("已读取 %d/%d 个数据集，Pi Agent 正在查数并撰写结论。", len(job.datasets), len(datasets))); err != nil {
		return nil, 0, err
	}
	report, err := s.runUnitAnalysis(ctx, job)
	if err != nil {
		// The data was read; a failed model run must not hide why there is no
		// conclusion, so the reason is returned with the dataset statuses.
		if ctx.Err() != nil || !recoverablePiFailure(err) {
			return nil, 0, err
		}
		p := asProblem(err)
		return body{"unitConclusion": nil, "datasets": statuses, "conclusionError": conclusionFailureMessage(p), "conclusionCode": p.Code}, 200, nil
	}
	if err := s.recheckAgentScene(rq, kind, scene); err != nil {
		return nil, 0, err
	}
	for _, sample := range samples {
		if err := s.verifyEffectSample(rq, sample); err != nil {
			return nil, 0, err
		}
	}
	if originalScope != s.previewGrantScope(rq, datasets) {
		return nil, 0, denied()
	}
	return body{"unitConclusion": report, "datasets": statuses}, 200, nil
}

// readAnalysisSample reads one dataset's scoped sample in its own short
// transaction. The request transaction is released before any source is read,
// so credentials and registrations are loaded fresh for each dataset.
func (s *Server) readAnalysisSample(rq *request, cfg engine.Config, datasetID string) (effectSample, error) {
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return effectSample{}, err
	}
	defer tx.Rollback(ctx)
	part := *rq
	part.tx = tx
	part.apiInputScopes = nil
	return s.collectEffectSample(&part, cfg, datasetID, rulePreviewSampleSize)
}
