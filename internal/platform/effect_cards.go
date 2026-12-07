package platform

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"rulehub/internal/engine"
)

type ruleEffectCard struct {
	CapabilityGaps []capabilityGap   `json:"capabilityGaps,omitempty"`
	Preview        *ruleAgentPreview `json:"preview"`
	SampleCount    int               `json:"sampleCount"`
	SourceRowCount *int              `json:"sourceRowCount,omitempty"`
	ScriptSHA256   string            `json:"scriptSha256,omitempty"`
	Truncated      bool              `json:"truncated"`
	ScanLimited    bool              `json:"scanLimited"`
}

// explainPlan attaches diagnostics to both new previews and cards cached before
// diagnostics were exposed. Original display notes remain available to older clients.
func (card *ruleEffectCard) explainPlan(plan *datasetExecutionPlan) {
	if plan == nil || len(plan.Gaps) == 0 {
		return
	}
	card.CapabilityGaps = plan.Gaps
	if card.Preview == nil {
		return
	}
	notes := []string{}
	for _, note := range planGapNotes(plan.Gaps) {
		if !slices.Contains(card.Preview.Notes, note) {
			notes = append(notes, note)
		}
	}
	card.Preview.Notes = append(notes, card.Preview.Notes...)
}

type ruleEffectResult struct {
	ruleEffectCard
	contribution *previewGroupContribution
	Sample       body                `json:"sample,omitempty"`
	SampleKind   string              `json:"sampleKind"`
	RowResult    *rowPreviewResult   `json:"rowResult,omitempty"`
	GroupResult  *groupCounts        `json:"groupResult,omitempty"`
	Fallback     *processingFallback `json:"fallback,omitempty"`
}

// conclusionProjection removes the sample and row decisions at the response boundary.
func (r ruleEffectResult) conclusionProjection() ruleEffectResult {
	r.Sample = nil
	r.Preview = previewConclusions(r.Preview)
	if r.RowResult != nil {
		counts := *r.RowResult
		counts.Conclusions = nil
		r.RowResult = &counts
	}
	r.Fallback = conclusionPreviewFallback(r.Fallback)
	return r
}

// previewConclusions returns the preview shown with conclusions.
func previewConclusions(preview *ruleAgentPreview) *ruleAgentPreview {
	return preview
}

type rowPreviewResult struct {
	SourceRowCount  int    `json:"sourceRowCount"`
	ResultRowCount  int    `json:"resultRowCount"`
	DroppedRowCount int    `json:"droppedRowCount"`
	Conclusions     []body `json:"conclusions,omitempty"`
}

type sceneEffectCardKey struct {
	tenant, scene, dataset, config, scope string
	version                               int
}

func effectCardConfig(cfg engine.Config, design string) string {
	// Description and tags do not affect the sampled rows or generated card.
	cfg.Description, cfg.Tags = "", nil
	cfg.AnalysisUnitCode = ""
	if !cfg.AnalysisUnitFollowCurrent {
		cfg.AnalysisUnitVersion = 0
	}
	return fingerprint(struct {
		Config engine.Config
		Design string
	}{cfg, design})
}

// effectCardDefaultsKey identifies the catalog defaults that can affect this
// dataset. An empty key keeps cards for datasets without defaults reusable.
func effectCardDefaultsKey(t *tenantState, cfg engine.Config, datasetID string) string {
	defaults := make(map[string]parameterAsset)
	for _, use := range unitSearchBindings("", cfg) {
		if use.binding.DatasetID != datasetID {
			continue
		}
		asset := t.ParameterAssets[use.parameterID]
		if len(asset.Default) > 0 {
			defaults[use.parameterID] = parameterAsset{Code: asset.Code, Type: asset.Type, Shape: asset.Shape, Default: asset.Default}
		}
	}
	if len(defaults) == 0 {
		return ""
	}
	return fingerprint(defaults)
}

// effectCardSampleConfig ties the persisted card to the defaults used to
// sample it, including when a previous version is previewed again later.
func effectCardSampleConfig(config, defaultsKey string) string {
	if defaultsKey == "" {
		return config
	}
	return fingerprint([]string{config, defaultsKey})
}

