package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/datafusion"
)

// metricPlan 按已冻结的拓扑把公共节点编译成临时表，所有指标只上传一次授权输入。
// p 为期间，k0…为原始维度，v 为最简分数，a/b 与 na/nb 为两侧证据及其笔数。
type metricPlan struct {
	run      *OperatorRun
	build    datafusion.Builder
	plan     datafusion.Plan
	writes   []func(io.Writer) error
	names    map[*rowStore]string
	nodes    map[string]metricTable
	failures []error
	counts   map[int]string
	roots    []int
}

// metricTable 标记内部表名、维度数和来源列映射。所有 SQL 标识符由编译器生成。
type metricTable struct {
	name  string
	width int
	src   *metricInput
}

// input 为授权输入分配序号，以字符串保留原始键、空值和数值精度。
func (p *metricPlan) input(f *rowStore, width int) string {
	if name := p.names[f]; name != "" {
		return name
	}
	name := fmt.Sprintf("t%d", len(p.writes))
	p.names[f] = name
	p.plan.Tables = append(p.plan.Tables, name)
	in := dfInput{cols: make([]RelColumn, width), digits: make([]dfDigits, width)}
	for i := range in.cols {
		in.cols[i].Type = "string"
	}
	p.writes = append(p.writes, func(w io.Writer) error { return dfWrite(w, f, in) })
	return name
}

// store 同一节点仅执行一次，返回的真实行数用于执行跟踪。
func (p *metricPlan) store(id, query string, width int) metricTable {
	name, at := p.build.Store(1, p.run.metric.res.limits.Rows, query)
	if id != "" {
		p.counts[at] = id
	}
	return metricTable{name: name, width: width}
}

// guard 在交付前检查整张表，防止后续过滤掩盖无效数据。
func (p *metricPlan) guard(condition, message string) {
	p.failures = append(p.failures, errors.New(message))
	p.build.Stage(datafusion.Stage{Kind: "error", SQL: []string{fmt.Sprintf("SELECT CASE WHEN %s THEN %d END", condition, len(p.failures))}})
}

// field 将业务名转为当前投影的内部列号，禁止将字段名直接拼入 SQL。
func (s *metricInput) field(id string) string { return "c" + strconv.Itoa(slices.Index(s.fields, id)) }

// metricCompare 只允许已登记的比较符。数值比较按连分数键，文本按原始字节。
func metricCompare(left, op, right string, numeric bool) (string, error) {
	sign := map[string]string{"eq": "=", "ne": "<>", "lt": "<", "lte": "<=", "gt": ">", "gte": ">="}[op]
	if sign == "" {
		return "", errors.New("判断条件无效")
	}
	if numeric {
		n := decimalOperand(right)
		if n == nil {
			return "", errors.New("筛选条件不是有效数值")
		}
		return "rh_key(" + left + ") " + sign + " rh_key(" + dfText(n.RatString()) + ")", nil
	}
	return left + " " + sign + " " + dfText(right), nil
}

// predicate 依据字段契约翻译指标筛选条件。
func (s *metricInput) predicate(w Predicate) (string, error) {
	return metricCompare(s.field(w.Field), w.Op, w.Value, relNumber(s.kinds[w.Field]))
}

// batch 把投影后的过滤及派生写进计划，复用同一授权扫描。纯下推的输入不另读明细。
func (p *metricPlan) batch(n OperatorNode) (metricTable, error) {
	src := p.run.sources[n.Dataset]
	if src == nil || src.rows == nil {
		return metricTable{}, nil
	}
	if n.Op == "scan" {
		return metricTable{name: p.input(src.rows, len(src.fields)), src: src}, nil
	}
	prev := p.nodes[n.Parents[0]]
	switch n.Op {
	case "project":
		return prev, nil
	case "filter":
		var cond []string
		for _, w := range n.Where {
			test, e := src.predicate(w)
			if e != nil {
				return prev, e
			}
			cond = append(cond, test)
		}
		t := p.store(n.ID, "SELECT * FROM "+prev.name+" WHERE "+strings.Join(cond, " AND "), 0)
		t.src = src
		return t, nil
	case "derive":
		v, e := src.derived(*n.Input)
		if e != nil {
			return prev, e
		}
		t := p.store(n.ID, "SELECT *, "+v+" AS derived FROM "+prev.name, 0)
		t.src = src
		return t, nil
	}
	return prev, errors.New("未知指标输入节点")
}

