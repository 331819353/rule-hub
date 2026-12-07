package platform

import (
	"slices"

	"rulehub/internal/engine"
)

func conclusionPartsSchema() body {
	str := body{"type": "string"}
	return schemaArray(schemaObject(body{
		"text":       str,
		"field":      str,
		"evidenceId": str,
		"tone":       body{"enum": []string{"met", "below", "info", "warning", "critical", "emphasis"}},
	}, "text"))
}

// processedReportSchema covers unit and topic structured conclusions.
func processedReportSchema() body {
	str := body{"type": "string"}
	return schemaObject(body{
		"method":     str,
		"title":      str,
		"sections":   schemaArray(body{"type": "object"}),
		"styledText": body{"type": "object", "additionalProperties": conclusionPartsSchema()},
		"evidence": schemaArray(schemaObject(body{
			"id":               str,
			"datasetId":        str,
			"sectionCode":      str,
			"row":              body{"type": "integer", "minimum": 1},
			"data":             body{"type": "object"},
			"sourceDatasetIds": schemaArray(str),
			"partial":          body{"type": "boolean"},
		})),
	}, "title", "sections")
}

func conclusionDatasetSchema(datasetID string) body {
	str := body{"type": "string"}
	count := body{"type": "integer", "minimum": 0}
	return schemaObject(body{
		"datasetId":      body{"const": datasetID},
		"name":           str,
		"sourceRowCount": count,
		"truncated":      body{"type": "boolean"},
		"method":         str,
	}, "datasetId", "sourceRowCount")
}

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
		var dsSchemas []body
		for _, d := range datasets {
			if _, _, _, err := s.sceneForDataset(rq.tenant, principal, unit.reference(), d.DatasetID); err != nil {
				continue
			}
			if !slices.ContainsFunc(public.Datasets, func(ds publicDataset) bool { return ds.DatasetID == d.DatasetID && len(ds.Fields) > 0 }) {
				continue
			}
			dsSchemas = append(dsSchemas, conclusionDatasetSchema(d.DatasetID))
		}
		if len(dsSchemas) > 0 {
			section := body{
				"sectionCode":         body{"const": unit.Code},
				"title":               body{"type": "string"},
				"sceneCode":           body{"type": "string"},
				"ruleVersion":         body{"type": "integer"},
				"analysisUnitVersion": body{"type": "integer"},
				"datasets":            schemaArray(body{"oneOf": dsSchemas}),
				"unitConclusion":      processedReportSchema(),
			}
			shapes = append(shapes, schemaObject(section, "sectionCode", "datasets"))
		}
	}
	return shapes
}
