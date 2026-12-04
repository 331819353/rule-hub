package platform

import (
	"slices"

	"rulehub/internal/engine"
)

func wireValueSchema(kind string) body {
	switch kind {
	case "integer", "boolean", "string":
		return body{"type": []string{kind, "null"}}
	case "stringList":
		return body{"type": []string{"array", "null"}, "items": body{"type": "string"}}
	default:
		// Decimal, timestamp and date values are serialized losslessly as strings.
		return body{"type": []string{"string", "null"}}
	}
}

func budgetRecordSchema() body {
	str := body{"type": "string"}
	return schemaObject(body{"level": body{"enum": []string{"total", "period", "channel"}}, "period": str, "channel": str,
		"sourceRowCount": body{"type": "integer"}, "netRevenue": str, "budgetRevenue": str, "budgetGap": str,
		"attainmentRate": body{"type": []string{"string", "null"}}, "dataThrough": str}, "level", "sourceRowCount")
}

func conclusionPartsSchema() body {
	str := body{"type": "string"}
	return schemaArray(schemaObject(body{"text": str, "field": str, "evidenceId": str, "tone": body{"enum": []string{"met", "below", "info", "warning", "critical", "emphasis"}}}, "text"))
}

// processedReportSchema covers both verified budget reports and reports over independently processed datasets.
func processedReportSchema() body {
	str := body{"type": "string"}
	return schemaObject(body{"method": str, "title": str, "sections": schemaArray(body{"type": "object"}), "styledText": body{"type": "object", "additionalProperties": conclusionPartsSchema()},
		"evidence": schemaArray(schemaObject(body{"id": str, "datasetId": str, "sectionCode": str, "row": body{"type": "integer", "minimum": 1}, "data": body{"type": "object"}, "sourceDatasetIds": schemaArray(str), "partial": body{"type": "boolean"}}))}, "title", "sections")
}

func rowStyleSchema() body {
	highlight := schemaObject(body{"highlight": body{"enum": []string{"info", "warning", "critical"}}}, "highlight")
	return schemaObject(body{"row": highlight, "cells": body{"type": "object", "additionalProperties": highlight}})
}

func datasetOutputSchema(script *publishedRuleScript, output serviceOutput) body {
	str := body{"type": "string"}
	count := body{"type": "integer", "minimum": 0}
	props := body{"datasetId": body{"const": script.DatasetID}, "name": str, "grain": body{"const": script.Grain}, "sourceRowCount": count, "planSha256": str,
		"droppedRowCount": count, "resultRowCount": count}
	if script.Plan.isAnalysis() {
		props["contract"], props["scriptSha256"] = body{"const": analysisContract}, str
		props["verification"] = body{"enum": []string{"script_executed", "no_data"}}
		delete(props, "droppedRowCount")
		props["processing"] = schemaObject(body{"strategy": body{"const": "chunked"}, "batches": count, "splits": count, "repairs": count, "effectiveScriptSha256": str})
		if output == outputData {
			props["records"] = schemaArray(schemaObject(body{"data": body{"type": "object"}}, "data"))
		} else {
			props["conclusions"] = schemaArray(schemaObject(body{"summary": str, "tone": str, "sourceRows": schemaArray(body{"type": "integer", "minimum": 1}),
				"evidence": schemaArray(body{"type": "object"})}, "summary", "sourceRows", "evidence"))
		}
	} else if script.Plan != nil && script.Plan.Contract == groupPlanContract {
		props["contract"] = body{"const": groupPlanContract}
		props["verification"] = body{"enum": []string{"plan_verified", "no_data"}}
		props["keptRowCount"] = count
		fields := body{}
		if script.Plan.acrossRule() != "" {
			props["sourceDatasetIds"], props["sourcePlanSha256"] = schemaArray(str), schemaArray(str)
		}
		for _, column := range script.Plan.groupColumns(nil) {
			fields[column.Field] = wireValueSchema(column.Type)
		}
		if output == outputData {
			props["records"] = schemaArray(schemaObject(body{"data": schemaObject(fields)}, "data"))
		} else {
			props["conclusions"] = schemaArray(schemaObject(body{"summary": str, "evidence": schemaObject(fields)}, "summary", "evidence"))
		}
	} else if script.Plan != nil && script.Plan.Contract == rowPlanContract {
		props["contract"] = body{"const": rowPlanContract}
		props["verification"] = body{"enum": []string{"plan_verified", "no_data"}}
		fields := body{}
		for _, field := range script.Plan.Fields {
			fields[field.Alias] = wireValueSchema(field.Type)
		}
		for _, c := range script.Plan.Calculations {
			fields[c.Alias] = wireValueSchema("decimal")
		}
		evidence := schemaObject(fields)
		decision := schemaObject(body{"ruleId": str, "field": str, "status": body{"enum": []string{"match", "no_match", "unknown"}}, "value": body{}, "operator": str, "action": str, "threshold": str, "label": str, "reason": str}, "ruleId", "status")
		if output == outputData {
			props["records"] = schemaArray(schemaObject(body{"data": evidence, "decisions": schemaArray(decision), "style": rowStyleSchema()}, "data", "decisions"))
		} else {
			props["conclusions"] = schemaArray(schemaObject(body{"evidence": evidence, "decisions": schemaArray(decision), "style": rowStyleSchema()}, "evidence", "decisions"))
		}
	} else {
		props["verification"] = body{"enum": []string{"oracle_verified", "no_data"}}
		props["scriptSha256"] = str
		record := budgetRecordSchema()
		if output == outputData {
			props["records"] = schemaArray(record)
			props["units"] = body{"type": "object"}
		} else {
			props["conclusions"] = schemaArray(schemaObject(body{"kind": str, "summary": str, "summaryParts": conclusionPartsSchema(), "status": str, "evidence": body{"anyOf": []body{record, schemaArray(record), {"type": "object"}}}}, "kind", "evidence"))
		}
	}
	return schemaObject(props, "datasetId", "verification", "sourceRowCount")
}

