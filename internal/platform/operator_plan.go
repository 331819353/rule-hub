package platform

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// operatorEdit 只描述对一份未验证候选的一次业务修改。服务器从原摘要恢复两份封存提案，前端不能替换图。
type operatorEdit struct {
	Metric      *int                 `json:"metric"`
	Fork        string               `json:"fork,omitempty"`
	Step        *engine.OperatorStep `json:"step,omitempty"`
	Filter      *engine.Predicate    `json:"filter,omitempty"`
	Side        int                  `json:"side,omitempty"`
	Shared      bool                 `json:"shared,omitempty"`
	At          *int                 `json:"at,omitempty"`
	Remove      *int                 `json:"remove,omitempty"`
	Agent       *operatorDesign      `json:"agent,omitempty"`
	Use         *operatorRef         `json:"use,omitempty"`
	Chain       string               `json:"chain,omitempty"`
	Link        string               `json:"link,omitempty"`
	replacement *engine.Measure
}

// operatorDigest 把来源依赖、算子语义、计算图、阈值、取数路径与人工修改记录绑定到同一不可变版本。
func (s *Server) operatorDigest(t *tenantState, cfg engine.Config, raw json.RawMessage, p executionPackage) string {
	deps := s.planDependencies(t, cfg, raw)
	if deps == "" {
		return ""
	}
	return jsonFingerprint([]any{engine.OperatorFormat, engine.OperatorCompiler, deps, p.Plan.Graph, p.Plan.QueryBlocks, p.Measures, p.Changes})
}

// validExecutionPlan 兼容原 Oracle 模板和旧指标包。严格区分 v1 与 v2，禁止静默降级或混用摘要。
func (s *Server) validExecutionPlan(t *tenantState, cfg engine.Config, raw json.RawMessage, p executionPackage, rules []engine.RuleCoverage) bool {
	if p.Plan.InputDigest == "" || p.Plan.CheckCoverage(rules) != nil {
		return false
	}
	if p.Plan.Format == engine.OperatorFormat {
		return p.Profile == "" && p.Plan.CheckOperatorBindings(p.Measures) == nil && p.Plan.InputDigest == s.operatorDigest(t, cfg, raw, p)
	}
	return (p.Profile == "" && p.Plan.Compiler == "measures/v1" || p.Profile != "" && p.Plan.Compiler == "oracle-pilot/v1") && p.Plan.InputDigest == s.planDependencies(t, cfg, raw)
}

// freezeOperators 对新增和人工调整后的每份方案执行相同的授权检查。只保存正式方案的可执行图。
func (s *Server) freezeOperators(rq *request, cfg engine.Config, raw json.RawMessage, review *ruleReview, c *compilationCandidate) error {
	dict, err := s.modelDictionary(rq, cfg, review, nil)
	if err != nil {
		return err
	}
	p := &c.Package
	if p.Profile != "" || review.Pilot != "" {
		return blockedPlan("固定模板不能改用通用算子")
	}
	for _, ms := range [][]engine.Measure{p.Measures, c.Independent} {
		for _, m := range ms {
			if m.SameSnapshot {
				return blockedPlan("当前来源无法证明统一快照，请先提供可核验的数据水位")
			}
		}
		if err = engine.CheckMeasures(ms, review.Rules, dict.types); err != nil {
			return badConfig("/rules", err.Error())
		}
	}
	if !slices.Equal(measureReadKeys(p.Measures), measureReadKeys(c.Independent)) {
		return blockedPlan("两路对来源或接口入参的定义有分歧")
	}
	// 分月方式影响实际发出的请求，两路必须在请求前就一致。
	for _, ds := range sceneDatasets(cfg) {
		b, ok := s.resolveTable(rq.tenant, ds.TableID)
		if !ok || b.Disabled {
			return denied()
		}
		var first *operatorRead
		for _, ms := range [][]engine.Measure{p.Measures, c.Independent} {
			var reads []engine.QueryBlock
			for _, m := range ms {
				for _, in := range m.SourceInputs() {
					if in.Dataset == ds.DatasetID {
						reads = append(reads, engine.QueryBlock{Input: &in})
					}
				}
			}
			scan, e := planOperatorRead(ds, b, reads)
			if e != nil {
				return e
			}
			if first != nil && (first.path != scan.path || first.month != scan.month) {
				return blockedPlan("两路对分月取数口径有分歧")
			}
			first = scan
		}
	}
	p.Plan = engine.CompiledRulePlan{Format: engine.OperatorFormat, Compiler: engine.OperatorCompiler}
	if p.Plan.QueryBlocks, err = s.buildBlocks(rq, cfg, p.Measures); err != nil {
		return err
	}
	if p.Plan.Graph, err = engine.BuildOperatorGraph(p.Measures); err != nil {
		return badConfig("/rules", err.Error())
	}
	p.Plan.InputDigest = s.operatorDigest(rq.tenant, cfg, raw, *p)
	if !s.validExecutionPlan(rq.tenant, cfg, raw, *p, review.Rules) {
		return blockedPlan("规则覆盖、来源或算子依赖不完整")
	}
	return nil
}