// derived 在独立列上计算派生，避免改变同名筛选和分组字段。
func (s *metricInput) derived(in MeasureInput) (string, error) {
	if in.Field == "" {
		return "'1'", nil
	}
	v := s.field(in.Field)
	d := in.Derive
	if d == nil {
		return v, nil
	}
	switch d.Op {
	case "coalesce":
		return "COALESCE(" + v + "," + dfText(d.Value) + ")", nil
	case "case":
		if d.When == nil {
			return "", errors.New("缺少派生条件")
		}
		cond, err := s.predicate(*d.When)
		if err != nil {
			return "", err
		}
		return "CASE WHEN " + cond + " THEN " + dfText(d.Value) + " ELSE " + v + " END", nil
	case "cast":
		return dfScalar("cast_decimal", v), nil
	}
	return "", errors.New("未知数值投影")
}

// metricKeys 生成同构维度列表，期间列恒存在，无期间时用空文本。
func metricKeys(width int, prefix string) string {
	s := prefix + "p"
	for i := range width {
		s += fmt.Sprintf(", %sk%d", prefix, i)
	}
	return s
}

// metricOn 按期间和左侧维度前缀对齐。右侧宽度由已审核的关联粒度决定。
func metricOn(width int, period string) string {
	s := "r.p = " + period
	for i := range width {
		s += fmt.Sprintf(" AND l.k%d = r.k%d", i, i)
	}
	return s
}

// rollups 核对已下推分组的契约。平均值的总和与行数交给 DataFusion 做除法。
func (p *metricPlan) rollups(in MeasureInput, rows []Rollup) (metricTable, error) {
	if len(rows) > MaxOperatorGroups {
		return metricTable{}, errors.New("下推分组超过预算")
	}
	width := len(in.By)
	f := p.run.metric.table(nil)
	for _, row := range rows {
		n := decimalOperand(row.Value)
		if n == nil || len(row.Keys) != width || (in.Month == "") != (row.Month == "") || row.Count < 0 || row.Count == 0 && ((in.Op != "count" && in.Op != "distinct") || n.Sign() != 0) || in.Op == "unique" && row.Count != 1 {
			return metricTable{}, errors.New("下推结果不完整或关联键重复")
		}
		cells := []any{row.Month, n.RatString(), strconv.Itoa(row.Count)}
		for _, k := range row.Keys {
			cells = append(cells, k)
		}
		if err := f.add(cells); err != nil {
			return metricTable{}, err
		}
	}
	v := "c1"
	if in.Op == "avg" {
		v = dfScalar("/", "c1", "c2")
	}
	text := "SELECT c0 AS p, " + v + " AS v, CAST(c2 AS BIGINT) AS na"
	for i := range width {
		text += fmt.Sprintf(", c%d AS k%d", i+3, i)
	}
	t := p.store("", text+" FROM "+p.input(f, 3+width), width)
	p.guard("EXISTS (SELECT 1 FROM "+t.name+" GROUP BY "+metricKeys(width, "")+" HAVING COUNT(*)>1)", "下推结果不完整或关联键重复")
	p.run.Stats.SQLBlocks++
	return t, nil
}

