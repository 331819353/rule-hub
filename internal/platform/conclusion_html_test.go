package platform

import (
	"strings"
	"testing"
)

func TestSanitizeConclusionInlineHTML(t *testing.T) {
	// Plain text including numeric comparisons stays untouched.
	plain := "达成率 <90% 且 ROI <3.0，周转 >60 天，A & B"
	if got := sanitizeConclusionInlineHTML(plain); got != plain {
		t.Fatalf("plain text mutated: got %q, want %q", got, plain)
	}

	// Markdown bold outside tags converts to <strong>, while valid inline HTML is preserved.
	mixed := `**核心结论**：达成率 <span class="badge critical" style="color:#d93025;background-color:#fbeaf0;font-weight:bold;font-size:14px;font-family:'Microsoft YaHei', sans-serif;padding:2px 6px;border-radius:4px">77.77%</span>（低于 <90% 警戒线），<em style="font-style:italic;text-decoration:underline">需立即整改</em>`
	got := sanitizeConclusionInlineHTML(mixed)
	want := `<strong>核心结论</strong>：达成率 <span class="badge critical" style="color:#d93025;background-color:#fbeaf0;font-weight:bold;font-size:14px;font-family:&#39;Microsoft YaHei&#39;, sans-serif;padding:2px 6px;border-radius:4px">77.77%</span>（低于 &lt;90% 警戒线），<em style="font-style:italic;text-decoration:underline">需立即整改</em>`
	if got != want {
		t.Fatalf("inline HTML mismatch:\ngot:  %s\nwant: %s", got, want)
	}
	if stripped := stripConclusionInlineHTML(got); stripped != "核心结论：达成率 77.77%（低于 <90% 警戒线），需立即整改" {
		t.Fatalf("stripConclusionInlineHTML = %q", stripped)
	}

	// Dangerous tags, event handlers, and disallowed CSS/classes are stripped.
	xss := `<span class="badge critical evil-class" onclick="alert(1)" style="color:red;position:fixed;background:url(javascript:alert(1));font-size:99px;font-weight:700">高危</span><script>alert("xss")</script><img src=x onerror=alert(1)><a href="javascript:alert(1)">链接文本</a><mark>高亮</mark>`
	cleanXSS := sanitizeConclusionInlineHTML(xss)
	wantXSS := `<span class="badge critical" style="color:red;font-weight:700">高危</span>链接文本<mark>高亮</mark>`
	if cleanXSS != wantXSS {
		t.Fatalf("XSS sanitization failed:\ngot:  %s\nwant: %s", cleanXSS, wantXSS)
	}

	// Unclosed tags are auto-closed and stray closing tags are ignored.
	unbalanced := `<span><strong>未闭合</b></div>文本`
	if got := sanitizeConclusionInlineHTML(unbalanced); got != `<span><strong>未闭合</strong>文本</span>` {
		t.Fatalf("unbalanced tags not normalized: %q", got)
	}

	// Disallowed-only tags degrade to safe plain text.
	if got := sanitizeConclusionInlineHTML(`<script>evil()</script><div>安全正文</div>`); got != "安全正文" {
		t.Fatalf("stripped text mismatch: %q", got)
	}

	// Clipping byte limit never leaves broken HTML tags.
	longHTML := `<span style="color:#d93025">` + strings.Repeat("长", 200) + `</span>`
	clipped := sanitizeAndClipConclusionText(longHTML, 400)
	if len(clipped) > 400 || strings.Contains(clipped, "<span") {
		t.Fatalf("clipped HTML exceeded bound or left broken tags: len=%d val=%q", len(clipped), clipped)
	}
}
