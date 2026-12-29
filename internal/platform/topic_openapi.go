package platform

import (
	"encoding/json"
	"maps"
	"strings"
)

func schemaObject(properties body, required ...string) body {
	schema := body{"type": "object", "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func schemaArray(item body) body { return body{"type": "array", "items": item} }

func parameterObject(parameters []body) body {
	properties := body{}
	required := []string{}
	for _, p := range parameters {
		name, _ := p["name"].(string)
		// 接口数据集的 JSON 入参可以是任意结构。
		if p["type"] == "json" {
			schema := body{"description": p["description"]}
			if p["required"] == true {
				required = append(required, name)
			}
			properties[name] = schema
			continue
		}
		schema := body{"type": "string"}
		switch p["type"] {
		case "integer":
			schema["type"] = []string{"integer", "string"}
		case "decimal":
			schema["type"] = []string{"number", "string"}
		case "boolean":
			schema["type"] = []string{"boolean", "integer", "string"}
		}
		if p["inputFormat"] == "epochSeconds" || p["inputFormat"] == "epochMilliseconds" {
			schema["type"] = []string{"integer", "string"}
		}
		// 整数算子使用时声明同一组边界。保留旧契约接受整数文本的能力。
		if p["type"] == "integer" {
			if n, ok := normalizeSearchInteger(p["min"]); ok {
				schema["minimum"] = n
			}
			if n, ok := normalizeSearchInteger(p["max"]); ok {
				schema["maximum"] = n
			}
		}
		switch p["shape"] {
		case "list":
			items := schema
			if p["nullable"] != false {
				items = body{"anyOf": []body{schema, {"type": "null"}}}
			}
			schema = body{"oneOf": []body{{"type": "string"}, {"type": "array", "minItems": 1, "maxItems": maxSearchListItems, "items": items}}}
		case "range":
			schema = schemaObject(body{"min": schema, "max": schema, "exclusiveMin": body{"type": "boolean"}, "exclusiveMax": body{"type": "boolean"}})
			schema["anyOf"] = []body{{"required": []string{"min"}}, {"required": []string{"max"}}}
			schema["additionalProperties"] = false
		case filterShape:
			bounds := schemaObject(body{"min": schema, "max": schema, "exclusiveMin": body{"type": "boolean"}, "exclusiveMax": body{"type": "boolean"}})
			bounds["anyOf"] = []body{{"required": []string{"min"}}, {"required": []string{"max"}}}
			bounds["additionalProperties"] = false
			schema = body{"oneOf": []body{schema, {"type": "array", "minItems": 1, "maxItems": datasetFilterMembers, "items": schema}, bounds}}
		case "scalar":
			schema = body{"anyOf": []body{schema, {"type": "null"}}}
		}
		for _, key := range []string{"description", "default", "enum"} {
			if value, exists := p[key]; exists {
				schema[key] = value
			}
		}
		if label, ok := p["label"]; ok {
			schema["title"] = label
		}
		if f, ok := p["inputFormat"]; ok {
			schema["x-input-format"] = f
		}
		if p["required"] == true && p["default"] == nil {
			required = append(required, name)
		}
		properties[name] = schema
	}
	schema := schemaObject(properties, required...)
	schema["additionalProperties"] = false
	return schema
}

func apiOperation(id string, parameters []body, input body, output body) body {
	content := func(schema body) body { return body{"application/json": body{"schema": schema}} }
	op := body{"operationId": id, "responses": body{"200": body{"description": "成功", "content": content(output)}, "default": body{"description": "请求失败", "content": content(body{"$ref": "#/components/schemas/Error"})}}}
	if len(parameters) > 0 {
		op["parameters"] = parameters
	}
	if input != nil {
		op["requestBody"] = body{"required": true, "content": content(input)}
	}
	return op
}

func endpointParam(name, in string, schema body) body {
	return body{"name": name, "in": in, "required": in == "path", "schema": schema}
}

// queryRequestSchema 是三个接口共用的请求体：检索参数与可选的章节、数据集；extra 为接口特有的字段。
func queryRequestSchema(params, extra body) body {
	props := body{"params": params, "sectionCode": body{"type": "string"}, "datasetId": body{"type": "string"}}
	maps.Copy(props, extra)
	schema := schemaObject(props, "params")
	schema["additionalProperties"] = false
	schema["dependentRequired"] = body{"datasetId": []string{"sectionCode"}}
	return schema
}

// typedOutputPaths 是数据或图形卡片接口的路径：查询返回 JSON，数据另有按执行编号翻页的接口。
func typedOutputPaths(base string, output serviceOutput, params body, versions []body, accepted any, failed body) body {
	path := base + "/" + string(output)
	str := body{"type": "string"}
	pageProps := body{
		"resultId": body{"type": "string", "description": "只返回指定的数据集合，取自返回结果的 resultId；不填时每个集合各返回一页"},
		"page":     body{"type": "integer", "minimum": 1, "default": 1},
		"pageSize": body{"type": "integer", "minimum": 1, "maximum": maxResultPageSize, "default": defaultResultPageSize},
	}
	name, extra := "queryCharts", body(nil)
	if output == outputData {
		name, extra = "queryData", pageProps
	}
	jsonContent := func(schema body) body { return body{"application/json": body{"schema": schema}} }
	ok := body{"description": "成功", "content": jsonContent(typedResultSchema(output))}
	failure := body{"description": "请求失败", "content": failed}
	out := body{path: body{"post": body{
		"operationId": name,
		"parameters": append(versions,
			endpointParam("Prefer", "header", body{"type": "string", "enum": []string{"respond-async"}}),
			endpointParam("Idempotency-Key", "header", str)),
		"requestBody": body{"required": true, "content": jsonContent(queryRequestSchema(params, extra))},
		"responses":   body{"200": ok, "202": accepted, "default": failure},
	}}}
	if output == outputData {
		out[path+"/{executionId}"] = body{"get": body{
			"operationId": "getDataPage",
			"summary":     "读取已保存结果的一页，不重新查数和加工",
			"parameters": []body{endpointParam("executionId", "path", str), endpointParam("resultId", "query", pageProps["resultId"].(body)),
				endpointParam("page", "query", pageProps["page"].(body)), endpointParam("pageSize", "query", pageProps["pageSize"].(body))},
			"responses": body{"200": ok, "default": failure},
		}}
	}
	return out
}

// tokenOperation 是换取访问票据的接口说明，各类对象相同。
func tokenOperation() body {
	str := body{"type": "string"}
	request := schemaObject(body{"username": str, "password": str}, "username", "password")
	request["additionalProperties"] = false
	response := schemaObject(body{
		"accessToken": str,
		"tokenType":   body{"type": "string", "const": "Bearer"},
		"expiresIn":   body{"type": "integer", "minimum": 1},
		"expiresAt":   body{"type": "string", "format": "date-time"},
	}, "accessToken", "tokenType", "expiresIn", "expiresAt")
	op := apiOperation("exchangeToken", nil, request, response)
	op["security"] = []body{}
	op["summary"] = "使用长期账号密码换取短期访问票据"
	return op
}

// openAPIDocument 组成完整的 OpenAPI 文档，code 为对象编码。
func openAPIDocument(code string, paths body) body {
	str := body{"type": "string"}
	return body{
		"openapi": "3.1.0",
		"info":    body{"title": "Rule Hub · " + code, "version": "1"},
		"paths":   paths,
		"components": body{
			"securitySchemes": body{
				"bearerAuth": body{
					"type":         "http",
					"scheme":       "bearer",
					"bearerFormat": "RuleHubTicket",
					"description":  "先调用 POST /api/v1/auth/token 提交长期有效的 username/password 换取 accessToken，再通过 Authorization: Bearer <accessToken> 调用接口",
				},
			},
			"schemas": body{"Error": schemaObject(body{"requestId": str, "error": schemaObject(body{"code": str, "message": str}, "code", "message")}, "requestId", "error")},
		},
		"security": []body{{"bearerAuth": []string{}}},
	}
}

// keyOpenAPI 返回凭据可调用对象的 OpenAPI 文档。单元与数据集的字段名称在生成后统一替换，与实际响应一致。
func (s *Server) keyOpenAPI(rq *request, key apiKey, topicCode string) (body, error) {
	doc, err := s.buildKeyOpenAPI(rq, key, topicCode)
	kind, _ := splitSubject(topicCode)
	if err != nil || kind == subjectTopic {
		return doc, err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	codeField, versionField := subjectFieldNames(kind)
	text := strings.NewReplacer(`"topicCode"`, `"`+codeField+`"`, `"topicVersion"`, `"`+versionField+`"`).Replace(string(raw))
	var out body
	return out, json.Unmarshal([]byte(text), &out)
}

func (s *Server) buildKeyOpenAPI(rq *request, key apiKey, topicCode string) (body, error) {
	number, err := s.topicReadVersion(rq, "")
	if err != nil {
		return nil, err
	}
	base := subjectAPIPath(topicCode)
	paths := body{}
	str := body{"type": "string"}
	obj := body{"type": "object"}
	num := body{"type": "integer", "minimum": 1}
	objectList := schemaArray(obj)

	const kind = "conclusion-services"
	var release *version
	var cfg serviceConfig
	if number == 0 {
		release, cfg, err = key.discoverRelease(rq, rq.tenant, topicCode, kind)
	} else {
		_, _, release, cfg, err = key.access(rq, rq.tenant, topicCode, kind, number)
	}
	if err != nil {
		return nil, missing()
	}
	view := *rq
	if err = view.useReleaseManifest(release); err != nil {
		return nil, err
	}
	if cfg.Dataset != nil {
		return s.datasetOpenAPI(&view, release, base)
	}
	topicVersion := cfg.topicReference().storedSnapshot(view.tenant)
	if topicVersion == nil {
		return nil, missing()
	}
	topic, err := cfg.serviceSearchTopic(view.tenant, topicVersion.Config)
	if err != nil {
		return nil, err
	}
	params := parameterObject(topicDocumentParameters(cfg, topic))
	versions := []body{endpointParam("serviceVersion", "query", body{"oneOf": []body{num, {"type": "string", "const": "latest"}}, "default": release.Version})}
	envelope := func(extra body) body {
		fields := body{
			"requestId": str, "executionId": str, "serviceVersion": num, "topicVersion": num, "topicCode": str,
			"releaseEvidence": schemaObject(body{"dependencyPolicy": str, "manifestSha256": str, "serviceConfigSha256": str, "inputSha256": str, "sourceDataPolicy": str}),
		}
		for name, field := range extra {
			fields[name] = field
		}
		return schemaObject(fields, "requestId", "serviceVersion")
	}

	paths[authTokenPath] = body{"post": tokenOperation()}

	if _, _, _, _, err := key.access(rq, rq.tenant, topicCode, kind, release.Version); err != nil {
		return nil, err
	}
	outputs := topic.outputs()
	path := base + "/" + string(outputConclusions)
	// 编制过的发行版才保存结论成品，条件与 external_results.go 及分享页接口文档一致。
	// 此时在结论接口上补充三处说明：接口描述写成品有效期，请求体声明 refresh，200 响应声明核对时间响应头。
	// 数据与图形卡片接口不接受 refresh，因此只加在结论接口的请求体上。
	products := topic.Compiled != nil
	var conclusionExtra body
	if products {
		conclusionExtra = body{"refresh": body{"type": "boolean", "default": true, "description": productRefreshNote()}}
	}
	requestSchema := queryRequestSchema(params, conclusionExtra)
	errorContent := body{"application/json": body{"schema": body{"$ref": "#/components/schemas/Error"}}}
	queryOp := body{
		"operationId": "queryConclusions",
		"parameters": append(versions,
			endpointParam("Accept", "header", body{"type": "string", "default": sseContentType}),
			endpointParam("Prefer", "header", body{"type": "string", "enum": []string{"respond-async"}}),
			endpointParam("Idempotency-Key", "header", str),
		),
		"requestBody": body{"required": true, "content": body{"application/json": body{"schema": requestSchema}}},
		"responses": body{
			"200": body{
				"description": "SSE 事件流：结论按序推送 answer（HTML）",
				"content": body{
					sseContentType: body{"schema": conclusionSSEStreamSchema()},
				},
			},
			"202": body{
				"description": "请求已排队（Prefer: respond-async）",
				"headers":     body{"Location": body{"description": "任务状态路径", "schema": str}},
				"content":     body{"application/json": body{"schema": schemaObject(body{"jobId": str, "status": str}, "jobId", "status")}},
			},
			"default": body{"description": "流启动前校验、鉴权或限流失败", "content": errorContent},
		},
	}
	if products {
		queryOp["description"] = productValidityNote()
		queryOp["responses"].(body)["200"].(body)["headers"] = body{productTimeHeader: body{
			"description": "结论依据的数据最近一次核对的时间（UTC）。只在同步调用直接返回 " + productHours(productFreshWindow) + "内核对过的成品时提供；本次重新读取数据核对或重新撰写时没有此响应头",
			"schema":      body{"type": "string", "format": "date-time"},
		}}
	}
	paths[path] = body{"post": queryOp}
	for _, output := range outputs {
		paths[base+"/"+string(output)+"/parameters"] = body{"get": apiOperation(string(output)+"Parameters", versions[:1:1], nil, envelope(body{"parameters": objectList}))}
		if output != outputConclusions {
			maps.Copy(paths, typedOutputPaths(base, output, params, versions[:1:1], queryOp["responses"].(body)["202"], errorContent))
		}
	}
	paths[base+"/jobs/{jobId}"] = body{"get": apiOperation("getJob", []body{endpointParam("jobId", "path", str)}, nil, schemaObject(body{"jobId": str, "status": body{"enum": []string{"queued", "running", "succeeded", "failed"}}, "executionId": str, "error": obj}, "jobId", "status"))}
	execOp := body{
		"operationId": "getExecution",
		"parameters": []body{
			endpointParam("executionId", "path", str),
			endpointParam("Accept", "header", body{"type": "string", "enum": []string{"application/json", sseContentType}}),
		},
		"responses": body{
			"200": body{
				"description": "已完成的结果。结论的 JSON 仅含 title/sections，请求头带 Accept: text/event-stream 时返回 SSE 结论流；数据与图形卡片返回各自接口的 JSON，数据支持 resultId、page、pageSize",
				"content": body{
					"application/json": body{"schema": executionResultSchema(outputs)},
					sseContentType:     body{"schema": conclusionSSEStreamSchema()},
				},
			},
			"default": body{"description": "请求失败", "content": errorContent},
		},
	}
	paths[base+"/executions/{executionId}"] = body{"get": execOp}

	_, code := splitSubject(topicCode)
	return openAPIDocument(code, paths), nil
}

// datasetOpenAPI 是数据集接口的文档：只有数据、翻页、参数、异步任务与执行结果。
func (s *Server) datasetOpenAPI(rq *request, release *version, base string) (body, error) {
	a, cfg, err := lockedDataset(rq.tenant, release)
	if err != nil {
		return nil, err
	}
	str, num := body{"type": "string"}, body{"type": "integer", "minimum": 1}
	params := parameterObject(rq.tenant.datasetParameters(a, *cfg.Dataset))
	versions := []body{endpointParam("serviceVersion", "query", body{"oneOf": []body{num, {"type": "string", "const": "latest"}}, "default": release.Version})}
	failed := body{"application/json": body{"schema": body{"$ref": "#/components/schemas/Error"}}}
	job := schemaObject(body{"jobId": str, "status": str}, "jobId", "status")
	accepted := body{"description": "请求已排队（Prefer: respond-async）", "headers": body{"Location": body{"description": "任务状态路径", "schema": str}}, "content": body{"application/json": body{"schema": job}}}
	paths := typedOutputPaths(base, outputData, params, versions, accepted, failed)
	// 数据集没有章节，请求体只保留参数与分页。
	post := paths[base+"/data"].(body)["post"].(body)
	schema := post["requestBody"].(body)["content"].(body)["application/json"].(body)["schema"].(body)
	delete(schema, "dependentRequired")
	delete(schema["properties"].(body), "sectionCode")
	delete(schema["properties"].(body), "datasetId")
	if params["required"] == nil {
		delete(schema, "required")
	}
	paths[authTokenPath] = body{"post": tokenOperation()}
	paths[base+"/data/parameters"] = body{"get": apiOperation("dataParameters", versions[:1:1], nil,
		schemaObject(body{"requestId": str, "serviceVersion": num, "topicCode": str, "topicVersion": num, "parameters": schemaArray(body{"type": "object"})}, "requestId", "serviceVersion"))}
	paths[base+"/jobs/{jobId}"] = body{"get": apiOperation("getJob", []body{endpointParam("jobId", "path", str)}, nil,
		schemaObject(body{"jobId": str, "status": body{"enum": []string{"queued", "running", "succeeded", "failed"}}, "executionId": str, "errorCode": str, "errorMessage": str}, "jobId", "status"))}
	paths[base+"/executions/{executionId}"] = body{"get": apiOperation("getExecution", []body{endpointParam("executionId", "path", str)}, nil, typedResultSchema(outputData))}
	_, code := splitSubject(cfg.Topic)
	return openAPIDocument(code, paths), nil
}
