package platform

import (
	"html"
	"regexp"
	"strconv"
	"strings"
)

const maxConclusionHTMLDepth = 12

var (
	conclusionMarkdownBold = regexp.MustCompile(`\*\*([^*\r\n<>]+?)\*\*`)
	conclusionHexColor     = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)
	conclusionRGBColor     = regexp.MustCompile(`^rgba?\(\s*(\d{1,3})\s*,\s*(\d{1,3})\s*,\s*(\d{1,3})(?:\s*,\s*(0|1|0?\.\d+))?\s*\)$`)
	conclusionFontSize     = regexp.MustCompile(`^(?:(\d{1,2}(?:\.\d)?)(px)|(\d(?:\.\d{1,2})?)(em|rem)|small|medium|large|x-large)$`)
	conclusionPadding      = regexp.MustCompile(`^(\d{1,2})px(?:\s+(\d{1,2})px)?$`)
	conclusionBorderRadius = regexp.MustCompile(`^(\d{1,3})px$`)
)

var allowedConclusionClasses = map[string]bool{
	"badge":    true,
	"tag":      true,
	"line":     true,
	"heading":  true,
	"emphasis": true,
	"muted":    true,
	"info":     true,
	"warning":  true,
	"critical": true,
	"met":      true,
	"below":    true,
}

var allowedConclusionColorNames = map[string]bool{
	"black":     true,
	"white":     true,
	"red":       true,
	"green":     true,
	"blue":      true,
	"orange":    true,
	"gray":      true,
	"grey":      true,
	"purple":    true,
	"yellow":    true,
	"teal":      true,
	"navy":      true,
	"maroon":    true,
	"crimson":   true,
	"darkred":   true,
	"darkgreen": true,
	"darkblue":  true,
	"gold":      true,
	"indigo":    true,
	"coral":     true,
	"brown":     true,
	"olive":     true,
	"cyan":      true,
	"magenta":   true,
}

var allowedConclusionFontFamilies = map[string]string{
	"sans-serif":      "sans-serif",
	"serif":           "serif",
	"monospace":       "monospace",
	"pingfang sc":     "PingFang SC",
	"microsoft yahei": "Microsoft YaHei",
	"simsun":          "SimSun",
	"simhei":          "SimHei",
	"kaiti":           "KaiTi",
	"fangsong":        "FangSong",
	"noto sans sc":    "Noto Sans SC",
	"noto serif sc":   "Noto Serif SC",
	"helvetica":       "Helvetica",
	"arial":           "Arial",
	"georgia":         "Georgia",
	"times new roman": "Times New Roman",
	"courier new":     "Courier New",
}

var dangerousHTMLBlockTags = map[string]bool{
	"script": true,
	"style":  true,
	"iframe": true,
	"object": true,
	"embed":  true,
	"svg":    true,
	"math":   true,
}

func canonicalConclusionTag(name string) (string, bool) {
	switch strings.ToLower(name) {
	case "span":
		return "span", true
	case "strong", "b":
		return "strong", true
	case "em", "i":
		return "em", true
	case "u":
		return "u", true
	case "s", "del":
		return "s", true
	case "mark":
		return "mark", true
	default:
		return "", false
	}
}

func isValidConclusionColor(value string) bool {
	v := strings.TrimSpace(value)
	if conclusionHexColor.MatchString(v) {
		return true
	}
	lower := strings.ToLower(v)
	if allowedConclusionColorNames[lower] {
		return true
	}
	if m := conclusionRGBColor.FindStringSubmatch(lower); m != nil {
		for _, ch := range m[1:4] {
			n, err := strconv.Atoi(ch)
			if err != nil || n < 0 || n > 255 {
				return false
			}
		}
		if m[4] != "" {
			alpha, err := strconv.ParseFloat(m[4], 64)
			if err != nil || alpha < 0 || alpha > 1 {
				return false
			}
		}
		return true
	}
	return false
}

func sanitizeConclusionFontSize(value string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(value))
	m := conclusionFontSize.FindStringSubmatch(v)
	if m == nil {
		return "", false
	}
	if m[2] == "px" {
		n, err := strconv.ParseFloat(m[1], 64)
		if err != nil || n < 11 || n > 24 {
			return "", false
		}
		return v, true
	}
	if m[4] == "em" || m[4] == "rem" {
		n, err := strconv.ParseFloat(m[3], 64)
		if err != nil || n < 0.75 || n > 1.5 {
			return "", false
		}
		return v, true
	}
	return v, true
}

