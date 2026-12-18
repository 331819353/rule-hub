package platform

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"rulehub/internal/engine"
)

// 自订算子：由用户或 Agent 编写 Python 脚本实现一个算子，填写名称、功能描述、参数与使用示例，测试通过后按版本发布。
// 发布的版本不可修改，可在分析单元的编排中作为 custom 步骤使用，并随链路一起封存。

const (
	scriptSourceLimit = 32 << 10
	scriptProofAge    = 30 * time.Minute
	scriptTestRows    = 500
	// 保存的修改记录条数，以及每次交给模型参考的最近条数。
	scriptHistoryLimit  = 50
	scriptHistoryPrompt = 8
)

// operatorTemplate 是新建算子的起点，也是 Agent 编写时遵循的结构。
//
//go:embed operator_template.py
var operatorTemplate string

var scriptParameterName = regexp.MustCompile(`^[\p{Han}A-Za-z_][\p{Han}\w]{0,39}$`)

// scriptTest 是编辑者填写的测试输入，随草稿保存，不进入发布的版本。
type scriptTest struct {
	Rows   []body         `json:"rows"`
	Params map[string]any `json:"params,omitempty"`
}

// scriptTurn 是与 Agent 的一轮对话：用户的要求，以及 Agent 对改动的说明或提出的问题。
type scriptTurn struct {
	Requirement string `json:"requirement"`
	Reply       string `json:"reply"`
}

// trimHistory 只保留最近的若干轮，并限制每段长度。
func trimHistory(history []scriptTurn, limit int) []scriptTurn {
	out := []scriptTurn{}
	for _, turn := range history[max(0, len(history)-limit):] {
		out = append(out, scriptTurn{truncateRunes(turn.Requirement, 2000), truncateRunes(turn.Reply, 1000)})
	}
	return out
}

// scriptInput 是脚本算子各操作共用的请求体。
type scriptInput struct {
	Definition  engine.CustomOperator `json:"definition"`
	Test        scriptTest            `json:"test"`
	Revision    int                   `json:"revision"`
	Proof       string                `json:"proof"`
	Requirement string                `json:"requirement"`
	History     []scriptTurn          `json:"history"`
	// KeepRows 表示测试数据由用户提供：Agent 修改后继续用它测试，不替换，也不把含数据取值的报错交给模型。
	KeepRows bool `json:"keepRows"`
	// Composite 表示新建组合算子；已有步骤的定义自动识别。
	Composite bool `json:"composite"`
}

