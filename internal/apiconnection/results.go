package apiconnection

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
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
	Pagination      Pagination `json:"pagination,omitzero"`
	Path            string     `json:"path,omitempty"`
	RecordsPath     string     `json:"recordsPath,omitempty"`
	NextCursorPath  string     `json:"nextCursorPath,omitempty"`
	CursorParameter string     `json:"cursorParameter,omitempty"`
	// InputValues belongs to one query and is never stored in the registration.
	InputValues map[string]any `json:"-"`
	// Budget 由单次算子执行持有，所有分月请求共用。禁止把运行中的计数写入登记配置。
	Budget *ScanBudget `json:"-"`
	// SnapshotGuard 仅在相同端点的分片读取间共享，不能与另一来源串用。
	SnapshotGuard *SnapshotGuard `json:"-"`
	// Presence 仅由执行器指定，不属于登记契约。
	Presence *FieldPresence `json:"-"`
}

// SnapshotGuard 记录同一端点已验证的版本摘要，不持久化响应字段。
type SnapshotGuard struct {
	version     [32]byte
	initialized bool
}

// ScanBudget 在解析业务记录前限制累计页数、响应体及行数。缺省的旧读取契约保持不变。
type ScanBudget struct {
	Pages, Bytes, Rows          int
	MaxPages, MaxBytes, MaxRows int
	OnPage                      func(pages, rows, bytes int)
	// 仅由执行器指定。组织过滤后必须能区分登记字段缺失与合法的显式 null。
	RequiredFields map[string]bool
}

// FieldPresence 跟踪过滤所用的可空列是否在本次读取的任一记录中出现。个别记录缺键按空值处理，
// 但整列都未返回时多半是上游改名或移除了字段，不能让「为空」条件误中全部记录。
// 一次逻辑读取共用一份状态，跨页与分月请求合并判断；显式 null 也算已返回。
type FieldPresence struct {
	rows    int
	missing []string
}

// TrackFields 为指定列建立跟踪；没有需要跟踪的列时返回 nil，其方法均可安全调用。
func TrackFields(columns []string) *FieldPresence {
	if len(columns) == 0 {
		return nil
	}
	return &FieldPresence{missing: slices.Clone(columns)}
}

// Observe 登记一条已通过组织过滤的记录，未授权记录不参与判断。
func (p *FieldPresence) Observe(record map[string]json.RawMessage) {
	if p == nil {
		return
	}
	p.rows++
	if len(p.missing) > 0 {
		p.missing = slices.DeleteFunc(p.missing, func(column string) bool { return len(record[column]) > 0 })
	}
}

// Absent 在完整读取后返回一个从未出现的列及已核对的记录数。没有记录时无从判断，返回空列名。
func (p *FieldPresence) Absent() (string, int) {
	if p == nil || p.rows == 0 || len(p.missing) == 0 {
		return "", 0
	}
	return p.missing[0], p.rows
}

// ResultEndpoint 只为数据源自动识别生成默认端点，手工登记的结果表保留各自的配置。
func (cfg Config) ResultEndpoint() ResultEndpoint {
	return ResultEndpoint{Pagination: cfg.Options.Pagination, Path: cfg.Options.ResultPath, RecordsPath: cfg.RecordsPath,
		NextCursorPath: cfg.Options.NextCursorPath, CursorParameter: cfg.Options.CursorParameter}
}

// MappingChanged 仅比较决定取数范围的登记配置，忽略单次查询传入的参数值。
func (endpoint ResultEndpoint) MappingChanged(other ResultEndpoint) bool {
	return endpoint.Pagination != other.Pagination || endpoint.Path != other.Path || endpoint.RecordsPath != other.RecordsPath ||
		endpoint.NextCursorPath != other.NextCursorPath || endpoint.CursorParameter != other.CursorParameter
}

// NormalizeResultEndpoint checks the paired pagination fields. A fixed query or
// binding can seed the first page. Later pages follow the returned cursor.
func NormalizeResultEndpoint(cfg Config, endpoint ResultEndpoint) (ResultEndpoint, error) {
	return normalizeResultEndpoint(cfg, endpoint, false)
}

