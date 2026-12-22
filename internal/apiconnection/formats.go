package apiconnection

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 请求体格式。json 为默认值，form 为 application/x-www-form-urlencoded，xml 用于 SOAP 等 XML 接口。
const (
	bodyFormatForm = "form"
	bodyFormatXML  = "xml"
)

// 响应格式由 Content-Type 自动识别，统一转换为 JSON 后沿用记录路径、分页和字段识别逻辑。
const (
	responseJSON  = ""
	responseCSV   = "csv"
	responseLines = "ndjson"
	responseSSE   = "sse"
	responseXML   = "xml"
)

// pathParameter 匹配取数路径或测试路径中的 {name} 占位符。
var pathParameter = regexp.MustCompile(`\{([A-Za-z0-9_][A-Za-z0-9_.-]{0,63})\}`)

// normalizeBodyFormat 规范化请求体格式，只有 POST 可以使用非 JSON 正文。
func normalizeBodyFormat(cfg Config) (Config, error) {
	cfg.BodyFormat = strings.ToLower(strings.TrimSpace(cfg.BodyFormat))
	if cfg.BodyFormat == "json" || cfg.Method != "POST" {
		cfg.BodyFormat = ""
	}
	switch cfg.BodyFormat {
	case "", bodyFormatForm, bodyFormatXML:
		return cfg, nil
	}
	return Config{}, invalid("/bodyFormat", "请求体格式仅支持 JSON、表单或 XML")
}

// validateRequestBody 按请求体格式校验内容，不修改原文以保留数字精度与字段顺序。
func validateRequestBody(cfg Config, body string) error {
	switch cfg.BodyFormat {
	case bodyFormatForm:
		if _, err := url.ParseQuery(body); err != nil || strings.IndexFunc(body, func(r rune) bool { return r < ' ' }) >= 0 {
			return invalid("/requestBody", "表单请求体须为 key=value&key2=value2 格式")
		}
	case bodyFormatXML:
		if body[0] != '<' || !wellFormedXML(body) {
			return invalid("/requestBody", "XML 请求体须为格式正确的 XML 文档")
		}
	default:
		if (body[0] != '{' && body[0] != '[') || !json.Valid([]byte(body)) {
			return invalid("/requestBody", "请求体须为有效的 JSON 对象或数组")
		}
	}
	return nil
}

// bodyContentType 返回请求体对应的 Content-Type。
func bodyContentType(format string) string {
	switch format {
	case bodyFormatForm:
		return "application/x-www-form-urlencoded"
	case bodyFormatXML:
		return "text/xml; charset=utf-8"
	}
	return "application/json"
}

// bodyMediaAllowed 检查公共请求头里的 Content-Type 是否与请求体格式一致。
func bodyMediaAllowed(format, media string) bool {
	switch format {
	case bodyFormatForm:
		return media == "application/x-www-form-urlencoded"
	case bodyFormatXML:
		return media == "text/xml" || media == "application/xml" || media == "application/soap+xml" || strings.HasSuffix(media, "+xml")
	}
	return media == "application/json" || strings.HasSuffix(media, "+json")
}

// wellFormedXML 逐个读取标记，只验证结构，不展开外部实体。
func wellFormedXML(text string) bool {
	decoder := xml.NewDecoder(strings.NewReader(text))
	decoder.Strict = true
	for {
		if _, err := decoder.Token(); err != nil {
			return errors.Is(err, io.EOF)
		}
	}
}

// pathParameters 列出路径中的占位符名称，用于校验固定查询参数是否提供默认值。
func pathParameters(path string) []string {
	var names []string
	for _, match := range pathParameter.FindAllStringSubmatch(path, -1) {
		names = append(names, match[1])
	}
	return names
}

// expandPathParameters 用查询参数的值替换路径中的 {name}，并把这些参数从查询串中移除。
// 取值按路径段转义，禁止 . 和 ..，确保请求仍落在 Base URL 之下。
func expandPathParameters(relativePath, rawQuery string) (string, string, error) {
	names := pathParameters(relativePath)
	if len(names) == 0 {
		return relativePath, rawQuery, nil
	}
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", "", invalid("/queryParams", "固定查询参数编码无效")
	}
	var problem error
	expanded := pathParameter.ReplaceAllStringFunc(relativePath, func(token string) string {
		name := token[1 : len(token)-1]
		values, ok := query[name]
		if !ok || len(values) != 1 || values[0] == "" || values[0] == "." || values[0] == ".." || strings.Contains(values[0], "/") {
			if problem == nil {
				problem = invalid("/queryParams", "路径参数 "+name+" 须在固定查询参数或本次传参中提供单个非空值，且不能包含 /")
			}
			return token
		}
		return url.PathEscape(values[0])
	})
	if problem != nil {
		return "", "", problem
	}
	for _, name := range names {
		query.Del(name)
	}
	return expanded, query.Encode(), nil
}