// aggregate 过滤后按真实业务键分组。明细与下推同时存在时，在执行服务中逐组核验证据笔数和数值。
func (p *metricPlan) aggregate(ctx context.Context, n OperatorNode, totals map[string][]Rollup) (metricTable, error) {
	in := *n.Input
	width := len(in.By)
	var db metricTable
	if rows, ok := totals[in.InputKey()]; ok {
		var err error
		db, err = p.rollups(in, rows)
		if err != nil {
			return db, err
		}
		if !p.run.read[in.ScanKey()] {
			p.counts[p.stageOf(db.name)] = n.ID
			return db, nil
		}
	}
	src := p.nodes[n.Parents[0]]
	if in.Relation != nil {
		raw, err := p.run.relationInput(ctx, n)
		if err != nil {
			return src, err
		}
		src = metricTable{name: p.input(raw.rows, len(raw.fields)), src: raw}
		p.run.Trace[n.ID].Input = raw.rows.n
		if len(in.Where) > 0 {
			var cond []string
			for _, w := range in.Where {
				test, e := raw.predicate(w)
				if e != nil {
					return src, e
				}
				cond = append(cond, test)
			}
			src.name = "(SELECT * FROM " + src.name + " WHERE " + strings.Join(cond, " AND ") + ")"
		}
	}
	if src.src == nil || src.name == "" {
		return src, errors.New("缺少完整的授权数据集")
	}
	v, e := src.src.derived(in)
	if e != nil {
		return src, e
	}
	if in.Derive != nil && in.Relation == nil {
		v = "derived"
	}
	period := "''"
	if in.Month != "" {
		raw := src.src.field(in.Month)
		period = "CASE WHEN length(" + raw + ")>=10 THEN left(" + raw + ",7) ELSE " + raw + " END"
	}
	projection := period + " AS p, " + v + " AS raw"
	var nulls []string
	for i, id := range in.By {
		projection += fmt.Sprintf(", %s AS k%d", src.src.field(id), i)
		nulls = append(nulls, fmt.Sprintf("k%d IS NULL", i))
	}
	base := "(SELECT " + projection + " FROM " + src.name + ") base"
	if len(nulls) > 0 {
		p.guard("EXISTS (SELECT 1 FROM "+base+" WHERE "+strings.Join(nulls, " OR ")+")", "关联键缺失")
	}
	if in.Month != "" {
		p.guard("EXISTS (SELECT 1 FROM "+base+" WHERE p IS NULL OR NOT regexp_like(p, '^[0-9]{4}-(0[1-9]|1[0-2])$'))", "期间字段须为年月或日期")
	}
	var value string
	switch in.Op {
	case "count":
		value = dfString("COUNT(raw)")
	case "distinct":
		value = dfString("COUNT(DISTINCT raw)")
	case "sum", "avg", "min", "max", "unique":
		p.guard("EXISTS (SELECT 1 FROM "+base+" WHERE raw IS NULL)", "必要数值缺失")
		if in.Op == "unique" {
			value = "rh_ratio(MIN(raw),'1')"
		} else {
			value = "rh_stat(" + dfText(in.Op) + ",array_agg(raw))"
			// 普通十进制列使用窄定点数原生聚合。无法在 76 位中表达的分数保持原始写法交给精确聚合函数。
			if in.Derive == nil {
				idx := slices.Index(src.src.fields, in.Field)
				if idx < 0 {
					return src, errors.New("缺少必要的指标字段")
				}
				gauge := datafusion.Gauge{}
				finite := true
				err := src.src.rows.scan(0, src.src.rows.n, func(_ int, cells []any) error {
					if cells[idx] != nil && finite {
						x := decimalOperand(cells[idx].(string))
						finite = x != nil && gauge.Add(x)
					}
					return nil
				})
				if err != nil {
					return src, err
				}
				digits := gauge.Digits()
				digits.I += len(strconv.Itoa(src.src.rows.n + 1))
				if finite && digits.Fits() {
					op := in.Op
					den := "'1'"
					if op == "avg" {
						op = "sum"
						den = dfString("COUNT(raw)")
					}
					value = "rh_ratio(" + dfString(strings.ToUpper(op)+"("+dfCast("raw", digits)+")") + "," + den + ")"
				}
			}
		}
	default:
		return src, errors.New("未知聚合方式")
	}
	keys := metricKeys(width, "")
	t := p.store(n.ID, "SELECT "+keys+", COUNT(raw) AS na, "+value+" AS v FROM "+base+" GROUP BY "+keys, width)
	if in.Op == "unique" {
		p.guard("EXISTS (SELECT 1 FROM "+t.name+" WHERE na<>1)", "一对一关联出现重复键")
	}
	if db.name != "" {
		p.guard("EXISTS (SELECT 1 FROM "+t.name+" l FULL JOIN "+db.name+" r ON "+metricOn(width, "l.p")+" WHERE l.v IS DISTINCT FROM r.v OR l.na IS DISTINCT FROM r.na)", "下推与 DataFusion 数值或证据笔数不一致")
	}
	return t, nil
}

// stageOf 只为已登记的临时表查找计量位置。
func (p *metricPlan) stageOf(name string) int {
	return slices.IndexFunc(p.build.Stages, func(s datafusion.Stage) bool { return s.Name == name })
}

// shiftedMonth 在自然月上移动，与是否存在上一条记录无关。
func shiftedMonth(period string, delta int) string {
	return "left(" + dfScalar("date_add", "'month'", dfText(strconv.Itoa(delta)), period) + ",7)"
}

