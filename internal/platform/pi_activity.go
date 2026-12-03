package platform

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
)

// readPiActivity forwards only the optimizer's known stage names. Model content
// and unvalidated candidates never enter the browser's progress stream.
func readPiActivity(reader io.Reader, activity func(string) error) ([]byte, error) {
	// Leave room for the small stage frames around one maximum-sized result.
	scanner := bufio.NewScanner(io.LimitReader(reader, piOutputLimit+(16<<10)))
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
			var update struct{ Stage string }
			if json.Unmarshal(frame.Data, &update) != nil {
				return nil, invalidPiOutput()
			}
			switch update.Stage {
			case "planning", "executing", "validating", "repairing", "reviewing", "retrying":
				if err := activity(update.Stage); err != nil {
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
