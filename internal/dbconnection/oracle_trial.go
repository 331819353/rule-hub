package dbconnection

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// OraclePilotBinding 只允许使用已登记的结果表及本次请求获准的完整字段集。
// 试点不支持组织过滤或字段脱敏，平台须先拒绝部分授权请求。
type OraclePilotBinding struct {
	Table    engine.Table
	Relation ResultTable
}

// OraclePilotTables 返回受控模板的逻辑和物理映射。调用方不能传入任意表或追加条件。
func OraclePilotTables(profile string) map[string]string {
	switch profile {
	case "retail":
		return map[string]string{"sales": "RULEHUB_V3_RT_STORE_SALES", "targets": "RULEHUB_V3_RT_STORE_TARGET"}
	case "domestic", "overseas":
		suffix := strings.ToUpper(profile)
		return map[string]string{"revenue": "RULEHUB_V3_SB_REV_" + suffix, "profit": "RULEHUB_V3_SB_PROFIT_" + suffix, "trend": "RULEHUB_V3_SB_PROFIT_TREND_" + suffix}
	}
	return nil
}

// TrialRow 将同一查询块中同一业务对象的事实保持在一起，供固定模板直接展示。
type TrialRow struct {
	Name  string                `json:"name"`
	Facts []engine.VerifiedFact `json:"facts"`
}

// OracleTrial 在一次只读快照上完成字典复核、独立计算和候选检查。
// 仅接受完整的已登记试点，按请求月份重新编译，不缓存带月份或调用者范围的计划。
func (target ResultTarget) OracleTrial(ctx context.Context, password, profile, period, scope, inputDigest string, coverage []engine.RuleCoverage, bindings map[string]OraclePilotBinding) ([]TrialRow, error) {
	return target.runPilot(ctx, password, profile, period, scope, inputDigest, coverage, bindings, nil)
}

// CompileOraclePilot 冻结经月份校验的参数化模板，用于批准和执行时逐块核对。
func CompileOraclePilot(profile, period string) ([]engine.QueryBlock, error) {
	return compileOraclePilot(profile, period)
}

// PublishedPilot 只执行与服务端白名单完全相符的批准版本，运行期不调用参照算法。
func (target ResultTarget) PublishedPilot(ctx context.Context, password, profile, period, scope string, plan engine.CompiledRulePlan, coverage []engine.RuleCoverage, bindings map[string]OraclePilotBinding) ([]TrialRow, error) {
	if len(plan.QueryBlocks) == 0 || plan.Compiler != "oracle-pilot/v1" {
		return nil, ErrTrialMismatch
	}
	return target.runPilot(ctx, password, profile, period, scope, plan.InputDigest, coverage, bindings, plan.QueryBlocks)
}