func planCardConfig(config string, plan *datasetExecutionPlan, scriptHash ...string) string {
	if plan.isAnalysis() {
		return fingerprint(append([]string{config, jsonFingerprint(plan), "authored-dataset-v1"}, scriptHash...))
	}
	if plan.acrossRule() != "" {
		return fingerprint([]string{config, jsonFingerprint(plan), "per-dataset-group-v1"})
	}
	if plan != nil && (len(plan.Sort) > 0 || plan.Group != nil || plan.Limit > 0 || len(plan.Calculations) > 0) {
		// The evaluator now compares timestamps chronologically, places nulls
		// last, and canonicalizes group keys. Refresh older cached samples.
		return fingerprint([]string{config, fingerprint(plan), "table-processing-v2"})
	}
	if plan != nil && (plan.Native != nil || len(plan.Steps) > 0) {
		return fingerprint([]string{config, fingerprint(plan)})
	}
	return config
}

func (pkg *publishedRulePackage) cardConfig(config, datasetID string) string {
	if script := pkg.script(datasetID); script != nil {
		return planCardConfig(config, script.Plan, script.SHA256)
	}
	return config
}

func effectCardScope(table engine.Table, access grant) string {
	canonical := func(ids []string) []string {
		if len(ids) == 0 {
			return nil
		}
		ids = slices.Clone(ids)
		slices.Sort(ids)
		return slices.Compact(ids)
	}
	access.Organizations = canonical(access.Organizations)
	access.Usable = canonical(access.Usable)
	access.Readable = canonical(access.Readable)
	return fingerprint(struct {
		Table  engine.Table
		Access grant
	}{table, access})
}

func (key sceneEffectCardKey) save(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, card ruleEffectCard) error {
	data, err := json.Marshal(card)
	if err != nil {
		return err
	}
	// A sample-only release can be supplemented once with a business card.
	conflict := `DO UPDATE SET card=excluded.card, saved_at=excluded.saved_at
		WHERE rulehub_scene_effect_cards.card->'preview' = 'null'::jsonb
		AND excluded.card->'preview' <> 'null'::jsonb`
	if key.version == 0 {
		conflict = "DO UPDATE SET card=excluded.card, saved_at=excluded.saved_at"
	}
	_, err = db.Exec(ctx, `INSERT INTO rulehub_scene_effect_cards
		(tenant_id,scene_code,scene_version,dataset_id,config_hash,scope_hash,card)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (tenant_id,scene_code,scene_version,config_hash,dataset_id,scope_hash) `+conflict,
		key.tenant, key.scene, key.version, key.dataset, key.config, key.scope, data)
	return err
}