// normalizeResultEndpoint 仅在自动发现时允许暂时未知的数组位置，普通读取仍按根数组处理空路径。
func normalizeResultEndpoint(cfg Config, endpoint ResultEndpoint, discover bool) (ResultEndpoint, error) {
	path, err := normalizeTestPath(endpoint.Path)
	if err != nil {
		return endpoint, invalid("/api/path", "结果路径须为 Base URL 下的相对路径，固定查询参数在数据源中配置")
	}
	endpoint.Path = path
	endpoint.RecordsPath = strings.TrimSpace(endpoint.RecordsPath)
	if endpoint.RecordsPath == "" {
		endpoint.RecordsPath = cfg.RecordsPath
	}
	if endpoint.RecordsPath == "" && !discover {
		endpoint.RecordsPath = "$"
	}
	if !validRecordsPath(endpoint.RecordsPath) {
		return endpoint, invalid("/api/recordsPath", "记录路径须使用点分隔的字段名，根数组使用 $")
	}
	endpoint.NextCursorPath = strings.TrimSpace(endpoint.NextCursorPath)
	endpoint.CursorParameter = strings.TrimSpace(endpoint.CursorParameter)
	if e := endpoint.validatePaging(cfg); e != nil {
		return endpoint, e
	}
	if endpoint.Pagination.Mode == "" || endpoint.Pagination.Mode == "cursor" {
		if endpoint.NextCursorPath != "" || endpoint.CursorParameter != "" || endpoint.Pagination.Mode == "cursor" {
			if endpoint.NextCursorPath == "" || endpoint.NextCursorPath == "$" || !validRecordsPath(endpoint.NextCursorPath) ||
				endpoint.RecordsPath == "$" || !cursorParameterName.MatchString(endpoint.CursorParameter) {
				return endpoint, invalid("/api/nextCursorPath", "游标分页须使用对象内的记录数组，并同时填写下页游标字段和有效的游标查询参数")
			}
		}
	}
	return endpoint, nil
}

func (p *Tester) ReadResult(ctx context.Context, cfg Config, credentials Credentials, endpoint ResultEndpoint, visit func(map[string]json.RawMessage) error) error {
	return p.readResult(ctx, cfg, credentials, endpoint, false, visit, nil)
}

// ScanResult follows the registered cursor to its end. Individual responses
// remain size-bounded, and the caller supplies the complete execution deadline.
func (p *Tester) ScanResult(ctx context.Context, cfg Config, credentials Credentials, endpoint ResultEndpoint, visit func(map[string]json.RawMessage) error) error {
	return p.readResult(ctx, cfg, credentials, endpoint, true, visit, nil)
}