// formula 对齐两个汇总或自然月，分母为零与缺行在后续步骤之前阻断。
func (p *metricPlan) formula(n OperatorNode) (metricTable, error) {
	m := n.Calc
	l := p.nodes[n.Parents[0]]
	width := l.width
	var r metricTable
	if len(n.Parents) > 1 {
		r = p.nodes[n.Parents[1]]
	}
	keys := metricKeys(width, "l.")
	from := l.name + " l"
	v, a, b, nb, side := "l.v", "l.v", "CAST(NULL AS VARCHAR)", "CAST(NULL AS BIGINT)", "0"
	union := m.Formula == "union" || m.Formula == "unionAll"
	if union {
		if width != r.width {
			return l, errors.New("集合输入粒度不一致")
		}
		from = "(SELECT *, 1 AS origin FROM " + l.name + " UNION ALL SELECT *, 2 AS origin FROM " + r.name + ") l"
		side = "l.origin"
	} else if m.Formula != "value" {
		period := "l.p"
		if m.Formula == "mom" || m.Formula == "yoy" {
			r = l
			delta := -1
			if m.Formula == "yoy" {
				delta = -12
			}
			period = shiftedMonth("l.p", delta)
			latest := "(SELECT max(p) FROM " + l.name + ")"
			p.guard("EXISTS (SELECT 1 FROM "+l.name+" l LEFT ANTI JOIN "+l.name+" r ON "+metricOn(width, latest)+")", "有对象缺少当期数据")
			from = "(SELECT * FROM " + l.name + " WHERE p=" + latest + ") l"
		} else {
			if r.name == "" || m.Join == "" && r.width != width || m.Join == "manyToOne" && r.width >= width {
				return l, errors.New("关联键粒度无效")
			}
			if m.Join == "" {
				p.guard("(SELECT COUNT(*) FROM "+l.name+")<>(SELECT COUNT(*) FROM "+r.name+")", "关联两侧对象不一致")
			}
		}
		from += " LEFT JOIN " + r.name + " r ON " + metricOn(r.width, period)
		b, nb = "r.v", "r.na"
		p.guard("EXISTS (SELECT 1 FROM "+from+" WHERE r.v IS NULL)", "必要关联行或基期缺失")
		switch m.Formula {
		case "sum":
			v = dfScalar("+", a, b)
		case "difference":
			v = dfScalar("-", a, b)
		case "mom", "yoy", "ratio", "percent", "profitPercent":
			v = dfScalar("/", a, b)
			if m.Formula == "mom" || m.Formula == "yoy" {
				v = dfScalar("/", dfScalar("-", a, b), dfScalar("abs", b))
			}
			if m.Formula == "profitPercent" {
				v = "CASE WHEN starts_with(r.v,'-') THEN " + dfScalar("-", "'2'", v) + " ELSE " + v + " END"
			}
			if m.Formula != "ratio" {
				v = dfScalar("*", v, "'100'")
			}
		default:
			return l, errors.New("公式不受支持")
		}
	}
	if m.Scale != "" {
		if decimalOperand(m.Scale) == nil {
			return l, errors.New("无效倍率")
		}
		v = dfScalar("*", v, dfText(m.Scale))
	}
	order := keys + ", " + side
	if !union {
		order = keys
	}
	query := "SELECT " + keys + ", " + v + " AS v," + a + " AS a," + b + " AS b,l.na," + nb + " AS nb," + side + " AS side, 0 AS pos, '' AS note, '' AS tone, ROW_NUMBER() OVER (ORDER BY " + order + ") AS seq FROM " + from
	if m.Formula == "union" {
		query = metricDistinctSQL("("+query+")", width)
	}
	t := p.store(n.ID, query, width)
	p.guard("NOT EXISTS (SELECT 1 FROM "+t.name+")", "没有可核对的记录")
	p.guard("EXISTS (SELECT 1 FROM "+t.name+" WHERE v IS NULL)", "分母为零，无法判断")
	return t, nil
}

// metricDistinctSQL 按键和精确值去重，同一值来自两侧时保留两个来源的证据。
func metricDistinctSQL(name string, width int) string {
	keys := metricKeys(width, "")
	partition := "PARTITION BY " + keys + ",v"
	return "SELECT " + keys + ",v,a,na,CASE WHEN both_sides THEN other_a ELSE b END AS b,CASE WHEN both_sides THEN other_n ELSE nb END AS nb,CASE WHEN both_sides THEN 3 ELSE side END AS side,pos,note,tone,original AS seq FROM (SELECT *, MIN(side) OVER (" + partition + ") <> MAX(side) OVER (" + partition + ") AS both_sides, FIRST_VALUE(a) OVER (" + partition + " ORDER BY side DESC) AS other_a, FIRST_VALUE(na) OVER (" + partition + " ORDER BY side DESC) AS other_n, ROW_NUMBER() OVER (" + partition + " ORDER BY side,seq) AS rn, MIN(seq) OVER (" + partition + ") AS original FROM " + name + ") WHERE rn=1"
}

