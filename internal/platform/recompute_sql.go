package platform

import (
	"context"
	"errors"
	"math/big"
)

// 旧协议只保留历史证据结构和标量核对接口。没有可创建数据库或执行 SQL 的实现。
var errEmbeddedSQLRetired = errors.New("已停用临时数据库和自由 SQL 重算")

type recomputeDB struct {
	tables []recomputeTable
	scalar func(context.Context, string, string) (*big.Rat, error)
}

// recomputeTable describes one dataset table: its SQL name (the dataset id),
// business name, row count and columns with the SQL type they were stored as.
type recomputeTable struct {
	Table    string            `json:"table"`
	Name     string            `json:"name"`
	RowCount int               `json:"rowCount"`
	Partial  bool              `json:"partial,omitempty"`
	Columns  []recomputeColumn `json:"columns"`
}

// recomputeColumn is one column of a dataset table: the SQL column name (the
// field), its business label and the storage type (NUMERIC or TEXT).
type recomputeColumn struct {
	Column string `json:"column"`
	Label  string `json:"label,omitempty"`
	Type   string `json:"type"`
}