// applyOperatorEdit 以计算口径而非数组位置匹配独立提案。分支使用写时复制，保留前一摘要供撤销及对照。
func applyOperatorEdit(c *compilationCandidate, edit operatorEdit) error {
	p := &c.Package
	if edit.Metric == nil || *edit.Metric < 0 || *edit.Metric >= len(p.Measures) || edit.replacement == nil && (edit.Filter == nil) == (edit.Step == nil && edit.Remove == nil) || edit.Side < 0 || edit.Side > 1 || edit.Filter == nil && (edit.Side != 0 || edit.Shared) || len(p.Changes) >= 24 {
		return invalid("请选定一个指标及一个有效的修改步骤", "/edit")
	}
	target := p.Measures[*edit.Metric]
	if edit.At != nil && (edit.Step == nil || *edit.At < 0 || *edit.At > len(target.Steps)) || edit.Remove != nil && (edit.Step != nil || edit.Fork != "" || *edit.Remove < 0 || *edit.Remove >= len(target.Steps)) {
		return invalid("串接或移除位置无效", "/edit")
	}
	pos := len(target.Steps)
	if edit.At != nil {
		pos = *edit.At
	}
	label := strings.TrimSpace(edit.Fork)
	if edit.Fork != "" && (label == "" || len([]rune(label)) > 60 || edit.Shared || slices.ContainsFunc(p.Measures, func(m engine.Measure) bool { return m.Label == label })) {
		return invalid("新分支需要独立的指标名称", "/edit/fork")
	}
	if edit.Filter != nil && slices.ContainsFunc(target.Inputs(), func(in engine.MeasureInput) bool { return in.Relation != nil }) {
		return invalid("多来源明细请在完整算子链中指定过滤位置", "/edit/chain")
	}
	if edit.Side == 1 && target.Right == nil {
		return invalid("该指标没有右侧输入", "/edit/side")
	}
	// 共享过滤不能隐式跨越投影、聚合或右侧子链，否则相同字段在两个阶段可能有不同含义。
	if edit.Filter != nil && edit.Shared {
		id := target.Inputs()[edit.Side].Dataset
		for _, m := range p.Measures {
			for _, in := range m.Inputs() {
				if in.Relation != nil && slices.ContainsFunc(in.Sources(), func(src engine.MeasureInput) bool { return src.Dataset == id }) {
					return invalid("共享来源包含明细链，请逐条指定过滤位置", "/edit/chain")
				}
			}
		}
	}
	// 先按原始结构匹配，再将经确认的人工修改同步应用到两个候选上，避免任一侧重写另一侧的计算依据。
	signature := compareMeasures([]engine.Measure{target}, nil)
	other := -1
	for i, m := range c.Independent {
		if compareMeasures([]engine.Measure{m}, nil) == signature {
			if other != -1 {
				return blockedPlan("存在相同计算口径的多个指标，请先在规则中明确区分")
			}
			other = i
		}
	}
	if other < 0 {
		return blockedPlan("两份独立方案无法对应到同一指标，请先核对原始规则")
	}
	change := func(ms []engine.Measure, index int) []engine.Measure {
		ms = slices.Clone(ms)
		if label != "" {
			next := ms[index]
			next.Label = label
			ms = append(ms, next)
			index = len(ms) - 1
		}
		if edit.replacement != nil {
			next := *edit.replacement
			next.Label, next.Rules = ms[index].Label, ms[index].Rules
			ms[index] = next
			return ms
		}
		if edit.Remove != nil {
			ms[index].Steps = slices.Delete(slices.Clone(ms[index].Steps), *edit.Remove, *edit.Remove+1)
			return ms
		}
		if edit.Step != nil {
			ms[index].Steps = slices.Insert(slices.Clone(ms[index].Steps), pos, *edit.Step)
			return ms
		}
		dataset := target.Inputs()[edit.Side].Dataset
		for i, m := range ms {
			if !edit.Shared && i != index {
				continue
			}
			for side, in := range m.Inputs() {
				if in.Dataset != dataset || !edit.Shared && side != edit.Side {
					continue
				}
				in.Where = append(slices.Clone(in.Where), *edit.Filter)
				if side == 0 {
					ms[i].Left = in
				} else {
					ms[i].Right = &in
				}
			}
		}
		return ms
	}
	p.Measures = change(p.Measures, *edit.Metric)
	c.Independent = change(c.Independent, other)
	msg := "「" + target.Label + "」"
	if label != "" {
		msg += "新增分支「" + label + "」"
	}
	if edit.Link != "" {
		msg += " · Agent 从清单串接算子"
	} else if edit.replacement != nil {
		msg += " · 编辑算子链"
	} else if edit.Remove != nil {
		msg += fmt.Sprintf(" · 移除第 %d 步，%s", *edit.Remove+1, describeStep(target.Steps[*edit.Remove]))
	} else if edit.Step != nil {
		msg += fmt.Sprintf(" · 第 %d 步，%s", pos+1, describeStep(*edit.Step))
	} else if edit.Shared {
		msg += " · 对该数据集的全部指标追加明细条件"
	} else {
		msg += " · 仅在本分支汇总前追加明细条件"
	}
	p.Changes = append(p.Changes, msg)
	return nil
}