// result 按 YAML 允许的步骤逐层编译，排名只比较数值，展示和分页另加稳定键。
func (p *metricPlan) result(prev metricTable, s OperatorStep, id string, precision int) (metricTable, error) {
	width := prev.width
	keys := metricKeys(width, "")
	table := prev.name
	query := "SELECT * FROM " + table
	test := "v"
	if p.run.displayBeforeDecision {
		test = dfScalar("display_round", "v", dfText(strconv.Itoa(precision)))
	}
	switch s.Op {
	case "custom":
		if s.Custom == nil {
			return prev, errors.New("缺少自定义算子版本")
		}
		if s.Custom.Version == 0 {
			p.guard("NOT EXISTS (SELECT 1 FROM "+table+")", "没有记录进入自定义算子，请调整试算范围后核对")
		}
		for i, step := range s.Custom.Steps {
			var err error
			next := ""
			if i+1 == len(s.Custom.Steps) {
				next = id
			}
			prev, err = p.result(prev, step, next, precision)
			if err != nil {
				return prev, err
			}
		}
		return prev, nil
	case "latest":
		query += " WHERE p=(SELECT MAX(p) FROM " + table + ")"
	case "threshold", "having":
		cond, err := metricCompare(test, s.Compare, s.Value, true)
		if err != nil {
			return prev, err
		}
		if s.Op == "having" {
			query += " WHERE " + cond
		} else {
			query = "SELECT " + keys + ",v,a,b,na,nb,side,pos,seq,CASE WHEN " + cond + " THEN " + dfText(s.Notice) + " ELSE note END AS note,CASE WHEN " + cond + " THEN " + dfText(s.Tone) + " ELSE tone END AS tone FROM " + table
		}
	case "compute":
		expr, err := parseExpression(s.Expression)
		if err != nil {
			return prev, err
		}
		query = "SELECT " + keys + ", " + expr + " AS v,a,b,na,nb,side,0 AS pos,'' AS note,'' AS tone,seq FROM " + table
	case "sort", "rank", "denseRank", "rowNumber":
		dir := " DESC"
		if s.Order == "asc" {
			dir = " ASC"
		}
		by := "rh_key(" + test + ")" + dir
		stable := by + ", " + keys + ",side,seq"
		pos := "0"
		if s.Op != "sort" {
			fn := map[string]string{"rank": "RANK", "denseRank": "DENSE_RANK", "rowNumber": "ROW_NUMBER"}[s.Op]
			if s.Op == "rowNumber" {
				by = stable
			}
			pos = fn + "() OVER (PARTITION BY p ORDER BY " + by + ")"
		}
		query = "SELECT " + keys + ",v,a,b,na,nb,side,note,tone," + pos + " AS pos, ROW_NUMBER() OVER (ORDER BY p," + stable + ") AS seq FROM " + table
	case "offset", "limit":
		window := "PARTITION BY p ORDER BY seq"
		n := strconv.Itoa(s.N)
		extra, cond := "", "rn > "+n
		if s.Op == "limit" {
			cond = "rn <= " + n
			if s.Ties {
				extra = ", NTH_VALUE(v," + n + ") OVER (" + window + " ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING) AS cut"
				cond += " OR v=cut"
			}
		}
		query = "SELECT " + keys + ",v,a,b,na,nb,side,note,tone,pos,seq FROM (SELECT *, ROW_NUMBER() OVER (" + window + ") AS rn" + extra + " FROM " + table + ") WHERE " + cond
	case "distinct":
		query = metricDistinctSQL(table, width)
	case "lag", "lead":
		delta := s.N
		if s.Op == "lag" {
			delta = -delta
		}
		p.guard("EXISTS (SELECT 1 FROM "+table+" GROUP BY "+keys+" HAVING count(*)>1 OR p='')", "月份窗口含重复键或缺少期间")
		target := shiftedMonth("l.p", delta)
		query = "SELECT " + metricKeys(width, "l.") + ",r.v,r.a,r.b,r.na,r.nb,r.side,0 AS pos,'' AS note,'' AS tone, ROW_NUMBER() OVER (ORDER BY " + metricKeys(width, "l.") + ") AS seq FROM " + table + " l LEFT JOIN " + table + " r ON " + metricOn(width, target) + " WHERE " + target + " BETWEEN (SELECT MIN(p) FROM " + table + ") AND (SELECT MAX(p) FROM " + table + ")"
	default:
		return prev, errors.New("未知结果算子")
	}
	t := p.store(id, query, width)
	if s.Op == "compute" {
		p.guard("EXISTS (SELECT 1 FROM "+t.name+" WHERE v IS NULL)", "自定义公式的分母为零")
	}
	if s.Op == "lag" || s.Op == "lead" {
		p.guard("EXISTS (SELECT 1 FROM "+t.name+" WHERE v IS NULL)", "窗口内缺少必要月份")
		p.guard("EXISTS (SELECT 1 FROM "+table+") AND NOT EXISTS (SELECT 1 FROM "+t.name+")", "没有完整的月份窗口")
	}
	return t, nil
}

