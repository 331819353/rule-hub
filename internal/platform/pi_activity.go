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
// number that groups updates to one streaming line.
type piActivity struct {
	Stage        string `json:"stage"`
	Message      string `json:"message"`
	ModelAttempt int    `json:"modelAttempt"`
}

type piPreviewActivityKey struct{}

// acceptRulePreviewActivity carries the negotiated progress stream through
// rule-configuration preview execution.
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

var rulePreviewWorkflowLabels = map[string]string{
	mcpRuleConfigDomain: "依据单元设计与规则查数并生成单元结论",
	mcpAnalysisDomain:   "综合各分析单元结论生成主题最终结论",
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

// readPiActivity forwards known public fields as each frame arrives.
func readPiActivity(reader io.Reader, activity func(piActivity) error) ([]byte, error) {
	return readPiStream(reader, activity, nil)
}

const piDeltaStreamLimit = 4 << 20
const piMaxDeltaChars = 16 * 1024

// readPiStream consumes NDJSON frames from Pi, forwarding public activity logs
// and/or incremental conclusion deltas as each frame arrives.
func readPiStream(reader io.Reader, activity func(piActivity) error, deltas conclusionDeltaSink) ([]byte, error) {
	limit := int64(piOutputLimit + (64 << 10))
	if deltas != nil {
		limit = piDeltaStreamLimit
	}
	scanner := bufio.NewScanner(io.LimitReader(reader, limit))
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
			if activity == nil {
				continue
			}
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
		case "delta":
			if deltas == nil {
				continue
			}
			var delta conclusionStreamDelta
			if json.Unmarshal(frame.Data, &delta) != nil || len(delta.Delta) > piMaxDeltaChars {
				return nil, invalidPiOutput()
			}
			if err := deltas.SendDelta(delta); err != nil {
				return nil, err
			}
		case "reset":
			if deltas == nil {
				continue
			}
			var reset struct {
				Reason string `json:"reason"`
			}
			_ = json.Unmarshal(frame.Data, &reset)
			if err := deltas.SendReset(reset.Reason); err != nil {
				return nil, err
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

// piFailureReasons are the run outcomes Pi may report with a failure.
var piFailureReasons = map[string]bool{
	"timeout": true, "turn_limit": true, "model_stopped": true, "incomplete": true, "validation_limit": true,
}

func piResponseFailure(status int, code, reason string) error {
	err := piResponseProblem(status, code)
	if p, ok := err.(*problem); ok && piFailureReasons[reason] && p.Details != nil {
		p.Details["reason"] = reason
	}
	return err
}

func piResponseProblem(status int, code string) error {
	switch {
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