// describeStep 从执行参数反向生成核对文字，不相信模型的摘要能代替平台核对。
func describeStep(step engine.OperatorStep) string {
	if step.Param != nil || step.Arguments != nil {
		return stepText(step)
	}
	direction := map[string]string{"asc": "升序", "desc": "降序"}[step.Order]
	condition := map[string]string{"lt": "小于", "lte": "不高于", "gt": "大于", "gte": "不低于", "eq": "等于", "ne": "不等于"}[step.Compare] + step.Value
	switch step.Op {
	case "compute":
		return "计算 " + step.Expression
	case "latest":
		return "仅保留最新月"
	case "custom":
		if d := step.Custom; d != nil {
			var chain []string
			for _, s := range d.Steps {
				chain = append(chain, describeStep(s))
			}
			version := "待注册"
			if d.Version > 0 {
				version = fmt.Sprintf("v%d", d.Version)
			}
			return d.Name + "（" + version + "）" + strings.Join(chain, " → ")
		}
	case "limit":
		text := fmt.Sprintf("每期取前 %d 项", step.N)
		if step.Ties {
			text += "，含末位并列"
		} else {
			text += "，同值按对象键截取"
		}
		return text
	case "offset":
		return fmt.Sprintf("每期跳过 %d 行", step.N)
	case "denseRank":
		return "每期按原值" + direction + "连续并列排名"
	case "sort":
		return "每期按原值" + direction
	case "rank":
		return "每期按原值" + direction + "排名，同值并列"
	case "rowNumber":
		return "每期按原值" + direction + "连续编号"
	case "having":
		return "仅保留原值" + condition + "的结果"
	case "threshold":
		return "原值" + condition + "时提示「" + step.Notice + "」"
	case "lag", "lead":
		return fmt.Sprintf("取%d个月%s的值，仅保留完整窗口", step.N, map[string]string{"lag": "前", "lead": "后"}[step.Op])
	case "distinct":
		return "按对象、期间及原值去重"
	}
	return "未支持的计算"
}

// describeTransform 明示缺失值处理和条件命中后的实际替换值，便于核对汇总口径。
func describeTransform(d engine.InputTransform, names map[string]string) string {
	if d.Op == "cast" {
		return "转换为十进制数后汇总"
	}
	if d.When == nil {
		return "空值替换为 " + fmt.Sprint(paramText(d.Param, d.Value))
	}
	op := map[string]string{"lt": "<", "lte": "≤", "gt": ">", "gte": "≥", "eq": "=", "ne": "≠"}[d.When.Op]
	return fmt.Sprintf("当%s %s %s 时改用 %s", names[d.When.Field], op, paramText(d.When.Param, d.When.Value), paramText(d.Param, d.Value))
}

