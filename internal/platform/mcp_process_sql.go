package platform

// 保留已归档记录的可信度标记。新执行不再接受 SQL 加工步骤。
// trust is "downgraded" for a dataset built by a sql step, else empty.
func (p *processedDataset) trust() string {
	if p.sqlDowngraded() {
		return "downgraded"
	}
	return ""
}

// sqlDowngraded reports whether a processed dataset was built (at least
// partly) by a sql step, or by a script operator that dropped the row numbers, and therefore carries no row-level lineage.
func (p *processedDataset) sqlDowngraded() bool {
	for _, s := range p.Steps {
		if s.Op == "sql" {
			return true
		}
		// 脚本算子没有在输出行中保留 _row 时，同样无法逐行追溯。
		if traced, ok := s.Detail["traced"].(bool); ok && s.Op == "custom" && !traced {
			return true
		}
	}
	return false
}
