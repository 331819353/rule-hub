package dbconnection

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// compileOraclePilot 用受限的试点规则集生成参数化查询，仅供已登记的项目试点表验收。
// 不接收外部 SQL、字段或物理表名。历史列按已校验的月份从固定枚举选择。
func compileOraclePilot(profile, period string) ([]engine.QueryBlock, error) {
	month, err := time.Parse("2006-01", period)
	if err != nil {
		return nil, errors.New("月份格式须为 YYYY-MM")
	}
	if profile == "retail" {
		return []engine.QueryBlock{{ID: "q_store_kpi", DatasetIDs: []string{"sales", "targets"}, RuleInputs: map[string][]string{"L1": {"sales", "targets"}, "L2": {"sales", "targets"}, "L3": {"sales"}, "S1": {"sales", "targets"}},
			Grain: []string{"PERIOD", "STORE_CODE"}, Parameters: []string{"period", "region", "period"}, SQL: storePilotSQL}}, nil
	}
	suffix := ""
	switch profile {
	case "domestic":
		suffix = "DOMESTIC"
	case "overseas":
		suffix = "OVERSEAS"
	default:
		return nil, errors.New("未定义的 Oracle 试点")
	}
	// 收入只依赖收入源。利润同时检查年内趋势，计算完成率本身不读趋势列。
	revenue := engine.QueryBlock{ID: "q_revenue", DatasetIDs: []string{"revenue"}, RuleInputs: map[string][]string{"R1": {"revenue"}, "R2": {"revenue"}, "R3": {"revenue"}, "R7": {"revenue"}},
		Grain: []string{"PERIOD", "ENTITY"}, Parameters: []string{"period", "parent"}}
	profit := engine.QueryBlock{ID: "q_profit", DatasetIDs: []string{"profit", "trend"}, RuleInputs: map[string][]string{"R1": {"profit", "trend"}, "R2": {"profit"}, "R4": {"profit"}, "R5": {"trend"}, "R6": {"profit", "trend"}, "R7": {"profit"}},
		Grain: []string{"PERIOD", "ENTITY"}, Parameters: []string{"period", "parent", "year"}}
	revenue.SQL = fmt.Sprintf(budgetPilotSQL, "a.YL_SJ / NULLIF(a.YLJ_MB,0)", "'NA'", "REV_"+suffix, "")
	history := priorLossSQL(month.Month())
	profit.SQL = fmt.Sprintf(budgetPilotSQL, `CASE WHEN a.YLJ_MB < 0 THEN 2 - a.YL_SJ / a.YLJ_MB ELSE a.YL_SJ / NULLIF(a.YLJ_MB,0) END`,
		history, "PROFIT_"+suffix, `LEFT JOIN (SELECT * FROM RULEHUB_V3_SB_PROFIT_TREND_`+suffix+` WHERE YEAR_NO=:3) h ON h.ENTITY=a.ENTITY
		AND h.PART_OF_ROW_CODE=`+map[string]string{"DOMESTIC": "a.ENTITY", "OVERSEAS": "'BU'||SUBSTR(a.PARENT_ENTITY,4)"}[suffix])
	return []engine.QueryBlock{revenue, profit}, nil
}

// priorLossSQL 只检查年初至上月。已知更早的亏损可排除首亏，其余历史缺口保持未知。
func priorLossSQL(month time.Month) string {
	names := []string{"JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"}
	var prior, missing []string
	for _, m := range names[:int(month)-1] {
		prior = append(prior, "h."+m+"_MON < 0")
		missing = append(missing, "h."+m+"_MON IS NULL")
	}
	branches := ""
	if len(prior) > 0 {
		branches = " WHEN " + strings.Join(prior, " OR ") + " THEN 'REPEAT' WHEN " + strings.Join(missing, " OR ") + " THEN 'UNKNOWN'"
	}
	return "CASE WHEN a.YL_SJ IS NULL THEN 'UNKNOWN' WHEN a.YL_SJ >= 0 THEN 'NONE'" + branches + " ELSE 'FIRST' END"
}

// storePilotSQL 先按门店汇总品类，核对门店属性，再按同月唯一目标计算、分类和排序。
const storePilotSQL = `WITH totals AS (
 SELECT PERIOD,STORE_CODE,CASE WHEN MIN(STORE_NAME)=MAX(STORE_NAME) THEN MIN(STORE_NAME) END store_label,
   CASE WHEN COUNT(SALES_AMT)=COUNT(*) THEN SUM(SALES_AMT) END sales,
   CASE WHEN COUNT(STORE_AREA)=COUNT(*) AND MIN(STORE_AREA)=MAX(STORE_AREA) AND MIN(STORE_AREA)>0 THEN MIN(STORE_AREA) END area,
   CASE WHEN COUNT(SAME_STORE_FLAG)=COUNT(*) AND MIN(SAME_STORE_FLAG)=MAX(SAME_STORE_FLAG) THEN MIN(SAME_STORE_FLAG) END flag
 FROM RULEHUB_V3_RT_STORE_SALES WHERE PERIOD=:1 AND REGION=:2 GROUP BY PERIOD,STORE_CODE
), metrics AS (
 SELECT a.*,t.SALES_TARGET target,
   CASE WHEN t.SALES_TARGET>0 THEN ROUND(a.sales/(100*t.SALES_TARGET),2) END rate,
   ROUND(a.sales/a.area,2) density
 FROM totals a LEFT JOIN RULEHUB_V3_RT_STORE_TARGET t ON t.PERIOD=:3 AND a.PERIOD=t.PERIOD AND t.STORE_CODE=a.STORE_CODE
)
SELECT STORE_CODE,rate,CASE
 WHEN flag='N' THEN 'NEW_STORE_EXEMPT' WHEN flag IS NULL OR flag<>'Y' THEN 'INVALID_FLAG'
 WHEN sales IS NULL THEN 'MISSING_SALES' WHEN target IS NULL THEN 'MISSING_TARGET'
 WHEN target=0 THEN 'ZERO_TARGET' WHEN target<0 THEN 'INVALID_TARGET'
 WHEN rate<90 THEN 'BELOW_TARGET' WHEN rate>=110 THEN 'OVER_TARGET' ELSE 'NORMAL_OMIT_ALERT' END,
 density, ROUND(sales/10000,2), CASE WHEN flag='Y' AND rate<90 THEN ROUND(target-sales/10000,2) END,store_label
FROM metrics ORDER BY density DESC NULLS LAST, STORE_CODE`

// budgetPilotSQL 以父节点限定同一层级，当月、累计、完成率分支和首亏状态独立输出。
const budgetPilotSQL = `WITH measures AS (
 SELECT a.ENTITY,a.ENTITY_NAME, ROUND((%s)*100,2) rate, %s loss_state,a.YL_SJ,a.NL_SJ
 FROM (SELECT ENTITY,ENTITY_NAME,PARENT_ENTITY,YL_SJ,YLJ_MB,NL_SJ FROM RULEHUB_V3_SB_%s WHERE PERIOD=:1 AND PARENT_ENTITY=:2) a
 %s
)
SELECT ENTITY,rate,CASE WHEN rate IS NULL THEN 'UNKNOWN' WHEN rate<=80 THEN 'LOW'
 WHEN rate>=100 THEN 'MET' ELSE 'OMIT' END, loss_state,YL_SJ,NL_SJ,ENTITY_NAME
FROM measures ORDER BY ENTITY`