// normalizeOperator 整理并校验定义，含步骤的为组合算子，其余为脚本算子。返回值只含两者使用的字段，
// 客户端不能夹带版本号或旧的声明式步骤；catalog 是可以放进组合算子的已发布算子。
func normalizeOperator(d engine.CustomOperator, catalog []engine.CustomOperator) (engine.CustomOperator, error) {
	out := engine.CustomOperator{Code: strings.TrimSpace(d.Code), Name: strings.TrimSpace(d.Name), Description: strings.TrimSpace(d.Description),
		Category: d.Category, Output: strings.TrimSpace(d.Output)}
	if len(d.Flow) == 0 {
		out.Script = strings.ReplaceAll(d.Script, "\r\n", "\n")
	}
	if d.Origin == "agent" {
		out.Origin, out.Source = d.Origin, truncateRunes(strings.TrimSpace(d.Source), 120)
	}
	if !engine.ValidOperatorIdentity(out.Code, cmp.Or(out.Name, "-")) {
		return out, invalid("编码须以小写字母开头，使用 3 至 48 位小写字母、数字或下划线", "/definition/code")
	}
	if out.Name == "" || utf8.RuneCountInString(out.Name) > 60 {
		return out, invalid("请填写 1 至 60 个字的名称", "/definition/name")
	}
	if out.Description == "" || utf8.RuneCountInString(out.Description) > 1000 {
		return out, invalid("请填写功能描述，不超过 1000 个字", "/definition/description")
	}
	if n := utf8.RuneCountInString(out.Output); n < 4 || n > 600 {
		return out, invalid("请填写输出结果，4 至 600 个字：行数怎样变化，新增或移除哪些字段，取值代表什么", "/definition/output")
	}
	if categoryName(out.Category) == "" {
		return out, invalid("请选择用途类别", "/definition/category")
	}
	if len(d.Parameters) > 12 {
		return out, invalid("参数最多 12 个", "/definition/parameters")
	}
	for _, p := range d.Parameters {
		p.Name, p.Description = strings.TrimSpace(p.Name), strings.TrimSpace(p.Description)
		if !scriptParameterName.MatchString(p.Name) || slices.ContainsFunc(out.Parameters, func(q engine.ScriptParameter) bool { return q.Name == p.Name }) {
			return out, invalid("参数名须以文字或下划线开头，只含文字、数字与下划线，且不能重复", "/definition/parameters")
		}
		if !slices.Contains([]string{"field", "text", "number", "boolean", "date"}, p.Type) || utf8.RuneCountInString(p.Description) > 200 {
			return out, invalid("参数「"+p.Name+"」的类型或说明无效", "/definition/parameters")
		}
		if text, ok := p.Default.(string); ok && strings.TrimSpace(text) == "" {
			p.Default = nil
		}
		if p.Default != nil {
			if _, err := scriptValue(p, p.Default); err != nil {
				return out, invalid("默认值无效："+err.Error(), "/definition/parameters")
			}
		}
		// 没有默认值的字段参数必须由编排者指定，否则脚本读不到输入。
		if p.Type == "field" && p.Default == nil {
			p.Required = true
		}
		out.Parameters = append(out.Parameters, p)
	}
	if len(d.Flow) > 0 {
		if err := normalizeComposite(&out, d.Flow, catalog, d.Operators); err != nil {
			return out, err
		}
	} else if strings.TrimSpace(out.Script) == "" || len(out.Script) > scriptSourceLimit {
		return out, invalid("请填写 Python 脚本，不超过 32 KB", "/definition/script")
	}
	// 与数据库往返后的形式一致，保证指纹稳定。
	raw, _ := json.Marshal(out)
	out = engine.CustomOperator{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, err
	}
	out.Example = scriptUsage(out)
	return out, nil
}

// scriptUsage 按编码与参数生成在算子链中的写法，与内置算子的调用样式一致。没有默认值的参数以「参数名」占位。
func scriptUsage(d engine.CustomOperator) string {
	parts := make([]string, 0, len(d.Parameters))
	for _, p := range d.Parameters {
		value := p.Default
		if value == nil {
			value = p.Name
		} else if converted, err := scriptValue(p, value); err == nil {
			value = converted
		}
		raw, _ := json.Marshal(value)
		parts = append(parts, string(raw))
	}
	return "." + d.Code + "(" + strings.Join(parts, ", ") + ")"
}

// scriptStep 给出编排时可以直接照用的加工步骤，参数取默认值，没有默认值的以参数名占位。
func scriptStep(d engine.CustomOperator) body {
	args := body{}
	for _, p := range d.Parameters {
		if args[p.Name] = p.Default; p.Default == nil {
			args[p.Name] = "<" + p.Name + ">"
		}
	}
	return body{"op": "custom", "operator": d.Code, "version": d.Version, "args": args}
}

