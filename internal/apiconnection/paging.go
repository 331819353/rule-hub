package apiconnection

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strconv"
	"strings"
)

// Pagination 是登记时冻结的读取契约。空值保留原有的无分页或游标模式，避免改变历史摘要。
type Pagination struct {
	Mode      string `json:"mode,omitempty"`
	SizeKey   string `json:"sizeKey,omitempty"`
	Size      int    `json:"size,omitempty"`
	Total     string `json:"total,omitempty"`
	Snapshot  string `json:"snapshot,omitempty"`
	Key       string `json:"key,omitempty"`
	Immutable bool   `json:"immutable,omitempty"`
	Strict    bool   `json:"strict,omitempty"`
}

// BusinessInput 只开放查询中的业务位置。分页键由连接器独占，鉴权和凭据不能通过业务参数传递。
func (e ResultEndpoint) BusinessInput(path string) bool {
	if validatePointer(path) != nil {
		return false
	}
	parts := queryInputParts(path)
	if parts[0] == e.CursorParameter || parts[0] == e.Pagination.SizeKey {
		return false
	}
	for _, part := range parts {
		switch strings.ToLower(strings.NewReplacer("-", "", "_", "", ".", "").Replace(part)) {
		case "authorization", "cookie", "password", "passwd", "secret", "clientsecret", "apikey", "accesskey", "accesskeyid", "accesstoken", "refreshtoken", "token", "sign", "signature", "sessionid", "bearer", "auth", "privatekey", "secretkey":
			return false
		}
	}
	return true
}

// validatePaging 不允许把动态业务筛选条件覆盖为分页参数。数值页码从 1 开始，偏移从 0 开始。
func (e ResultEndpoint) validatePaging(cfg Config) error {
	p := e.Pagination
	bad := func(message string) error { return invalid("/api/pagination", message) }
	if p.Mode != "" && p.Mode != "cursor" && p.Mode != "page" && p.Mode != "offset" && p.Mode != "keyset" {
		return bad("未知分页模式")
	}
	if p.Mode != "" && !cursorParameterName.MatchString(e.CursorParameter) {
		return bad("请指定有效的分页查询参数")
	}
	if p.SizeKey != "" || p.Size != 0 || p.Mode != "" && p.Mode != "cursor" {
		if !cursorParameterName.MatchString(p.SizeKey) || p.SizeKey == e.CursorParameter || p.Size < 1 || p.Size > 50000 {
			return bad("每页笔数须为 1 到 50000，且参数不能与分页位置重复")
		}
	}
	for path := range e.InputValues {
		if !e.BusinessInput(path) {
			return bad("业务输入不得指定分页或认证参数")
		}
	}
	for _, name := range cfg.QueryInputs {
		key := strings.Split(strings.TrimPrefix(name, "/"), "/")[0]
		if key != "" && (key == p.SizeKey || key == e.CursorParameter) {
			return bad("分页参数与业务输入重复")
		}
	}
	for _, v := range []string{p.Total, p.Snapshot} {
		if v != "" && (!validRecordsPath(v) || v == "$" || e.RecordsPath == "$") {
			return bad("总数和快照字段须为响应对象中的独立路径")
		}
	}
	if p.Mode != "" && p.Mode != "cursor" && (e.NextCursorPath != "" || p.Total == "") {
		return bad("页码、偏移或末键分页需要总笔数字段，请清空下页游标字段")
	}
	if (p.Mode == "keyset" || p.Immutable) && p.Key == "" || p.Key != "" && !validResultFieldName(p.Key) {
		return bad("请指定按升序返回的唯一键字段")
	}
	if p.Strict && (p.Mode != "" || e.NextCursorPath != "") && p.Total == "" {
		return bad("严格分页须提供声明总数")
	}
	if p.Strict && p.Snapshot == "" && !p.Immutable {
		return bad("严格读取需要固定快照或已确认封闭范围的不可变数据及唯一键")
	}
	return nil
}

// pageState 的一致性证据限于本次扫描，不能将参数、快照或原始游标写入运行日志。
type pageState struct {
	p                  Pagination
	count, total, page int
	snapshot, last     string
	keyNumber          bool
}

// setup 将分页参数限定在当前请求。自定义游标由原查询配置给出，数值翻页禁止从中途开始。
func (s *pageState) setup(e ResultEndpoint, u *url.URL) error {
	s.p = e.Pagination
	s.total = -1
	s.page = 1
	q := u.Query()
	if (s.p.Mode == "keyset" || s.p.Strict && (s.p.Mode == "cursor" || s.p.Mode == "")) && e.CursorParameter != "" && q.Get(e.CursorParameter) != "" {
		return invalidPaging("游标参数「" + e.CursorParameter + "」已有固定取值，无法从第一页开始读取")
	}
	if s.p.SizeKey != "" {
		q.Set(s.p.SizeKey, strconv.Itoa(s.p.Size))
	}
	if s.p.Mode == "page" || s.p.Mode == "offset" {
		start := map[string]string{"page": "1", "offset": "0"}[s.p.Mode]
		if v := q.Get(e.CursorParameter); v != "" && v != start {
			return invalidPaging("分页参数「" + e.CursorParameter + "」已有固定取值，无法从第一页开始读取")
		}
		q.Set(e.CursorParameter, start)
	}
	if s.p.SizeKey != "" {
		u.RawQuery = q.Encode()
	}
	return nil
}

