package platform

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// piActivity is one line of the Pi agent work log and an optional entry
// number that groups updates to one streaming line. Older services send just the stage.
type piActivity struct {
	Stage        string `json:"stage"`
	Message      string `json:"message"`
	ModelAttempt int    `json:"modelAttempt"`
}

type piPreviewActivityKey struct{}

// acceptRulePreviewActivity carries the negotiated progress stream through the
// preview's data processing, script authoring and conclusion stages.
func (rq *request) acceptRulePreviewActivity() {
	rq.acceptPreviewStream()
	if rq.previewStream != nil {
		rq.r = rq.r.WithContext(context.WithValue(rq.r.Context(), piPreviewActivityKey{}, rq.previewStream))
	}
}

// rulePreviewActivity sends platform observations only for an opted-in preview.
func rulePreviewActivity(ctx context.Context, stage, message string) error {
	if stream, ok := ctx.Value(piPreviewActivityKey{}).(*previewStream); ok {
		return stream.sendPiActivity(piActivity{Stage: stage, Message: message})
	}
	return nil
}

// Rule preview can run several independent workflows, each with its own model
// attempt numbers. A labelled start event marks the boundary between calls.
var rulePreviewWorkflowLabels = map[string]string{
	"bind-data-rules":      "核对统计规则和字段",
	"generate-analysis":    "编写并试跑数据加工脚本",
	"repair-analysis":      "修复数据加工脚本",
	"preview":              "生成数据集结论",
	"processed-conclusion": "依据加工数据生成综合结论",
}

// sendPiActivity timestamps each observation on one clock and flushes it to this
// request's editor. Only updates from the same model call are grouped in the UI.
func (stream *previewStream) sendPiActivity(event piActivity) error {
	data := body{"stage": event.Stage, "message": event.Message, "timestamp": time.Now().UTC()}
	if event.ModelAttempt > 0 {
		data["modelAttempt"] = event.ModelAttempt
	}
	return stream.sendData(data)
}

// readPiActivity forwards known public fields as each frame arrives. The stream
// budget leaves room for per-turn updates alongside a maximum-sized final result.
func readPiActivity(reader io.Reader, activity func(piActivity) error) ([]byte, error) {
	scanner := bufio.NewScanner(io.LimitReader(reader, piOutputLimit+(64<<10)))
	scanner.Buffer(make([]byte, 4096), piOutputLimit+1024)
	for scanner.Scan() {
		var frame struct {
			Type   string
			Data   json.RawMessage
			Status int
			Error  string
			Reason string
		}
		if json.Unmarshal(scanner.Bytes(), &frame) != nil {
			return nil, invalidPiOutput()
		}
		switch frame.Type {
		case "data":
			var update piActivity
			if json.Unmarshal(frame.Data, &update) != nil || len(update.Message) > 2048 || update.ModelAttempt < 0 {
				return nil, invalidPiOutput()
			}
			switch update.Stage {
			case "planning", "executing", "validating", "repairing", "reviewing", "retrying":
				if err := activity(update); err != nil {
					return nil, err
				}
			default:
				return nil, invalidPiOutput()
			}
		case "complete":
			return frame.Data, nil
		case "error":
			return nil, piResponseFailure(frame.Status, frame.Error, frame.Reason)
		default:
			return nil, invalidPiOutput()
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, piTransportFailure(err)
	}
	return nil, invalidPiOutput()
}

// piFailureReasons are the run outcomes Pi may report with a failure. Only these
// reach the author, so an unexpected value from the service is never shown.
var piFailureReasons = map[string]bool{
	"timeout": true, "turn_limit": true, "model_stopped": true, "incomplete": true, "validation_limit": true,
}

// piResponseFailure applies the same retry and fallback rules to HTTP failures
// and terminal errors received after a Pi workflow has already streamed activity.
// A known reason is kept in the problem details so the editor can say why the
// run produced no result (timeout, turn limit, model stopped, failed checks).
func piResponseFailure(status int, code, reason string) error {
	err := piResponseProblem(status, code)
	if p, ok := err.(*problem); ok && piFailureReasons[reason] && p.Details != nil {
		p.Details["reason"] = reason
	}
	return err
}

// piResponseProblem maps a Pi HTTP status and error code to the platform problem.
func piResponseProblem(status int, code string) error {
	switch {
	case status == 422 && code == "step_capacity":
		return issue(422, "PI_BATCH_CAPACITY", "当前分块超出沙箱资源，请精简分块或中间状态", "")
	case status == 422 && code == "step_invalid":
		return issue(422, "PI_BATCH_INVALID", "分块脚本遇到字段类型、空值或输出结构异常", "")
	case status == http.StatusGatewayTimeout || status == http.StatusRequestTimeout:
		return piTransportFailure(context.DeadlineExceeded)
	case status == http.StatusTooManyRequests:
		return issue(503, "PI_RATE_LIMIT", "分析服务当前较忙", "")
	case status < 500 || code == "model_provider_rejected":
		return issue(503, "PI_PROTOCOL_ERROR", "分析结果暂不可用", "")
	case code == "model_output_invalid":
		return invalidPiOutput()
	case status == http.StatusServiceUnavailable && code == "model_not_configured":
		return issue(503, "PI_NOT_CONFIGURED", "分析模型尚未配置", "")
	default:
		return issue(502, "PI_RUN_FAILED", "分析结果暂未生成", "")
	}
}
