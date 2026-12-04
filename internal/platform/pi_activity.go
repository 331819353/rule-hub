package platform

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// piActivity contains the optimizer's public log text and optional model call
// number. Older Pi services send just the stage.
type piActivity struct {
	Stage        string `json:"stage"`
	Message      string `json:"message"`
	ModelAttempt int    `json:"modelAttempt"`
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
			return nil, piResponseFailure(frame.Status, frame.Error)
		default:
			return nil, invalidPiOutput()
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, piTransportFailure(err)
	}
	return nil, invalidPiOutput()
}

// piResponseFailure applies the same retry and fallback rules to HTTP failures
// and terminal errors received after a Pi workflow has already streamed activity.
func piResponseFailure(status int, code string) error {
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