// runPilot 共用只读快照和表身份检查，只有试跑需要读取第二路原始数据。
func (target ResultTarget) runPilot(ctx context.Context, password, profile, period, scope, inputDigest string, coverage []engine.RuleCoverage, bindings map[string]OraclePilotBinding, frozen []engine.QueryBlock) ([]TrialRow, error) {
	tables := OraclePilotTables(profile)
	_, hasRevenue := bindings["revenue"]
	revenueOnly := frozen != nil && len(bindings) == 1 && hasRevenue && tables["revenue"] != ""
	if !SharedBusinessTarget(target.config) || target.config.ConnectorType != "oracle" || len(tables) == 0 || !revenueOnly && len(bindings) != len(tables) {
		return nil, ErrUnsupported
	}
	blocks, err := compileOraclePilot(profile, period)
	if err != nil {
		return nil, err
	}
	if frozen != nil {
		if !reflect.DeepEqual(blocks, frozen) {
			return nil, ErrTrialMismatch
		}
		blocks = frozen
	}
	plan := engine.CompiledRulePlan{Format: "rule-plan/v1", Compiler: "oracle-pilot/v1", InputDigest: inputDigest, QueryBlocks: blocks}
	if err = plan.CheckCoverage(coverage); err != nil {
		return nil, err
	}
	// 先检查完整发布包，再按本次授权裁剪。收入子集不得读取利润或趋势。
	if revenueOnly {
		if len(blocks) != 2 || blocks[0].ID != "q_revenue" || !slices.Equal(blocks[0].DatasetIDs, []string{"revenue"}) {
			return nil, ErrTrialMismatch
		}
		plan.QueryBlocks = blocks[:1]
		tables = map[string]string{"revenue": tables["revenue"]}
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var result []TrialRow
	err = withOracleResult(ctx, target.config, password, func(q oracleQuery) error {
		for ds, name := range tables {
			b := bindings[ds]
			if !SharedSchema("oracle", b.Relation.Schema) || b.Relation.Table != name || b.Table.OrganizationFieldID != "" || len(b.Table.Fields) != len(b.Relation.Columns) {
				return ErrResultTableChanged
			}
			if b.Relation.Query != nil {
				return ErrUnsupported
			}
			_, current, err := oracleResultRelation(q, nil, target.config, b.Relation, b.Table)
			if err != nil {
				return err
			}
			if current.OID != b.Relation.OID || current.NonUniqueKey || !slices.Equal(current.SortKey, b.Relation.SortKey) || len(current.Columns) != len(b.Table.Fields) {
				return ErrResultTableChanged
			}
			for _, col := range current.Columns {
				if !slices.ContainsFunc(b.Table.Fields, func(f engine.Field) bool { return f.ColumnName == col.Name && f.Nullable == col.Nullable }) {
					return ErrResultTableChanged
				}
			}
		}
		rows, err := readPilotRows(q, profile, period, scope, plan.QueryBlocks, frozen == nil)
		if err != nil {
			return err
		}
		result = rows
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// trialNumber 保留驱动返回的十进制精度，拒绝缺失及非数值，不把缺值转换为零。
func trialNumber(value any) *big.Rat {
	if v, ok := new(big.Rat).SetString(fmt.Sprint(value)); ok {
		return v
	}
	return nil
}

// trialExpected 独立结果按对象编号定位，不用 SQL 的输出顺序推断对应关系。
type trialExpected struct {
	name, rate, branch, loss, amount, secondary, gap string
}

var ErrTrialMismatch = errors.New("试算与来源核对不一致或数据不完整")

// storeReference 从每个品类取原始金额，只累加销售额，面积和目标每店只取一次。
// 当前模板仅交付完整有效的样本，重复属性、丢失目标及缺值均阻断通过。
func storeReference(q oracleQuery, period, scope string) (map[string]trialExpected, error) {
	type store struct {
		name, flag        string
		sum, area, target *big.Rat
	}
	stores := map[string]*store{}
	err := q(`SELECT s.STORE_CODE,s.STORE_NAME,s.SALES_AMT,t.SALES_TARGET,s.STORE_AREA,s.SAME_STORE_FLAG
 FROM RULEHUB_V3_RT_STORE_SALES s LEFT JOIN RULEHUB_V3_RT_STORE_TARGET t ON t.STORE_CODE=s.STORE_CODE AND s.PERIOD=t.PERIOD
 WHERE s.PERIOD=:1 AND s.REGION=:2 FETCH FIRST 501 ROWS ONLY`, []any{period, scope}, limitedTrialRows(func(r []driver.Value) error {
		id, name, flag := fmt.Sprint(r[0]), fmt.Sprint(r[1]), fmt.Sprint(r[5])
		amount, target, area := trialNumber(r[2]), trialNumber(r[3]), trialNumber(r[4])
		if amount == nil || target == nil || area == nil || target.Sign() <= 0 || area.Sign() <= 0 || (flag != "N" && flag != "Y") {
			return ErrTrialMismatch
		}
		if stores[id] == nil {
			stores[id] = &store{name, flag, new(big.Rat), area, target}
		}
		x := stores[id]
		if x.name != name || x.flag != flag || x.area.Cmp(area) != 0 || x.target.Cmp(target) != 0 {
			return ErrTrialMismatch
		}
		x.sum.Add(x.sum, amount)
		return nil
	}))
	if err != nil {
		return nil, err
	}
	result := map[string]trialExpected{}
	for id, x := range stores {
		amount := new(big.Rat).Quo(x.sum, big.NewRat(10000, 1))
		rate, branch := storeRate(amount, x.target, x.flag)
		row := trialExpected{name: x.name, rate: rate, amount: amount.FloatString(2), secondary: new(big.Rat).Quo(x.sum, x.area).FloatString(2), branch: branch}
		if branch == "BELOW_TARGET" {
			row.gap = new(big.Rat).Sub(x.target, amount).FloatString(2)
		}
		result[id] = row
	}
	return result, nil
}

// storeRate 用相同单位的未取整金额计算百分比，四舍五入到两位后才判断所属分支。
// 调用前已核对正目标与有效同店标志，展示金额的舍入不会影响此处的比较。
func storeRate(amount, target *big.Rat, flag string) (string, string) {
	rate := new(big.Rat).Mul(new(big.Rat).Quo(amount, target), big.NewRat(100, 1)).FloatString(2)
	v := trialNumber(rate)
	switch {
	case flag == "N":
		return rate, "NEW_STORE_EXEMPT"
	case v.Cmp(big.NewRat(90, 1)) < 0:
		return rate, "BELOW_TARGET"
	case v.Cmp(big.NewRat(110, 1)) >= 0:
		return rate, "OVER_TARGET"
	default:
		return rate, "NORMAL_OMIT_ALERT"
	}
}

// historicalLoss 判断本月已亏损时是否首亏。一月之前的空序列是完整的，
// 缺值只阻止首亏结论，既往亏损一旦出现就不受其他缺值影响。
func historicalLoss(prior []driver.Value) string {
	status := "FIRST"
	for _, value := range prior {
		v := trialNumber(value)
		if v == nil {
			status = "UNKNOWN"
		} else if v.Sign() < 0 {
			return "REPEAT"
		}
	}
	return status
}

// limitedTrialRows 在多取一行时停止，不把被截断的数据当成完整结果。
func limitedTrialRows(visit func([]driver.Value) error) func([]driver.Value) error {
	n := 0
	return func(row []driver.Value) error {
		n++
		if n > 500 {
			return ErrTrialMismatch
		}
		return visit(row)
	}
}

// budgetReference 使用同一父节点的来源完成率作独立对照。仅在利润块读取授权对象的逐月历史，
// 从一月向后按时间逐一判断，已发生的亏损优先于其他缺失月份。
func budgetReference(q oracleQuery, profile, period, scope string, profit bool) (map[string]trialExpected, error) {
	month, err := time.Parse("2006-01", period)
	if err != nil {
		return nil, err
	}
	tables := OraclePilotTables(profile)
	name := tables["revenue"]
	if profit {
		name = tables["profit"]
	}
	if name == "" {
		return nil, ErrUnsupported
	}
	result := map[string]trialExpected{}
	err = q("SELECT ENTITY,ENTITY_NAME,YL_WCL,YL_SJ,NL_SJ FROM "+name+" WHERE PERIOD=:1 AND PARENT_ENTITY=:2 FETCH FIRST 501 ROWS ONLY", []any{period, scope}, limitedTrialRows(func(r []driver.Value) error {
		id := fmt.Sprint(r[0])
		v, a, y := trialNumber(r[2]), trialNumber(r[3]), trialNumber(r[4])
		if _, ok := result[id]; ok || v == nil || a == nil || y == nil {
			return ErrTrialMismatch
		}
		e := trialExpected{name: fmt.Sprint(r[1]), rate: v.FloatString(2), amount: a.FloatString(2), secondary: y.FloatString(2), branch: "OMIT", loss: "NA"}
		if v.Cmp(big.NewRat(80, 1)) <= 0 {
			e.branch = "LOW"
		} else if v.Cmp(big.NewRat(100, 1)) >= 0 {
			e.branch = "MET"
		}
		if profit {
			e.loss = "NONE"
			if a.Sign() < 0 {
				e.loss = "UNKNOWN"
				if month.Month() == time.January {
					e.loss = "FIRST"
				}
			}
		}
		result[id] = e
		return nil
	}))
	if err != nil || !profit || month.Month() == time.January {
		return result, err
	}
	code := "h.ENTITY"
	if profile == "overseas" {
		code = "'BU'||SUBSTR(a.PARENT_ENTITY,4)"
	}
	err = q(`SELECT h.ENTITY,h.JAN_MON,h.FEB_MON,h.MAR_MON,h.APR_MON,h.MAY_MON,h.JUN_MON,h.JUL_MON,h.AUG_MON,h.SEP_MON,h.OCT_MON,h.NOV_MON
 FROM `+tables["trend"]+` h WHERE h.YEAR_NO=:1 AND EXISTS (SELECT 1 FROM `+name+` a WHERE a.PERIOD=:2 AND a.PARENT_ENTITY=:3 AND a.ENTITY=h.ENTITY AND h.PART_OF_ROW_CODE=`+code+") FETCH FIRST 501 ROWS ONLY", []any{month.Year(), period, scope}, limitedTrialRows(func(r []driver.Value) error {
		id := fmt.Sprint(r[0])
		e := result[id]
		if e.loss != "UNKNOWN" {
			return nil
		}
		e.loss = historicalLoss(r[1:int(month.Month())])
		result[id] = e
		return nil
	}))
	return result, err
}

// verifyTrial 所有对象、指标、分支及金额逐项一致后才输出带证据的事实。
// 只使用服务端生成的查询块，参数与历史列从同一个月份解析，调用方无法提交 SQL。
func verifyTrial(q oracleQuery, profile, period, scope string, blocks []engine.QueryBlock) ([]TrialRow, error) {
	return readPilotRows(q, profile, period, scope, blocks, true)
}

// readPilotRows 按业务键拒绝重复输出。发布后保留相同的空值、字段、精度与证据检查。
func readPilotRows(q oracleQuery, profile, period, scope string, blocks []engine.QueryBlock, trial bool) ([]TrialRow, error) {
	month, err := time.Parse("2006-01", period)
	if err != nil {
		return nil, err
	}
	var rows []TrialRow
	for _, block := range blocks {
		args := []any{period, scope}
		var expected map[string]trialExpected
		if profile == "retail" {
			if trial {
				expected, err = storeReference(q, period, scope)
			}
			args = append(args, period)
		} else {
			profit := block.ID == "q_profit"
			if trial {
				expected, err = budgetReference(q, profile, period, scope, profit)
			}
			if profit {
				args = append(args, month.Year())
			}
		}
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		if trial && len(expected) == 0 {
			return nil, ErrTrialMismatch
		}
		err = q(block.SQL+" FETCH FIRST 501 ROWS ONLY", args, limitedTrialRows(func(r []driver.Value) error {
			if len(r) != 7 || r[0] == nil || r[6] == nil || r[2] == nil {
				return ErrTrialMismatch
			}
			id := fmt.Sprint(r[0])
			if seen[id] {
				return ErrTrialMismatch
			}
			seen[id] = true
			want, ok := expected[id]
			if !trial {
				secondary := 5
				if profile == "retail" {
					secondary = 3
				}
				rate, a, y := trialNumber(r[1]), trialNumber(r[4]), trialNumber(r[secondary])
				if rate == nil || a == nil || y == nil {
					return ErrTrialMismatch
				}
				want = trialExpected{name: fmt.Sprint(r[6]), branch: fmt.Sprint(r[2]), rate: rate.FloatString(2), amount: a.FloatString(2), secondary: y.FloatString(2)}
				if profile != "retail" {
					want.loss = fmt.Sprint(r[3])
				} else if r[5] != nil {
					gap := trialNumber(r[5])
					if gap == nil {
						return ErrTrialMismatch
					}
					want.gap = gap.FloatString(2)
				}
				ok = true
			}
			if !ok {
				return ErrTrialMismatch
			}
			delete(expected, id)
			row, err := compareTrialRow(r, want, profile, period, scope, block)
			if err != nil {
				return err
			}
			rows = append(rows, row)
			return nil
		}))
		if err != nil {
			return nil, err
		}
		if len(expected) > 0 || len(seen) == 0 {
			return nil, ErrTrialMismatch
		}
	}
	return rows, nil
}

// compareTrialRow 用候选输出重建展示事实。比较前只进行与业务精度一致的十进制序列化。
func compareTrialRow(r []driver.Value, want trialExpected, profile, period, scope string, b engine.QueryBlock) (TrialRow, error) {
	if len(r) != 7 || r[6] != want.name || r[2] != want.branch {
		return TrialRow{}, ErrTrialMismatch
	}
	id := fmt.Sprint(r[0])
	out := TrialRow{Name: want.name}
	// 每条证据绑定块、逻辑数据集、期间和对象；不同指标不能借用另一对象的证据。
	add := func(metric, definition, value, unit, branch string, ds ...string) {
		key := strings.Join([]string{profile, scope, period, b.ID, id, metric}, "/")
		f := engine.VerifiedFact{ID: key, Section: profile, Block: b.ID, Object: id, Period: period, Metric: metric, Definition: definition, DecisionValue: value, DisplayValue: value + unit, Unit: unit, Branch: branch, Complete: branch != "UNKNOWN"}
		for _, d := range ds {
			f.Evidence = append(f.Evidence, d+"/"+key)
		}
		out.Facts = append(out.Facts, f)
	}
	amount, secondary := 4, 5
	if profile == "retail" {
		secondary = 3
	}
	rate, a, y := trialNumber(r[1]), trialNumber(r[amount]), trialNumber(r[secondary])
	if rate == nil || a == nil || y == nil || rate.FloatString(2) != want.rate || a.FloatString(2) != want.amount || y.FloatString(2) != want.secondary {
		return TrialRow{}, ErrTrialMismatch
	}
	if profile == "retail" {
		add("amount", "销售额", want.amount, "万元", "", "sales")
		add("density", "每平方米销售额", want.secondary, "元/㎡", "", "sales")
		add("rate", "完成率", want.rate, "%", want.branch, "sales", "targets")
		if want.gap != "" {
			gap := trialNumber(r[5])
			if gap == nil || gap.FloatString(2) != want.gap {
				return TrialRow{}, ErrTrialMismatch
			}
			add("gap", "差额", want.gap, "万元", want.branch, "sales", "targets")
		} else if r[5] != nil {
			return TrialRow{}, ErrTrialMismatch
		}
	} else {
		if r[3] != want.loss {
			return TrialRow{}, ErrTrialMismatch
		}
		ds := b.DatasetIDs[0]
		add("month", "当月", want.amount, "万元", "", ds)
		add("ytd", "年累计", want.secondary, "万元", "", ds)
		add("rate", "完成率", want.rate, "%", want.branch, ds)
		if want.loss != "NA" {
			add("loss", "年内亏损", want.loss, "", want.loss, "profit", "trend")
		}
	}
	return out, nil
}
