package platform

func conclusionSectionSchema() body {
	str := body{"type": "string"}
	return schemaObject(body{
		"heading": str,
		"layout":  body{"type": "string", "enum": []string{"paragraphs", "bullets", "table"}},
		"items":   schemaArray(str),
		"columns": schemaArray(str),
		"rows":    schemaArray(schemaArray(str)),
	}, "heading", "layout")
}

// conclusionPayloadSchema describes the conclusion-only JSON payload returned
// by completed execution retrieval (GET .../executions/{executionId}).
func conclusionPayloadSchema() body {
	return schemaObject(body{
		"title":    body{"type": "string"},
		"sections": schemaArray(conclusionSectionSchema()),
	}, "title", "sections")
}

// conclusionSSEStreamSchema describes the text/event-stream response emitted by
// POST /api/v1/topics/{topicCode}/conclusions and SSE execution retrieval.
func conclusionSSEStreamSchema() body {
	return body{
		"type":        "string",
		"description": "Server-Sent Events (text/event-stream) 结论流，只推送一种事件：单行 `data:` JSON `{\"event\":\"message\",\"answer\":\"HTML 增量\"}`。综合多个单元的结论核对通过后才一次推送全文，等待期间只有心跳，其余情况边撰写边推送；不要假定事件的条数与大小。按到达顺序拼接 answer 即得完整结论 HTML（未经清洗，调用方渲染前须按白名单处理）；连接正常关闭即表示结束；流启动后的运行时错误同样以一条 message 推送错误提示。等待期间发送 `: keep-alive` 注释心跳（非事件，可忽略）。不包含证据或内部元数据。请求 `type` 为 data 或 chart 时只推送一个事件 `{\"event\":\"message\",\"type\":\"data\",\"data\":{...}}`，data 的结构见执行结果接口；失败时事件另带 `error: {code, message}`。",
	}
}