func sanitizeConclusionFontFamily(value string) (string, bool) {
	var out []string
	for _, part := range strings.Split(value, ",") {
		name := strings.TrimSpace(part)
		name = strings.Trim(name, `"'`)
		if name == "" {
			continue
		}
		canonical, ok := allowedConclusionFontFamilies[strings.ToLower(name)]
		if !ok {
			continue
		}
		if strings.ContainsRune(canonical, ' ') {
			out = append(out, "'"+canonical+"'")
		} else {
			out = append(out, canonical)
		}
		if len(out) >= 4 {
			break
		}
	}
	if len(out) == 0 {
		return "", false
	}
	return strings.Join(out, ", "), true
}

func sanitizeConclusionPadding(value string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(value))
	m := conclusionPadding.FindStringSubmatch(v)
	if m == nil {
		return "", false
	}
	p1, err := strconv.Atoi(m[1])
	if err != nil || p1 < 0 || p1 > 8 {
		return "", false
	}
	if m[2] == "" {
		return strconv.Itoa(p1) + "px", true
	}
	p2, err := strconv.Atoi(m[2])
	if err != nil || p2 < 0 || p2 > 14 {
		return "", false
	}
	return strconv.Itoa(p1) + "px " + strconv.Itoa(p2) + "px", true
}

func sanitizeConclusionBorderRadius(value string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(value))
	m := conclusionBorderRadius.FindStringSubmatch(v)
	if m == nil {
		return "", false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 0 || n > 999 {
		return "", false
	}
	return strconv.Itoa(n) + "px", true
}

func sanitizeConclusionClasses(value string) string {
	var out []string
	seen := map[string]bool{}
	for _, token := range strings.Fields(strings.ToLower(value)) {
		if allowedConclusionClasses[token] && !seen[token] {
			seen[token] = true
			out = append(out, token)
		}
	}
	return strings.Join(out, " ")
}

func sanitizeConclusionStyle(value string) string {
	var out []string
	for _, decl := range strings.Split(value, ";") {
		decl = strings.TrimSpace(decl)
		if decl == "" {
			continue
		}
		prop, rawVal, ok := strings.Cut(decl, ":")
		if !ok {
			continue
		}
		prop = strings.ToLower(strings.TrimSpace(prop))
		val := strings.TrimSpace(rawVal)
		switch prop {
		case "color", "background-color":
			if isValidConclusionColor(val) {
				out = append(out, prop+":"+val)
			}
		case "font-weight":
			lv := strings.ToLower(val)
			if includes([]string{"normal", "bold", "400", "500", "600", "700", "800"}, lv) {
				out = append(out, "font-weight:"+lv)
			}
		case "font-style":
			lv := strings.ToLower(val)
			if lv == "normal" || lv == "italic" {
				out = append(out, "font-style:"+lv)
			}
		case "text-decoration":
			lv := strings.ToLower(val)
			if includes([]string{"none", "underline", "line-through"}, lv) {
				out = append(out, "text-decoration:"+lv)
			}
		case "font-size":
			if clean, ok := sanitizeConclusionFontSize(val); ok {
				out = append(out, "font-size:"+clean)
			}
		case "font-family":
			if clean, ok := sanitizeConclusionFontFamily(val); ok {
				out = append(out, "font-family:"+clean)
			}
		case "padding":
			if clean, ok := sanitizeConclusionPadding(val); ok {
				out = append(out, "padding:"+clean)
			}
		case "border-radius":
			if clean, ok := sanitizeConclusionBorderRadius(val); ok {
				out = append(out, "border-radius:"+clean)
			}
		}
	}
	return strings.Join(out, ";")
}

func parseTagAttributes(raw string) map[string]string {
	attrs := map[string]string{}
	i, n := 0, len(raw)
	for i < n {
		for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r' || raw[i] == '/') {
			i++
		}
		if i >= n {
			break
		}
		start := i
		for i < n && raw[i] != '=' && raw[i] != ' ' && raw[i] != '\t' && raw[i] != '\n' && raw[i] != '\r' && raw[i] != '/' {
			i++
		}
		name := strings.ToLower(raw[start:i])
		for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
			i++
		}
		val := ""
		if i < n && raw[i] == '=' {
			i++
			for i < n && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
				i++
			}
			if i < n && (raw[i] == '"' || raw[i] == '\'') {
				quote := raw[i]
				i++
				vstart := i
				for i < n && raw[i] != quote {
					i++
				}
				val = html.UnescapeString(raw[vstart:i])
				if i < n && raw[i] == quote {
					i++
				}
			} else {
				vstart := i
				for i < n && raw[i] != ' ' && raw[i] != '\t' && raw[i] != '\n' && raw[i] != '\r' {
					i++
				}
				val = html.UnescapeString(raw[vstart:i])
			}
		}
		if name != "" {
			attrs[name] = val
		}
	}
	return attrs
}

