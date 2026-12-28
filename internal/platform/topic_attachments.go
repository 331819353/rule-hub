package platform

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	topicDesignMarkdownLimit = 256 << 10
	topicAttachmentCount     = 10
	topicAttachmentSize      = 10 << 20
	topicAttachmentTextLimit = 64 << 10
	topicUploadLimit         = topicAttachmentCount*topicAttachmentSize + 2*adminJSONLimit
)

type topicAttachment struct {
	ID   string `json:"attachmentId"`
	Name string `json:"name"`
	Size int    `json:"size"`
}

func topicConfigShape(raw json.RawMessage) error {
	cfg, err := configDecode[topicConfig](raw)
	if err != nil {
		return err
	}
	if !utf8.Valid(raw) || len(cfg.DesignMarkdown) > topicDesignMarkdownLimit {
		return invalid("设计思路须为 UTF-8 文本，最多 256 KiB", "/config/designMarkdown")
	}
	for _, unit := range cfg.Sections {
		if unit.Version < 0 {
			return invalid("分析单元版本无效", "/config/sections")
		}
		// 编辑中的草稿可以暂时没有填完，只拒绝无法识别的写法；是否完整在校验与发布时核对。
		if unit.When != nil && (len(unit.When.Values) > conditionMaxValues || unit.When.Op != "" && unit.When.Op != conditionIn && unit.When.Op != conditionNotIn) {
			return invalid("分析单元的执行条件无效", "/config/sections")
		}
	}
	if cfg.Outputs != nil && slices.ContainsFunc(cfg.Outputs.Types, func(kind string) bool { return !slices.Contains(resultTypes, kind) }) {
		return invalid("输出类型仅支持结论、数据与图形卡片", "/config/outputs/types")
	}
	if len(cfg.DesignAttachments) > topicAttachmentCount {
		return topicAttachmentCountError()
	}
	seen := make(map[string]bool, len(cfg.DesignAttachments))
	for _, item := range cfg.DesignAttachments {
		if !codePattern.MatchString(item.ID) || !validTopicAttachmentName(item.Name) || item.Size < 0 || item.Size > topicAttachmentSize || seen[item.ID] {
			return invalid("设计思路附件信息无效", "/config/designAttachments")
		}
		seen[item.ID] = true
	}
	return nil
}

func topicAttachmentCountError() error {
	return invalid("分析主题最多可添加 10 个附件", "/config/designAttachments")
}

