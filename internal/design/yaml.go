package design

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// 平台内以 JSON 保存与核对加工设计，YAML 只供查看与导出，因此只需要输出，不需要解析。
// 键的顺序与 JSON 相同，便于对照；字符串按需加双引号，JSON 的双引号写法在 YAML 中同样有效。

// object 是保留键顺序的 JSON 对象。
type object struct {
	keys   []string
	values map[string]any
}

// MarshalJSON 按原有的键顺序输出。
func (o *object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, key := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		name, _ := json.Marshal(key)
		value, err := json.Marshal(o.values[key])
		if err != nil {
			return nil, err
		}
		b.Write(name)
		b.WriteByte(':')
		b.Write(value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// decodeOrdered 解析 JSON 并保留对象的键顺序，数字保持原样。
func decodeOrdered(raw []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return readValue(d)
}

// readValue 读取下一个值。
func readValue(d *json.Decoder) (any, error) {
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		out := &object{values: map[string]any{}}
		for d.More() {
			name, err := d.Token()
			if err != nil {
				return nil, err
			}
			key := name.(string)
			value, err := readValue(d)
			if err != nil {
				return nil, err
			}
			if _, seen := out.values[key]; !seen {
				out.keys = append(out.keys, key)
			}
			out.values[key] = value
		}
		_, err = d.Token()
		return out, err
	case json.Delim('['):
		out := []any{}
		for d.More() {
			value, err := readValue(d)
			if err != nil {
				return nil, err
			}
			out = append(out, value)
		}
		_, err = d.Token()
		return out, err
	}
	return token, nil
}

// plainText 匹配不加引号也不会被误读的文字：以文字开头，只含文字、数字与少量符号。
var plainText = regexp.MustCompile(`^[\p{Han}A-Za-z_][\p{Han}\w（）、，。·%/.\-]*(?: [\p{Han}\w（）、，。·%/.\-]+)*$`)

// reservedWords 是 YAML 会当作布尔或空值的写法。
var reservedWords = regexp.MustCompile(`(?i)^(?:null|true|false|yes|no|on|off|y|n)$`)

// scalar 写出一个单值。
func scalar(value any) string {
	if text, ok := value.(string); ok {
		if plainText.MatchString(text) && !reservedWords.MatchString(text) {
			return text
		}
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		_ = e.Encode(text)
		return strings.TrimSpace(b.String())
	}
	raw, _ := json.Marshal(value)
	return string(raw)
}

// inline 把内容简短的单值列表写成一行，不适用时返回假。
func inline(list []any) (string, bool) {
	parts := make([]string, len(list))
	size := 0
	for i, item := range list {
		switch v := item.(type) {
		case *object, []any:
			return "", false
		case string:
			parts[i] = scalar(v)
			if strings.ContainsAny(parts[i], ",[]{}") && !strings.HasPrefix(parts[i], `"`) {
				parts[i] = fmt.Sprintf("%q", v)
			}
		default:
			parts[i] = scalar(v)
		}
		size += len(parts[i])
	}
	return "[" + strings.Join(parts, ", ") + "]", size <= 160 || len(list) < 2
}

// writeYAML 写出一个值。indent 是当前缩进；调用时光标在键或列表标记之后。
func writeYAML(b *strings.Builder, value any, indent int, inList bool) {
	pad := strings.Repeat("  ", indent)
	switch v := value.(type) {
	case *object:
		if len(v.keys) == 0 {
			b.WriteString(" {}\n")
			return
		}
		for i, key := range v.keys {
			switch {
			case i == 0 && inList:
				b.WriteByte(' ')
			case i == 0 && b.Len() > 0:
				b.WriteString("\n" + pad)
			case i > 0:
				b.WriteString(pad)
			}
			b.WriteString(scalar(key) + ":")
			writeYAML(b, v.values[key], indent+1, false)
		}
	case []any:
		if line, ok := inline(v); ok {
			b.WriteString(" " + line + "\n")
			return
		}
		b.WriteByte('\n')
		for _, item := range v {
			b.WriteString(pad + "-")
			writeYAML(b, item, indent+1, true)
		}
	default:
		b.WriteString(" " + scalar(v) + "\n")
	}
}

// YAML 把设计写成便于阅读的 YAML。
func (d *Design) YAML() (string, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	value, err := decodeOrdered(raw)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	writeYAML(&b, value, 0, false)
	return b.String(), nil
}