func findTagEnd(s string, start int) int {
	var quote byte
	for i := start; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			return i
		}
	}
	return -1
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isTagNameChar(b byte) bool {
	return isASCIILetter(b) || (b >= '0' && b <= '9') || b == '-'
}

func escapeInlineHTMLText(text string) string {
	// Normalize existing entities first to avoid double-escaping (&lt; -> &amp;lt;),
	// then escape only &, <, > so Chinese text and quotes stay clean.
	decoded := html.UnescapeString(text)
	var b strings.Builder
	b.Grow(len(decoded))
	for i := 0; i < len(decoded); i++ {
		switch decoded[i] {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		default:
			b.WriteByte(decoded[i])
		}
	}
	return b.String()
}

func replaceMarkdownBoldOutsideTags(input string) string {
	if !strings.Contains(input, "**") {
		return input
	}
	var out strings.Builder
	out.Grow(len(input))
	i, n := 0, len(input)
	for i < n {
		if input[i] == '<' {
			end := findTagEnd(input, i+1)
			if end != -1 && i+1 < end && (isASCIILetter(input[i+1]) || input[i+1] == '/' || input[i+1] == '!') {
				out.WriteString(input[i : end+1])
				i = end + 1
				continue
			}
		}
		nextTag := strings.IndexByte(input[i+1:], '<')
		var chunk string
		if nextTag == -1 {
			chunk = input[i:]
			i = n
		} else {
			chunk = input[i : i+1+nextTag]
			i = i + 1 + nextTag
		}
		out.WriteString(conclusionMarkdownBold.ReplaceAllStringFunc(chunk, func(match string) string {
			inner := match[2 : len(match)-2]
			if strings.TrimSpace(inner) == "" {
				return match
			}
			return "<strong>" + inner + "</strong>"
		}))
	}
	return out.String()
}

