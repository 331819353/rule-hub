package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

func (s *Server) logCall(rq *request, kind, code, callerID string, start time.Time, result body, err error) {
	status := 200
	var errorCode, sectionCode any
	if err != nil {
		p := asProblem(err)
		status = p.Status
		errorCode = p.Code
		if p.SectionCode != "" {
			sectionCode = p.SectionCode
		}
	}
	count := 0
	if sections, ok := result["sections"].([]body); ok {
		if len(sections) == 1 {
			sectionCode = sections[0]["sectionCode"]
		}
		for _, entry := range sections {
			if rows, ok := entry["rows"].([]engine.Row); ok {
				count += len(rows)
			}
		}
	} else if sections, ok := result["sections"].([]json.RawMessage); ok && len(sections) == 1 {
		// Cached processed sections keep datasets encoded. Only extract the
		// section label for the call log; sourceRowCount already covers the rows.
		var metadata struct{ SectionCode string }
		if json.Unmarshal(sections[0], &metadata) == nil {
			sectionCode = metadata.SectionCode
		}
	}
	if checked, ok := result["sourceRowCount"].(int); ok {
		count = checked
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rq.r.Context()), time.Second)
	defer cancel()
	_, writeErr := s.store.db.Exec(ctx, `
		INSERT INTO rulehub_call_logs
		(request_id, tenant_id, service_type, service_code, caller_id, service_version,
		 section_code, status, error_code, row_count, duration_ms, called_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		rq.id, rq.tenant.ID, objectTypes[kind], code, callerID, result["serviceVersion"],
		sectionCode, status, errorCode, count, time.Since(start).Milliseconds(), start)
	if writeErr != nil {
		slog.Error("external call log unavailable", "requestId", rq.id)
	}
}

func (s *Server) callLogs(rq *request) (any, int, error) {
	if rq.r.Method != http.MethodGet || !rq.admin() {
		return nil, 0, denied()
	}

	query := rq.r.URL.Query()
	limit := 20
	if query.Has("limit") {
		n, ok := positive(query.Get("limit"))
		if !ok || n > 100 {
			return nil, 0, invalid("分页大小须在 1 至 100 之间", "/limit")
		}
		limit = n
	}
	var start, end *time.Time
	for _, bound := range []struct {
		key string
		dst **time.Time
	}{{"start", &start}, {"end", &end}} {
		if query.Has(bound.key) {
			point, err := time.Parse(time.RFC3339, query.Get(bound.key))
			if err != nil {
				return nil, 0, invalid("日期时间须使用 RFC 3339", "/"+bound.key)
			}
			*bound.dst = &point
		}
	}

	rows, err := rq.tx.Query(rq.r.Context(), `
		SELECT request_id, service_type, service_code, caller_id, service_version, section_code,
		       status, error_code, row_count, duration_ms, called_at
		FROM rulehub_call_logs
		WHERE tenant_id = $1 AND ($2 = '' OR request_id = $2) AND ($3 = '' OR service_type = $3)
		  AND ($4 = '' OR service_code = $4) AND ($5 = '' OR caller_id = $5)
		  AND ($6 = '' OR error_code = $6)
		  AND ($7::timestamptz IS NULL OR called_at >= $7) AND ($8::timestamptz IS NULL OR called_at < $8)
		ORDER BY called_at DESC, request_id
		LIMIT $9`,
		rq.tenant.ID, query.Get("requestId"), query.Get("serviceType"), query.Get("serviceCode"),
		query.Get("callerId"), query.Get("errorCode"), start, end, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := []body{}
	for rows.Next() {
		var id, typ, code, callerID string
		var version sql.NullInt64
		var section, errorCode sql.NullString
		var status, count int
		var duration int64
		var at time.Time
		if err := rows.Scan(&id, &typ, &code, &callerID, &version, &section, &status, &errorCode, &count, &duration, &at); err != nil {
			return nil, 0, err
		}
		item := body{"requestId": id, "serviceType": typ, "serviceCode": code, "callerId": callerID,
			"status": status, "rowCount": count, "durationMs": duration, "calledAt": at}
		if version.Valid {
			item["serviceVersion"] = version.Int64
		}
		if section.Valid {
			item["sectionCode"] = section.String
		}
		if errorCode.Valid {
			item["errorCode"] = errorCode.String
		}
		items = append(items, item)
	}
	return listing(items), 200, rows.Err()
}

func auditLogs(rq *request) (any, int, error) {
	query := rq.r.URL.Query()
	var start, end time.Time
	for _, boundary := range []struct {
		key         string
		destination *time.Time
	}{{"start", &start}, {"end", &end}} {
		if query.Has(boundary.key) {
			point, err := time.Parse(time.RFC3339, query.Get(boundary.key))
			if err != nil {
				return nil, 0, invalid("日期时间须使用 RFC 3339", "/"+boundary.key)
			}
			*boundary.destination = point
		}
	}
	items := []auditEntry{}
	// Earlier deployments stored audit entries inside the scope. Read both
	// generations without rewriting historical records at startup.
	optional := func(key string) any {
		if query.Has(key) {
			return query.Get(key)
		}
		return nil
	}
	var from, to *time.Time
	if !start.IsZero() {
		from = &start
	}
	if !end.IsZero() {
		to = &end
	}
	rows, err := rq.tx.Query(rq.r.Context(), `SELECT request_id,actor,action,object_code,occurred_at FROM rulehub_audit_events
	WHERE scope_id=$1 AND ($2::text IS NULL OR request_id=$2) AND ($3::text IS NULL OR actor=$3)
	  AND ($4::text IS NULL OR object_code=$4) AND ($5::text IS NULL OR action=$5)
	  AND ($6::timestamptz IS NULL OR occurred_at >= $6) AND ($7::timestamptz IS NULL OR occurred_at < $7)
	ORDER BY occurred_at DESC,event_id DESC`, rq.tenant.ID, optional("requestId"), optional("actor"), optional("object"), optional("action"), from, to)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var e auditEntry
		if err := rows.Scan(&e.RequestID, &e.Actor, &e.Action, &e.Object, &e.At); err != nil {
			return nil, 0, err
		}
		e.At = e.At.UTC()
		items = append(items, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	for i := len(rq.tenant.Audit) - 1; i >= 0; i-- {
		entry := rq.tenant.Audit[i]
		if (query.Has("requestId") && entry.RequestID != query.Get("requestId")) ||
			(query.Has("actor") && entry.Actor != query.Get("actor")) ||
			(query.Has("object") && entry.Object != query.Get("object")) ||
			(query.Has("action") && entry.Action != query.Get("action")) ||
			(!start.IsZero() && entry.At.Before(start)) || (!end.IsZero() && !entry.At.Before(end)) {
			continue
		}
		entry.At = entry.At.UTC()
		items = append(items, entry)
	}
	if len(rq.tenant.Audit) > 0 {
		slices.SortStableFunc(items, func(a, b auditEntry) int { return b.At.Compare(a.At) })
	}
	if kw := strings.ToLower(strings.TrimSpace(query.Get("q"))); kw != "" {
		filtered := make([]auditEntry, 0, len(items))
		for _, item := range items {
			if strings.Contains(strings.ToLower(item.RequestID+" "+item.Actor+" "+item.Action+" "+item.Object), kw) {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}
	total := len(items)
	if limitText := query.Get("limit"); limitText != "" {
		limit, ok := positive(limitText)
		if ok && limit <= 500 {
			offset := 0
			if off, valid := positive(query.Get("offset")); valid {
				offset = off
			}
			if offset >= len(items) {
				items = []auditEntry{}
			} else {
				endIdx := min(offset+limit, len(items))
				var next any
				if endIdx < total {
					next = strconv.Itoa(endIdx)
				}
				return body{"items": items[offset:endIdx], "nextCursor": next, "total": total}, http.StatusOK, nil
			}
		}
	}
	return body{"items": items, "nextCursor": nil, "total": total}, http.StatusOK, nil
}