// readResult 在首次成功读取后按需识别记录位置。后续分页固定使用该路径，任何失败都保留原有错误分类。
func (p *Tester) readResult(ctx context.Context, cfg Config, credentials Credentials, endpoint ResultEndpoint, complete bool, visit func(map[string]json.RawMessage) error, discoveredPath *string) error {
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
	endpoint, err = normalizeResultEndpoint(cfg, endpoint, discoveredPath != nil)
	if err != nil {
		return err
	}
	target, err := endpointURL(cfg.BaseURL, endpoint.Path, credentials.QueryParams)
	if err != nil {
		return err
	}
	remaining, seenRows := int64(maxResultBytes), 0
	var state pageState
	if err = state.setup(endpoint, target); err != nil {
		return err
	}
	if complete && endpoint.Budget == nil {
		endpoint.Budget = &ScanBudget{}
	}
	if b := endpoint.Budget; b != nil {
		if b.MaxRows == 0 {
			b.MaxRows = 10_000_000
		}
		if b.MaxPages == 0 {
			b.MaxPages = 100_000
		}
		if b.MaxBytes == 0 {
			b.MaxBytes = 10 << 30
		}
	}
	seenCursors := map[[32]byte]bool{}
	if seed := target.Query().Get(endpoint.CursorParameter); seed != "" {
		// 绑定或固定查询串也可能指定首个游标，避免重复读取同一页。
		seenCursors[sha256.Sum256([]byte(seed))] = true
	}
	for page := 0; complete || page < maxResultPages; page++ {
		if endpoint.Budget != nil && endpoint.Budget.Pages >= endpoint.Budget.MaxPages {
			return ErrResultLimit
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		data, format, err := p.readPageWithRetry(ctx, cfg, credentials, target, remaining)
		if err != nil {
			if page > 0 && ctx.Err() == nil {
				// Earlier pages were already delivered; a caller that accepts
				// incomplete data can keep them.
				return &PartialScanError{PagesRead: page, Err: err}
			}
			return err
		}
		if budget := endpoint.Budget; budget != nil {
			budget.Pages++
			budget.Bytes += len(data)
			if budget.Bytes > budget.MaxBytes {
				return ErrResultLimit
			}
		}
		if !complete {
			remaining -= int64(len(data))
		}
		if !json.Valid(data) {
			return invalidResponse(fmt.Sprintf("第 %d 页返回的内容不是有效的 JSON", page+1))
		}
		if page == 0 && discoveredPath != nil {
			if endpoint.RecordsPath == "" {
				if path, found := detectXMLRecordsPath(data); format == responseXML && found {
					endpoint.RecordsPath = path
				} else if endpoint.RecordsPath, err = detectRecordsPath(data); err != nil {
					return err
				}
				if endpoint.RecordsPath == "$" && endpoint.NextCursorPath != "" {
					return invalidPaging("接口直接返回数组，无法从中读取下页游标「" + endpoint.NextCursorPath + "」")
				}
			}
			*discoveredPath = endpoint.RecordsPath
		}
		if err := state.begin(data); err != nil {
			return err
		}
		if guard := endpoint.SnapshotGuard; guard != nil && state.snapshot != "" {
			version := sha256.Sum256([]byte(state.snapshot))
			if guard.initialized && guard.version != version {
				return ErrSnapshotChanged
			}
			guard.version, guard.initialized = version, true
		}
		before := state.count
		array := bytes.TrimSpace(resultPath(data, endpoint.RecordsPath))
		// 记录路径指向单个对象（详情类接口，或 XML 中只出现一次的元素）时按一条记录处理；
		// 带错误说明的对象仍视为接口错误。
		if bytes.HasPrefix(array, []byte("{")) && (format == responseXML || apiErrorMessage(array) == "") {
			array = wrapSingleRecord(array)
		}
		if !bytes.HasPrefix(array, []byte("[")) {
			if message := apiErrorMessage(data); message != "" {
				return &ResponseError{Message: message}
			}
			return invalidResponse(fmt.Sprintf("第 %d 页响应中，记录路径「%s」%s，没有得到记录数组", page+1, endpoint.RecordsPath, valueKind(array)))
		}
		decoder := json.NewDecoder(bytes.NewReader(array))
		_, _ = decoder.Token()
		for decoder.More() {
			if budget := endpoint.Budget; budget != nil {
				budget.Rows++
				if budget.Rows > budget.MaxRows {
					return ErrResultLimit
				}
			}
			if !complete && seenRows == maxResultRows {
				return ErrResultLimit
			}
			seenRows++
			var record map[string]json.RawMessage
			if err := decoder.Decode(&record); err != nil || record == nil {
				return invalidResponse(fmt.Sprintf("第 %d 页的第 %d 条记录不是对象，无法按字段读取", page+1, state.count-before+1))
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			flattenRecord(record)
			if err := state.observe(record); err != nil {
				return err
			}
			if err := visit(record); err != nil {
				return err
			}
		}
		if state.p.Size > 0 && state.count-before > state.p.Size {
			return invalidPaging(fmt.Sprintf("第 %d 页返回 %d 条记录，超过设置的每页 %d 条", page+1, state.count-before, state.p.Size))
		}
		if b := endpoint.Budget; b != nil && b.OnPage != nil {
			b.OnPage(b.Pages, b.Rows, b.Bytes)
		}
		if state.p.Mode != "" && state.p.Mode != "cursor" {
			next, e := state.advance(before)
			if e != nil {
				return e
			}
			if next == "" {
				return state.finish()
			}
			q := target.Query()
			q.Set(endpoint.CursorParameter, next)
			target.RawQuery = q.Encode()
			continue
		}
		if endpoint.NextCursorPath == "" {
			return state.finish()
		}
		value := resultPath(data, endpoint.NextCursorPath)
		if len(value) == 0 {
			return invalidPaging(fmt.Sprintf("第 %d 页响应中没有下页游标「%s」", page+1, endpoint.NextCursorPath))
		}
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return state.finish()
		}
		var cursor string
		if err := json.Unmarshal(value, &cursor); err != nil {
			var number json.Number
			if err := json.Unmarshal(value, &number); err != nil {
				return invalidPaging(fmt.Sprintf("第 %d 页的下页游标「%s」既不是文本也不是数值", page+1, endpoint.NextCursorPath))
			}
			cursor = number.String()
		}
		if len(cursor) > 2048 {
			return invalidPaging(fmt.Sprintf("第 %d 页的下页游标超过 2048 个字符", page+1))
		}
		if cursor == "" {
			return state.finish()
		}
		if seenCursors[sha256.Sum256([]byte(cursor))] {
			return invalidPaging(fmt.Sprintf("第 %d 页返回的下页游标与之前重复，继续读取会陷入循环", page+1))
		}
		seenCursors[sha256.Sum256([]byte(cursor))] = true
		query := target.Query()
		query.Set(endpoint.CursorParameter, cursor)
		target.RawQuery = query.Encode()
	}
	return ErrResultLimit
}

// apiErrorMessage 从 JSON 错误响应中提取简短说明。依次识别 {"error": "…"}、
// {"error": {"message": …}}、OAuth2 的 error_description、FastAPI 的 {"detail": …}、
// RFC 9457 problem+json 的 detail/title，以及 GraphQL / JSON-RPC 的 errors / error.message。
func apiErrorMessage(data json.RawMessage) string {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(data, &envelope); err != nil {
		return ""
	}
	text := func(raw json.RawMessage) string {
		var value string
		if json.Unmarshal(raw, &value) == nil {
			return strings.TrimSpace(value)
		}
		var object map[string]json.RawMessage
		if json.Unmarshal(raw, &object) == nil {
			for _, key := range []string{"message", "error_description", "detail", "error"} {
				if json.Unmarshal(object[key], &value) == nil && strings.TrimSpace(value) != "" {
					return strings.TrimSpace(value)
				}
			}
		}
		return ""
	}
	message := ""
	if described := text(envelope["error_description"]); described != "" {
		message = described
	}
	for _, key := range []string{"error", "detail"} {
		if message == "" {
			message = text(envelope[key])
		}
	}
	if message == "" {
		var errs []json.RawMessage
		if json.Unmarshal(envelope["errors"], &errs) == nil && len(errs) > 0 {
			message = text(errs[0])
		}
	}
	if message == "" {
		var status json.Number
		if json.Unmarshal(envelope["status"], &status) == nil && status != "" {
			// 只有带状态码的 problem+json 才读取 title，避免把普通业务字段当作错误。
			message = text(envelope["detail"])
			if message == "" {
				message = text(envelope["title"])
			}
		}
	}
	if runes := []rune(message); len(runes) > 200 {
		return string(runes[:200]) + "…"
	}
	return message
}

// readPageWithRetry reissues only idempotent reads on the same cursor before any
// rows are delivered. Authentication, schema and pagination failures are terminal.
func (p *Tester) readPageWithRetry(ctx context.Context, cfg Config, credentials Credentials, target *url.URL, remaining int64) ([]byte, string, error) {
	for attempt := 0; ; attempt++ {
		data, format, err := p.readResultPage(ctx, cfg, credentials, target, remaining)
		// POST 无法保证幂等性，遇到超时、限流或断流也不自动重复提交。
		if err == nil || cfg.Method != http.MethodGet || attempt >= 2 || ctx.Err() != nil {
			return data, format, err
		}
		var status *resultHTTPStatus
		wait := time.Duration(100<<attempt) * time.Millisecond
		if errors.As(err, &status) {
			switch status.code {
			case 408, 429, 500, 502, 503, 504:
			default:
				return nil, "", err
			}
			if seconds, e := strconv.ParseUint(status.retryAfter, 10, 31); e == nil {
				wait = max(wait, time.Duration(seconds)*time.Second)
			} else if at, e := http.ParseTime(status.retryAfter); e == nil {
				wait = max(wait, time.Until(at))
			}
			if wait > 5*time.Second {
				return nil, "", err
			}
		} else if !errors.Is(err, ErrConnectionFailed) {
			return nil, "", err
		}
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case <-time.After(wait):
		}
	}
}

// readResultPage buffers one response so a truncated transport can be retried atomically.
// CSV、NDJSON、SSE 与 XML 响应按 Content-Type 转换为 JSON，并返回识别出的格式。
func (p *Tester) readResultPage(ctx context.Context, cfg Config, credentials Credentials, target *url.URL, remaining int64) ([]byte, string, error) {
	resp, err := p.send(ctx, cfg, credentials, target)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, remaining+1))
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if int64(len(data)) > remaining {
		return nil, "", ErrResultLimit
	}
	if err != nil {
		return nil, "", ErrConnectionFailed
	}
	format := responseFormat(resp.Header.Get("Content-Type"))
	if data, err = decodeResponse(format, data); err != nil {
		return nil, "", err
	}
	return data, format, nil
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
