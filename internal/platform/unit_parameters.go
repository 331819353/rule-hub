package platform

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// unitParameter is one parameter value in effect for a unit analysis: the
// value the caller passed, or the parameter asset's default. The agent sees
// these in get_unit_context and refers to them as {param:code} in conditions,
// expressions and compute items, so rules such as "the industry named by the
// request" or "months before the analysis month" are processed against the
// actual request rather than guessed from the data.
type unitParameter struct {
	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Value       any    `json:"value"`
	// Source is "input" for a caller value and "default" for the asset default.
	Source string `json:"source"`
}

// paramRefPattern matches {param:code} and {param:code.part}.
var paramRefPattern = regexp.MustCompile(`\{param:([^{}]+)\}`)

// paramDatePattern recognizes date-like values whose year, month and day
// can be addressed as {param:code.year}, {param:code.month}, {param:code.day}.
var paramDatePattern = regexp.MustCompile(`^(\d{4})-(\d{1,2})(?:-(\d{1,2}))?`)

// paramShiftParts are the parts that shift a date-like parameter back by a
// number of months, keeping its format: {param:month.prev_month} is the
// month before (上月, 环比), {param:month.prev_year} the same period a year
// earlier (去年同期, 同比). They let a rule compare periods without the
// agent or a check doing text arithmetic on periods.
var paramShiftParts = map[string]int{"prevmonth": 1, "prevyear": 12}

// paramParts are every part a {param:code.part} reference may name.
var paramParts = map[string]bool{"year": true, "month": true, "day": true, "prevmonth": true, "prevyear": true}

// normalizeParamPart lowercases a part and drops '_' / '-', so prev_month,
// prevMonth and prev-month name the same part.
func normalizeParamPart(part string) string {
	return strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(strings.TrimSpace(part)))
}

// shiftParamDate moves the date-like text v (matched by paramDatePattern as
// m) back by months, keeping the widths of its year, month and day and
// whatever follows the date; a day past the end of the target month is
// clamped to its last day (2026-03-31 → 2026-02-28).
func shiftParamDate(v string, m []string, months int) string {
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	total := y*12 + (mo - 1) - months
	y, mo = total/12, total%12+1
	out := fmt.Sprintf("%04d-%0*d", y, len(m[2]), mo)
	if m[3] != "" {
		d, _ := strconv.Atoi(m[3])
		last := time.Date(y, time.Month(mo)+1, 0, 0, 0, 0, 0, time.UTC).Day()
		out += fmt.Sprintf("-%0*d", len(m[3]), min(d, last))
	}
	return out + v[len(m[0]):]
}

// resolveUnitParameters lists the parameters a unit configuration binds
// (unifiedParameterBindings, including context-only bindings without
// fields) with their effective values: explicit[code] when the request
// carries it, else the asset's default. Parameters without either are listed
// with a null value so the agent knows the request left them open.
func resolveUnitParameters(cfg engine.Config, assets map[string]parameterAsset, explicit map[string]any) []unitParameter {
	out := make([]unitParameter, 0, len(cfg.UnifiedParameterBindings))
	seen := map[string]bool{}
	for _, binding := range cfg.UnifiedParameterBindings {
		asset, ok := assets[binding.ParameterID]
		if !ok || seen[asset.Code] {
			continue
		}
		seen[asset.Code] = true
		p := unitParameter{Code: asset.Code, Name: asset.Name, Description: asset.Description}
		if v, ok := explicit[asset.Code]; ok && v != nil {
			p.Value, p.Source = v, "input"
		} else if len(asset.Default) > 0 {
			var v any
			decoder := json.NewDecoder(bytes.NewReader(asset.Default))
			decoder.UseNumber()
			if decoder.Decode(&v) == nil && v != nil {
				p.Value, p.Source = v, "default"
			}
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b unitParameter) int { return strings.Compare(a.Code, b.Code) })
	return out
}

// relativeNow 是换算相对日期所用的当前时间，测试中替换为固定时间。
var relativeNow = time.Now

// paramValue resolves a {param:…} reference: "code" gives the value itself,
// "code.year" / "code.month" / "code.day" the parts of a date-like value.
func paramValue(params []unitParameter, ref string) (any, error) {
	ref = strings.TrimSpace(ref)
	// 相对日期（本月、最近 30 天等）不是单元参数，每次执行时按当天换算，发布后的链路重放时同样如此。
	if date, ok, err := engine.ResolveRelativeDate(ref, relativeNow()); ok {
		return date, err
	}
	code, part, _ := strings.Cut(ref, ".")
	i := slices.IndexFunc(params, func(p unitParameter) bool { return strings.EqualFold(p.Code, code) })
	if i < 0 {
		codes := make([]string, 0, len(params))
		for _, p := range params {
			codes = append(codes, p.Code)
		}
		if len(codes) == 0 {
			return nil, fmt.Errorf("unknown parameter %q: this unit has no parameters", code)
		}
		return nil, fmt.Errorf("unknown parameter %q (available: %s)", code, strings.Join(codes, ", "))
	}
	v := params[i].Value
	if v == nil {
		return nil, fmt.Errorf("parameter %q has no value in this request", code)
	}
	if part == "" {
		return v, nil
	}
	m := paramDatePattern.FindStringSubmatch(fmt.Sprint(v))
	if m == nil {
		return nil, fmt.Errorf("parameter %q = %v is not a date; .%s is not available", code, v, part)
	}
	if months, ok := paramShiftParts[normalizeParamPart(part)]; ok {
		return shiftParamDate(fmt.Sprint(v), m, months), nil
	}
	idx := map[string]int{"year": 1, "month": 2, "day": 3}[strings.ToLower(part)]
	if idx == 0 || m[idx] == "" {
		return nil, fmt.Errorf("parameter %q has no part %q (use year, month, day, prev_month or prev_year)", code, part)
	}
	n, _ := strconv.Atoi(m[idx])
	return json.Number(strconv.Itoa(n)), nil
}

