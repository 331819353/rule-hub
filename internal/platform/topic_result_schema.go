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
		"description": "Server-Sent Events (text/event-stream) 结论流。等待生成期间定期发送 `: keep-alive` 注释心跳；结论就绪后依次推送 `event: conclusion`（`{\"type\":\"title\",\"title\":\"...\"}` 与 `{\"type\":\"section\",\"index\":0,\"heading\":\"...\",\"layout\":\"paragraphs|bullets|table\",...}`）以及 `event: done`（`{\"done\":true}`）；流启动后发生运行时错误时推送 `event: error`（`{\"code\":\"...\",\"message\":\"...\"}`）。仅包含最终结论内容，不包含原始数据、证据或内部元数据。",
	}
}
