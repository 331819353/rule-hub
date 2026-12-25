package platform

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// piActivity is one line of the Pi agent work log and an optional entry
// number that groups updates to one streaming line.
type piActivity struct {
	Stage        string `json:"stage"`
	Message      string `json:"message"`
	ModelAttempt int    `json:"modelAttempt"`
	// Step 是面向业务人员的步骤标识，页面据此显示进度；空值表示沿用当前步骤。
	Step string `json:"step,omitempty"`
}

// activitySteps 是可以传到页面的业务步骤：读取、加工、核对、分析、撰写、提交核对、修正、独立复核、试算。
var activitySteps = map[string]bool{
	"read": true, "process": true, "check": true, "analyze": true, "write": true, "submit": true, "revise": true, "review": true, "test": true, "verifyText": true, "recompute": true, "reviewCalc": true, "reviewWording": true, "arrange": true,
}

// activityForStep 让一段子任务的全部日志归到同一业务步骤，避免子任务自己的读取、提交让主进度来回跳动。
func activityForStep(activity func(piActivity) error, step string) func(piActivity) error {
	if activity == nil {
		return nil
	}
	return func(event piActivity) error {
		event.Step = step
		return activity(event)
	}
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
	return rulePreviewStep(ctx, stage, "", message)
}

// rulePreviewStep 与 rulePreviewActivity 相同，并标明所属的业务步骤。
func rulePreviewStep(ctx context.Context, stage, step, message string) error {
	if stream, ok := ctx.Value(piPreviewActivityKey{}).(*previewStream); ok {
		return stream.sendPiActivity(piActivity{Stage: stage, Step: step, Message: message})
	}
	return nil
}

var rulePreviewWorkflowLabels = map[string]string{
	mcpProcessingPlanDomain: "设计加工步骤、输出与用途，由平台统一执行",
	mcpRuleConfigDomain:     "依据单元设计与规则查数并生成单元结论",
	mcpAnalysisDomain:       "综合各分析单元结论生成主题最终结论",
}

// sendPiActivity timestamps each observation on one clock and flushes it to this
// request's editor. Only updates from the same model call are grouped in the UI.
func (stream *previewStream) sendPiActivity(event piActivity) error {
	now := time.Now().UTC()
	data := body{"stage": event.Stage, "message": event.Message, "timestamp": now}
	if event.ModelAttempt > 0 {
		data["modelAttempt"] = event.ModelAttempt
		data["startedAt"] = stream.entryStart(event.ModelAttempt, event.Step, now)
	}
	if activitySteps[event.Step] {
		data["step"] = event.Step
	}
	return stream.sendData(data)
}

// readPiActivity forwards known public fields as each frame arrives.
func readPiActivity(reader io.Reader, activity func(piActivity) error) ([]byte, error) {
	return readPiStream(reader, activity)
}

// piRelayStreamLimit bounds the bytes of one relayed Pi SSE conclusion stream.
const piRelayStreamLimit = 4 << 20

// readPiStream consumes NDJSON frames from Pi, forwarding public activity logs
// as each frame arrives and returning the final completion payload.
// 单帧与最终结果受 piOutputLimit 限制；整段流另用 piRelayStreamLimit：进度日志随工具调用次数累积，
// 若与单份结果共用上限，调用两百多次的正常运行会被中途切断。
func readPiStream(reader io.Reader, activity func(piActivity) error) ([]byte, error) {
	scanner := bufio.NewScanner(io.LimitReader(reader, piRelayStreamLimit))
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
	"context_overflow": true, "stalled": true,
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

// relayPiSSE forwards Pi's SSE conclusion stream to the caller block by block,
// exactly as Pi wrote it. Every event is a `data:` line whose JSON names the
// event in its "event" field (status/message/message_replace/message_end/
// error). The delivered {title, sections} is read from message_end's
// "conclusion" so the platform can record what the caller received. A relayed
// "error" event is returned as the matching problem.
func relayPiSSE(reader io.Reader, relay conclusionRelay) ([]byte, error) {
	scanner := bufio.NewScanner(io.LimitReader(reader, piRelayStreamLimit))
	scanner.Buffer(make([]byte, 4096), piOutputLimit+1024)
	var (
		block bytes.Buffer
		data  strings.Builder
	)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) > 0 {
			// Accumulate the block verbatim and remember its data.
			block.Write(line)
			block.WriteByte('\n')
			if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				if data.Len() > 0 {
					data.WriteByte('\n')
				}
				data.Write(bytes.TrimPrefix(value, []byte(" ")))
			}
			continue
		}
		if block.Len() == 0 {
			continue
		}
		block.WriteByte('\n')
		var event struct {
			Event      string             `json:"event"`
			Code       string             `json:"code"`
			Message    string             `json:"message"`
			Conclusion *conclusionPayload `json:"conclusion"`
		}
		_ = json.Unmarshal([]byte(data.String()), &event)
		if err := relay.RelayEvent(event.Event, block.Bytes()); err != nil {
			return nil, err
		}
		switch event.Event {
		case "message_end":
			payload := conclusionPayload{Sections: []topicConclusionBlock{}}
			if event.Conclusion != nil {
				payload = conclusionPayloadFromReport(&topicConclusionReport{Title: event.Conclusion.Title, Sections: event.Conclusion.Sections})
			}
			return json.Marshal(payload)
		case "error":
			if event.Code == "" {
				event.Code = "PI_RUN_FAILED"
			}
			if event.Message == "" {
				event.Message = "分析结果暂未生成"
			}
			return nil, issue(502, event.Code, event.Message, "")
		}
		block.Reset()
		data.Reset()
	}
	if err := scanner.Err(); err != nil {
		return nil, piTransportFailure(err)
	}
	return nil, invalidPiOutput()
}

// 只提取进度中的计数，不将工具入参、查询返回值、调试信息或模型草稿透传到页面。
var writtenCount = regexp.MustCompile("已写 ([0-9]{1,9}) 字")
var receivedCount = regexp.MustCompile("^已收到 [0-9]{1,9} 个片段。$")

// publicAgentActivity 保留可验证的业务步骤与进度计数。未识别的步骤沿用上一阶段，避免展示内部动作。
func publicAgentActivity(event piActivity) piActivity {
	if receivedCount.MatchString(event.Message) {
		return event
	}
	count := writtenCount.FindString(event.Message)
	event.Message = map[string]string{
		"read": "正在读取要求与可用数据。", "process": "正在按规则加工数据。", "analyze": "正在分析数据。",
		"check": "正在核对计算结果。", "write": "正在整理内容。", "submit": "正在核对提交内容。",
		"revise": "正在修正核对发现的问题。", "test": "正在试算。",
	}[event.Step]
	if event.Message == "" {
		event.Message = cmp.Or(map[string]string{"planning": "正在准备下一步。", "executing": "正在处理当前步骤。", "validating": "正在核对结果。", "repairing": "正在处理核对发现的问题。", "reviewing": "正在复核结果。", "retrying": "本次请求未完成，正在重试。"}[event.Stage], "正在处理。")
	}
	if count != "" && (event.Step == "write" || event.Step == "process") {
		event.Message += "（" + count + "）"
	}
	return event
}
