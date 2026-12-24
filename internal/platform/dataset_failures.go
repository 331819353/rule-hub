package platform

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"rulehub/internal/engine"
)

// datasetFailure records one dataset that could not take part in a unit's
// conclusion. The unit continues with its other datasets and the topic
// conclusion states the limitation instead of failing as a whole.
type datasetFailure struct {
	DatasetID string `json:"datasetId"`
	Name      string `json:"name"`
	Code      string `json:"code"`
	Message   string `json:"message"`
}

// Error codes that describe a problem confined to one dataset: its source or
// interface is unreachable or slow, its registration or configuration no
// longer matches, its published script is unusable, or Pi could not process
// its rows. Everything else (cancellation, authorization, invalid request
// parameters, platform faults) still fails the whole request.
var degradableDatasetCodes = []string{
	"SOURCE_TIMEOUT", "SOURCE_UNAVAILABLE", "SOURCE_REJECTED", "SOURCE_RATE_LIMITED", "CONFIGURATION_UNAVAILABLE", "INVALID_CONFIGURATION",
	"RULE_PACKAGE_UNAVAILABLE", "RULE_PACKAGE_REPUBLISH_REQUIRED", "RULE_PACKAGE_SCHEMA_CHANGED",
	"DATASET_PROCESSING_FAILED", "PREVIEW_PARAMETER_DEFAULT_REQUIRED", "PARAMETERS_INCOMPLETE",
	"PI_INPUT_TOO_LARGE", "PI_BATCH_INVALID", "PI_BATCH_CAPACITY", "INVALID_PI_OUTPUT",
}

// degradableDatasetError reports whether err may be recorded against a single
// dataset while the rest of the request continues. A cancelled or expired
// request is never degradable: the caller is gone or the budget is spent.
func degradableDatasetError(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return false
	}
	if recoverablePiFailure(err) {
		return true
	}
	var p *problem
	if errors.As(err, &p) {
		// A result table the connection can no longer read is a source problem;
		// any other missing resource is an access or addressing error.
		return slices.Contains(degradableDatasetCodes, p.Code) || p.Code == "RESOURCE_NOT_FOUND" && p.Field == "/table"
	}
	var execution *engine.Error
	if errors.As(err, &execution) {
		return slices.Contains(degradableDatasetCodes, execution.Code)
	}
	return false
}

// newDatasetFailure captures the business-facing code and message of err.
// It must only be called for errors accepted by degradableDatasetError.
func newDatasetFailure(datasetID, name string, err error) datasetFailure {
	p := asProblem(err)
	return datasetFailure{DatasetID: datasetID, Name: name, Code: p.Code, Message: p.Message}
}

// note is the line added to the unit outcome so the unit and topic writers,
// and the reader, see which dataset is missing and why.
func (f datasetFailure) note() string {
	return "数据集「" + f.Name + "」本次未能参与结论：" + f.Message
}

func datasetFailureSummary(err error) string {
	return asProblem(err).Message
}

// datasetPartial records a dataset whose interface read stopped at a failed
// page. Unlike a datasetFailure the dataset still takes part in the unit
// conclusion, using the rows of the pages read before the failure.
type datasetPartial struct {
	DatasetID string `json:"datasetId"`
	Name      string `json:"name"`
	partialRead
}

// note tells the unit and topic writers, and the reader, that the conclusion
// for this dataset rests on the pages read before the failure only.
func (p datasetPartial) note() string {
	return fmt.Sprintf("数据集「%s」只读取到前 %d 页（%d 条记录），第 %d 页读取失败：%s。本次结论仅基于已读取的部分",
		p.Name, p.PagesRead, p.Rows, p.PagesRead+1, p.Message)
}