// pageScalar 只接受明确的文本或数值，避免错误信封、空值或复合对象被当成分页凭证。
func pageScalar(raw []byte) (string, bool) {
	var str string
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return "", false
	}
	if raw[0] == '"' {
		if json.Unmarshal(raw, &str) != nil {
			return "", false
		}
	} else if raw[0] >= '0' && raw[0] <= '9' || raw[0] == '-' {
		str = string(raw)
	}
	return str, str != "" && len(str) <= 2048
}

// begin 在下发本页之前检查来源声明，计数按组织过滤前的原始记录计算。
func (s *pageState) begin(data []byte) error {
	if path := s.p.Snapshot; path != "" {
		value, ok := pageScalar(resultPath(data, path))
		if !ok || s.snapshot != "" && s.snapshot != value {
			return ErrSnapshotChanged
		}
		s.snapshot = value
	}
	if path := s.p.Total; path != "" {
		v, ok := pageScalar(resultPath(data, path))
		n, err := strconv.Atoi(v)
		if !ok || err != nil || n < 0 || s.total >= 0 && s.total != n {
			return ErrTotalChanged
		}
		s.total = n
	}
	return nil
}

var (
	ErrSnapshotChanged = errors.New("API 快照标识缺失或已变化")
	ErrTotalChanged    = errors.New("API 声明总数缺失、变化或与实际读取不符")
)

// observe 对配置了稳定键的来源跨页核对严格递增，保留未要求唯一性的普通业务重复行。
func (s *pageState) observe(record map[string]json.RawMessage) error {
	if s.total >= 0 && s.count >= s.total {
		return ErrTotalChanged
	}
	if s.p.Key != "" {
		raw := record[s.p.Key]
		value, ok := pageScalar(raw)
		if !ok {
			return invalidPaging(fmt.Sprintf("第 %d 条记录的分页唯一键「%s」缺失或不是文本、数值", s.count+1, s.p.Key))
		}
		number := raw[0] != '"'
		if s.count > 0 {
			if number != s.keyNumber {
				return invalidPaging(fmt.Sprintf("第 %d 条记录的分页唯一键「%s」与前面的记录类型不一致", s.count+1, s.p.Key))
			}
			if number {
				// 限定普通小数，拒绝夸张指数导致的内存放大。
				if strings.ContainsAny(value+s.last, "Ee") {
					return invalidPaging(fmt.Sprintf("第 %d 条记录的分页唯一键「%s」使用了科学计数法，无法核对顺序", s.count+1, s.p.Key))
				}
				a, ok := new(big.Rat).SetString(value)
				b, prev := new(big.Rat).SetString(s.last)
				if !ok || !prev || a.Cmp(b) <= 0 {
					return invalidPaging(s.orderReason())
				}
			} else if value <= s.last {
				return invalidPaging(s.orderReason())
			}
		}
		s.last = value
		s.keyNumber = number
	}
	s.count++
	return nil
}

// orderReason 说明哪一条记录破坏了分页唯一键的升序。
func (s *pageState) orderReason() string {
	return fmt.Sprintf("第 %d 条记录的分页唯一键「%s」与上一条重复或没有按升序排列", s.count+1, s.p.Key)
}

// advance 用实际读到的记录推进位置，未达到总数时空页属于不完整读取。
func (s *pageState) advance(before int) (string, error) {
	if s.count-before > s.p.Size {
		return "", invalidPaging(fmt.Sprintf("第 %d 页返回 %d 条记录，超过设置的每页 %d 条", s.page, s.count-before, s.p.Size))
	}
	if s.count == s.total {
		return "", nil
	}
	if s.count <= before {
		return "", invalidPaging(fmt.Sprintf("第 %d 页没有返回记录，此时只读到 %d 条，接口声明共 %d 条", s.page, s.count, s.total))
	}
	s.page++
	switch s.p.Mode {
	case "page":
		return strconv.Itoa(s.page), nil
	case "offset":
		return strconv.Itoa(s.count), nil
	case "keyset":
		return s.last, nil
	}
	return "", invalidPaging("不支持的分页方式")
}

// finish 仅在终止标记和声明总数同时满足时交付。
func (s *pageState) finish() error {
	if s.total >= 0 && s.count != s.total {
		return ErrTotalChanged
	}
	return nil
}
