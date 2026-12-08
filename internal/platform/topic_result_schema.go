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
		"description": "Server-Sent Events (text/event-stream) 结论流。前置数据准备与模块分析期间定期发送 `: keep-alive` 注释心跳并推送脱敏的 `event: status` 进度提示（`stage`、`message`，以及可选的 `completed`/`total`，不泄露表名、原始明细或内部思维链）；结论撰写阶段由 Pi Agent 直接输出、平台原样直通：逐 token 推送 `event: delta`（`title`、`section_heading`、`section_layout`、`section_item`、`section_column`、`section_cell` 增量，未经 HTML 清洗，调用方渲染前须自行处理；模型重新提交时先推送 `event: reset`）；提交后依次推送 `event: conclusion`（`{\"type\":\"title\",\"title\":\"...\"}` 与 `{\"type\":\"section\",\"index\":0,\"heading\":\"...\",\"layout\":\"paragraphs|bullets|table\",...}`）以及 `event: done`（`{\"done\":true}`）；流启动后发生运行时错误时推送 `event: error`（`{\"code\":\"...\",\"message\":\"...\"}`）。仅包含脱敏进度与最终结论内容，不包含原始数据、证据或内部元数据。",
	}
}
