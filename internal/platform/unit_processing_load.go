package platform

import (
	"fmt"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 减少重复加工：指向同一张表、取数条件与数据都相同的数据集只加工一次（foldIdentical），核验口径与保存的数据都不变。

// foldedDataset 是与另一个数据集完全相同、不再单独加工的数据集。
type foldedDataset struct {
	ID, Scope, Name string
	// Into 是代表它的数据集编号。
	Into string
}

// foldIdentical 合并完全相同的数据集：配置除标识与名称外一致，且本次读到的字段、唯一键与数据行也一致。
// 被合并的数据集改用代表者的编号，适用于它的规则随之由代表者实现；configured 按范围标识给出各数据集的配置。
// 样式规则的适用范围不同时不合并：发布后按代表者的范围套用样式，合并会使只适用于其中一个的样式失效或扩大。
func (job *unitAnalysisJob) foldIdentical(configured map[string]engine.Dataset) {
	settings := func(in conclusionDatasetInput) string {
		ds, ok := configured[in.Dataset]
		if !ok || ds.TableID == "" {
			return ""
		}
		ds.DatasetID, ds.Name = "", ""
		return jsonFingerprint(ds)
	}
	content := func(in conclusionDatasetInput) string {
		return jsonFingerprint([]any{in.Columns, in.key, in.Partial, in.Rows})
	}
	sameStyles := func(a, b string) bool {
		if job.optimization == nil {
			return len(job.style) == 0
		}
		return !slices.ContainsFunc(job.optimization.StyleCards, func(card engine.RuleCard) bool {
			return card.AppliesToDataset(a) != card.AppliesToDataset(b)
		})
	}
	bySettings := map[string][]conclusionDatasetInput{}
	contents := map[string]string{}
	digest := func(in conclusionDatasetInput) string {
		if contents[in.ID] == "" {
			contents[in.ID] = content(in)
		}
		return contents[in.ID]
	}
	kept := make([]conclusionDatasetInput, 0, len(job.inputs))
	for _, in := range job.inputs {
		key := settings(in)
		// 配置相同才比较数据，避免为每个数据集计算整表摘要。
		at := slices.IndexFunc(bySettings[key], func(rep conclusionDatasetInput) bool {
			return key != "" && sameStyles(rep.Dataset, in.Dataset) && digest(rep) == digest(in)
		})
		if at < 0 {
			bySettings[key] = append(bySettings[key], in)
			kept = append(kept, in)
			continue
		}
		rep := bySettings[key][at]
		job.ids[in.Dataset] = rep.ID
		job.folded = append(job.folded, foldedDataset{ID: in.ID, Scope: in.Dataset, Name: in.Name, Into: rep.ID})
	}
	job.inputs = kept
}

// nameOf 返回数据集编号对应的名称。
func (job *unitAnalysisJob) nameOf(id string) string {
	for _, in := range job.inputs {
		if in.ID == id {
			return in.Name
		}
	}
	return id
}

// datasetNames 返回单元内各数据集作用域对应的名称：已并入其他数据集的作用域也按自身名称给出，
// 才能按口径找到同一份数据的其他口径数据集（见 rule_measure_scope.go）。
func (job *unitAnalysisJob) datasetNames() map[string]string {
	names := make(map[string]string, len(job.inputs)+len(job.folded))
	for _, f := range job.folded {
		names[f.Scope] = f.Name
	}
	for _, in := range job.inputs {
		names[in.Dataset] = in.Name
	}
	return names
}

// aliasesOf 返回合并到 id 的数据集名称。
func (job *unitAnalysisJob) aliasesOf(id string) []string {
	var names []string
	for _, f := range job.folded {
		if f.Into == id {
			names = append(names, f.Name)
		}
	}
	return names
}

// foldedInto 把被合并数据集的编号、范围标识或名称对应到代表它的数据集编号，没有对应时返回空。
func (job *unitAnalysisJob) foldedInto(selector string) string {
	for _, f := range job.folded {
		if strings.EqualFold(f.ID, selector) || strings.EqualFold(f.Scope, selector) || strings.EqualFold(f.Name, selector) {
			return f.Into
		}
	}
	return ""
}

// foldedNotice 说明合并后的数据集该如何加工与书写。
const foldedNotice = "datasets 中带 aliases 的数据集，与 aliases 列出的数据集是同一张表、同一份数据，平台已合并：只加工一次，结果同时代表全部名称，不要为 aliases 另行加工。适用于其中任何一个的规则都已列在该数据集下。结论中相同的发现只写一次，并说明适用于哪些名称。"

// distinctChecks 去掉合并数据集后内容重复的核对项。原先各数据集各有一份，合并后指向同一编号，重复核对没有意义。
// 核对项的标识不参与比较；没有合并时原样返回。
func distinctChecks[T any](job *unitAnalysisJob, checks []T, content func(T) any) []T {
	if len(job.folded) == 0 {
		return checks
	}
	seen := map[string]bool{}
	return slices.DeleteFunc(checks, func(c T) bool {
		key := jsonFingerprint(content(c))
		repeated := seen[key]
		seen[key] = true
		return repeated
	})
}

// emptyJoinNotice 在关联之后没有剩下任何行时说明原因与改法。只返回空结果时，智能体看不出是关联键不对，会原样重试。
func emptyJoinNotice(p *processedDataset) string {
	for _, step := range p.Steps {
		if step.Op != "join" || step.InputRows == 0 || step.OutputRows > 0 {
			continue
		}
		return fmt.Sprintf("第 %d 步 join 没有匹配到任何行：两边关联键的取值没有交集，原样重试仍为空。请核对 on 两侧是否为同一种对象。"+
			"要把两个互不相关的结果并到一行（如最高品类与最高门店求差额），先让对方结果只保留所需的行，并在两边各 derive 一个相同的常量列（如 field=\"关联键\"、expr=\"1\"），再以该列关联。", step.Index)
	}
	return ""
}