// compile 编译共享的指标节点。上游结构和入口已通过 BuildOperatorGraph 检查。
func (p *metricPlan) compile(ctx context.Context, totals map[string][]Rollup) error {
	r := p.run
	precision := map[string]int{}
	for _, n := range r.graph.Nodes {
		if err := ctx.Err(); err != nil {
			return err
		}
		var t metricTable
		var err error
		switch operatorRegistry[n.Op].stage {
		case "read", "batch":
			t, err = p.batch(n)
		case "detail":
			r.details[n.ID], err = r.detailRows(ctx, n)
			if err == nil {
				r.Trace[n.ID].Output = r.details[n.ID].Total
			}
		case "aggregate":
			t, err = p.aggregate(ctx, n, totals)
		case "formula":
			precision[n.ID] = n.Calc.Precision
			t, err = p.formula(n)
		case "result":
			precision[n.ID] = precision[n.Parents[0]]
			t, err = p.result(p.nodes[n.Parents[0]], *n.Step, n.ID, precision[n.ID])
		default:
			return errors.New("未知图节点")
		}
		if err != nil {
			return fmt.Errorf("算子 %s（%s）%w", n.Op, n.ID[:8], err)
		}
		p.nodes[n.ID] = t
	}
	for i, id := range r.graph.Roots {
		if r.measures[i].Detail() {
			continue
		}
		t := p.nodes[id]
		fields := strings.Split(metricKeys(t.width, "")+", v, a, b, na, nb, side, pos, note, tone", ", ")
		for j, f := range fields {
			fields[j] = fmt.Sprintf("CAST(%s AS VARCHAR) AS c%d", f, j)
		}
		p.roots = append(p.roots, i)
		p.plan.Extra = append(p.plan.Extra, "SELECT "+strings.Join(fields, ", ")+" FROM "+t.name+" ORDER BY seq LIMIT "+strconv.Itoa(MaxOperatorGroups+1))
	}
	p.plan.Stages = p.build.Stages
	if len(p.roots) > 0 {
		last := len(p.roots) - 1
		p.plan.SQL = p.plan.Extra[last]
		p.plan.Extra = p.plan.Extra[:last]
	}
	return p.build.Check(append(slices.Clone(p.plan.Extra), p.plan.SQL)...)
}

// 交付错误由客户端识别，协议截断或执行异常仍由传输层归类。
var errMetricRows = errors.New("必要指标超过展示预算，请缩小查询范围")
var errMetricPrecision = errors.New("结果超出数值精度预算")

