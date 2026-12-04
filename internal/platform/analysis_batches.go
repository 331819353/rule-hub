package platform

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

const reducerPrefix = "/*rulehub:batch-v1*/"

// boundedTrialRows keeps the authoring call small even for wide API fields. The
// complete authorized projection still runs in the separate execution stage.
func boundedTrialRows(rows []body) []body {
	out := []body{}
	size := 0
	for _, row := range rows {
		b, err := json.Marshal(row)
		if err != nil || len(b) > 128<<10 {
			continue
		}
		if size+len(b) > 128<<10 {
			break
		}
		out = append(out, row)
		size += len(b)
	}
	return out
}

// dataRecipe keeps the function and its independent acceptance contract together. The acceptance
// cases remain attached to the original package for every request-scoped repair.
type dataRecipe struct {
	Script, Cardinality, Dataset string
	Checks                       json.RawMessage
}

// decodeRecipe reads the immutable acceptance contract used by the publisher and repair agent.
func decodeRecipe(source string) (dataRecipe, error) {
	var recipe dataRecipe
	raw, ok := strings.CutPrefix(source, reducerPrefix)
	if metadata, wrapped := strings.CutPrefix(raw, "//"); wrapped {
		raw, _, _ = strings.Cut(metadata, "\n")
	}
	if !ok || json.Unmarshal([]byte(raw), &recipe) != nil || recipe.Script == "" || len(recipe.Checks) <= 2 || recipe.Checks[0] != '[' {
		return recipe, invalidPiOutput()
	}
	return recipe, nil
}

// batchRunner owns the checkpoint for one execution attempt. New attempts start
// with null state and no output. Only successful steps advance an offset.
type batchRunner struct {
	client                 *piAgentClient
	mode, script, hash     string
	state                  json.RawMessage
	records                encodedRows
	count, batches, splits int
	width                  int
	faultRows              []body
	diagnostic             string
	report                 *processedReportCandidate
}

// newBatchRunner starts one deterministic replay at the default source page size.
func newBatchRunner(client *piAgentClient, mode, script string) *batchRunner {
	return &batchRunner{client: client, mode: mode, script: script, hash: scriptDigest(script), width: 256}
}

// batchFault identifies recoverable data/size defects separately from revocation,
// transport failures or cancellation; those never trigger a change in business logic.
func batchFault(err error) bool {
	var p *problem
	return errors.As(err, &p) && slices.Contains([]string{"PI_BATCH_CAPACITY", "PI_BATCH_INVALID", "PI_INPUT_TOO_LARGE", "INVALID_PI_OUTPUT"}, p.Code)
}

// apply reduces one bounded slice. On a sandbox capacity or data-shape failure,
// bisect the failing slice from the last checkpoint to locate the offending row.
// Keeping global state across successful halves preserves exact totals and ranks.
func (w *batchRunner) apply(ctx context.Context, id string, rows []body, offset int, done bool) error {
	var result struct {
		SHA256  string
		State   json.RawMessage
		Records []body
		Report  *processedReportCandidate
	}
	err := w.client.run(ctx, "execute-step", body{"script": w.script, "mode": w.mode, "dataset": id, "offset": offset, "state": w.state, "rows": rows, "done": done}, &result)
	if err == nil && (result.SHA256 != w.hash || (w.mode == "data" && (result.Records == nil || len(result.State) == 0)) ||
		(w.mode == "report" && ((done && result.Report == nil) || (!done && len(result.State) == 0)))) {
		err = invalidPiOutput()
	}
	if err == nil && w.mode == "data" {
		err = validateAnalysisRecords(result.Records)
	}
	if err != nil {
		if !batchFault(err) {
			return err
		}
		if !done && len(rows) > 1 {
			mid := len(rows) / 2
			w.splits++
			if asProblem(err).Code != "PI_BATCH_INVALID" {
				w.width = min(w.width, (len(rows)+1)/2)
			}
			if err := w.apply(ctx, id, rows[:mid], offset, false); err != nil {
				return err
			}
			return w.apply(ctx, id, rows[mid:], offset+mid, false)
		}
		w.faultRows = rows
		w.diagnostic = fmt.Sprintf("数据集 %s，已处理 %d 行，结束阶段 %t，原因 %s。请检查字段类型、空值、分块状态和输出契约。", id, offset, done, asProblem(err).Code)
		return err
	}
	if w.mode == "data" {
		records := make([]body, len(result.Records))
		for i, row := range result.Records {
			records[i] = body{"data": row}
		}
		if err := w.records.add(records); err != nil {
			return err
		}
		w.count += len(records)
	}
	w.state, w.report = result.State, result.Report
	if !done {
		w.batches++
	}
	return nil
}

// page honors a smaller successful batch size on subsequent source pages.
func (w *batchRunner) page(ctx context.Context, id string, rows []body, offset int) error {
	for len(rows) > 0 {
		n := min(w.width, len(rows))
		if err := w.apply(ctx, id, rows[:n], offset, false); err != nil {
			return err
		}
		rows, offset = rows[n:], offset+n
	}
	return nil
}