func validTopicAttachmentName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 255 && utf8.ValidString(name) &&
		!strings.ContainsAny(name, `/\`) && strings.IndexFunc(name, unicode.IsControl) == -1
}

func decodeResourceSave(rq *request, kind string, dst any) ([]*multipart.FileHeader, error) {
	media, _, _ := mime.ParseMediaType(rq.r.Header.Get("Content-Type"))
	if kind != "topics" || media != "multipart/form-data" {
		return nil, rq.decode(dst)
	}
	rq.r.Body = http.MaxBytesReader(rq.w, rq.r.Body, topicUploadLimit)
	if err := rq.r.ParseMultipartForm(64 << 10); err != nil {
		return nil, invalid("附件上传请求格式无效或超出大小限制", "/config/designAttachments")
	}
	form := rq.r.MultipartForm
	payload, files := form.Value["payload"], form.File["files"]
	if len(form.Value) != 1 || len(payload) != 1 || len(form.File) > 1 || (len(form.File) == 1 && len(files) == 0) {
		return nil, invalid("附件上传请求须包含配置和附件字段", "/config/designAttachments")
	}
	if len(payload[0]) > adminJSONLimit {
		return nil, invalid("请求配置超出大小限制", "/config")
	}
	if len(files) > topicAttachmentCount {
		return nil, topicAttachmentCountError()
	}
	return files, decodeAdminJSON(strings.NewReader(payload[0]), dst)
}

func topicAttachments(raw json.RawMessage) []topicAttachment {
	cfg, _ := configDecode[topicConfig](raw)
	return cfg.DesignAttachments
}

func saveTopicAttachments(rq *request, code string, previous, submitted json.RawMessage, files []*multipart.FileHeader) (json.RawMessage, error) {
	cfg, err := configDecode[topicConfig](submitted)
	if err != nil {
		return nil, err
	}
	if len(cfg.DesignAttachments)+len(files) > topicAttachmentCount {
		return nil, topicAttachmentCountError()
	}
	known := topicAttachments(previous)
	for _, attachment := range cfg.DesignAttachments {
		if !includes(known, attachment) {
			return nil, invalid("附件须引用当前分析主题草稿中的文件", "/config/designAttachments")
		}
	}
	if stripped := cfg.discardResolvedSearch(); len(files) == 0 && !stripped {
		return submitted, nil
	}
	for _, file := range files {
		name := path.Base(strings.ReplaceAll(file.Filename, `\`, "/"))
		if !validTopicAttachmentName(name) {
			return nil, invalid("附件文件名无效", "/config/designAttachments")
		}
		content, err := readTopicAttachment(file)
		if err != nil {
			return nil, err
		}
		item := topicAttachment{ID: "attachment_" + randomToken(), Name: name, Size: len(content)}
		if _, err := rq.tx.Exec(rq.r.Context(), `
			INSERT INTO rulehub_topic_attachments (tenant_id, topic_code, attachment_id, content)
			VALUES ($1, $2, $3, $4)`, rq.tenant.ID, code, item.ID, content); err != nil {
			return nil, err
		}
		cfg.DesignAttachments = append(cfg.DesignAttachments, item)
	}
	return json.Marshal(cfg)
}

func readTopicAttachment(header *multipart.FileHeader) ([]byte, error) {
	tooLarge := invalid("单个附件不能超过 10 MiB", "/config/designAttachments")
	if header.Size > topicAttachmentSize {
		return nil, tooLarge
	}
	file, err := header.Open()
	if err != nil {
		return nil, err
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, topicAttachmentSize+1))
	if len(content) > topicAttachmentSize {
		return nil, tooLarge
	}
	return content, err
}

func pruneTopicAttachments(rq *request, o *object, next json.RawMessage) error {
	references := topicAttachments(next)
	removed := false
	for _, attachment := range topicAttachments(o.Config) {
		if !includes(references, attachment) {
			removed = true
			break
		}
	}
	if !removed {
		return nil
	}
	for _, v := range o.Versions {
		references = append(references, topicAttachments(v.Config)...)
	}
	for _, backup := range o.DraftBackups {
		references = append(references, topicAttachments(backup.Config)...)
	}
	keep := make([]string, 0, len(references))
	for _, attachment := range references {
		keep = append(keep, attachment.ID)
	}
	return deleteTopicAttachments(rq, o.Code, keep)
}

func deleteTopicAttachments(rq *request, code string, keep []string) error {
	_, err := rq.tx.Exec(rq.r.Context(), `
		DELETE FROM rulehub_topic_attachments
		WHERE tenant_id=$1 AND topic_code=$2 AND attachment_id<>ALL($3::text[])`, rq.tenant.ID, code, keep)
	return err
}

type topicAttachmentDownload struct {
	name    string
	content []byte
}

func (download topicAttachmentDownload) write(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": download.name}))
	w.Header().Set("Content-Length", strconv.Itoa(len(download.content)))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(download.content)
}

func (s *Server) topicAttachmentForRead(rq *request, o *object, id string) (topicAttachment, bool) {
	find := func(raw json.RawMessage) (topicAttachment, bool) {
		for _, attachment := range topicAttachments(raw) {
			if attachment.ID == id && s.canViewConfig(rq, "topics", raw) {
				return attachment, true
			}
		}
		return topicAttachment{}, false
	}
	if item, found := find(o.Config); found {
		return item, true
	}
	for _, v := range o.Versions {
		if item, found := find(v.Config); found {
			return item, true
		}
	}
	for _, backup := range o.DraftBackups {
		if item, found := find(backup.Config); found {
			return item, true
		}
	}
	return topicAttachment{}, false
}

func isTextDesignAttachment(name string) bool {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(name)))
	return ext == ".md" || ext == ".markdown" || ext == ".txt"
}

// effectiveTopicDesign combines topic.DesignMarkdown with any UTF-8 text
// attachments (.md/.markdown/.txt) uploaded on the topic so the agent sees the
// complete design specification.
func (s *Server) effectiveTopicDesign(ctx context.Context, tenantID, topicCode string, topic topicConfig) string {
	return topic.branchDesign(s.authoredTopicDesign(ctx, tenantID, topicCode, topic))
}

// authoredTopicDesign 是作者写明的设计思路，不含本次入参的分支说明。
func (s *Server) authoredTopicDesign(ctx context.Context, tenantID, topicCode string, topic topicConfig) string {
	base := strings.TrimSpace(topic.DesignMarkdown)
	if len(topic.DesignAttachments) == 0 || s == nil || s.store.db == nil || tenantID == "" || topicCode == "" {
		return base
	}
	var ids []string
	for _, att := range topic.DesignAttachments {
		if isTextDesignAttachment(att.Name) && att.ID != "" {
			ids = append(ids, att.ID)
		}
	}
	if len(ids) == 0 {
		return base
	}
	rows, err := s.store.db.Query(ctx, `
		SELECT attachment_id, content FROM rulehub_topic_attachments
		WHERE tenant_id=$1 AND topic_code=$2 AND attachment_id=ANY($3::text[])`,
		tenantID, topicCode, ids)
	if err != nil {
		return base
	}
	defer rows.Close()
	contents := map[string]string{}
	for rows.Next() {
		var id string
		var raw []byte
		if rows.Scan(&id, &raw) != nil || len(raw) == 0 || !utf8.Valid(raw) {
			continue
		}
		text := strings.TrimSpace(strings.TrimPrefix(string(raw), "\uFEFF"))
		if text != "" {
			contents[id] = text
		}
	}
	if len(contents) == 0 {
		return base
	}
	var parts []string
	if base != "" {
		parts = append(parts, base)
	}
	remaining := topicAttachmentTextLimit
	for _, att := range topic.DesignAttachments {
		text, ok := contents[att.ID]
		if !ok || remaining <= 0 {
			continue
		}
		if len(text) > remaining {
			text = clipBytes(text, remaining)
		}
		remaining -= len(text)
		if base == "" && len(parts) == 0 {
			parts = append(parts, text)
		} else {
			parts = append(parts, "### 设计思路附件："+att.Name+"\n\n"+text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (s *Server) downloadTopicAttachment(rq *request, o *object, id string) (any, int, error) {
	item, found := s.topicAttachmentForRead(rq, o, id)
	if !found {
		return nil, 0, missing()
	}
	download := topicAttachmentDownload{name: item.Name}
	err := rq.tx.QueryRow(rq.r.Context(), `
		SELECT content FROM rulehub_topic_attachments WHERE tenant_id=$1 AND topic_code=$2 AND attachment_id=$3`,
		rq.tenant.ID, o.Code, item.ID).Scan(&download.content)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, missing()
	}
	return download, http.StatusOK, err
}