func (s *Server) saveDraftEffectCard(rq *request, kind string, scene *object, key sceneEffectCardKey, sample effectSample, card ruleEffectCard) error {
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Serialize the short card write with publication, without locking during generation.
	rq.tenant, err = s.store.load(ctx, tx, rq.tenant.ID, true)
	if err != nil {
		return err
	}
	if !rq.canOpenScope(rq.tenant) {
		return denied()
	}
	current, err := s.previewAgentScene(rq, kind, scene.Code, scene.DraftRevision)
	if err != nil {
		return err
	}
	if err := s.verifyEffectSample(rq, sample); err != nil {
		return err
	}
	if !sameDraft(current.Config, scene.Config) {
		return issue(409, "VERSION_CONFLICT", "分析单元版本已更新，请刷新预览", "")
	}
	if err := key.save(ctx, tx, card); err != nil {
		return err
	}
	if current.CurrentVersion != nil {
		v := (reference{kind, scene.Code, *current.CurrentVersion}).snapshot(rq.tenant)
		if v != nil {
			cfg, err := engine.DecodeConfig(v.Config)
			if err != nil {
				return tx.Commit(ctx)
			}
			config := effectCardSampleConfig(effectCardConfig(cfg, rulePreviewAnalysis(cfg, v.Config)), effectCardDefaultsKey(rq.tenant, cfg, key.dataset))
			if key.config == v.RulePackage.cardConfig(config, key.dataset) {
				key.version = v.Version
				if err := key.save(ctx, tx, card); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit(ctx)
}

func (key sceneEffectCardKey) load(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (*ruleEffectCard, error) {
	var card ruleEffectCard
	err := db.QueryRow(ctx, `SELECT card FROM rulehub_scene_effect_cards
		WHERE tenant_id=$1 AND scene_code=$2 AND scene_version=$3 AND dataset_id=$4 AND config_hash=$5 AND scope_hash=$6`,
		key.tenant, key.scene, key.version, key.dataset, key.config, key.scope).Scan(&card)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &card, nil
}

func copySceneEffectCards(rq *request, code string, release *version) error {
	raw := release.Config
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return err
	}
	key := effectCardConfig(cfg, rulePreviewAnalysis(cfg, raw))
	for _, dataset := range sceneDatasets(cfg) {
		config := effectCardSampleConfig(key, effectCardDefaultsKey(rq.tenant, cfg, dataset.DatasetID))
		_, err = rq.tx.Exec(rq.r.Context(), `INSERT INTO rulehub_scene_effect_cards
		(tenant_id,scene_code,scene_version,dataset_id,config_hash,scope_hash,card,saved_at)
		SELECT tenant_id,scene_code,$3,dataset_id,config_hash,scope_hash,card,saved_at
		FROM rulehub_scene_effect_cards
		WHERE tenant_id=$1 AND scene_code=$2 AND scene_version=0 AND config_hash=$4 AND dataset_id=$5
		ON CONFLICT DO NOTHING`, rq.tenant.ID, code, release.Version, release.RulePackage.cardConfig(config, dataset.DatasetID), dataset.DatasetID)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) readPublishedRulePreview(rq *request, kind, code string) (any, int, error) {
	number, ok := positive(rq.r.URL.Query().Get("version"))
	if !ok {
		return nil, 0, invalid("请选择发布版本", "/version")
	}
	version, cfg, err := s.publishedEffectUnit(rq, reference{kind, code, number})
	if err != nil {
		return nil, 0, err
	}
	configKey := effectCardConfig(cfg, rulePreviewAnalysis(cfg, version.Config))
	cards := []body{}
	for index, dataset := range sceneDatasets(cfg) {
		binding, found := s.resolveTable(rq.tenant, dataset.TableID)
		name := effectDatasetName(dataset, binding.Table.Name, index)
		var card *ruleEffectCard
		refreshable := false
		if access, granted := rq.userDataGrants()[dataset.TableID]; found && !binding.Disabled && granted {
			scope := effectCardScope(binding.Table, access)
			script := version.RulePackage.script(dataset.DatasetID)
			planned := script != nil && (script.Plan.isTablePlan() || script.Plan.isAnalysis())
			refreshable = cfg.AnalysisUnitFollowCurrent && s.piAgent != nil && ruleConfigurationAccess(rq, code) == "edit"
			if planned && ruleConfigurationAccess(rq, code) == "edit" {
				refreshable = true
			}
			config := effectCardSampleConfig(configKey, effectCardDefaultsKey(rq.tenant, cfg, dataset.DatasetID))
			key := sceneEffectCardKey{tenant: rq.tenant.ID, scene: code, version: number, dataset: dataset.DatasetID,
				config: version.RulePackage.cardConfig(config, dataset.DatasetID), scope: scope}
			card, err = key.load(rq.r.Context(), rq.tx)
			if card != nil && script != nil {
				card.explainPlan(script.Plan)
			}
			if err != nil {
				return nil, 0, err
			}
		}
		if kind == ruleConfigurations && card != nil {
			card.Preview = previewConclusions(card.Preview)
		}
		cards = append(cards, body{"name": name, "card": card, "datasetId": dataset.DatasetID, "refreshable": refreshable})
	}
	return body{"cards": cards}, 200, nil
}