// scriptCatalog 读取当前账号已发布且未停用的脚本算子与组合算子，逐项核对内容与登记摘要。
func (rq *request) scriptCatalog() ([]engine.CustomOperator, error) {
	rows, err := rq.tx.Query(rq.r.Context(), `SELECT definition,digest FROM rulehub_operator_versions
		WHERE tenant_id=$1 AND owner_id=$2 AND retired_at IS NULL AND (definition ? 'script' OR definition ? 'flow') ORDER BY code,version DESC`, rq.tenant.ID, rq.account.user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []engine.CustomOperator
	for rows.Next() {
		var d engine.CustomOperator
		var digest string
		if err := rows.Scan(&d, &digest); err != nil {
			return nil, err
		}
		if jsonFingerprint(d) != digest {
			return nil, blockedPlan("自订算子版本与登记内容不一致")
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

// availableScripts 返回编排可用的算子：每个编码只提供最新版本。
func (s *Server) availableScripts(rq *request) (*scriptSet, error) {
	all, err := rq.scriptCatalog()
	if err != nil {
		return nil, err
	}
	var latest []engine.CustomOperator
	for _, d := range all {
		if !slices.ContainsFunc(latest, func(other engine.CustomOperator) bool { return other.Code == d.Code }) {
			latest = append(latest, d)
		}
	}
	return &scriptSet{ctx: context.WithoutCancel(rq.r.Context()), list: latest, run: runScript}, nil
}

// sealedScripts 使用链路中封存的算子定义，与当前目录无关。
func (s *Server) sealedScripts(ctx context.Context, list []engine.CustomOperator) *scriptSet {
	if len(list) == 0 {
		return nil
	}
	return &scriptSet{ctx: ctx, list: list, run: runScript}
}

// scriptDraft 是一份保存的草稿。
type scriptDraft struct {
	Definition engine.CustomOperator `json:"definition"`
	Test       scriptTest            `json:"test"`
	History    []scriptTurn          `json:"history"`
	Revision   int                   `json:"revision"`
	Updated    time.Time             `json:"updated"`
	// Changed 表示草稿与最新发布版本不同，或还没有发布过。
	Changed bool `json:"changed"`
}

// scriptVersion 是一个已发布版本。
type scriptVersion struct {
	Definition engine.CustomOperator `json:"definition"`
	Published  time.Time             `json:"published"`
	Retired    *time.Time            `json:"retired,omitempty"`
	References []string              `json:"references,omitempty"`
}

// scriptList 按编码汇总当前账号的草稿与版本，最近更新的在前。kind 为 script 或 flow，分别列出自订算子与组合算子。
func (rq *request) scriptList(kind string) ([]body, error) {
	ctx := rq.r.Context()
	type entry struct {
		code     string
		draft    *scriptDraft
		versions []scriptVersion
		at       time.Time
	}
	items := map[string]*entry{}
	at := func(code string, when time.Time) *entry {
		e := items[code]
		if e == nil {
			e = &entry{code: code}
			items[code] = e
		}
		if when.After(e.at) {
			e.at = when
		}
		return e
	}
	consumers := operatorConsumers(rq)
	if err := rq.composedIn(consumers); err != nil {
		return nil, err
	}
	rows, err := rq.tx.Query(ctx, `SELECT definition,published_at,retired_at FROM rulehub_operator_versions
		WHERE tenant_id=$1 AND owner_id=$2 AND definition ? $3 ORDER BY code,version DESC`, rq.tenant.ID, rq.account.user, kind)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var v scriptVersion
		if err := rows.Scan(&v.Definition, &v.Published, &v.Retired); err != nil {
			rows.Close()
			return nil, err
		}
		v.References = consumers[jsonFingerprint(v.Definition)]
		slices.Sort(v.References)
		e := at(v.Definition.Code, v.Published)
		e.versions = append(e.versions, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = rq.tx.Query(ctx, `SELECT definition,test,history,revision,updated_at FROM rulehub_script_drafts WHERE tenant_id=$1 AND owner_id=$2 AND definition ? $3`, rq.tenant.ID, rq.account.user, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		d := &scriptDraft{Changed: true}
		if err := rows.Scan(&d.Definition, &d.Test, &d.History, &d.Revision, &d.Updated); err != nil {
			return nil, err
		}
		e := at(d.Definition.Code, d.Updated)
		e.draft = d
		if len(e.versions) > 0 {
			latest := e.versions[0].Definition
			latest.Version = 0
			d.Changed = jsonFingerprint(latest) != jsonFingerprint(d.Definition)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	list := make([]*entry, 0, len(items))
	for _, e := range items {
		list = append(list, e)
	}
	slices.SortFunc(list, func(a, b *entry) int { return cmp.Or(b.at.Compare(a.at), strings.Compare(a.code, b.code)) })
	out := make([]body, 0, len(list))
	for _, e := range list {
		item := body{"code": e.code, "versions": e.versions}
		if e.draft != nil {
			item["draft"] = e.draft
		}
		out = append(out, item)
	}
	return out, nil
}

// composable 列出可以放进组合算子的脚本算子版本，不含脚本内容。
func composable(list []engine.CustomOperator) []engine.CustomOperator {
	out := []engine.CustomOperator{}
	for _, d := range list {
		if len(d.Flow) == 0 {
			d.Script = ""
			out = append(out, d)
		}
	}
	return out
}

// scriptProof 签发或核对测试凭证：绑定账号、定义与测试时间，发布时无须再次执行脚本。
func (s *Server) scriptProof(rq *request, d engine.CustomOperator, at time.Time) string {
	mac := hmac.New(sha256.New, s.cursorKey)
	stamp := strconv.FormatInt(at.Unix(), 10)
	mac.Write([]byte(strings.Join([]string{"script-operator", rq.tenant.ID, rq.account.user, jsonFingerprint(d), stamp}, "\x00")))
	return stamp + "." + hex.EncodeToString(mac.Sum(nil))
}

// proven 核对凭证属于当前定义且仍在有效期内。
func (s *Server) proven(rq *request, d engine.CustomOperator, proof string) bool {
	stamp, _, _ := strings.Cut(proof, ".")
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return false
	}
	at := time.Unix(seconds, 0)
	return time.Since(at) < scriptProofAge && time.Until(at) < time.Minute && hmac.Equal([]byte(proof), []byte(s.scriptProof(rq, d, at)))
}

// testScript 用测试输入执行一次。参数问题与脚本报错都作为测试结果返回，便于在页面就地修改。
func (s *Server) testScript(rq *request, d engine.CustomOperator, test scriptTest) (body, error) {
	if len(test.Rows) == 0 || len(test.Rows) > scriptTestRows {
		return nil, invalid(fmt.Sprintf("请提供 1 至 %d 行测试数据", scriptTestRows), "/test/rows")
	}
	if len(d.Flow) > 0 {
		return s.testComposite(rq, d, test, runScript)
	}
	failed := func(f *scriptFailure, log string, millis int) body {
		return body{"ok": false, "error": f, "message": f.Error(), "log": log, "millis": millis}
	}
	params, err := scriptArguments(d, test.Params)
	if err != nil {
		return failed(&scriptFailure{Message: err.Error()}, "", 0), nil
	}
	columns := testColumns(test.Rows)
	step := mcpProcessStep{call: &scriptCall{definition: d, params: params}}
	var last scriptResult
	step.call.set = &scriptSet{ctx: rq.r.Context(), run: func(ctx context.Context, task scriptTask) (scriptResult, error) {
		task.Template = true
		last, err = runScript(ctx, task)
		return last, err
	}}
	rows := make([]processedRow, len(test.Rows))
	for i, row := range test.Rows {
		rows[i] = processedRow{data: row, src: []int{i + 1}}
	}
	before := columns
	output, columns, detail, err := processCustom(rows, columns, step)
	if last.Failure != nil {
		return failed(last.Failure, last.Log, last.Millis), nil
	}
	var missing missingFieldError
	if errors.As(err, &missing) {
		return failed(&scriptFailure{Message: missing.message + "。「字段」类型只用于读取输入；新增字段的名称请改用「文本」类型"}, "", 0), nil
	}
	if err != nil {
		return nil, err
	}
	names := make([]body, 0, len(columns))
	for _, c := range columns {
		names = append(names, body{"name": cmp.Or(c.Label, c.Field), "type": c.Type})
	}
	return body{"ok": true, "inputRows": len(rows), "outputRows": len(output), "columns": names, "rows": previewCells(output, columns, 100), "log": last.Log, "millis": last.Millis,
		"traced": detail["traced"], "changes": columnChanges(before, columns), "agentCard": scriptCard(d),
		"proof": s.scriptProof(rq, d, time.Now())}, nil
}

// columnChanges 列出算子实际新增与移除的字段，供编辑者核对「输出结果」写得是否相符。
func columnChanges(before, after []engine.Column) body {
	missing := func(from, in []engine.Column) []string {
		out := []string{}
		for _, c := range from {
			if !slices.ContainsFunc(in, func(other engine.Column) bool { return other.Field == c.Field }) {
				out = append(out, cmp.Or(c.Label, c.Field))
			}
		}
		return out
	}
	return body{"added": missing(after, before), "removed": missing(before, after)}
}

// testColumns 由测试数据推断字段与类型，字段按首行的名称排序，后续行新增的字段排在后面。
func testColumns(rows []body) []engine.Column {
	var columns []engine.Column
	typed := make([]processedRow, len(rows))
	for i, row := range rows {
		typed[i] = processedRow{data: row}
	}
	seen := map[string]bool{}
	for _, row := range rows {
		keys := make([]string, 0, len(row))
		for key := range row {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			if !seen[key] && key != scriptRowKey {
				seen[key] = true
				columns = append(columns, engine.Column{Field: key, Label: key, Type: cmp.Or(scriptColumnType(typed, key), "string")})
			}
		}
	}
	return columns
}

// scriptRequest 处理脚本算子的列表、测试、保存、发布、删除草稿与 Agent 编写。
func (s *Server) scriptRequest(rq *request, action string) (any, int, error) {
	if action == "scripts" && rq.r.Method == http.MethodGet {
		items, err := rq.scriptList("script")
		if err != nil {
			return nil, 0, err
		}
		return body{"items": items, "categories": operatorCategories, "template": operatorTemplate, "modules": scriptModules(rq.r.Context())}, 200, nil
	}
	if action == "script-composites" && rq.r.Method == http.MethodGet {
		items, err := rq.scriptList("flow")
		if err != nil {
			return nil, 0, err
		}
		list, err := rq.scriptCatalog()
		if err != nil {
			return nil, 0, err
		}
		return body{"items": items, "categories": operatorCategories, "operators": composable(list)}, 200, nil
	}
	if rq.r.Method != http.MethodPost {
		return nil, 0, missing()
	}
	var input scriptInput
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	ctx := rq.r.Context()
	if action == "script-remove" {
		tag, err := rq.tx.Exec(ctx, `DELETE FROM rulehub_script_drafts WHERE tenant_id=$1 AND owner_id=$2 AND code=$3 AND revision=$4`, rq.tenant.ID, rq.account.user, input.Definition.Code, input.Revision)
		if err != nil {
			return nil, 0, err
		}
		if tag.RowsAffected() != 1 {
			return nil, 0, issue(409, "VERSION_CONFLICT", "草稿已更新或删除，请刷新后再操作", "")
		}
		rq.audit("operator.deleteDraft", input.Definition.Code)
		return body{"deleted": true}, 200, nil
	}
	list, err := rq.scriptCatalog()
	if err != nil {
		return nil, 0, err
	}
	d, err := normalizeOperator(input.Definition, list)
	if err != nil {
		return nil, 0, err
	}
	switch action {
	case "script-test":
		_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(2 * time.Minute))
		out, err := s.testScript(rq, d, input.Test)
		return out, 200, err
	case "script-save", "script-publish":
		if len(input.Test.Rows) > scriptTestRows {
			return nil, 0, invalid(fmt.Sprintf("测试数据最多 %d 行", scriptTestRows), "/test/rows")
		}
		if err := rq.saveScriptDraft(d, input.Test, trimHistory(input.History, scriptHistoryLimit), input.Revision); err != nil {
			return nil, 0, err
		}
		if action == "script-save" {
			rq.audit("operator.save", d.Code)
			return body{"revision": input.Revision + 1}, 200, nil
		}
		if !s.proven(rq, d, input.Proof) {
			return nil, 0, issue(409, "SCRIPT_TEST_REQUIRED", "请先用当前内容测试通过，再发布（测试结果 30 分钟内有效）", "/proof")
		}
		version, err := rq.publishScript(d, input.Proof)
		if err != nil {
			return nil, 0, err
		}
		rq.audit("operator.publish", d.Code)
		d.Version = version
		s.operatorVectors.index(s, rq.tenant.ID, rq.account.user, []engine.CustomOperator{d})
		return body{"version": version, "revision": input.Revision + 1}, 200, nil
	}
	return nil, 0, missing()
}

// saveScriptDraft 按修订号保存草稿。修订为 0 表示新建，编码已存在时拒绝，避免覆盖另一份算子。
func (rq *request) saveScriptDraft(d engine.CustomOperator, test scriptTest, history []scriptTurn, revision int) error {
	ctx := rq.r.Context()
	conflict := issue(409, "VERSION_CONFLICT", "草稿已在别处更新，请刷新后再操作", "/revision")
	if revision == 0 {
		// 已发布但没有草稿的算子可以从发布版本继续编辑；另一类算子已使用的编码则不能占用。
		kind := "script"
		if len(d.Flow) > 0 {
			kind = "flow"
		}
		var other bool
		if err := rq.tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM rulehub_operator_versions WHERE tenant_id=$1 AND owner_id=$2 AND code=$3 AND NOT definition ? $4)`,
			rq.tenant.ID, rq.account.user, d.Code, kind).Scan(&other); err != nil {
			return err
		}
		if other {
			return invalid("该编码已被其他算子使用，请换一个编码", "/definition/code")
		}
		tag, err := rq.tx.Exec(ctx, `INSERT INTO rulehub_script_drafts(tenant_id,owner_id,code,definition,test,history,revision) VALUES($1,$2,$3,$4,$5,$6,1) ON CONFLICT DO NOTHING`,
			rq.tenant.ID, rq.account.user, d.Code, d, test, history)
		if err == nil && tag.RowsAffected() != 1 {
			return invalid("已有使用该编码的算子，请换一个编码，或打开已有算子修改", "/definition/code")
		}
		return err
	}
	tag, err := rq.tx.Exec(ctx, `UPDATE rulehub_script_drafts SET definition=$4,test=$5,history=$7,revision=revision+1,updated_at=now()
		WHERE tenant_id=$1 AND owner_id=$2 AND code=$3 AND revision=$6`, rq.tenant.ID, rq.account.user, d.Code, d, test, revision, history)
	if err == nil && tag.RowsAffected() != 1 {
		return conflict
	}
	return err
}

// publishScript 分配下一个版本号并登记。内容与最新版本相同时拒绝，避免产生重复版本。
func (rq *request) publishScript(d engine.CustomOperator, proof string) (int, error) {
	ctx := rq.r.Context()
	var latest engine.CustomOperator
	err := rq.tx.QueryRow(ctx, `SELECT definition FROM rulehub_operator_versions WHERE tenant_id=$1 AND owner_id=$2 AND code=$3 ORDER BY version DESC LIMIT 1`,
		rq.tenant.ID, rq.account.user, d.Code).Scan(&latest)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	number := latest.Version + 1
	latest.Version = 0
	if number > 1 && jsonFingerprint(latest) == jsonFingerprint(d) {
		return 0, issue(409, "SCRIPT_UNCHANGED", fmt.Sprintf("内容与已发布的 v%d 相同，无需再次发布", number-1), "")
	}
	d.Version = number
	_, err = rq.tx.Exec(ctx, `INSERT INTO rulehub_operator_versions(tenant_id,owner_id,code,version,definition,digest,verification) VALUES($1,$2,$3,$4,$5,$6,$7)`,
		rq.tenant.ID, rq.account.user, d.Code, number, d, jsonFingerprint(d), digest(proof))
	return number, err
}

// categoryNames 给出用途类别的键与名称，供编写技能选择。
func categoryNames() body {
	out := body{}
	for _, c := range operatorCategories {
		out[c.Key] = c.Name
	}
	return out
}

// designScript 由算子编写技能（operator-authoring）或算子组合技能（operator-composition）编写、继续修改一个算子：技能经 MCP 读取要求、在隔离环境中测试并提交。
// 只提供要求、当前定义、修改记录与字段名称；用户提供的测试数据只用于执行，取值不进入对话。
// 结果只填入编辑器，是否发布由用户测试后决定。
func (s *Server) designScript(rq *request) (any, int, error) {
	var input scriptInput
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	requirement := strings.TrimSpace(input.Requirement)
	if requirement == "" || utf8.RuneCountInString(requirement) > 2000 {
		return nil, 0, invalid("请填写 1 至 2000 字的要求", "/requirement")
	}
	if len(input.Test.Rows) > scriptTestRows {
		return nil, 0, invalid(fmt.Sprintf("测试数据最多 %d 行", scriptTestRows), "/test/rows")
	}
	published, err := rq.scriptCatalog()
	if err != nil {
		return nil, 0, err
	}
	if err := rq.tx.Commit(rq.r.Context()); err != nil {
		return nil, 0, err
	}
	defer requestDeadline(rq, 2*scriptAuthorAttemptBudget+30*time.Second)()
	rq.acceptPreviewStream()

	keepRows := input.KeepRows && len(input.Test.Rows) > 0
	composite := input.Composite || len(input.Definition.Flow) > 0
	request := body{"requirement": requirement, "categories": categoryNames(), "keepRows": keepRows}
	if composite {
		cards := []body{}
		for _, d := range composable(published) {
			if !slices.ContainsFunc(cards, func(b body) bool { return b["operator"] == d.Code }) {
				cards = append(cards, scriptCard(d))
			}
		}
		request["operators"] = cards
	} else {
		request["template"], request["modules"] = operatorTemplate, scriptModules(rq.r.Context())
	}
	handler := &scriptAuthorHandler{request: request, composite: composite,
		normalize: func(d engine.CustomOperator) (engine.CustomOperator, error) { return normalizeOperator(d, published) },
		test:      func(d engine.CustomOperator, test scriptTest) (body, error) { return s.testScript(rq, d, test) }}
	title := cmp.Or(strings.TrimSpace(input.Definition.Name), "新算子")
	if strings.TrimSpace(input.Definition.Script) != "" || len(input.Definition.Flow) > 0 {
		current := input.Definition
		// 所用算子的说明另由 operators 提供，不重复传递其定义与脚本。
		current.Operators = nil
		handler.code = strings.TrimSpace(current.Code)
		request["current"] = current
	}
	if len(input.History) > 0 {
		request["history"] = trimHistory(input.History, scriptHistoryPrompt)
	}
	if columns := testColumns(input.Test.Rows); len(columns) > 0 {
		fields := []body{}
		for _, c := range columns {
			fields = append(fields, body{"name": c.Field, "type": c.Type})
		}
		request["fields"] = fields
	}
	if keepRows {
		handler.rows = input.Test.Rows
	}
	existing := []body{}
	for _, d := range published {
		if d.Code != handler.code && !slices.ContainsFunc(existing, func(b body) bool { return b["code"] == d.Code }) {
			existing = append(existing, body{"code": d.Code, "name": d.Name, "description": d.Description})
		}
	}
	request["existingOperators"] = existing

	var activity func(piActivity) error
	if stream := rq.previewStream; stream != nil {
		activity = stream.sendPiActivity
	}
	outcome, err := s.runScriptAuthor(rq.r.Context(), mcpSessionMeta{TenantID: rq.tenant.ID, Actor: rq.account.user, Mode: "preview"}, title, handler, activity)
	if err != nil {
		return nil, 0, err
	}
	if len(outcome.Questions) > 0 {
		return body{"questions": outcome.Questions}, 200, nil
	}
	return body{"definition": outcome.Definition, "test": outcome.Test, "result": outcome.Result, "summary": outcome.Summary}, 200, nil
}