// responseFormat 依据 Content-Type 判断响应格式。未知或缺省类型按 JSON 处理。
func responseFormat(contentType string) string {
	media, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return responseJSON
	}
	switch {
	case media == "text/csv" || media == "application/csv" || media == "text/comma-separated-values":
		return responseCSV
	case media == "application/x-ndjson" || media == "application/ndjson" || media == "application/jsonl" ||
		media == "application/x-jsonlines" || media == "application/jsonlines":
		return responseLines
	case media == "text/event-stream":
		return responseSSE
	case media == "application/xml" || media == "text/xml" || strings.HasSuffix(media, "+xml"):
		return responseXML
	}
	return responseJSON
}

// decodeResponse 把非 JSON 响应转换为 JSON。CSV、NDJSON 与 SSE 转为记录数组，XML 转为对象树。
func decodeResponse(format string, data []byte) ([]byte, error) {
	switch format {
	case responseCSV:
		return csvRecords(data)
	case responseLines:
		return lineRecords(data, false)
	case responseSSE:
		return lineRecords(data, true)
	case responseXML:
		return xmlDocument(data)
	}
	return data, nil
}

// csvRecords 以首行为表头。空单元格记为 null，以便字段识别推断数值与日期类型。
func csvRecords(data []byte) ([]byte, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	reader := csv.NewReader(bytes.NewReader(data))
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return []byte("[]"), nil
		}
		return nil, invalidResponse("CSV 表头无法解析")
	}
	names := make([]string, len(header))
	used := map[string]int{}
	for i, name := range header {
		name = strings.TrimSpace(name)
		if name == "" {
			name = "column_" + strconv.Itoa(i+1)
		}
		if used[name]++; used[name] > 1 {
			name += "_" + strconv.Itoa(used[name])
		}
		names[i] = name
	}
	var out bytes.Buffer
	out.WriteByte('[')
	rows := 0
	for {
		row, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, invalidResponse(fmt.Sprintf("CSV 第 %d 条数据无法解析", rows+1))
		}
		if len(row) == 1 && strings.TrimSpace(row[0]) == "" {
			continue
		}
		record := make(map[string]any, len(names))
		for i, name := range names {
			if i < len(row) && row[i] != "" {
				record[name] = row[i]
			} else {
				record[name] = nil
			}
		}
		encoded, err := json.Marshal(record)
		if err != nil {
			return nil, invalidResponse(fmt.Sprintf("CSV 第 %d 条数据无法转换", rows+1))
		}
		if rows > 0 {
			out.WriteByte(',')
		}
		out.Write(encoded)
		rows++
	}
	out.WriteByte(']')
	return out.Bytes(), nil
}

// lineRecords 读取逐行 JSON。SSE 模式只读取 data: 行，同一事件的多行合并，忽略 [DONE] 结束标记。
// 非对象的值包装为 {"value": …}，非 JSON 的 SSE 文本包装为 {"data": "…"}。
func lineRecords(data []byte, sse bool) ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('[')
	count := 0
	emit := func(line string) error {
		line = strings.TrimSpace(line)
		if line == "" || sse && line == "[DONE]" {
			return nil
		}
		var value []byte
		switch {
		case json.Valid([]byte(line)) && line[0] == '{':
			value = []byte(line)
		case json.Valid([]byte(line)):
			value, _ = json.Marshal(map[string]json.RawMessage{"value": json.RawMessage(line)})
		case sse && utf8.ValidString(line):
			value, _ = json.Marshal(map[string]string{"data": line})
		default:
			return invalidResponse(fmt.Sprintf("第 %d 条逐行数据不是有效的 JSON", count+1))
		}
		if count > 0 {
			out.WriteByte(',')
		}
		out.Write(value)
		count++
		return nil
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64<<10), maxResultBytes)
	var event []string
	for scanner.Scan() {
		line := scanner.Text()
		if !sse {
			if err := emit(line); err != nil {
				return nil, err
			}
			continue
		}
		switch {
		case line == "":
			if err := emit(strings.Join(event, "\n")); err != nil {
				return nil, err
			}
			event = nil
		case strings.HasPrefix(line, "data:"):
			event = append(event, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if scanner.Err() != nil {
		return nil, invalidResponse("逐行数据中有内容过长或无法读取的行")
	}
	if err := emit(strings.Join(event, "\n")); err != nil {
		return nil, err
	}
	out.WriteByte(']')
	return out.Bytes(), nil
}

// xmlNode 是 XML 元素转换后的中间结构。
type xmlNode struct {
	name     string
	attrs    []xml.Attr
	children []*xmlNode
	text     strings.Builder
}

// xmlDocument 把 XML 转为 {根元素名: 值}。元素名与属性名使用本地名（去掉命名空间前缀）；
// 只有文本的元素转为字符串，同名子元素转为数组，属性与子元素同名时以子元素为准，
// 同时含文本与子元素或属性的元素把文本放在 value 字段。
func xmlDocument(data []byte) ([]byte, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	decoder.Strict = true
	decoder.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		if strings.EqualFold(charset, "utf-8") || strings.EqualFold(charset, "us-ascii") {
			return input, nil
		}
		return nil, invalidResponse("XML 使用了不支持的字符编码，请改用 UTF-8")
	}
	var stack []*xmlNode
	var root *xmlNode
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, invalidResponse("响应不是有效的 XML")
		}
		switch t := token.(type) {
		case xml.StartElement:
			if len(stack) >= 64 {
				return nil, invalidResponse("XML 嵌套超过 64 层")
			}
			node := &xmlNode{name: t.Name.Local, attrs: t.Attr}
			if len(stack) == 0 {
				if root != nil {
					return nil, invalidResponse("XML 有多个根元素")
				}
				root = node
			} else {
				parent := stack[len(stack)-1]
				parent.children = append(parent.children, node)
			}
			stack = append(stack, node)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].text.Write(t)
			}
		}
	}
	if root == nil {
		return nil, invalidResponse("XML 响应没有内容")
	}
	return json.Marshal(map[string]any{root.name: root.value()})
}

