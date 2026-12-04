package apiconnection

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	maxResultBytes = 16 << 20
	maxResultPages = 100
	maxResultRows  = 50000
)

var (
	ErrResultLimit       = errors.New("API result exceeded the allowed size or number of pages")
	ErrInvalidPagination = errors.New("API result cursor is invalid or repeated")
	cursorParameterName  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
)

type ResultEndpoint struct {
	Path            string `json:"path,omitempty"`
	RecordsPath     string `json:"recordsPath,omitempty"`
	NextCursorPath  string `json:"nextCursorPath,omitempty"`
	CursorParameter string `json:"cursorParameter,omitempty"`
	// InputValues belongs to one query and is never stored in the registration.
	InputValues map[string]any `json:"-"`
}

// NormalizeResultEndpoint checks the paired pagination fields. A fixed query or
// binding can seed the first page. Later pages follow the returned cursor.
func NormalizeResultEndpoint(cfg Config, endpoint ResultEndpoint) (ResultEndpoint, error) {
	path, err := normalizeTestPath(endpoint.Path)
	if err != nil {
		return endpoint, invalid("/api/path", "结果路径须为 Base URL 下的相对路径，固定查询参数在数据源中配置")
	}
	endpoint.Path = path
	endpoint.RecordsPath = strings.TrimSpace(endpoint.RecordsPath)
	if endpoint.RecordsPath == "" {
		endpoint.RecordsPath = cfg.RecordsPath
	}
	if endpoint.RecordsPath == "" {
		endpoint.RecordsPath = "$"
	}
	if !validRecordsPath(endpoint.RecordsPath) {
		return endpoint, invalid("/api/recordsPath", "记录路径须使用点分隔的字段名，根数组使用 $")
	}
	endpoint.NextCursorPath = strings.TrimSpace(endpoint.NextCursorPath)
	endpoint.CursorParameter = strings.TrimSpace(endpoint.CursorParameter)
	if endpoint.NextCursorPath != "" || endpoint.CursorParameter != "" {
		if endpoint.NextCursorPath == "" || endpoint.NextCursorPath == "$" || !validRecordsPath(endpoint.NextCursorPath) ||
			endpoint.RecordsPath == "$" || !cursorParameterName.MatchString(endpoint.CursorParameter) {
			return endpoint, invalid("/api/nextCursorPath", "游标分页须填写响应中的游标字段和下页请求的查询参数")
		}
	}
	return endpoint, nil
}

func (p *Tester) ReadResult(ctx context.Context, cfg Config, credentials Credentials, endpoint ResultEndpoint, visit func(map[string]json.RawMessage) error) error {
	return p.readResult(ctx, cfg, credentials, endpoint, false, visit)
}

// ScanResult follows the registered cursor to its end. Individual responses
// remain size-bounded, and the caller supplies the complete execution deadline.
func (p *Tester) ScanResult(ctx context.Context, cfg Config, credentials Credentials, endpoint ResultEndpoint, visit func(map[string]json.RawMessage) error) error {
	return p.readResult(ctx, cfg, credentials, endpoint, true, visit)
}

func (p *Tester) readResult(ctx context.Context, cfg Config, credentials Credentials, endpoint ResultEndpoint, complete bool, visit func(map[string]json.RawMessage) error) error {
	cfg, err := p.Validate(cfg)
	if err != nil {
		return err
	}
	if cfg.AuthType == "haier_iam" {
		return ErrUserAuthorizationUnavailable
	}
	credentials, err = normalizeCredentials(cfg, credentials, endpoint.InputValues)
	if err != nil {
		return err
	}
	endpoint, err = NormalizeResultEndpoint(cfg, endpoint)
	if err != nil {
		return err
	}
	target, err := endpointURL(cfg.BaseURL, endpoint.Path, credentials.QueryParams)
	if err != nil {
		return err
	}
	remaining, seenRows := int64(maxResultBytes), 0
	seenCursors := map[string]bool{}
	for page := 0; complete || page < maxResultPages; page++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, err := p.readPageWithRetry(ctx, cfg, credentials, target, remaining)
		if err != nil {
			if page > 0 && ctx.Err() == nil {
				// Earlier pages were already delivered; a caller that accepts
				// incomplete data can keep them.
				return &PartialScanError{PagesRead: page, Err: err}
			}
			return err
		}
		if !complete {
			remaining -= int64(len(data))
		}
		if !json.Valid(data) {
			return ErrResponseInvalid
		}
		array := bytes.TrimSpace(resultPath(data, endpoint.RecordsPath))
		if !bytes.HasPrefix(array, []byte("[")) {
			if message := apiErrorMessage(data); message != "" {
				return &ResponseError{Message: message}
			}
			return ErrResponseInvalid
		}
		decoder := json.NewDecoder(bytes.NewReader(array))
		_, _ = decoder.Token()
		for decoder.More() {
			if !complete && seenRows == maxResultRows {
				return ErrResultLimit
			}
			seenRows++
			var record map[string]json.RawMessage
			if err := decoder.Decode(&record); err != nil || record == nil {
				return ErrResponseInvalid
			}
			flattenRecord(record)
			if err := visit(record); err != nil {
				return err
			}
		}
		if endpoint.NextCursorPath == "" {
			return nil
		}
		value := resultPath(data, endpoint.NextCursorPath)
		if len(value) == 0 {
			return ErrInvalidPagination
		}
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil
		}
		var cursor string
		if err := json.Unmarshal(value, &cursor); err != nil {
			var number json.Number
			if err := json.Unmarshal(value, &number); err != nil {
				return ErrInvalidPagination
			}
			cursor = number.String()
		}
		if len(cursor) > 2048 {
			return ErrInvalidPagination
		}
		if cursor == "" {
			return nil
		}
		if seenCursors[cursor] {
			return ErrInvalidPagination
		}
		seenCursors[cursor] = true
		query := target.Query()
		query.Set(endpoint.CursorParameter, cursor)
		target.RawQuery = query.Encode()
	}
	return ErrResultLimit
}