// repairReducedAnalysis gives Pi the immutable rules, original test vectors and
// the isolated failing shape. Repairs must pass all original cases and are local
// to this materialization, leaving the published version reproducible and intact.
func (s *Server) repairReducedAnalysis(ctx context.Context, spec publishedRuleScript, w *batchRunner) (string, error) {
	contract := maps.Clone(spec.Specification)
	if contract == nil {
		contract = body{}
	}
	contract["stage"], contract["originalRecipe"], contract["diagnostic"] = "process-data", spec.Source, w.diagnostic
	contract["previousScript"] = w.script
	var candidate struct{ Source string }
	rows := w.faultRows
	if rows == nil {
		rows = []body{}
	}
	err := s.piAgent.run(ctx, "repair-analysis", body{"specification": contract, "rows": boundedTrialRows(rows)}, &candidate, func() error {
		old, err := decodeRecipe(spec.Source)
		if err != nil {
			return err
		}
		next, err := decodeRecipe(candidate.Source)
		if err != nil {
			return err
		}
		if jsonDigest(old.Checks) != jsonDigest(next.Checks) || old.Cardinality != "" && old.Cardinality != next.Cardinality || old.Dataset != "" && old.Dataset != next.Dataset {
			return invalidPiOutput()
		}
		return nil
	})
	return candidate.Source, err
}

// completeReducedAnalysis reads authorized API/database rows once into a private,
// request-lifetime spool. Repairs replay that exact snapshot from the beginning;
// partial outputs are discarded, including on a terminal or upstream failure.
func (s *Server) completeReducedAnalysis(ctx context.Context, scan datasetScan, spec publishedRuleScript, name string, output serviceOutput, accepted ...*string) (body, int, error) {
	ctx, cancel := context.WithTimeout(ctx, datasetProcessingBudget)
	defer cancel()
	if spec.SHA256 != scriptDigest(spec.Source) {
		return nil, 0, invalidPiOutput()
	}
	if s.piAgent == nil {
		return nil, 0, issue(503, "PI_NOT_CONFIGURED", "执行加工脚本需要 Pi 服务", "")
	}
	spool, err := os.CreateTemp("", "rulehub-dataset-*.ndjson")
	if err != nil {
		return nil, 0, err
	}
	defer os.Remove(spool.Name())
	defer spool.Close()
	buffer := bufio.NewWriter(spool)
	enc := json.NewEncoder(buffer)
	sourceRows, inputRows := 0, 0
	err = scan(func(page engine.Result) error {
		sourceRows += page.Examined
		inputRows += len(page.Rows)
		return enc.Encode(analysisRows(spec.Plan.Fields, page.Rows))
	})
	if err != nil {
		return nil, 0, err
	}
	if err = buffer.Flush(); err != nil {
		return nil, 0, err
	}
	source := spec.Source
	failed := map[string]bool{}
	for attempt := 0; ; attempt++ {
		recipe, err := decodeRecipe(source)
		if err != nil {
			return nil, 0, err
		}
		// Archived recipes used the positional id d1. New recipes carry the actual
		// dataset scope used by the author and by the exported replay function.
		dataset := recipe.Dataset
		if dataset == "" {
			dataset = "d1"
		}
		w := newBatchRunner(s.piAgent, "data", recipe.Script)
		if _, err = spool.Seek(0, io.SeekStart); err != nil {
			return nil, 0, err
		}
		dec := json.NewDecoder(spool)
		dec.UseNumber()
		offset := 0
		for {
			var rows []body
			err = dec.Decode(&rows)
			if errors.Is(err, io.EOF) {
				err = w.apply(ctx, dataset, []body{}, offset, true)
				break
			}
			if err != nil {
				return nil, 0, err
			}
			if err = w.page(ctx, dataset, rows, offset); err != nil {
				break
			}
			offset += len(rows)
		}
		cardinality := recipe.Cardinality
		if fixed, ok := spec.Specification["cardinality"].(string); ok {
			cardinality = fixed
		}
		if err == nil && (inputRows == 0 && w.count != 0 || cardinality == "one-per-input" && inputRows != w.count || cardinality == "at-most-one-per-input" && w.count > inputRows) {
			err = invalidPiOutput()
			w.diagnostic = fmt.Sprintf("记录数不符合业务粒度 %s：输入 %d 笔，输出 %d 笔。请核对丢行、重复及混入明细的汇总行。", cardinality, inputRows, w.count)
		}
		if err == nil {
			status := "script_executed"
			if inputRows == 0 {
				status = "no_data"
			}
			data := body{"datasetId": spec.DatasetID, "contract": analysisContract, "grain": spec.Grain, "name": name, "verification": status, "sourceRowCount": sourceRows, "resultRowCount": w.count,
				"scriptSha256": spec.SHA256, "planSha256": spec.PlanSHA256, "processing": body{"strategy": "chunked", "batches": w.batches, "splits": w.splits, "repairs": attempt, "effectiveScriptSha256": scriptDigest(source)}}
			if output != outputConclusions {
				data["records"] = w.records.finish()
			}
			if output != outputData {
				data["conclusions"] = []body{}
			}
			if len(accepted) > 0 {
				*accepted[0] = source
			}
			return data, sourceRows, nil
		}
		if !batchFault(err) {
			return nil, 0, err
		}
		failed[scriptDigest(recipe.Script)] = true
		source, err = s.repairReducedAnalysis(ctx, spec, w)
		if err != nil {
			return nil, 0, err
		}
		next, err := decodeRecipe(source)
		if err != nil || failed[scriptDigest(next.Script)] {
			return nil, 0, issue(422, "DATASET_PROCESSING_FAILED", w.diagnostic, "")
		}
	}
}