// substituteParamExpr replaces {param:…} references in an expression with
// their numeric values; a non-numeric value is an error, since expressions
// compute numbers (compare text parameters in a field condition instead).
func substituteParamExpr(expr string, params []unitParameter) (string, error) {
	var failure error
	out := paramRefPattern.ReplaceAllStringFunc(expr, func(m string) string {
		ref := paramRefPattern.FindStringSubmatch(m)[1]
		v, err := paramValue(params, ref)
		if err != nil {
			failure = err
			return m
		}
		r, ok := parseMCPRat(v)
		if !ok {
			failure = fmt.Errorf("parameter %s = %v is not a number; compare it in a field condition (value \"{param:%s}\") instead", ref, v, ref)
			return m
		}
		return "(" + r.FloatString(ratDecimals(r)) + ")"
	})
	return out, failure
}

// ratDecimals is the fewest decimals that print r exactly (parameter values
// are decimals, so a small count always suffices; 30 is a safety cap).
func ratDecimals(r *big.Rat) int {
	for n := 0; n < 30; n++ {
		if back, ok := new(big.Rat).SetString(r.FloatString(n)); ok && back.Cmp(r) == 0 {
			return n
		}
	}
	return 30
}

// substituteParamValue replaces {param:…} in a condition value: a value that
// is exactly one reference takes the parameter's value as is (a list for
// "in"), text with embedded references gets them spliced in, and lists are
// substituted element by element.
func substituteParamValue(v any, params []unitParameter) (any, error) {
	switch x := v.(type) {
	case string:
		if m := paramRefPattern.FindStringSubmatch(x); m != nil && m[0] == strings.TrimSpace(x) {
			return paramValue(params, m[1])
		}
		var failure error
		out := paramRefPattern.ReplaceAllStringFunc(x, func(m string) string {
			val, err := paramValue(params, paramRefPattern.FindStringSubmatch(m)[1])
			if err != nil {
				failure = err
				return m
			}
			return fmt.Sprint(val)
		})
		return out, failure
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			sub, err := substituteParamValue(item, params)
			if err != nil {
				return nil, err
			}
			out[i] = sub
		}
		return out, nil
	}
	return v, nil
}

// substituteParamConditions applies parameters to a list of conditions.
func substituteParamConditions(conds []mcpDatasetFilter, params []unitParameter) error {
	for i := range conds {
		if conds[i].Expr != "" {
			expr, err := substituteParamExpr(conds[i].Expr, params)
			if err != nil {
				return err
			}
			conds[i].Expr = expr
		}
		v, err := substituteParamValue(conds[i].Value, params)
		if err != nil {
			return err
		}
		conds[i].Value = v
	}
	return nil
}

// substituteParamSteps applies parameters to every condition, expression and
// case value of a processing run before it runs.
func substituteParamSteps(steps []mcpProcessStep, params []unitParameter) error {
	for i := range steps {
		s := &steps[i]
		if err := substituteParamConditions(s.Conditions, params); err != nil {
			return fmt.Errorf("step %d: %w", i+1, err)
		}
		if s.Expr != "" {
			expr, err := substituteParamExpr(s.Expr, params)
			if err != nil {
				return fmt.Errorf("step %d: %w", i+1, err)
			}
			s.Expr = expr
		}
		for j := range s.Cases {
			if err := substituteParamConditions(s.Cases[j].When, params); err != nil {
				return fmt.Errorf("step %d case %d: %w", i+1, j+1, err)
			}
			// A case value "{param:x}" yields the parameter value; "{字段}"
			// field copies are left alone.
			if str, ok := s.Cases[j].Value.(string); ok && paramRefPattern.MatchString(str) {
				v, err := substituteParamValue(str, params)
				if err != nil {
					return fmt.Errorf("step %d case %d: %w", i+1, j+1, err)
				}
				s.Cases[j].Value = v
			}
		}
		// 默认取值与各分支写法相同，同样可以引用参数。
		if str, ok := s.Default.(string); ok && paramRefPattern.MatchString(str) {
			v, err := substituteParamValue(str, params)
			if err != nil {
				return fmt.Errorf("step %d default: %w", i+1, err)
			}
			s.Default = v
		}
		for name, value := range s.Args {
			if str, ok := value.(string); ok && paramRefPattern.MatchString(str) {
				v, err := substituteParamValue(str, params)
				if err != nil {
					return fmt.Errorf("step %d 参数 %s: %w", i+1, name, err)
				}
				s.Args[name] = v
			}
		}
	}
	return nil
}

// addParamsToLedger registers parameter values (and the parts of dates) as
// legitimate sources of conclusion numbers.
func addParamsToLedger(l *numberLedger, params []unitParameter) {
	for _, p := range params {
		if p.Value == nil {
			continue
		}
		label := fmt.Sprintf("参数 %s（%s）", p.Code, p.Name)
		if r, ok := parseMCPRat(p.Value); ok {
			l.add(r, ledgerContext, label)
			continue
		}
		if m := paramDatePattern.FindStringSubmatch(fmt.Sprint(p.Value)); m != nil {
			for i, part := range []string{"年", "月", "日"} {
				if n, err := strconv.Atoi(m[i+1]); err == nil {
					l.add(big.NewRat(int64(n), 1), ledgerContext, label+part)
				}
			}
		}
	}
}
