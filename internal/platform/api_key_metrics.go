package platform

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

type apiKeyMetric struct {
	CallerID       string  `json:"callerId"`
	KeyID          string  `json:"keyId"`
	Scope          string  `json:"scope"`
	TopicCode      string  `json:"topicCode"`
	Calls          int64   `json:"calls"`
	SuccessPercent float64 `json:"successPercent"`
	P95Ms          int64   `json:"p95Ms"`
	Timeouts       int64   `json:"timeouts"`
	RateLimited    int64   `json:"rateLimited"`
}

func (s *Server) apiKeyMetrics(rq *request, keyID string) (any, int, error) {
	ctx := rq.r.Context()
	end := time.Now().UTC()
	start := end.Add(-24 * time.Hour)
	rows, err := s.store.db.Query(ctx, `WITH attributed AS (
		SELECT COALESCE(k.bindings -> c.topic_code ->> 'callerId', '') AS caller_id,
		       c.key_id, COALESCE(k.topic_scopes ->> c.topic_code, '') AS scope, c.topic_code,
		       c.status, c.duration_ms
		FROM rulehub_api_key_calls c LEFT JOIN rulehub_api_keys k USING (key_id)
		WHERE c.called_at >= $1 AND c.called_at < $2 AND ($3 = '' OR c.key_id = $3)
	)
	SELECT caller_id, CASE WHEN caller_id = '' THEN key_id ELSE '' END AS fallback_key,
	       scope, topic_code, count(*),
	       round(100.0 * count(*) FILTER (WHERE status BETWEEN 200 AND 299) / count(*), 2)::float8,
	       percentile_disc(0.95) WITHIN GROUP (ORDER BY duration_ms),
	       count(*) FILTER (WHERE status IN (408, 504)), count(*) FILTER (WHERE status = 429)
	FROM attributed GROUP BY caller_id, fallback_key, scope, topic_code
	ORDER BY count(*) DESC, caller_id, fallback_key, scope, topic_code`, start, end, keyID)
	if err != nil {
		return nil, 0, err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[apiKeyMetric])
	if err != nil {
		return nil, 0, err
	}
	return body{"from": start, "to": end, "items": items}, http.StatusOK, nil
}