// operatorView 展示逻辑步骤、复用及分支，不向浏览器发送查询语句、密钥或已封存的独立方案。
func (s *Server) operatorView(rq *request, cfg engine.Config, review *ruleReview, p executionPackage) body {
	graph := p.Plan.Graph
	if graph == nil {
		return nil
	}
	dict, err := s.modelDictionary(rq, cfg, review, nil)
	if err != nil {
		return nil
	}
	usages := map[string]int{}
	names := map[string]string{"scan": "取数", "project": "选列", "derive": "派生", "filter": "过滤", "aggregate": "聚合", "period": "跨期", "join": "关联", "union": "合并", "calculate": "计算", "rank": "排名", "denseRank": "连续排名", "offset": "跳过行", "rowNumber": "编号", "threshold": "分级", "sort": "排序", "having": "筛选", "limit": "截取", "distinct": "去重", "lag": "前期", "lead": "后期"}
	nodes := map[string]engine.OperatorNode{}
	for _, n := range graph.Nodes {
		nodes[n.ID] = n
		for _, id := range n.Parents {
			usages[id]++
		}
	}
	for _, id := range graph.Roots {
		usages[id]++
	}
	shared := 0
	for _, n := range usages {
		if n > 1 {
			shared++
		}
	}
	var metrics []body
	for i, m := range p.Measures {
		var inputs []body
		for _, in := range m.SourceInputs() {
			part, _ := cfg.ForDataset(in.Dataset)
			b, _ := s.resolveTable(rq.tenant, part.DataScope.TableID)
			route := "Go"
			if b.Registration != nil && b.Registration.API != nil {
				route = "API · Go"
			}
			for _, block := range p.Plan.QueryBlocks {
				if block.Input != nil && block.Input.InputKey() == in.InputKey() && !block.Scoped {
					route = "SQL · 试算比对 Go"
				}
			}
			chain := []string{"取数"}
			for _, v := range in.APIInputs {
				chain = append(chain, "入参 "+v.Path)
			}
			chain = append(chain, "选列")
			if in.Op == "rows" {
				chain = append(chain, "明细运算")
			}
			if len(in.Where) > 0 {
				chain = append(chain, "过滤")
			}
			if in.Derive != nil {
				chain = append(chain, "派生")
			}
			chain = append(chain, "聚合")
			inputs = append(inputs, body{"name": review.Datasets[in.Dataset], "id": in.Dataset, "fields": dict.Fields[in.Dataset], "route": route, "steps": chain})
		}
		// 从选中输出反向查找祖先，展示顺序保持与冻结的拓扑一致。
		used := map[string]bool{graph.Roots[i]: true}
		for j := len(graph.Nodes) - 1; j >= 0; j-- {
			n := graph.Nodes[j]
			if used[n.ID] {
				for _, id := range n.Parents {
					used[id] = true
				}
			}
		}
		var steps []string
		// 结果链单独按声明位置展示，不能用拓扑遍历顺序代替当前分支的串接顺序。
		var links []string
		for _, n := range graph.Nodes {
			if used[n.ID] && n.Step == nil && n.Calc != nil {
				steps = append(steps, names[n.Op])
			}
		}
		for _, d := range m.Decisions {
			steps = append(steps, "分级 · "+d.Notice)
		}
		if m.Rank {
			steps = append(steps, "排名")
		} else if m.Order != "" {
			steps = append(steps, "排序")
		}
		for _, step := range m.Steps {
			links = append(links, describeStep(step))
		}
		metrics = append(metrics, body{"name": m.Label, "expression": dict.expression(m), "steps": steps, "chain": links, "unit": m.Unit, "inputs": inputs, "relational": slices.ContainsFunc(m.Inputs(), func(in engine.MeasureInput) bool { return in.Relation != nil }), "monthly": m.Left.Month != "" && m.Formula != "yoy" && m.Formula != "mom"})
	}
	return body{"parameters": dict.Parameters, "apiInputs": dict.APIInputs, "format": p.Plan.Format, "nodes": len(nodes), "shared": shared, "metrics": metrics, "changes": p.Changes, "draft": draftOperator(p.Measures)}
}
