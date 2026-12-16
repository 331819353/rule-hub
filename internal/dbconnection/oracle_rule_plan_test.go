package dbconnection

import (
	"context"
	"database/sql/driver"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
)

// TestOraclePilotCompilation 校验白名单、粒度、阶段隔离与一月边界。生成 SQL 不接受用户字串拼接。
func TestOraclePilotCompilation(t *testing.T) {
	for _, input := range [][2]string{{"custom", "2026-01"}, {"domestic", "2026-13"}, {"retail", "2026-01' " + "OR 1=1"}} {
		if _, err := compileOraclePilot(input[0], input[1]); err == nil {
			t.Fatal("unrecognized input accepted")
		}
	}
	blocks, err := compileOraclePilot("domestic", "2026-01")
	if err != nil || len(blocks) != 2 || strings.Contains(blocks[0].SQL, "PROFIT") || strings.Contains(blocks[1].SQL, "_MON") {
		t.Fatal("wrong month or scope", err)
	}
	rows := []engine.RuleCoverage{}
	for i, ids := range [][]string{{"revenue", "profit", "trend"}, {"revenue", "profit"}, {"revenue"}, {"profit"}, {"trend"}, {"profit", "trend"}, {"revenue", "profit"}} {
		rows = append(rows, engine.RuleCoverage{RuleID: fmt.Sprintf("R%d", i+1), Applied: ids})
	}
	plan := engine.CompiledRulePlan{Format: "rule-plan/v1", Compiler: "oracle-pilot/v1", InputDigest: "input", QueryBlocks: blocks}
	if err := plan.CheckCoverage(rows); err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][]string{{"profit"}, {"profit", "revenue"}, {"trend", "profit", "trend"}, nil} {
		plan.QueryBlocks[1].RuleInputs["R6"] = ids
		if plan.CheckCoverage(rows) == nil {
			t.Fatal("incorrect pair accepted", ids)
		}
	}
	plan.QueryBlocks[1].RuleInputs["R6"] = []string{"profit", "trend"}
	plan.QueryBlocks[1].DatasetIDs = []string{"profit"}
	if plan.CheckCoverage(rows) == nil {
		t.Fatal("missing trend data accepted")
	}
}

// TestOraclePilotReadOnly 在同一个 Oracle 只读事务中执行候选和独立核对，默认不发起任何外部连接。
// 只接受统一网络和项目种子表，配置缺失时不能改用其他库。
func TestOraclePilotReadOnly(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_ORACLE") != "1" {
		t.Skip("opt in with shared Oracle credentials")
	}
	cfg := Config{Host: "mock-oracle", Port: 1521, Database: "FREEPDB1", Username: "MOCK_APP", ConnectorType: "oracle", OracleProtocol: "tcp"}
	password := os.Getenv("RULEHUB_ORACLE_PASSWORD")
	if !SharedBusinessTarget(cfg) || password == "" {
		t.Fatal("missing shared Oracle settings")
	}
	ctx, stop := context.WithTimeout(t.Context(), 25*time.Second)
	defer stop()
	err := withOracleResult(ctx, cfg, password, func(query oracleQuery) error {
		for _, period := range []string{"2026-11", "2026-10"} {
			stores, budget := 0, 0
			cases := map[string]int{}
			for _, scope := range [][2]string{{"retail", "华东"}, {"retail", "华南"}, {"retail", "华北"}, {"domestic", "BU01"}, {"overseas", "OVS0102"}, {"overseas", "OVS0103"}, {"overseas", "OVS0105"}, {"overseas", "OVS0107"}} {
				blocks, err := compileOraclePilot(scope[0], period)
				if err != nil {
					return err
				}
				rows, err := verifyTrial(query, scope[0], period, scope[1], blocks)
				if err != nil {
					return fmt.Errorf("%s %s %s: %w", period, scope[0], scope[1], err)
				}
				if scope[0] == "retail" {
					stores += len(rows)
				} else {
					budget += len(rows)
				}
				for _, row := range rows {
					for _, f := range row.Facts {
						if f.Object == "" || f.Period != period || len(f.Evidence) == 0 || !f.Complete {
							return fmt.Errorf("incomplete %s", f.ID)
						}
						if f.Branch != "" {
							cases[f.Branch]++
						}
					}
				}
			}
			if stores != 7 || budget != 38 {
				return fmt.Errorf("unexpected count: %d / %d", stores, budget)
			}
			t.Logf("%s 零售 %d 家、预算 %d 项，同快照比对一致，分支 %v", period, stores, budget, cases)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestOraclePilotDifference 不同对象、触发条件或完成率即使数值接近也不能通过比对。
func TestOraclePilotDifference(t *testing.T) {
	b := engine.QueryBlock{ID: "q_profit", DatasetIDs: []string{"profit", "trend"}}
	e := trialExpected{name: "样本", rate: "80.00", branch: "LOW", loss: "FIRST", amount: "-12.00", secondary: "80.00"}
	r := []driver.Value{"obj", "80", "LOW", "FIRST", "-12", "80", "样本"}
	for i, wrong := range map[int]string{1: "80.01", 2: "OMIT", 3: "REPEAT", 4: "12", 5: "79.99", 6: "其他对象"} {
		bad := slices.Clone(r)
		bad[i] = wrong
		if _, err := compareTrialRow(bad, e, "domestic", "2026-11", "BU01", b); err == nil {
			t.Fatalf("field %d mismatch accepted", i)
		}
	}
}

// TestOraclePilotBusinessBoundaries 对照业务定义检查捨入顺序、同店界限及跨期例外。
func TestOraclePilotBusinessBoundaries(t *testing.T) {
	for _, item := range [][3]string{
		{"89.994", "89.99", "BELOW_TARGET"}, {"89.996", "90.00", "NORMAL_OMIT_ALERT"},
		{"90.00", "90.00", "NORMAL_OMIT_ALERT"}, {"109.996", "110.00", "OVER_TARGET"}, {"110", "110.00", "OVER_TARGET"},
	} {
		rate, branch := storeRate(trialNumber(item[0]), trialNumber("100"), "Y")
		if rate != item[1] || branch != item[2] {
			t.Fatalf("rate %s classified as %s %s", item[0], rate, branch)
		}
	}
	if _, branch := storeRate(trialNumber("80"), trialNumber("100"), "N"); branch != "NEW_STORE_EXEMPT" {
		t.Fatal("new store rated")
	}
	for _, item := range []struct {
		months []driver.Value
		want   string
	}{
		{nil, "FIRST"}, {[]driver.Value{"0", "1.01"}, "FIRST"}, {[]driver.Value{"0", nil}, "UNKNOWN"},
		{[]driver.Value{nil, "-1"}, "REPEAT"}, {[]driver.Value{"-1", nil}, "REPEAT"},
	} {
		if actual := historicalLoss(item.months); actual != item.want {
			t.Fatalf("history %v: %s", item.months, actual)
		}
	}
}
