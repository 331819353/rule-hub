package engine

import (
	"context"
	"fmt"
	"math/big"
)

// DistinctCounter 供目录预览跨批统计真实重复行，将完整序列化值交给 DataFusion 去重。
type DistinctCounter struct{ values *rowStore }

// NewDistinctCounter 共享同一执行的暂存额度。
func NewDistinctCounter(ctx context.Context) *DistinctCounter {
	return &DistinctCounter{newSpillScope(ctx).table(nil)}
}

// Add 不依靠散列碰撞概率，保留可精确比较的完整值。
func (c *DistinctCounter) Add(v string) error { return c.values.add([]any{v}) }

// Count 复用明细编译器的 COUNT DISTINCT，不需要在 Go 中排序。
func (c *DistinctCounter) Count() (int, error) {
	f := c.values
	f.cols = []RelColumn{relColumn("v", "string")}
	q := &Relation{Version: 1, Dataset: "input", Fields: f.cols, Steps: []RelStep{{Op: "aggregate", Args: []string{"", "count(distinct v) AS n"}}}}
	stream := RelationStream{scope: f.s, data: map[string]*rowStore{"input": f}, schema: map[string][]Column{"input": nil}}
	n := 0
	err := stream.Walk(q, func(batch RelTable) error {
		if len(batch.Rows) != 1 || len(batch.Rows[0]) != 1 {
			return fmt.Errorf("去重计数结果无效")
		}
		v, ok := batch.Rows[0][0].(*big.Rat)
		if !ok || !v.IsInt() || !v.Num().IsInt64() {
			return errDataFusionResult
		}
		n = int(v.Num().Int64())
		return nil
	})
	return n, err
}

// Close 在正常结束和错误返回时释放任务私有文件。
func (c *DistinctCounter) Close() { c.values.s.close() }
