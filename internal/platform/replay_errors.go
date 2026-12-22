package platform

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// processStepError 记录加工计划中失败的步骤。Error 沿用给编排智能体的说明；
// 发布后重放失败时，页面改用 replayFailure 整理的业务说明。
type processStepError struct {
	index int
	op    string
	err   error
	// hint 只提供给智能体，列出该步可用的字段。
	hint string
}

func (e *processStepError) Error() string {
	return fmt.Sprintf("step %d (%s): %v%s", e.index, cmp.Or(e.op, "?"), e.err, e.hint)
}
func (e *processStepError) Unwrap() error { return e.err }

// replayReasons 把重放时可能遇到的执行错误改写为业务说明。已是中文的错误和没有列出的错误保留原文。
var replayReasons = []struct {
	pattern *regexp.Regexp
	text    string
}{
	{regexp.MustCompile(`unknown (?:[A-Za-z]+ )?field "([^"]*)" in .+$`), "被关联的数据中没有字段「$1」"},
	{regexp.MustCompile(`unknown (?:[A-Za-z]+ )?field "([^"]*)"`), "数据中没有字段「$1」"},
	{regexp.MustCompile(`unknown field (\S+)`), "数据中没有字段「$1」"},
	{regexp.MustCompile(`unknown dataset "([^"]*)"`), "要关联的数据集或结果集 $1 不可用"},
	{regexp.MustCompile(`field "([^"]*)" already exists.*$`), "字段「$1」已存在，新增列与它重名"},
	{regexp.MustCompile(`period field "([^"]*)": no value is a recognized period.*$`), "期间字段「$1」中没有可识别的期间，支持 2026、2026-11、202611、2026-W48、2026Q3、2026-11-05 等写法"},
	{regexp.MustCompile(`pivot field "([^"]*)" has more than (\d+) distinct values.*$`), "行转列字段「$1」的不同取值超过 $2 个，请先筛选"},
	{regexp.MustCompile(`pivot column "([^"]*)" clashes with a groupBy field.*$`), "行转列生成的列「$1」与分组字段重名"},
}

// replayReason 返回一步失败的业务说明。整句命中时只留说明，前缀（如 condition expr）对业务人员没有意义。
func replayReason(err error) string {
	message := err.Error()
	for _, r := range replayReasons {
		if at := r.pattern.FindStringSubmatchIndex(message); at != nil {
			return string(r.pattern.ExpandString(nil, r.text, message, at))
		}
	}
	return message
}

// replayFailure 说明已发布链路在本次数据上失败的位置：第几个结果集、第几步、什么操作，以及原因与处理方式。
// 字段缺失多由来源改名或删列引起，附上处理建议，便于直接定位。
func replayFailure(index int, args mcpProcessDatasetArgs, input string, err error) error {
	where := fmt.Sprintf("第 %d 个结果集", index+1)
	if name := strings.TrimSpace(args.Name); name != "" {
		where += "「" + name + "」"
	}
	if input != "" {
		where += "（来自「" + input + "」）"
	}
	reason := replayReason(err)
	var step *processStepError
	if errors.As(err, &step) {
		reason = replayReason(step.err)
		op := step.op
		if name, ok := processOperatorNames[op]; ok {
			op = name
		}
		where += fmt.Sprintf("第 %d 步", step.index)
		if op != "" {
			where += "「" + op + "」"
		}
	}
	reason = strings.TrimRight(reason, "。")
	if strings.Contains(reason, "没有字段「") {
		reason += "。请检查数据源是否改名或删除了该字段，修正后重新编排并发布"
	}
	return fmt.Errorf("%s失败：%s", where, reason)
}
