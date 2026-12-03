package platform

import "strings"

func schemaObject(properties body, required ...string) body {
	schema := body{"type": "object", "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func schemaArray(item body) body { return body{"type": "array", "items": item} }

// parameterObject describes the same caller keys, business labels and wire
// formats that the published service accepts and the human-readable document lists.
func parameterObject(parameters []body) body {
	properties := body{}
	required := []string{}
	for _, p := range parameters {
		name, _ := p["name"].(string)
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
		switch p["shape"] {
		case "list":
			schema = body{"oneOf": []body{{"type": "string"}, {"type": "array", "minItems": 1, "maxItems": maxSearchListItems, "items": body{"anyOf": []body{schema, {"type": "null"}}}}}}
		case "range":
			schema = schemaObject(body{"min": schema, "max": schema, "exclusiveMin": body{"type": "boolean"}, "exclusiveMax": body{"type": "boolean"}})
			schema["anyOf"] = []body{{"required": []string{"min"}}, {"required": []string{"max"}}}
			schema["additionalProperties"] = false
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

func (s *Server) keyOpenAPI(rq *request, key apiKey, topicCode string) (body, error) {
	number, err := s.topicReadVersion(rq, "")
	if err != nil {
		return nil, err
	}
	base := topicAPIPath(topicCode)
	paths := body{}
	str := body{"type": "string"}
	obj := body{"type": "object"}
	num := body{"type": "integer", "minimum": 1}
	objectList := schemaArray(obj)
	for _, kind := range topicOutputKinds {
		var release *version
		var cfg serviceConfig
		if number == 0 {
			release, cfg, err = key.discoverRelease(rq, rq.tenant, topicCode, kind)
		} else {
			_, _, release, cfg, err = key.access(rq, rq.tenant, topicCode, kind, number)
		}
		if err != nil {
			continue
		}
		view := *rq
		if err = view.useReleaseManifest(release); err != nil {
			return nil, err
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
			fields := body{"requestId": str, "executionId": str, "serviceVersion": num, "topicVersion": num, "topicCode": str,
				"releaseEvidence": schemaObject(body{"dependencyPolicy": str, "manifestSha256": str, "serviceConfigSha256": str, "inputSha256": str, "sourceDataPolicy": str})}
			for name, field := range extra {
				fields[name] = field
			}
			return schemaObject(fields, "requestId", "serviceVersion")
		}
		if kind == "rule-services" {
			listParams := append([]body{}, versions...)
			for _, name := range []string{"sceneCode", "tag", "name", "cursor"} {
				listParams = append(listParams, endpointParam(name, "query", str))
			}
			listParams = append(listParams, endpointParam("limit", "query", body{"type": "integer", "minimum": 1, "maximum": 100}))
			paths[base+"/rules"] = body{"get": apiOperation("listRules", listParams, nil, envelope(body{"items": objectList, "nextCursor": body{"type": []string{"string", "null"}}}))}
			ruleParams := append(versions, endpointParam("sceneCode", "path", str))
			paths[base+"/rules/{sceneCode}"] = body{"post": apiOperation("readRules", ruleParams, schemaObject(body{"params": params, "datasetId": str}), envelope(body{"sceneCode": str, "sceneVersion": num, "logicRules": objectList, "rulePackage": obj}))}
			continue
		}
		output := string(availableOutputs(objectTypes[kind])[0])
		path := base + "/" + output
		paths[path+"/parameters"] = body{"get": apiOperation(output+"Parameters", versions, nil, envelope(body{"parameters": objectList}))}
		props := body{"params": params}
		if cfg.hasVerifiedOutput() || kind == "conclusion-services" {
			props["sectionCode"], props["datasetId"] = str, str
		} else {
			props["page"] = schemaObject(body{"sectionCode": str, "datasetId": str, "cursor": str, "limit": body{"type": "integer", "minimum": 1, "maximum": 200}})
		}
		principal, _, _, _, err := key.access(rq, rq.tenant, topicCode, kind, release.Version)
		if err != nil {
			return nil, err
		}
		sections := schemaArray(obj)
		if shapes := s.topicSectionSchemas(&view, principal, cfg, topic, serviceOutput(output)); len(shapes) > 0 {
			sections = schemaArray(body{"oneOf": shapes})
		}
		responseFields := body{"queriedAt": body{"type": "string", "format": "date-time"}, "sections": sections}
		requestSchema := schemaObject(props, "params")
		requestSchema["additionalProperties"] = false
		if cfg.hasVerifiedOutput() || kind == "conclusion-services" {
			requestSchema["dependentRequired"] = body{"datasetId": []string{"sectionCode"}}
			responseFields["complete"] = body{"type": "boolean"}
			responseFields["sourceRowCount"] = body{"type": "integer", "minimum": 0}
			responseFields["outputType"] = body{"const": output}
			if kind == "conclusion-services" {
				responseFields["topicConclusion"] = body{"type": "object", "properties": body{"styledText": body{"type": "object", "additionalProperties": conclusionPartsSchema()}}}
			}
		} else {
			page := props["page"].(body)
			page["additionalProperties"] = false
			page["dependentRequired"] = body{"datasetId": []string{"sectionCode"}, "cursor": []string{"sectionCode"}}
		}
		result := envelope(responseFields)
		queryOp := apiOperation("query"+strings.ToUpper(output[:1])+output[1:], append(versions, endpointParam("Prefer", "header", body{"type": "string", "enum": []string{"respond-async"}}), endpointParam("Idempotency-Key", "header", str)), requestSchema, result)
		queryOp["responses"].(body)["202"] = body{"description": "请求已排队", "headers": body{"Location": body{"description": "任务状态路径", "schema": str}}, "content": body{"application/json": body{"schema": schemaObject(body{"jobId": str, "status": str}, "jobId", "status")}}}
		paths[path] = body{"post": queryOp}
	}
	if len(paths) == 0 {
		return nil, missing()
	}
	paths[base+"/jobs/{jobId}"] = body{"get": apiOperation("getJob", []body{endpointParam("jobId", "path", str)}, nil, schemaObject(body{"jobId": str, "status": body{"enum": []string{"queued", "running", "succeeded", "failed"}}, "executionId": str, "error": obj}, "jobId", "status"))}
	paths[base+"/executions/{executionId}"] = body{"get": apiOperation("getExecution", []body{endpointParam("executionId", "path", str)}, nil, schemaObject(body{"executionId": str, "result": obj}, "executionId", "result"))}
	return body{"openapi": "3.1.0", "info": body{"title": "Rule Hub · " + topicCode, "version": "1"}, "paths": paths,
		"components": body{"securitySchemes": body{"apiKey": body{"type": "apiKey", "in": "header", "name": "X-API-Key"}},
			"schemas": body{"Error": schemaObject(body{"requestId": str, "error": schemaObject(body{"code": str, "message": str}, "code", "message")}, "requestId", "error")}},
		"security": []body{{"apiKey": []string{}}}}, nil
}
