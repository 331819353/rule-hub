package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	sceneSearchTimeout    = 4 * time.Second
	sceneEmbeddingTimeout = 3 * time.Second
	sceneEmbeddingBatch   = 16
	sceneEmbeddingBuild   = 48
	sceneEmbeddingBody    = 2 << 20
	sceneMinSimilarity    = 0.4
)

type sceneSearchCandidate struct {
	Code        string
	Name        string
	Description string
	Revision    int
	Tags        []string
}

type sceneSearch struct {
	url, model, cacheModel, apiKey string
	client                         *http.Client
}

func newSceneSearch(endpoint, model, apiKey string) (*sceneSearch, error) {
	endpoint, model, apiKey = strings.TrimSpace(endpoint), strings.TrimSpace(model), strings.TrimSpace(apiKey)
	if endpoint == "" && model == "" && apiKey == "" {
		return nil, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || strings.ContainsAny(endpoint, "?#") || model == "" || len(model) > 256 || len(apiKey) > 4096 ||
		strings.IndexFunc(apiKey, unicode.IsControl) >= 0 {
		return nil, errors.New("invalid scene embedding configuration")
	}
	if u.Scheme == "http" && !net.ParseIP(u.Hostname()).IsLoopback() {
		return nil, errors.New("scene embeddings require HTTPS outside loopback")
	}
	endpointHash := sha256.Sum256([]byte(u.String()))
	return &sceneSearch{
		url: u.String(), model: model, cacheModel: model + "@" + hex.EncodeToString(endpointHash[:]), apiKey: apiKey,
		client: &http.Client{
			Transport:     &http.Transport{MaxResponseHeaderBytes: 64 << 10, IdleConnTimeout: 30 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (s *sceneSearch) rank(ctx context.Context, db *pgxpool.Pool, tenantID, query string, tags []string, candidates []sceneSearchCandidate) []string {
	filtered := make([]sceneSearchCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if matchesSceneTags(candidate.Tags, tags) {
			filtered = append(filtered, candidate)
		}
	}
	query = strings.TrimSpace(query)
	var semantic map[string]float64
	if s != nil && db != nil && query != "" && len(filtered) > 0 {
		semantic = s.vectorScores(ctx, db, tenantID, query, filtered)
	}

	type match struct {
		code  string
		score float64
	}
	normalizedQuery := strings.ToLower(query)
	terms := strings.FieldsFunc(normalizedQuery, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	slices.Sort(terms)
	terms = slices.Compact(terms)
	matches := make([]match, 0, len(filtered))
	for _, candidate := range filtered {
		score := sceneKeywordScore(candidate, normalizedQuery, terms)
		if similarity := semantic[candidate.Code]; similarity >= sceneMinSimilarity {
			score += similarity
		}
		if query == "" || score > 0 {
			matches = append(matches, match{candidate.Code, score})
		}
	}
	slices.SortStableFunc(matches, func(a, b match) int {
		if a.score > b.score {
			return -1
		}
		if a.score < b.score {
			return 1
		}
		return 0
	})
	codes := make([]string, 0, len(matches))
	for _, item := range matches {
		codes = append(codes, item.code)
	}
	return codes
}

func matchesSceneTags(actual, required []string) bool {
	for _, tag := range required {
		if tag != "" && !slices.Contains(actual, tag) {
			return false
		}
	}
	return true
}

func sceneKeywordScore(candidate sceneSearchCandidate, query string, terms []string) float64 {
	if query == "" {
		return 0
	}
	name, description := strings.ToLower(candidate.Name), strings.ToLower(candidate.Description)
	switch {
	case strings.Contains(name, query):
		return 1.2
	case strings.Contains(description, query):
		return 1
	}
	found := 0
	for _, term := range terms {
		if strings.Contains(name, term) || strings.Contains(description, term) {
			found++
		}
	}
	if found == 0 {
		return 0
	}
	return 0.8 * float64(found) / float64(len(terms))
}

func (s *sceneSearch) vectorScores(ctx context.Context, db *pgxpool.Pool, tenantID, query string, candidates []sceneSearchCandidate) map[string]float64 {
	codes, revisions := make([]string, 0, len(candidates)), make([]int32, 0, len(candidates))
	descriptions := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		description := strings.TrimSpace(candidate.Description)
		if description == "" || candidate.Revision < 1 || candidate.Revision > math.MaxInt32 {
			continue
		}
		codes = append(codes, candidate.Code)
		revisions = append(revisions, int32(candidate.Revision))
		descriptions = append(descriptions, sceneEmbeddingText(description))
	}
	if len(codes) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, sceneSearchTimeout)
	defer cancel()
	rows, err := db.Query(ctx, `
		SELECT e.scene_code, vector_dims(e.embedding)
		FROM rulehub_scene_embeddings e
		JOIN unnest($3::text[], $4::integer[]) AS c(code, revision)
		  ON e.scene_code = c.code AND e.draft_revision = c.revision
		WHERE e.tenant_id = $1 AND e.model = $2`, tenantID, s.cacheModel, codes, revisions)
	if err != nil {
		return nil
	}
	cached := make(map[string]int)
	for rows.Next() {
		var code string
		var dimension int
		if err := rows.Scan(&code, &dimension); err != nil {
			rows.Close()
			return nil
		}
		cached[code] = dimension
	}
	if rows.Err() != nil {
		return nil
	}

	embedCtx, cancelEmbedding := context.WithTimeout(ctx, sceneEmbeddingTimeout)
	defer cancelEmbedding()
	var missing []int
	input := []string{sceneEmbeddingText(query)}
	for i, code := range codes {
		if cached[code] == 0 {
			missing = append(missing, i)
			if len(input) < sceneEmbeddingBatch {
				input = append(input, descriptions[i])
			}
		}
	}
	vectors := s.embed(embedCtx, input)
	if len(vectors) == 0 && len(input) > 1 {
		vectors = s.embed(embedCtx, input[:1])
	}
	if len(vectors) == 0 {
		return nil
	}
	queryVector := vectors[0]
	if len(vectors) > 1 {
		s.cacheVectors(ctx, db, tenantID, codes, revisions, missing[:len(vectors)-1], vectors[1:])
		missing = missing[len(vectors)-1:]
	}
	for i, code := range codes {
		if dimension := cached[code]; dimension != 0 && dimension != len(queryVector) {
			missing = append(missing, i)
		}
	}
	budget := min(len(missing), sceneEmbeddingBuild-len(vectors)+1)
	for indexes := range slices.Chunk(missing[:budget], sceneEmbeddingBatch) {
		batch := make([]string, 0, len(indexes))
		for _, i := range indexes {
			batch = append(batch, descriptions[i])
		}
		vectors := s.embed(embedCtx, batch)
		if len(vectors) == 0 || len(vectors[0]) != len(queryVector) {
			break
		}
		s.cacheVectors(ctx, db, tenantID, codes, revisions, indexes, vectors)
	}
	cancelEmbedding()

	rows, err = db.Query(ctx, `
		SELECT e.scene_code,
			CASE WHEN vector_dims(e.embedding) = $6 THEN 1 - (e.embedding <=> $5::text::vector) END
		FROM rulehub_scene_embeddings e
		JOIN unnest($3::text[], $4::integer[]) AS c(code, revision)
		  ON e.scene_code = c.code AND e.draft_revision = c.revision
		WHERE e.tenant_id = $1 AND e.model = $2`, tenantID, s.cacheModel, codes, revisions, vectorText(queryVector), len(queryVector))
	if err != nil {
		return nil
	}
	defer rows.Close()
	scores := make(map[string]float64)
	for rows.Next() {
		var code string
		var score *float64
		if err := rows.Scan(&code, &score); err != nil {
			return nil
		}
		if score != nil && !math.IsNaN(*score) && !math.IsInf(*score, 0) {
			scores[code] = *score
		}
	}
	if rows.Err() != nil {
		return nil
	}
	return scores
}

func sceneEmbeddingText(value string) string {
	const maxBytes = 3072
	if len(value) <= maxBytes {
		return value
	}
	end := maxBytes
	for !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end]
}

func (s *sceneSearch) embed(ctx context.Context, input []string) [][]float32 {
	if len(input) == 0 {
		return nil
	}
	data, _ := json.Marshal(struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}{s.model, input})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(data))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if s.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.apiKey)
	}
	response, err := s.client.Do(req)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, sceneEmbeddingBody+1))
	if err != nil || len(raw) > sceneEmbeddingBody {
		return nil
	}
	var result struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &result) != nil || len(result.Data) != len(input) {
		return nil
	}
	vectors := make([][]float32, len(input))
	dimension := len(result.Data[0].Embedding)
	if dimension == 0 || dimension > 16000 {
		return nil
	}
	for _, row := range result.Data {
		if row.Index < 0 || row.Index >= len(vectors) || vectors[row.Index] != nil ||
			len(row.Embedding) != dimension || !validSceneVector(row.Embedding) {
			return nil
		}
		vectors[row.Index] = row.Embedding
	}
	return vectors
}

func validSceneVector(vector []float32) bool {
	var norm float64
	for _, value := range vector {
		x := float64(value)
		norm += x * x
	}
	return norm > 0 && !math.IsNaN(norm) && !math.IsInf(norm, 0)
}

func vectorText(v []float32) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func (s *sceneSearch) cacheVectors(ctx context.Context, db *pgxpool.Pool, tenantID string, candidates []string, revisions []int32, indexes []int, vectors [][]float32) {
	codes, versions, embeddings := make([]string, len(indexes)), make([]int32, len(indexes)), make([]string, len(indexes))
	for n, i := range indexes {
		codes[n], versions[n], embeddings[n] = candidates[i], revisions[i], vectorText(vectors[n])
	}
	_, _ = db.Exec(ctx, `
		INSERT INTO rulehub_scene_embeddings (tenant_id, scene_code, draft_revision, model, embedding)
		SELECT $1, c.code, c.revision, $2, c.features::vector
		FROM unnest($3::text[], $4::integer[], $5::text[]) AS c(code, revision, features)
		ON CONFLICT (tenant_id, scene_code, draft_revision, model)
		DO UPDATE SET embedding = EXCLUDED.embedding`, tenantID, s.cacheModel, codes, versions, embeddings)
}