// apiErrorMessage extracts a short upstream error description from a JSON object.
func apiErrorMessage(data json.RawMessage) string {
	var envelope struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || strings.TrimSpace(envelope.Error) == "" {
		return ""
	}
	message := strings.TrimSpace(envelope.Error)
	if runes := []rune(message); len(runes) > 200 {
		return string(runes[:200]) + "…"
	}
	return message
}

// readPageWithRetry reissues only idempotent reads on the same cursor before any
// rows are delivered. Authentication, schema and pagination failures are terminal.
func (p *Tester) readPageWithRetry(ctx context.Context, cfg Config, credentials Credentials, target *url.URL, remaining int64) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		data, err := p.readResultPage(ctx, cfg, credentials, target, remaining)
		if err == nil || attempt >= 2 || ctx.Err() != nil {
			return data, err
		}
		var status *resultHTTPStatus
		wait := time.Duration(100<<attempt) * time.Millisecond
		if errors.As(err, &status) {
			switch status.code {
			case 408, 429, 500, 502, 503, 504:
			default:
				return nil, err
			}
			if seconds, e := strconv.ParseUint(status.retryAfter, 10, 31); e == nil {
				wait = max(wait, time.Duration(seconds)*time.Second)
			} else if at, e := http.ParseTime(status.retryAfter); e == nil {
				wait = max(wait, time.Until(at))
			}
			if wait > 5*time.Second {
				return nil, err
			}
		} else if !errors.Is(err, ErrConnectionFailed) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// readResultPage buffers one response so a truncated transport can be retried atomically.
func (p *Tester) readResultPage(ctx context.Context, cfg Config, credentials Credentials, target *url.URL, remaining int64) ([]byte, error) {
	resp, err := p.get(ctx, cfg, credentials, target)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, remaining+1))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if int64(len(data)) > remaining {
		return nil, ErrResultLimit
	}
	if err != nil {
		return nil, ErrConnectionFailed
	}
	return data, nil
}

// flattenRecord exposes the members of each object-valued field one level deep
// as dotted fields, so {"customer":{"region":"east"}} also carries
// "customer.region". A literal key that already has the dotted name wins, and
// deeper objects stay whole and are reported as unregistrable by discovery.
// Discovery and every later read see the same flattened shape, so registered
// dotted fields resolve the same way on each request.
func flattenRecord(record map[string]json.RawMessage) {
	// Keys added during a range may be visited by it, which would flatten a
	// second level, so only the record's original keys are walked.
	names := make([]string, 0, len(record))
	for name := range record {
		names = append(names, name)
	}
	for _, name := range names {
		trimmed := bytes.TrimSpace(record[name])
		if len(trimmed) == 0 || trimmed[0] != '{' {
			continue
		}
		var members map[string]json.RawMessage
		if json.Unmarshal(trimmed, &members) != nil {
			continue
		}
		for member, value := range members {
			dotted := name + "." + member
			if _, exists := record[dotted]; !exists {
				record[dotted] = value
			}
		}
	}
}

// PartialScanError reports that a later page of a multi-page read failed after
// PagesRead complete pages had been delivered to the visitor. It unwraps to the
// page failure, so callers that need the whole result classify it exactly as
// before; only a caller that accepts incomplete data looks for this type.
// Malformed pages, bad cursors and visitor errors are never reported this way.
type PartialScanError struct {
	PagesRead int
	Err       error
}

func (e *PartialScanError) Error() string { return e.Err.Error() }
func (e *PartialScanError) Unwrap() error { return e.Err }

// PartialScan reports how many pages were delivered before err, when err is a
// page failure that followed at least one successful page.
func PartialScan(err error) (int, bool) {
	var partial *PartialScanError
	if errors.As(err, &partial) {
		return partial.PagesRead, true
	}
	return 0, false
}