// sanitizeConclusionInlineHTML normalizes model-authored conclusion text into
// either untouched plain text (when no HTML tags are present) or a strictly
// allowlisted, balanced inline HTML fragment supporting safe colors, badges,
// fonts, bold, italic, underline and highlight styling.
func sanitizeConclusionInlineHTML(input string) string {
	if input == "" {
		return ""
	}
	converted := replaceMarkdownBoldOutsideTags(input)
	if !strings.ContainsRune(converted, '<') {
		return converted
	}

	var (
		htmlOut     strings.Builder
		plainOut    strings.Builder
		stack       []string
		discardTag  string
		discardNest int
		emittedTag  bool
		sawAnyTag   bool
	)
	htmlOut.Grow(len(converted))
	plainOut.Grow(len(converted))

	writeText := func(seg string) {
		if seg == "" || discardTag != "" {
			return
		}
		plainOut.WriteString(html.UnescapeString(seg))
		htmlOut.WriteString(escapeInlineHTMLText(seg))
	}

	i, n := 0, len(converted)
	for i < n {
		if converted[i] != '<' {
			next := strings.IndexByte(converted[i:], '<')
			if next == -1 {
				writeText(converted[i:])
				break
			}
			writeText(converted[i : i+next])
			i += next
			continue
		}

		// HTML comment: <!-- ... -->
		if strings.HasPrefix(converted[i:], "<!--") {
			sawAnyTag = true
			if end := strings.Index(converted[i+4:], "-->"); end != -1 {
				i = i + 4 + end + 3
			} else {
				i = n
			}
			continue
		}

		// Check if this '<' opens a tag rather than a comparison like "<90%".
		pos := i + 1
		closing := false
		if pos < n && converted[pos] == '/' {
			closing = true
			pos++
		}
		if pos >= n || !isASCIILetter(converted[pos]) {
			writeText("<")
			i++
			continue
		}
		nameStart := pos
		for pos < n && isTagNameChar(converted[pos]) {
			pos++
		}
		if pos < n && converted[pos] != '>' && converted[pos] != '/' &&
			converted[pos] != ' ' && converted[pos] != '\t' && converted[pos] != '\n' && converted[pos] != '\r' {
			writeText("<")
			i++
			continue
		}
		end := findTagEnd(converted, pos)
		if end == -1 {
			writeText("<")
			i++
			continue
		}

		sawAnyTag = true
		tagName := strings.ToLower(converted[nameStart:pos])
		rawAttrs := strings.TrimSpace(converted[pos:end])
		selfClosing := !closing && strings.HasSuffix(rawAttrs, "/")
		if selfClosing {
			rawAttrs = strings.TrimSpace(strings.TrimSuffix(rawAttrs, "/"))
		}
		i = end + 1

		// Inside a discarded dangerous block (e.g. <script>...</script>)
		if discardTag != "" {
			if tagName == discardTag {
				if closing {
					discardNest--
					if discardNest <= 0 {
						discardTag = ""
						discardNest = 0
					}
				} else if !selfClosing {
					discardNest++
				}
			}
			continue
		}

		if dangerousHTMLBlockTags[tagName] {
			if !closing && !selfClosing {
				discardTag = tagName
				discardNest = 1
			}
			continue
		}

		if tagName == "br" {
			writeText(" ")
			continue
		}

		canonical, allowed := canonicalConclusionTag(tagName)
		if !allowed {
			// 去掉表格标签后相邻单元格会连成一个数字，以空格分开。
			if closing && (tagName == "td" || tagName == "th" || tagName == "tr" || tagName == "caption") {
				writeText(" ")
			}
			continue
		}

		if closing {
			// Close up to matching tag on stack (ignore stray closing tags).
			idx := -1
			for k := len(stack) - 1; k >= 0; k-- {
				if stack[k] == canonical {
					idx = k
					break
				}
			}
			if idx >= 0 {
				for k := len(stack) - 1; k >= idx; k-- {
					htmlOut.WriteString("</" + stack[k] + ">")
				}
				stack = stack[:idx]
			}
			continue
		}

		if selfClosing || len(stack) >= maxConclusionHTMLDepth {
			continue
		}

		attrs := parseTagAttributes(rawAttrs)
		cleanClass := sanitizeConclusionClasses(attrs["class"])
		cleanStyle := sanitizeConclusionStyle(attrs["style"])

		// Drop bare empty-attribute <span> wrappers only when not needed? Keep valid tags so structure stays predictable.
		emittedTag = true
		htmlOut.WriteString("<" + canonical)
		if cleanClass != "" {
			htmlOut.WriteString(` class="` + html.EscapeString(cleanClass) + `"`)
		}
		if cleanStyle != "" {
			htmlOut.WriteString(` style="` + html.EscapeString(cleanStyle) + `"`)
		}
		htmlOut.WriteByte('>')
		stack = append(stack, canonical)
	}

	for k := len(stack) - 1; k >= 0; k-- {
		htmlOut.WriteString("</" + stack[k] + ">")
	}

	if !emittedTag {
		if !sawAnyTag {
			return converted
		}
		return plainOut.String()
	}
	return htmlOut.String()
}

// stripConclusionInlineHTML returns the visible plain text of a conclusion
// string with all HTML tags (and dangerous tag contents) removed.
func stripConclusionInlineHTML(input string) string {
	sanitized := sanitizeConclusionInlineHTML(input)
	if !strings.ContainsRune(sanitized, '<') {
		return sanitized
	}
	var out strings.Builder
	out.Grow(len(sanitized))
	i, n := 0, len(sanitized)
	for i < n {
		if sanitized[i] == '<' {
			if end := findTagEnd(sanitized, i+1); end != -1 && i+1 < end && (isASCIILetter(sanitized[i+1]) || sanitized[i+1] == '/') {
				i = end + 1
				continue
			}
		}
		next := strings.IndexByte(sanitized[i+1:], '<')
		if next == -1 {
			out.WriteString(html.UnescapeString(sanitized[i:]))
			break
		}
		out.WriteString(html.UnescapeString(sanitized[i : i+1+next]))
		i = i + 1 + next
	}
	return out.String()
}

// sanitizeAndClipConclusionText sanitizes inline HTML and enforces a byte limit
// without leaving broken or unclosed HTML tags.
func sanitizeAndClipConclusionText(input string, limit int) string {
	clean := sanitizeConclusionInlineHTML(strings.TrimSpace(input))
	if len(clean) <= limit {
		return clean
	}
	// If clipping would slice through HTML tags, fall back to clipping the safe plain text
	// so tags are never broken and the byte bound is always respected.
	plain := strings.TrimSpace(stripConclusionInlineHTML(clean))
	return clipBytes(plain, limit)
}
