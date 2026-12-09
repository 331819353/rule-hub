//go:build live

package platform

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestArbitrationLive runs the real arbitration agent (Pi service and model)
// on captured disputes. It is excluded from normal runs (build tag live) and
// needs, inside the compose network:
//
//	ARB_TASK        JSON with title, design, rules, params, missing, inputs
//	ARB_CASES       JSON array of arbitrationCase (id, text, values, reasons)
//	ARB_LISTEN      address this test serves MCP on, e.g. :9099
//	ARB_SELF_URL    base URL the Pi container reaches it at
//	RULEHUB_PI_URL  Pi service URL; RULEHUB_PI_TOKEN_FILE its token file
//	ARB_EXPECT      optional comma list of expected sides, in case order
func TestArbitrationLive(t *testing.T) {
	taskPath, casesPath := os.Getenv("ARB_TASK"), os.Getenv("ARB_CASES")
	if taskPath == "" || casesPath == "" {
		t.Skip("ARB_TASK and ARB_CASES are required")
	}
	task := loadLiveArbitrationTask(t, taskPath, casesPath)

	token, err := os.ReadFile(os.Getenv("RULEHUB_PI_TOKEN_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{}
	if err := s.ConfigurePiAgent(os.Getenv("RULEHUB_PI_URL"), strings.TrimSpace(string(token))); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureInternalURL(os.Getenv("ARB_SELF_URL")); err != nil {
		t.Fatal(err)
	}
	// Serve only the arbitration MCP domain for the Pi container.
	srv := &http.Server{Addr: os.Getenv("ARB_LISTEN"), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serveMCP(w, r, mcpArbitrationDomain)
	})}
	go func() { _ = srv.ListenAndServe() }()
	defer srv.Close()
	time.Sleep(200 * time.Millisecond)

	started := time.Now()
	verdicts, err := s.runArbitration(context.Background(), mcpSessionMeta{TenantID: "live", Mode: "preview"}, task, arbitrationMaxBudget)
	t.Logf("arbitration took %s, err=%v", time.Since(started).Round(time.Second), err)
	if err != nil {
		t.Fatal(err)
	}
	expect := strings.Split(os.Getenv("ARB_EXPECT"), ",")
	for i, c := range task.Cases {
		v := verdicts[c.ID]
		value := ""
		if v.Value != nil {
			value = formatRecomputed(v.Value)
		}
		t.Logf("%s conclusion=%s recompute=%s → %s (sql value %s)\n  reason: %s\n  sql: %s", c.ID, c.ConclusionValue, c.RecomputeValue, v.Side, value, v.Reason, v.SQL)
		if i < len(expect) && expect[i] != "" && v.Side != expect[i] {
			t.Errorf("%s: verdict %s, expected %s", c.ID, v.Side, expect[i])
		}
	}
}

// loadLiveArbitrationTask reads the captured task data and cases, and fills
// the parsed figures the platform would have attached.
func loadLiveArbitrationTask(t *testing.T, taskPath, casesPath string) *arbitrationTask {
	t.Helper()
	var raw struct {
		Title   string                   `json:"title"`
		Design  string                   `json:"design"`
		Rules   []recomputeRule          `json:"rules"`
		Params  []unitParameter          `json:"params"`
		Missing []string                 `json:"missing"`
		Inputs  []conclusionDatasetInput `json:"inputs"`
	}
	readLiveJSON(t, taskPath, &raw)
	var cases []arbitrationCase
	readLiveJSON(t, casesPath, &cases)
	for i := range cases {
		nums := extractNumbers(cases[i].ConclusionValue, true)
		if len(nums) != 1 {
			t.Fatalf("%s: cannot parse %q", cases[i].ID, cases[i].ConclusionValue)
		}
		cases[i].number = nums[0]
		r, ok := new(big.Rat).SetString(cases[i].RecomputeValue)
		if !ok {
			t.Fatalf("%s: cannot parse %q", cases[i].ID, cases[i].RecomputeValue)
		}
		cases[i].recompute = r
	}
	return &arbitrationTask{Title: raw.Title, Design: raw.Design, Rules: raw.Rules, Params: raw.Params,
		Missing: raw.Missing, Inputs: raw.Inputs, Cases: cases}
}

// readLiveJSON decodes a JSON file, keeping numbers as json.Number.
func readLiveJSON(t *testing.T, path string, out any) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.UseNumber()
	if err := dec.Decode(out); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}