// Derive row shapes only from datasets that pass the same grant and projection
// checks as execution. A restricted caller's contract must not reveal field names.
func (s *Server) topicSectionSchemas(rq *request, principal *caller, cfg serviceConfig, topic topicConfig, output serviceOutput) []body {
	shapes := []body{}
	for _, unit := range topic.Sections {
		idx := slices.IndexFunc(cfg.Sections, func(p publicSection) bool { return p.Code == unit.Code })
		release := unit.reference().snapshot(rq.tenant)
		if idx < 0 || release == nil {
			continue
		}
		scene, err := engine.DecodeConfig(release.Config)
		if err != nil {
			continue
		}
		public := cfg.Sections[idx]
		datasets := sceneDatasets(scene)
		verified := cfg.hasVerifiedOutput() || output == outputConclusions
		var processed []body
		visiblePlans := map[string]*publishedRuleScript{}
		for _, d := range datasets {
			selected, table, opts, err := s.sceneForDataset(rq.tenant, principal, unit.reference(), d.DatasetID)
			if err != nil {
				continue
			}
			if verified {
				if release.RulePackage == nil {
					continue
				}
				script := release.RulePackage.script(d.DatasetID)
				i := slices.IndexFunc(public.Datasets, func(ds publicDataset) bool { return ds.DatasetID == d.DatasetID })
				if script == nil || i < 0 {
					continue
				}
				binding, found := s.resolveTable(rq.tenant, table.ID)
				access, granted := principal.Data[table.ID]
				if !found {
					continue
				}
				if _, _, err := publishedDatasetProjection(rq, selected, binding, public.Datasets[i], script, access, granted); err != nil {
					continue
				}
				visiblePlans[d.DatasetID] = script
				continue
			}
			_, fields, err := selectDetailDataset(datasets, public, d.DatasetID)
			if err != nil {
				continue
			}
			opts.PublicFieldIDs = fields
			columns, err := engine.ProjectColumns(selected, table, opts)
			if err != nil {
				continue
			}
			aliases := body{}
			for _, col := range columns {
				aliases[col.Field] = wireValueSchema(col.Type)
			}
			str := body{"type": "string"}
			shapes = append(shapes, schemaObject(body{"sectionCode": body{"const": unit.Code}, "datasetId": body{"const": d.DatasetID}, "title": str, "sceneCode": str,
				"sceneVersion": body{"type": "integer"}, "columns": schemaArray(schemaObject(body{"field": str, "type": str, "label": str})),
				"rows":       schemaArray(schemaObject(body{"data": schemaObject(aliases), "style": rowStyleSchema()}, "data")),
				"nextCursor": body{"type": []string{"string", "null"}}}, "sectionCode", "datasetId", "rows"))
		}
		// Each public dataset has its own projection and authorization boundary.
		for _, d := range datasets {
			script := visiblePlans[d.DatasetID]
			if script == nil {
				continue
			}
			processed = append(processed, datasetOutputSchema(script, output))
		}
		if len(processed) > 0 {
			section := body{"sectionCode": body{"const": unit.Code}, "title": body{"type": "string"}, "sceneCode": body{"type": "string"},
				"ruleVersion": body{"type": "integer"}, "analysisUnitVersion": body{"type": "integer"}, "contract": body{"type": "string"},
				"datasets": schemaArray(body{"oneOf": processed})}
			if output == outputConclusions {
				section["unitConclusion"] = processedReportSchema()
			}
			shapes = append(shapes, schemaObject(section, "sectionCode", "datasets"))
		}
	}
	return shapes
}
