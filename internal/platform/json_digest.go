package platform

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// PostgreSQL JSONB changes object-key order and can expand exponent notation.
// Normalize both before hashing published or retried JSON, preserving integers
// larger than the float64 exact range.
func jsonDigest(raw json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return fingerprint(raw)
	}
	return fingerprint(normalizeJSONNumbers(value))
}

func normalizeJSONNumbers(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			v[key] = normalizeJSONNumbers(item)
		}
	case []any:
		for i, item := range v {
			v[i] = normalizeJSONNumbers(item)
		}
	case json.Number:
		coefficient, expText, hasExp := strings.Cut(strings.ToLower(v.String()), "e")
		var exponent int64
		if hasExp {
			var err error
			exponent, err = strconv.ParseInt(expText, 10, 32)
			if err != nil {
				return v
			} // Beyond the range storable in JSONB.
		}
		unsigned, negative := strings.CutPrefix(coefficient, "-")
		whole, fraction, _ := strings.Cut(unsigned, ".")
		digits := strings.TrimLeft(whole+fraction, "0")
		if digits == "" {
			return json.Number("0")
		}
		significant := strings.TrimRight(digits, "0")
		exponent += int64(len(digits) - len(significant) - len(fraction))
		if negative {
			significant = "-" + significant
		}
		if exponent != 0 {
			significant += "e" + strconv.FormatInt(exponent, 10)
		}
		return json.Number(significant)
	}
	return value
}

func jsonFingerprint(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return jsonDigest(raw)
}