// value 把元素转换为 JSON 值，规则见 xmlDocument。
func (n *xmlNode) value() any {
	text := strings.TrimSpace(n.text.String())
	attrs := make([]xml.Attr, 0, len(n.attrs))
	for _, attr := range n.attrs {
		// 命名空间声明不是业务数据。
		if attr.Name.Space != "xmlns" && attr.Name.Local != "xmlns" {
			attrs = append(attrs, attr)
		}
	}
	if len(n.children) == 0 && len(attrs) == 0 {
		return text
	}
	object := map[string]any{}
	for _, attr := range attrs {
		object[attr.Name.Local] = attr.Value
	}
	order := []string{}
	groups := map[string][]any{}
	for _, child := range n.children {
		if _, seen := groups[child.name]; !seen {
			order = append(order, child.name)
		}
		groups[child.name] = append(groups[child.name], child.value())
	}
	for _, name := range order {
		if values := groups[name]; len(values) == 1 {
			object[name] = values[0]
		} else {
			object[name] = values
		}
	}
	if text != "" {
		if _, exists := object["value"]; !exists {
			object["value"] = text
		}
	}
	return object
}

// wrapSingleRecord 处理 XML 中只出现一次的重复元素：记录路径指向对象时视为只含一条记录的数组。
func wrapSingleRecord(value []byte) []byte {
	trimmed := bytes.TrimSpace(value)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		wrapped := make([]byte, 0, len(trimmed)+2)
		wrapped = append(wrapped, '[')
		wrapped = append(wrapped, trimmed...)
		return append(wrapped, ']')
	}
	return value
}

// detectXMLRecordsPath 在 XML 转换结果中按广度优先寻找第一个对象数组；
// 找不到时取第一个只含标量字段的对象（只有一条记录的情形）。
func detectXMLRecordsPath(data []byte) (string, bool) {
	type item struct {
		path  string
		value json.RawMessage
		depth int
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(data, &root) != nil || len(root) != 1 {
		return "", false
	}
	var queue []item
	for name, value := range root {
		queue = append(queue, item{name, value, 0})
	}
	single := ""
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		trimmed := bytes.TrimSpace(current.value)
		if len(trimmed) == 0 || current.depth > 8 {
			continue
		}
		if trimmed[0] == '[' {
			var members []json.RawMessage
			if json.Unmarshal(trimmed, &members) == nil && len(members) > 0 && bytes.HasPrefix(bytes.TrimSpace(members[0]), []byte("{")) {
				return current.path, true
			}
			continue
		}
		if trimmed[0] != '{' {
			continue
		}
		var object map[string]json.RawMessage
		if json.Unmarshal(trimmed, &object) != nil {
			continue
		}
		// 只含标量字段的对象视为一条记录（XML 中只出现一次的重复元素），根元素本身除外。
		if single == "" && current.depth >= 1 && scalarObject(object) {
			single = current.path
		}
		for _, name := range sortedKeys(object) {
			queue = append(queue, item{current.path + "." + name, object[name], current.depth + 1})
		}
	}
	if single != "" {
		return single, true
	}
	return "", false
}

// scalarObject 判断对象的所有成员都是字符串、数字、布尔或 null。
func scalarObject(object map[string]json.RawMessage) bool {
	if len(object) == 0 {
		return false
	}
	for _, value := range object {
		trimmed := bytes.TrimSpace(value)
		if len(trimmed) == 0 || trimmed[0] == '{' || trimmed[0] == '[' {
			return false
		}
	}
	return true
}

// sortedKeys 让 XML 记录位置识别的结果与字段顺序无关、可重复。
func sortedKeys(object map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}
