package platform

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTopicDesignShape(t *testing.T) {
	legacy := json.RawMessage(`{"name":"历史主题","description":"说明","sections":[]}`)
	if err := topicConfigShape(legacy); err != nil {
		t.Fatalf("legacy topic config is no longer accepted: %v", err)
	}
	attachment := topicAttachment{ID: "attachment_design", Name: "设计说明.pdf", Size: 50}
	for _, tc := range []struct {
		name  string
		cfg   topicConfig
		field string
	}{
		{name: "markdown and attachments", cfg: topicConfig{DesignMarkdown: "## 核对顺序", DesignAttachments: []topicAttachment{attachment}}},
		{name: "oversized UTF-8 markdown", cfg: topicConfig{DesignMarkdown: strings.Repeat("思", topicDesignMarkdownLimit/3+1)}, field: "/config/designMarkdown"},
		{name: "duplicate attachment", cfg: topicConfig{DesignAttachments: []topicAttachment{attachment, attachment}}, field: "/config/designAttachments"},
		{name: "invalid filename", cfg: topicConfig{DesignAttachments: []topicAttachment{{ID: "attachment_design", Name: "../design.pdf", Size: 50}}}, field: "/config/designAttachments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.cfg)
			if err != nil {
				t.Fatal(err)
			}
			err = topicConfigShape(raw)
			if tc.field == "" && err == nil {
				return
			}
			if p, ok := err.(*problem); !ok || p.Field != tc.field {
				t.Fatalf("validation error = %v, wanted field %q", err, tc.field)
			}
		})
	}
}

func TestDecodeTopicDraftWithAttachment(t *testing.T) {
	var requestBody bytes.Buffer
	form := multipart.NewWriter(&requestBody)
	if err := form.WriteField("payload", `{"draftRevision":4,"config":{"name":"工作量","designMarkdown":"## 分析步骤","sections":[]}}`); err != nil {
		t.Fatal(err)
	}
	file, err := form.CreateFormFile("files", "设计思路.txt")
	if err != nil {
		t.Fatal(err)
	}
	const wantContent = "分析步骤\n"
	if _, err := file.Write([]byte(wantContent)); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPut, "/topics/workload/draft", &requestBody)
	r.Header.Set("Content-Type", form.FormDataContentType())
	rq := &request{w: httptest.NewRecorder(), r: r}
	var input struct {
		DraftRevision int         `json:"draftRevision"`
		Config        topicConfig `json:"config"`
	}
	files, err := decodeResourceSave(rq, "topics", &input)
	if r.MultipartForm != nil {
		t.Cleanup(func() { _ = r.MultipartForm.RemoveAll() })
	}
	if err != nil || input.DraftRevision != 4 || input.Config.DesignMarkdown != "## 分析步骤" || len(files) != 1 || files[0].Filename != "设计思路.txt" {
		t.Fatalf("unexpected multipart request fields: %+v, %v, %v", input, files, err)
	}
	content, err := readTopicAttachment(files[0])
	if err != nil || string(content) != wantContent {
		t.Fatalf("attachment content = %q, error = %v", content, err)
	}
}
