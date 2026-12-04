package platform

import (
	"slices"
	"strings"
)

// Output skills pinned on data and conclusion services. Both use the generic
// pipeline: each dataset is processed by its Pi-authored script, each unit
// writes its conclusion and the topic conclusion is synthesized from those.
const (
	processedDataSkillID        = "processed-data@1"
	processedConclusionsSkillID = "processed-conclusions@1"
)

// Services saved before the Oracle budget template was removed keep these ids.
// They are read as the generic skills of the same output type.
var legacyOutputSkills = map[string]string{
	"oracle-budget-data@1":        processedDataSkillID,
	"oracle-budget-conclusions@1": processedConclusionsSkillID,
}

var serviceSkills = []body{
	{"id": processedDataSkillID, "name": "加工数据", "version": 1, "outputType": outputData},
	{"id": processedConclusionsSkillID, "name": "单元与主题结论", "version": 1, "outputType": outputConclusions},
}

// normalizeOutputSkills maps legacy skill ids to their generic replacement so
// stored service configurations stay valid.
func (cfg *serviceConfig) normalizeOutputSkills() {
	if id, ok := legacyOutputSkills[cfg.DataSkill]; ok {
		cfg.DataSkill = id
	}
	if id, ok := legacyOutputSkills[cfg.ConclusionSkill]; ok {
		cfg.ConclusionSkill = id
	}
}

// pinOutputSkills records the skills a service uses when it is saved, so a
// later skill version never changes an existing service silently.
func (cfg *serviceConfig) pinOutputSkills(kind string) {
	cfg.normalizeOutputSkills()
	if cfg.DataSkill == "" {
		cfg.DataSkill = processedDataSkillID
	}
	if kind == "conclusion-services" && cfg.ConclusionSkill == "" {
		cfg.ConclusionSkill = processedConclusionsSkillID
	}
}

// validateOutputSkills accepts the generic skills and their legacy ids.
func (cfg serviceConfig) validateOutputSkills(kind string) error {
	cfg.normalizeOutputSkills()
	if cfg.DataSkill != "" && (cfg.DataSkill != processedDataSkillID || kind == "rule-services") {
		return badConfig("/config/dataSkill", "请选择可用的数据处理 Skill 版本")
	}
	if cfg.ConclusionSkill != "" && (cfg.ConclusionSkill != processedConclusionsSkillID || kind != "conclusion-services") {
		return badConfig("/config/conclusionSkill", "请选择可用的结论 Skill 版本")
	}
	return nil
}

// serviceUnitDesign is one unit's published design as used by conclusions.
type serviceUnitDesign struct {
	SectionCode string `json:"sectionCode"`
	Title       string `json:"title"`
	Version     int    `json:"analysisUnitVersion"`
	Design      string `json:"analysisUnitDesign"`
}

// serviceSkillDesign carries the topic design and every unit's design.
type serviceSkillDesign struct {
	TopicDesign string              `json:"topicDesign"`
	Units       []serviceUnitDesign `json:"units"`
}

// hasDesignFor reports whether a section has any design to write against.
func (design serviceSkillDesign) hasDesignFor(section string) bool {
	return strings.TrimSpace(design.TopicDesign) != "" || slices.ContainsFunc(design.Units, func(unit serviceUnitDesign) bool {
		return unit.SectionCode == section && strings.TrimSpace(unit.Design) != ""
	})
}

// conclusionPart is one styled run of conclusion text. Text remains available
// for plain-text consumers; rich clients render the tone.
type conclusionPart struct {
	Text       string `json:"text"`
	Tone       string `json:"tone,omitempty"`
	EvidenceID string `json:"evidenceId,omitempty"`
	Field      string `json:"field,omitempty"`
}

// partsText joins the plain text of styled runs.
func partsText(parts []conclusionPart) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// hasStyledText reports whether any run carries a tone.
func hasStyledText(parts []conclusionPart) bool {
	for _, p := range parts {
		if p.Tone != "" {
			return true
		}
	}
	return false
}
