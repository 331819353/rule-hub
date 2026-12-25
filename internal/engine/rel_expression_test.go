package engine

import "testing"

// TestRelScalar 用常量验证表达式语义，覆盖短路、空值、精度、中文字符、日期及非法输入。
func TestRelScalar(t *testing.T) {
	eval := func(expr string) (any, error) {
		q := dfPlan("d", dfStep("derive", "z", expr))
		out, _, err := q.Evaluate(t.Context(), map[string]Result{"d": dfResult(dfData()[:1])}, nil)
		if err != nil {
			return nil, err
		}
		return out.Rows[0][len(out.Columns)-1], nil
	}
	for expr, want := range map[string]string{
		"CASE WHEN NULL IS NULL THEN 0.1 + 0.2 ELSE 1/0 END":                                           "0.3",
		"cast('2025-01-01T08:00:00+08:00' as timestamp) = cast('2025-01-01T00:00:00Z' as timestamp)":   "true",
		"cast('2025-01-01T08:00:00.1+08:00' as timestamp) > cast('2025-01-01T00:00:00Z' as timestamp)": "true",
		"1 IN (1,1/0)": "true", "1 BETWEEN 2 AND 1/0": "false", "NULL IS UNKNOWN": "true", "least(null,42,2)": "2", "greatest(0,null,12)": "12", "replace('a','','b')": "a",
		"1 NOT IN (2,NULL)": "<nil>", "NULL OR TRUE": "true", "NULL AND FALSE": "false", "NULLIF(0,0) IS NULL": "true",
		"1 IS DISTINCT FROM NULL": "true", "1 BETWEEN 0 AND 1": "true", "'華東' LIKE '華_'": "true",
		"round(-1.255,2)": "-1.26", "floor(-1.2)": "-2", "power(2,-3)": "0.125", "abs(-0.0001)*10000": "1",
		"coalesce(NULL, 'ok', cast(1/0 as text))": "ok", "case 1 when 2 then 'a' when 1 then 'b' end": "b",
		"date_add('month',1,'2024-01-31')": "2024-02-29", "datediff('2024-03-01','2024-02-28')": "2",
		"date_trunc('quarter','2026-11-11')": "2026-10-01", "substr('華東區',2,2)": "東區",
		"length(trim(' 華東 '))": "2", "json_value('{\"a\":[1,2]}','a.1')": "2",
		"CAST('0.0003' AS DECIMAL)*10000": "3", "false OR NOT false AND true": "true",
	} {
		v, err := eval(expr)
		if err != nil || relText(v) != want {
			t.Errorf("%s: %v %v want %s", expr, v, err, want)
		}
	}
	for _, bad := range []string{"select * from t", "1; select 1", "1 + 'x'", "unknown(1)", "1 OR true", "case when true then 1 else hidden end", "1/0", "1 IN (2,1/0)", "1 BETWEEN 0 AND 1/0", "coalesce()", "not()", "()", "1 in ()", "1+", "1/*hi*/", "cast('x' as decimal)", "foo.bar"} {
		_, err := eval(bad)
		if err == nil {
			t.Error("accepted", bad)
		}
	}
}