// read 还原已完成的指标，Go 只做展示格式化和协议检查，超过展示预算整批拒绝。
func (p *metricPlan) read(i int, reader io.Reader, values *[]MeasureValue) error {
	metric := p.roots[i]
	precision := p.run.measures[metric].Precision
	if precision < 0 || precision > 8 {
		return errors.New("展示精度无效")
	}
	width := p.nodes[p.run.graph.Roots[metric]].width
	t := dfTable{cols: make([]dfColumn, width+10)}
	for j := range t.cols {
		t.cols[j].Type = "string"
	}
	_, _, err := dfRead(reader, t, func(row []any) error {
		if len(*values) >= MaxOperatorGroups {
			return errMetricRows
		}
		text := func(j int) string { x, _ := row[j].(string); return x }
		v := MeasureValue{Metric: metric, Period: text(0)}
		for j := range width {
			v.Object = append(v.Object, text(j+1))
		}
		at := width + 1
		v.Exact = text(at)
		exact, ok := new(big.Rat).SetString(v.Exact)
		if !ok {
			return errDataFusionResult
		}
		v.Value = exact.FloatString(precision)
		if decimalOperand(v.Value) == nil {
			return errMetricPrecision
		}
		for j := range 2 {
			if j == 1 && row[at+2] == nil {
				break
			}
			count, e := strconv.Atoi(text(at + 3 + j))
			if e != nil || count < 0 {
				return errDataFusionResult
			}
			v.Rows = append(v.Rows, count)
			v.Components = append(v.Components, text(at+1+j))
		}
		var e error
		if v.Side, e = strconv.Atoi(text(at + 5)); e != nil {
			return errDataFusionResult
		}
		if v.Rank, e = strconv.Atoi(text(at + 6)); e != nil {
			return errDataFusionResult
		}
		v.Notice, v.Tone = text(at+7), text(at+8)
		*values = append(*values, v)
		return nil
	})
	return err
}

// Finish 在所有授权输入完整到达后一次提交指标图，保留同一图中的独立明细输出。
func (r *OperatorRun) Finish(ctx context.Context, totals map[string][]Rollup) (values []MeasureValue, err error) {
	if r.failed != nil {
		return nil, r.failed
	}
	r.failed = errors.New("该执行已结束")
	defer r.Close()
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if r.metric == nil {
		r.metric = newSpillScope(ctx)
	}
	r.metric.ctx = ctx
	o := dataFusionOptions(ctx)
	p := metricPlan{run: r, plan: datafusion.Plan{Version: 3}, names: map[*rowStore]string{}, nodes: map[string]metricTable{}, counts: map[int]string{}}
	if err = p.compile(ctx, totals); err != nil {
		return nil, err
	}
	if len(p.roots) > 0 {
		start := time.Now()
		report := DataFusionReport{Engine: "datafusion", Steps: len(r.graph.Nodes), Stages: len(p.plan.Stages), Rows: r.Stats.Rows}
		var resultErr error
		err = datafusion.Execute(ctx, o, p.plan, p.writes, &report, func(reply datafusion.Reply) (func(int, io.Reader) error, error) {
			if reply.Step < 0 {
				return nil, errors.New("中间结果超过任务行数预算")
			}
			if reply.Step > len(p.failures) {
				return nil, errDataFusionResult
			}
			if reply.Step > 0 {
				return nil, p.failures[reply.Step-1]
			}
			if len(reply.Rows) != len(p.plan.Stages) {
				return nil, errDataFusionResult
			}
			for at, id := range p.counts {
				if json.Unmarshal(reply.Rows[at], &r.Trace[id].Output) != nil {
					return nil, errDataFusionResult
				}
			}
			return func(i int, input io.Reader) error {
				readErr := p.read(i, input, &values)
				if errors.Is(readErr, errMetricRows) || errors.Is(readErr, errMetricPrecision) {
					resultErr = readErr
					return datafusion.ErrStop
				}
				return readErr
			}, nil
		})
		if err == nil {
			err = resultErr
		}
		report.DataFusionMillis = time.Since(start).Milliseconds()
		if err != nil {
			report.Reason = "指标执行失败"
			if strings.HasPrefix(err.Error(), "DataFusion") {
				report.Reason = err.Error()
			}
		}
		if o.Observe != nil {
			o.Observe(report)
		}
		if err != nil {
			return nil, err
		}
		for _, node := range r.graph.Nodes {
			trace := r.Trace[node.ID]
			if node.Op == "scan" || node.Op == "project" || node.Op == "relRows" {
				continue
			}
			trace.Engine = "datafusion"
			trace.StartedAt = start.UnixMilli()
			trace.FinishedAt = time.Now().UnixMilli()
			if node.Op != "relAggregate" {
				for _, id := range node.Parents {
					trace.Input += r.Trace[id].Output
				}
			}
			if operatorRegistry[node.Op].stage == "aggregate" {
				r.Stats.Groups += trace.Output
			}
		}
	}
	for i, id := range r.graph.Roots {
		if t := r.details[id]; t != nil {
			x := *t
			x.Metric = i
			r.tables = append(r.tables, x)
		}
	}
	r.Stats.Nodes = len(r.Trace)
	return values, nil
}
