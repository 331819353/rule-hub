package platform

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migration.sql
var migration string

type store struct{ db *pgxpool.Pool }

type tenantState struct {
	Datasets               map[string]*businessAsset `json:"businessDatasets,omitempty"`
	Workflows              map[string]*dataFlow      `json:"dataFlows,omitempty"`
	StudioRuns             []studioRun               `json:"studioRuns,omitempty"`
	pendingAudit           []auditEntry
	release                *releaseManifest
	ID                     string                        `json:"tenantId"`
	Name                   string                        `json:"name"`
	Status                 string                        `json:"status"`
	Members                map[string]string             `json:"members"`
	MemberDisabled         map[string]bool               `json:"memberDisabled,omitempty"`
	Invitations            json.RawMessage               `json:"invitations,omitempty"`
	PreviousStatus         string                        `json:"previousStatus,omitempty"`
	MemberGrants           map[string]map[string]grant   `json:"memberGrants"`
	Resources              map[string]map[string]*object `json:"resources"`
	Callers                map[string]*caller            `json:"callers"`
	Tokens                 map[string]*tokenRecord       `json:"tokens"`
	Sources                map[string]sourceRegistration `json:"sources,omitempty"`
	ResultRegistrations    map[string]resultRegistration `json:"resultRegistrations,omitempty"`
	ParameterAssets        map[string]parameterAsset     `json:"parameterAssets,omitempty"`
	SourceChecks           map[string]sourceCheck        `json:"sourceChecks"`
	Audit                  []auditEntry                  `json:"audit"`
	APIBasePolicy          int                           `json:"apiBasePolicy,omitempty"`
	VersionReferencePolicy int                           `json:"versionReferencePolicy,omitempty"`
	ReleaseRevision        int                           `json:"releaseRevision,omitempty"`
	OutputServicePolicy    int                           `json:"outputServicePolicy,omitempty"`
	OwnershipPolicy        int                           `json:"ownershipPolicy,omitempty"`
	ChainPolicy            int                           `json:"chainPolicy,omitempty"`
	RulePolicy             int                           `json:"rulePolicy,omitempty"`
	CapabilityGaps         json.RawMessage               `json:"capabilityGaps,omitempty"`
}

type object struct {
	LegacyKeyHistory map[string]keyServiceBaseline `json:"legacyKeyHistory,omitempty"`
	OwnerID          string                        `json:"ownerId,omitempty"`
	ManagedTopic     string                        `json:"managedTopic,omitempty"`
	APIDocShareID    string                        `json:"apiDocShareId,omitempty"`
	Code             string                        `json:"code"`
	DraftRevision    int                           `json:"draftRevision"`
	CurrentVersion   *int                          `json:"currentVersion"`
	Config           json.RawMessage               `json:"config"`
	RestoredFrom     *int                          `json:"restoredFromVersion,omitempty"`
	Disabled         bool                          `json:"disabled"`
	DeletedAt        *time.Time                    `json:"deletedAt,omitempty"`
	Versions         map[int]*version              `json:"versions"`
	Grants           map[string]string             `json:"grants"`
	Publications     map[string]publication        `json:"publications"`
	DraftBackups     []draftBackup                 `json:"draftBackups,omitempty"`
	// Chains 是分析单元的算子链路版本，独立编号（见 operator_chains.go）。
	Chains map[int]*operatorChain `json:"chains,omitempty"`
}

type publication struct {
	Fingerprint string `json:"fingerprint"`
	Version     int    `json:"version"`
}

type version struct {
	Manifest    *releaseManifest `json:"releaseManifest,omitempty"`
	Version     int              `json:"version"`
	Config      json.RawMessage  `json:"config"`
	ChangeNote  string           `json:"changeNote"`
	By          string           `json:"publishedBy"`
	ByAccount   string           `json:"publishedByAccount,omitempty"`
	ByName      string           `json:"publishedByName,omitempty"`
	At          time.Time        `json:"publishedAt"`
	Retired     bool             `json:"retired"`
	Restored    *int             `json:"restoredFromVersion,omitempty"`
	RuleReview  *ruleReview      `json:"ruleReview,omitempty"`
	RulePackage json.RawMessage  `json:"rulePackage,omitempty"`

	// The saved analysis-unit revision used to create this release.
	SourceDraftRevision int `json:"sourceDraftRevision,omitempty"`
	// ChainDigest 是含规则的单元版本中影响算子链路的配置摘要，用于判断已有链路是否仍适用。
	ChainDigest string `json:"chainDigest,omitempty"`
	// chain 是读取时附上的链路版本号，不保存。
	chain int
}

