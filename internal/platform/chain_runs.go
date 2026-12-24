package platform

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// 链路执行记录：分析单元每次编排，以及对外调用中每个单元的链路执行各留一条。只存统计与原因，
// 不存业务数据、参数值与结论内容。算子试算另存于 StudioRuns，由执行记录页一并展示。

const (
	chainRunOrchestrate = "orchestrate"
	chainRunService     = "service"
	// chainRunLimit 是执行记录页一次读取的条数。
	chainRunLimit = 200
	// chainRunCancelled 是主动停止或被新任务取代的执行原因，执行记录页据此与失败区分。
	chainRunCancelled = "执行已取消"
)

// chainRunStats 是一次链路执行的规模：加工步骤数、读取行数与最终输出行数。
type chainRunStats struct {
	Steps, SourceRows, OutputRows int
}

// chainRun 是一条待保存的执行记录。
type chainRun struct {
	chainRunStats
	Kind, Scene, Topic, Actor, ActorName      string
	UnitVersion, ChainVersion, ReleaseVersion int
	Started                                   time.Time
	Error                                     string
}

// optionalNumber 把 0 存为空值：未发布的草稿没有版本号，编排不属于任何 Release。
func optionalNumber(n int) any {
	if n == 0 {
		return nil
	}
	return n
}

// chainRunError 取可以展示给业务人员的失败原因。请求被取消或超时时没有业务错误可用，单独说明。
func chainRunError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return chainRunCancelled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "执行超时"
	}
	// 智能体类失败的 Message 只说结果未生成，执行记录改写为具体原因。
	return conclusionFailureMessage(asProblem(err))
}

// saveChainRun 独立于业务事务写入一条执行记录，因此失败与取消的执行也会留下记录。写入失败只记日志，不影响业务结果。
func (s *Server) saveChainRun(rq *request, run chainRun) {
	if s.store.db == nil || rq.tenant == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rq.r.Context()), 2*time.Second)
	defer cancel()
	_, err := s.store.db.Exec(ctx, `INSERT INTO rulehub_chain_runs
		(run_id,tenant_id,kind,scene_code,topic_code,actor,actor_name,request_id,unit_version,chain_version,release_version,
		 steps,source_rows,output_rows,error,duration_ms,started_at)
		VALUES ($1,$2,$3,$4,NULLIF($5,''),$6,NULLIF($7,''),$8,$9,$10,$11,$12,$13,$14,NULLIF($15,''),$16,$17)`,
		randomToken()[:24], rq.tenant.ID, run.Kind, run.Scene, run.Topic, run.Actor, run.ActorName, rq.id,
		optionalNumber(run.UnitVersion), optionalNumber(run.ChainVersion), optionalNumber(run.ReleaseVersion),
		run.Steps, run.SourceRows, run.OutputRows, run.Error, time.Since(run.Started).Milliseconds(), run.Started.UTC())
	if err != nil {
		slog.Error("chain run log unavailable", "requestId", rq.id, "error", err)
	}
}

// reportRunStats 统计一次编排产出的步骤数与最终输出行数，仍被其他结果使用的中间结果不计入输出。
func reportRunStats(report *topicConclusionReport) (steps, rows int) {
	if report == nil {
		return 0, 0
	}
	intermediate := intermediateIDs(report.ProcessedDatasets)
	for _, p := range report.ProcessedDatasets {
		if p.SupersededBy == "" {
			// 一个结果集可以由多步加工得到，与发布确认、链路图按相同口径计步。
			steps += max(len(p.Steps), 1)
		}
	}
	for _, p := range report.ProcessedDatasets {
		if p.SupersededBy == "" && !intermediate[p.ID] {
			rows += p.RowCount
		}
	}
	return steps, rows
}

// orchestrationFailure 取编排响应中的失败原因：读取成功但没有得到结论时，接口仍返回 200 与 conclusionError。
func orchestrationFailure(result any, err error) string {
	if err != nil {
		return chainRunError(err)
	}
	if view, ok := result.(body); ok {
		message, _ := view["conclusionError"].(string)
		return message
	}
	return ""
}

// chainRuns 返回最近的链路执行。管理员查看全部；其他账号只看自己发起的编排和自己可编辑单元的编排，
// 对外调用涉及调用方身份，与调用日志一致仅限管理员。
// 以 API Key 调用时没有单独的调用方名称，显示该 Key 的名称。
func (s *Server) chainRuns(rq *request) (any, int, error) {
	editable := []string{}
	for code, o := range rq.tenant.Resources["scenes"] {
		if rq.objectAccess(o) == "edit" {
			editable = append(editable, code)
		}
	}
	rows, err := rq.tx.Query(rq.r.Context(), `SELECT run_id,kind,scene_code,COALESCE(topic_code,''),actor,COALESCE(actor_name,(SELECT label FROM rulehub_api_keys WHERE key_id=actor),''),request_id,
			COALESCE(unit_version,0),COALESCE(chain_version,0),COALESCE(release_version,0),steps,source_rows,output_rows,COALESCE(error,''),duration_ms,started_at
		FROM rulehub_chain_runs
		WHERE tenant_id=$1 AND ($2 OR kind=$3 AND (actor=$4 OR scene_code=ANY($5)))
		ORDER BY started_at DESC, run_id LIMIT $6`, rq.tenant.ID, rq.admin(), chainRunOrchestrate, rq.account.user, editable, chainRunLimit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := []body{}
	for rows.Next() {
		var id, kind, scene, topic, actor, actorName, requestID, failure string
		var unitVersion, chainVersion, releaseVersion, steps, sourceRows, outputRows int
		var millis int64
		var at time.Time
		if err := rows.Scan(&id, &kind, &scene, &topic, &actor, &actorName, &requestID, &unitVersion, &chainVersion, &releaseVersion,
			&steps, &sourceRows, &outputRows, &failure, &millis, &at); err != nil {
			return nil, 0, err
		}
		item := body{"id": id, "kind": kind, "sceneCode": scene, "sceneName": scene, "actor": actor, "requestId": requestID,
			"steps": steps, "sourceRows": sourceRows, "outputRows": outputRows, "durationMs": millis, "at": at.UTC()}
		// 名称取当前名称；单元或主题已删除时只给出编码，页面不提供链接。
		if o := rq.tenant.Resources["scenes"][scene]; o != nil && o.DeletedAt == nil && rq.objectAccess(o) != "" {
			item["sceneName"], item["available"] = nameOf(o.Config), true
		}
		// 单元单独对外的调用没有主题，单元名称已在上面给出。
		if kind, _ := splitSubject(topic); topic != "" && kind == subjectTopic {
			item["topicCode"], item["topicName"] = topic, topic
			if o := rq.tenant.Resources["topics"][topic]; o != nil {
				item["topicName"] = nameOf(o.Config)
			}
		}
		for key, value := range map[string]string{"actorName": actorName, "error": failure} {
			if value != "" {
				item[key] = value
			}
		}
		if failure == chainRunCancelled {
			item["cancelled"] = true
		}
		for key, value := range map[string]int{"unitVersion": unitVersion, "chainVersion": chainVersion, "releaseVersion": releaseVersion} {
			if value != 0 {
				item[key] = value
			}
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return listing(items), 200, nil
}
