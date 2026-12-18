package platform

// A manifest pins every follow-current edge to its target at publication. The
// underlying versions and permissions remain subject to retirement/revocation.
type releaseManifest struct {
	Current      map[string]int      `json:"current"`
	Dependencies []releaseDependency `json:"dependencies"`
	// Assets 是发布时用到的数据集与算子版本；早期发行版没有记录，为 nil。
	Assets []releaseAsset `json:"assets,omitempty"`
}

type releaseDependency struct {
	reference
	ConfigDigest  string `json:"configDigest"`
	PackageDigest string `json:"packageDigest,omitempty"`
	// Chain 是锁定的算子链路版本；旧 Release 为 0，使用单元版本自带的计算包。
	Chain int `json:"chainVersion,omitempty"`
}

// hasRulePackage 判断分析单元版本是否带有发布时冻结的计算包。
// 带包的版本按规则执行；不带包的版本是纯单元，只按授权数据集计数。
func hasRulePackage(v *version) bool {
	return v != nil && len(v.RulePackage) > 0 && string(v.RulePackage) != "null"
}

func dependencyAt(ref reference, v *version) releaseDependency {
	dep := releaseDependency{reference: ref, ConfigDigest: jsonDigest(v.Config), Chain: v.chain}
	if len(v.RulePackage) > 0 && string(v.RulePackage) != "null" {
		dep.PackageDigest = jsonDigest(v.RulePackage)
	}
	return dep
}

func buildReleaseManifest(t *tenantState, roots []reference) (*releaseManifest, error) {
	m := &releaseManifest{Current: map[string]int{}}
	seen := map[reference]bool{}
	var visit func(reference) error
	visit = func(ref reference) error {
		v := ref.storedSnapshot(t)
		if v == nil {
			return badConfig("/config", "发布清单引用了不可用的版本")
		}
		if ref.Version == 0 {
			m.Current[ref.Kind+"/"+ref.Code] = v.Version
			if v.chain > 0 {
				m.Current[chainKind+"/"+ref.Code] = v.chain
			}
		}
		ref.Version = v.Version
		if seen[ref] {
			return nil
		}
		seen[ref] = true
		m.Dependencies = append(m.Dependencies, dependencyAt(ref, v))
		for _, child := range references(ref.Kind, v.Config) {
			if child.Code != "" {
				if err := visit(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, ref := range roots {
		if err := visit(ref); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (rq *request) useReleaseManifest(v *version) error {
	if v.Manifest == nil {
		return nil
	}
	// 先切换到清单锁定的视图再核对，链路才会取锁定的版本而不是最新版本。
	view := *rq.tenant
	view.release = v.Manifest
	for _, dep := range v.Manifest.Dependencies {
		stored := dep.storedSnapshot(&view)
		if stored == nil || dependencyAt(dep.reference, stored) != dep {
			return issue(409, "RELEASE_DEPENDENCY_UNAVAILABLE", "发布清单中的依赖版本已不可用", "")
		}
	}
	if !view.verifyAssets(v.Manifest.Assets) {
		return issue(409, "RELEASE_DEPENDENCY_UNAVAILABLE", "发行版锁定的数据集版本已不可用", "")
	}
	rq.tenant = &view
	return nil
}
