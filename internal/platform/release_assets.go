package platform

import (
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// 发行版除主题、分析单元与链路外，还记录它们用到的数据集与算子版本。单元版本绑定的是数据集的某一次修订，
// 链路版本封存了自订算子的完整定义，因此两者随单元与链路一起固定；这里把版本列出供核对，
// 并为数据集定义留下摘要，对外调用前确认没有变化。

const (
	assetDataset  = "dataset"
	assetOperator = "operator"
)

// releaseAsset 是发行版用到的一个数据集修订或算子版本。
type releaseAsset struct {
	Kind string `json:"kind"`
	// ID 唯一标识一次修订：数据集为表标识，自订算子为「编码/版本」。
	ID   string `json:"id"`
	Code string `json:"code,omitempty"`
	Name string `json:"name"`
	// Version 为 0 表示平台内置算子，没有单独的版本。
	Version int `json:"version,omitempty"`
	// Upstream 标记没有被单元直接使用、而是作为其他数据集来源的数据集。
	Upstream bool `json:"upstream,omitempty"`
	// Composite 区分组合算子与自订算子。
	Composite bool `json:"composite,omitempty"`
	// Latest 是数据集的最新修订，只在比使用中的版本更新时给出，且不保存在发行版中。
	Latest int `json:"latestVersion,omitempty"`
	// Digest 是数据集定义的摘要。直接使用来源表的旧单元没有数据集定义，留空且不核对。
	Digest string `json:"digest,omitempty"`
}

// processOperatorNames 是加工步骤中内置算子的名称。
var processOperatorNames = map[string]string{"filter": "筛选", "derive": "派生字段", "aggregate": "分组汇总", "sort": "排序", "select": "选取字段",
	"limit": "截取", "join": "关联", "window": "窗口计算", "compare_period": "同比环比", "pivot": "行转列"}

// definitionDigest 概括一次修订中影响取数的定义。名称、分类、标签与说明可以就地修改，不计入。
func (a *businessAsset) definitionDigest() string {
	fields := make([]string, 0, len(a.Fields))
	for _, f := range a.Fields {
		fields = append(fields, f.ID)
	}
	parts := []any{a.Table.ID, a.Code, a.Revision, a.Kind, a.Parents, fields, a.Filter, a.Inputs, a.Flow}
	// 仅 SQL 数据集追加语句，已发布版本中其他类型的摘要保持不变。
	if a.SQL != nil {
		parts = append(parts, a.SQL)
	}
	return jsonFingerprint(parts)
}

// releaseAssets 汇总各单元版本与链路版本用到的数据集和算子，tables 是另外直接提供的数据集。数据集在前、算子在后，各自按首次出现的顺序排列。
func (s *Server) releaseAssets(rq *request, units []releaseUnit, tables ...string) []releaseAsset {
	var datasets, operators []releaseAsset
	var builtin []string
	t := rq.tenant
	addDataset := func(asset releaseAsset) {
		i := slices.IndexFunc(datasets, func(a releaseAsset) bool { return a.ID == asset.ID })
		if i < 0 {
			datasets = append(datasets, asset)
		} else {
			// 同一数据集既被直接使用又是其他数据集的来源时，按直接使用展示。
			datasets[i].Upstream = datasets[i].Upstream && asset.Upstream
		}
	}
	addOperators := func(measures ...engine.Measure) {
		for _, m := range measures {
			for _, step := range m.Steps {
				if c := step.Custom; c != nil && c.Version > 0 {
					id := customOperatorID(*c)
					if !slices.ContainsFunc(operators, func(a releaseAsset) bool { return a.ID == id }) {
						operators = append(operators, releaseAsset{Kind: assetOperator, ID: id, Code: c.Code, Name: cmp.Or(c.Name, c.Code), Version: c.Version, Composite: len(c.Steps) > 1})
					}
				}
			}
		}
	}
	var visit func(id string, upstream bool, depth int)
	visit = func(id string, upstream bool, depth int) {
		if depth > 16 {
			return
		}
		a := t.Datasets[id]
		if a == nil {
			// 数据集的来源表属于数据源，不是数据集；只有旧单元直接使用来源表时才列出。
			if binding, ok := s.resolveTable(t, id); ok && !upstream {
				addDataset(releaseAsset{Kind: assetDataset, ID: id, Name: binding.Table.Name, Version: max(1, binding.Table.MetadataRevision)})
			}
			return
		}
		addDataset(releaseAsset{Kind: assetDataset, ID: id, Code: a.Code, Name: a.Name, Version: a.Revision, Upstream: upstream, Digest: a.definitionDigest()})
		if a.Flow != nil {
			addOperators(*a.Flow)
		}
		for _, parent := range a.Parents {
			visit(parent, true, depth+1)
		}
	}
	for _, id := range tables {
		visit(id, false, 0)
	}
	for _, unit := range units {
		source := t.Resources["scenes"][unit.Code]
		if source == nil || source.Versions[unit.Version] == nil {
			continue
		}
		v := source.Versions[unit.Version]
		cfg, err := engine.DecodeConfig(v.Config)
		if err != nil {
			continue
		}
		for _, ds := range sceneDatasets(cfg) {
			visit(ds.TableID, false, 0)
		}
		chain, raw := source.Chains[unit.Chain], v.RulePackage
		if chain != nil {
			raw = chain.Package
		}
		var p executionPackage
		if len(raw) == 0 || json.Unmarshal(raw, &p) != nil {
			continue
		}
		addOperators(p.Measures...)
		if p.Chain != nil {
			for _, c := range p.Chain.Operators {
				if id := customOperatorID(c); !slices.ContainsFunc(operators, func(a releaseAsset) bool { return a.ID == id }) {
					operators = append(operators, releaseAsset{Kind: assetOperator, ID: id, Code: c.Code, Name: cmp.Or(c.Name, c.Code), Version: c.Version, Composite: len(c.Flow) > 0})
				}
			}
		}
		if chain == nil {
			continue
		}
		for _, d := range s.chainFlow(rq, source, chain).Datasets {
			for _, step := range d.Steps {
				if step.Op == "custom" {
					continue
				}
				name := processOperatorNames[step.Op]
				if i := slices.IndexFunc(operatorLibrary, func(e operatorEntry) bool { return step.Title != "" && e.Name == step.Title }); i >= 0 {
					name = step.Title
				} else if step.Title != "" {
					name = ""
				}
				if name != "" && !slices.Contains(builtin, name) {
					builtin = append(builtin, name)
				}
			}
		}
	}
	if len(builtin) > 0 {
		operators = append(operators, releaseAsset{Kind: assetOperator, ID: "builtin", Name: strings.Join(builtin, "、")})
	}
	return append(append([]releaseAsset{}, datasets...), operators...)
}

// customOperatorID 以编码与版本标识一个已发布的自订算子。
func customOperatorID(c engine.CustomOperator) string {
	return c.Code + "/" + strconv.Itoa(c.Version)
}

// lockedAssets 返回发行版记录的数据集与算子；早期发行版没有记录，按其锁定的单元与链路推出，仅供展示。
func (s *Server) lockedAssets(rq *request, release *version, units []releaseUnit) []releaseAsset {
	if release.Manifest != nil && release.Manifest.Assets != nil {
		return release.Manifest.Assets
	}
	return s.releaseAssets(rq, units)
}

// withLatest 标出已有更新修订的数据集。分析单元绑定固定修订，改用新修订须在单元中重新选择并发布。
func withLatest(t *tenantState, assets []releaseAsset) []releaseAsset {
	out := slices.Clone(assets)
	for i := range out {
		if out[i].Kind != assetDataset || out[i].Code == "" {
			continue
		}
		for _, a := range t.Datasets {
			if a.Code == out[i].Code && a.Revision > max(out[i].Version, out[i].Latest) {
				out[i].Latest = a.Revision
			}
		}
	}
	return out
}

// sameAssets 比较两组数据集与算子的版本，忽略名称等展示信息。
func sameAssets(a, b []releaseAsset) bool {
	return slices.EqualFunc(a, b, func(x, y releaseAsset) bool { return x.Kind == y.Kind && x.ID == y.ID && x.Version == y.Version })
}

// verifyAssets 核对发行版锁定的数据集定义仍然存在且未变化。
func (t *tenantState) verifyAssets(assets []releaseAsset) bool {
	for _, asset := range assets {
		if asset.Kind == assetDataset && asset.Digest != "" {
			if a := t.Datasets[asset.ID]; a == nil || a.definitionDigest() != asset.Digest {
				return false
			}
		}
	}
	return true
}