type grant struct {
	Revoked       bool     `json:"revoked,omitempty"`
	Organizations []string `json:"organizationIds"`
	Usable        []string `json:"usableFieldIds"`
	Readable      []string `json:"readableFieldIds"`
}

type caller struct {
	ID       string                     `json:"callerId"`
	Name     string                     `json:"name"`
	Status   string                     `json:"status"`
	Services map[string][]int           `json:"services"`
	Outputs  map[string][]serviceOutput `json:"outputs,omitempty"`
	Data     map[string]grant           `json:"dataGrants"`
}

type tokenRecord struct {
	ID        string     `json:"tokenId"`
	CallerID  string     `json:"callerId"`
	CreatedAt time.Time  `json:"createdAt"`
	ExpiresAt time.Time  `json:"expiresAt"`
	RevokedAt *time.Time `json:"revokedAt,omitempty"`
}

type sourceCheck struct {
	Status   string    `json:"status"`
	TestedAt time.Time `json:"testedAt"`
	Message  string    `json:"message,omitempty"`
	// 保存请求方式、地址和固定参数名，省略参数值、请求头和 JSON 正文。
	Request string `json:"request,omitempty"`
	// GeneratedTableID records the result table the platform derived from a
	// passing interface test, so the client can confirm what it can now select.
	GeneratedTableID string `json:"generatedTableId,omitempty"`
	GenerateMessage  string `json:"generateMessage,omitempty"`
	// GenerateNotes lists fields the derived table left out and fields worth
	// a business name, so the user can review the generated table.
	GenerateNotes []string `json:"generateNotes,omitempty"`
}

