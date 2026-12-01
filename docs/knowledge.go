// Package knowledge exposes version-matched user documentation for project help.
package knowledge

import (
	"embed"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

//go:embed product-design.md api-contract.md deployment-guide.md development-guide.md project-architecture.md test-plan.md product-requirements.md
var bundle embed.FS

type Passage struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// Search ranks bounded prose excerpts. Never index runtime files or credentials.
func Search(question string) []Passage {
	terms := map[string]bool{}
	var prev rune
	for _, r := range strings.ToLower(question) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if prev != 0 {
				terms[string([]rune{prev, r})] = true
			}
			if len(terms) >= 96 {
				break
			}
			prev = r
		} else {
			prev = 0
		}
	}
	type hit struct {
		Passage
		score int
	}
	var hits []hit
	for _, file := range []string{"product-design.md", "api-contract.md", "deployment-guide.md", "development-guide.md", "project-architecture.md", "test-plan.md", "product-requirements.md"} {
		data, _ := bundle.ReadFile(file)
		heading := ""
		code := false
		for i, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "```") {
				code = !code
				continue
			}
			if code {
				continue
			}
			if strings.HasPrefix(line, "#") {
				heading = strings.TrimLeft(line, "# ")
				continue
			}
			if len(line) < 35 || len(line) > 2400 || strings.HasPrefix(line, "|") || heading == "页面 AI 助手" {
				continue
			}
			score := 0
			lower, section := strings.ToLower(line), strings.ToLower(heading)
			for t := range terms {
				if strings.Contains(lower, t) {
					score++
				}
				if strings.Contains(section, t) {
					score++
				}
			}
			if score > 0 {
				hits = append(hits, hit{Passage{fmt.Sprintf("docs/%s:%d", file, i+1), heading + "：" + line}, score})
			}
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	out := []Passage{}
	for _, h := range hits[:min(4, len(hits))] {
		out = append(out, h.Passage)
	}
	return out
}