type auditEntry struct {
	RequestID string    `json:"requestId"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	Object    string    `json:"object,omitempty"`
	At        time.Time `json:"at"`
}

type session struct {
	user, csrf, issuer, subject, displayName string
	platformAdmin                            bool
	expiresAt                                time.Time
}

const (
	sessionLifetime   = 12 * time.Hour
	sessionRenewAfter = 30 * time.Minute
)

func (s store) migrate(ctx context.Context) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(17830402)"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, migration); err != nil {
		return err
	}
	if err := migrateRulesIntoUnits(ctx, tx); err != nil {
		return err
	}
	if err := migrateVersionReferences(ctx, tx); err != nil {
		return err
	}
	if err := migrateOutputServices(ctx, tx); err != nil {
		return err
	}
	if err := migrateContentOwnership(ctx, tx); err != nil {
		return err
	}
	if err := migrateOperatorChains(ctx, tx); err != nil {
		return err
	}
	if err := migrateLegacyRules(ctx, tx); err != nil {
		return err
	}
	if err := migrateKeyBindings(ctx, tx); err != nil {
		return err
	}
	if err := migrateAPIBaseDatasets(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s store) cursorKey(ctx context.Context) ([]byte, error) {
	key := make([]byte, 32)
	rand.Read(key)
	if _, err := s.db.Exec(ctx, "INSERT INTO rulehub_local_settings VALUES ('cursor_key', $1) ON CONFLICT DO NOTHING", key); err != nil {
		return nil, err
	}
	if err := s.db.QueryRow(ctx, "SELECT value FROM rulehub_local_settings WHERE name='cursor_key'").Scan(&key); err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("invalid local cursor key")
	}
	return key, nil
}

func newTenant(id, name, status, user string, grants map[string]grant) tenantState {
	if grants == nil {
		grants = map[string]grant{}
	}
	return tenantState{
		ID: id, Name: name, Status: status, Members: map[string]string{user: "tenant_admin"},
		MemberGrants: map[string]map[string]grant{user: grants},
		Resources:    map[string]map[string]*object{}, Callers: make(map[string]*caller),
		Tokens: make(map[string]*tokenRecord), SourceChecks: make(map[string]sourceCheck), Audit: []auditEntry{}, APIBasePolicy: 1, VersionReferencePolicy: 1, OutputServicePolicy: 1, OwnershipPolicy: 1, RulePolicy: 1,
	}
}

func lockMembership(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(17830403)")
	return err
}

func (s store) login(ctx context.Context, subject string, grants map[string]grant) (session, string, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return session{}, "", err
	}
	defer tx.Rollback(ctx)
	if err = lockMembership(ctx, tx); err != nil {
		return session{}, "", err
	}
	if err := ensureContentScope(ctx, tx, grants); err != nil {
		return session{}, "", err
	}
	const issuer = "rulehub-local"
	var account session
	var disabled bool
	err = tx.QueryRow(ctx, "SELECT user_id, disabled FROM rulehub_local_identities WHERE issuer=$1 AND subject=$2", issuer, subject).Scan(&account.user, &disabled)
	if errors.Is(err, pgx.ErrNoRows) {
		account.user = localAdminUserID
		if subject == "secondary" {
			account.user = "user_support_b"
		}
		_, err = tx.Exec(ctx, "INSERT INTO rulehub_local_identities (issuer,subject,user_id,temporary_tenant_id,default_tenant_id,platform_admin) VALUES ($1,$2,$3,$4,$4,$5)", issuer, subject, account.user, defaultContentScope, account.user == localAdminUserID)
	}
	if err != nil {
		return session{}, "", err
	}
	if disabled {
		return session{}, "", denied()
	}
	account.csrf = randomToken()
	secret := randomToken()
	_, err = tx.Exec(ctx, "INSERT INTO rulehub_sessions (digest,user_id,active_tenant_id,csrf,expires_at,login_issuer) VALUES ($1,$2,$3,$4,$5,$6)", digest(secret), account.user, defaultContentScope, account.csrf, time.Now().Add(sessionLifetime), issuer)
	if err != nil {
		return session{}, "", err
	}
	return account, secret, tx.Commit(ctx)
}

func (s store) session(ctx context.Context, secret string) (session, error) {
	return loadSession(ctx, s.db, digest(secret))
}

// loadSession 后台任务只保留不可逆会话摘要，与浏览器共用失效和身份检查。
func loadSession(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, sessionDigest string) (session, error) {
	var v session
	err := db.QueryRow(ctx, "SELECT user_id,csrf,platform_admin,issuer,subject,display_name,expires_at FROM rulehub_sessions JOIN rulehub_local_identities USING (user_id) WHERE digest=$1 AND expires_at>now() AND NOT disabled AND login_issuer=issuer AND (issuer=$2 OR ($3 AND issuer='rulehub-local'))", sessionDigest, iamIssuer, fixtureLoginEnabled).Scan(&v.user, &v.csrf, &v.platformAdmin, &v.issuer, &v.subject, &v.displayName, &v.expiresAt)
	return v, err
}

func (s store) renewSession(ctx context.Context, sessionDigest string, expiresAt time.Time) (bool, error) {
	if time.Until(expiresAt) >= sessionLifetime-sessionRenewAfter {
		return false, nil
	}
	tag, err := s.db.Exec(ctx, `UPDATE rulehub_sessions AS sessions
		SET expires_at=now()+make_interval(secs => $3)
		FROM rulehub_local_identities AS identity
		WHERE sessions.digest=$1 AND sessions.expires_at=$2 AND sessions.expires_at>now()
		AND sessions.expires_at<now()+make_interval(secs => $3)
		AND sessions.user_id=identity.user_id AND sessions.login_issuer=identity.issuer AND NOT identity.disabled`,
		sessionDigest, expiresAt, sessionLifetime.Seconds())
	return tag.RowsAffected() == 1, err
}

func (s store) load(ctx context.Context, tx interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, tenantID string, write bool) (*tenantState, error) {
	q := "SELECT state FROM rulehub_tenants WHERE tenant_id=$1"
	if write {
		q += " FOR UPDATE"
	}
	var data []byte
	if err := tx.QueryRow(ctx, q, tenantID).Scan(&data); err != nil {
		return nil, err
	}
	var tenant tenantState
	return &tenant, json.Unmarshal(data, &tenant)
}

func (s store) save(ctx context.Context, tx pgx.Tx, tenant *tenantState) error {
	data, err := json.Marshal(tenant)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "UPDATE rulehub_tenants SET state=$2 WHERE tenant_id=$1", tenant.ID, data); err != nil {
		return err
	}
	for _, event := range tenant.pendingAudit {
		_, err = tx.Exec(ctx, `INSERT INTO rulehub_audit_events(scope_id,request_id,actor,action,object_code,occurred_at) VALUES($1,$2,$3,$4,$5,$6)`, tenant.ID, event.RequestID, event.Actor, event.Action, event.Object, event.At)
		if err != nil {
			return err
		}
	}
	tenant.pendingAudit = nil
	return nil
}

// auditConclusionUnverified is the audit action of a conclusion delivered
// without passing every verification gate.
const auditConclusionUnverified = "conclusion.unverified"

// audit writes one audit event outside a tenant-state transaction, for
// background work (agent runs) that holds no request transaction.
func (s store) audit(ctx context.Context, tenantID, requestID, actor, action, object string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO rulehub_audit_events(scope_id,request_id,actor,action,object_code,occurred_at) VALUES($1,$2,$3,$4,$5,$6)`, tenantID, requestID, actor, action, object, time.Now().UTC())
	return err
}

func randomToken() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func digest(s string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))
}

func fingerprint(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}
