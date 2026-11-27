package platform

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const localIssuer = "rulehub-local"

var platformCapabilities = []string{"tenant.read", "tenant.create", "tenant.manage", "user.read", "user.edit"}

func isPlatformAdmin(user string) bool { return user == "user_support_a" }

func memberRole(t *tenantState, user string) string {
	if t.MemberDisabled[user] {
		return ""
	}
	return t.Members[user]
}

func validRole(role string) bool { return role == "tenant_admin" || role == "user" }

func isPlatformPath(parts []string) bool {
	switch parts[0] {
	case "users", "invitations":
		return true
	case "tenants":
		return len(parts) <= 2 || (len(parts) == 3 && includes([]string{"convert", "freeze", "resume", "administrators"}, parts[2]))
	}
	return false
}

func (s *Server) platformRequest(rq *request, parts []string) (any, int, error) {
	if parts[0] == "invitations" && len(parts) == 3 && parts[2] == "accept" && rq.r.Method == http.MethodPost {
		return s.acceptInvitation(rq, parts[1])
	}
	if !isPlatformAdmin(rq.account.user) && !(parts[0] == "tenants" && len(parts) == 2 && rq.r.Method == http.MethodGet) {
		return nil, 0, denied()
	}
	switch parts[0] {
	case "tenants":
		return s.platformTenants(rq, parts)
	case "users":
		return s.platformUsers(rq, parts)
	}
	return nil, 0, missing()
}

func tenantView(t *tenantState) body {
	admins := []string{}
	for user := range t.Members {
		if memberRole(t, user) == "tenant_admin" {
			admins = append(admins, user)
		}
	}
	slices.Sort(admins)
	counts := map[string]int{"members": len(t.Members), "sources": len(t.Sources)}
	for kind, objects := range t.Resources {
		for _, object := range objects {
			if object.DeletedAt == nil {
				counts[kind]++
			}
		}
	}
	return body{"tenantId": t.ID, "name": t.Name, "status": t.Status, "administratorUserIds": admins, "resourceCounts": counts}
}

func (s *Server) platformTenants(rq *request, parts []string) (any, int, error) {
	ctx, method := rq.r.Context(), rq.r.Method
	if len(parts) == 1 && method == http.MethodGet {
		rows, err := s.store.db.Query(ctx, "SELECT state FROM rulehub_tenants ORDER BY tenant_id")
		if err != nil {
			return nil, 0, err
		}
		defer rows.Close()
		items := []body{}
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return nil, 0, err
			}
			var tenant tenantState
			if err := json.Unmarshal(raw, &tenant); err != nil {
				return nil, 0, err
			}
			items = append(items, tenantView(&tenant))
		}
		return listing(items), 200, rows.Err()
	}

	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	if method != http.MethodGet {
		if err := lockMembership(ctx, tx); err != nil {
			return nil, 0, err
		}
	}
	rq.tx = tx
	if len(parts) == 1 && method == http.MethodPost {
		var input struct {
			Code                string `json:"code"`
			Name                string `json:"name"`
			AdministratorUserID string `json:"administratorUserId"`
		}
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
		if !codePattern.MatchString(input.Code) {
			return nil, 0, invalid("请输入有效的租户编码", "/code")
		}
		name := strings.TrimSpace(input.Name)
		if name == "" {
			return nil, 0, invalid("请输入租户名称", "/name")
		}
		if err := s.activeUser(rq, input.AdministratorUserID); err != nil {
			return nil, 0, err
		}
		tenant := newTenant(input.Code, name, "formal", input.AdministratorUserID, nil)
		rq.tenant = &tenant
		rq.audit("tenant.create", tenant.ID)
		raw, err := json.Marshal(&tenant)
		if err != nil {
			return nil, 0, err
		}
		tag, err := tx.Exec(ctx, "INSERT INTO rulehub_tenants (tenant_id,state) VALUES ($1,$2) ON CONFLICT DO NOTHING", tenant.ID, raw)
		if err != nil {
			return nil, 0, err
		}
		if tag.RowsAffected() == 0 {
			return nil, 0, issue(409, "DUPLICATE_CODE", "租户编码已存在", "/code")
		}
		return tenantView(&tenant), 201, tx.Commit(ctx)
	}
	if len(parts) < 2 {
		return nil, 0, missing()
	}
	t, err := s.store.load(ctx, tx, parts[1], method != http.MethodGet)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, missing()
	}
	if err != nil {
		return nil, 0, err
	}
	rq.tenant = t
	if len(parts) == 2 && method == http.MethodGet {
		if !isPlatformAdmin(rq.account.user) {
			if memberRole(t, rq.account.user) == "" {
				return nil, 0, missing()
			}
			if t.Status == "frozen" {
				return nil, 0, denied()
			}
			return body{"tenantId": t.ID, "name": t.Name, "status": t.Status, "capabilities": capabilities(t, rq.account.user)}, 200, nil
		}
		view := tenantView(t)
		if memberRole(t, rq.account.user) != "" {
			view["capabilities"] = capabilities(t, rq.account.user)
		}
		return view, 200, nil
	}
	if len(parts) != 3 || method != http.MethodPost {
		return nil, 0, missing()
	}
	var input struct {
		UserID string `json:"userId"`
		Reason string `json:"reason"`
	}
	if rq.r.ContentLength != 0 {
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
	}
	switch parts[2] {
	case "convert":
		if t.Status != "temporary" {
			return nil, 0, issue(409, "TENANT_STATUS_CONFLICT", "只有临时租户可以转正", "")
		}
		t.Status = "formal"
	case "freeze":
		if t.Status == "frozen" {
			return tenantView(t), 200, nil
		}
		t.PreviousStatus, t.Status = t.Status, "frozen"
	case "resume":
		if t.Status != "frozen" {
			return tenantView(t), 200, nil
		}
		t.Status, t.PreviousStatus = t.PreviousStatus, ""
		if t.Status == "" {
			t.Status = "formal"
		}
	case "administrators":
		if err := s.activeUser(rq, input.UserID); err != nil {
			return nil, 0, err
		}
		t.Members[input.UserID] = "tenant_admin"
		delete(t.MemberDisabled, input.UserID)
	default:
		return nil, 0, missing()
	}

	rq.audit("tenant."+parts[2], t.ID)
	if err := s.store.save(ctx, tx, t); err != nil {
		return nil, 0, err
	}
	return tenantView(t), 200, tx.Commit(ctx)
}

func (s *Server) activeUser(rq *request, user string) error {
	var disabled bool
	err := rq.tx.QueryRow(rq.r.Context(), "SELECT disabled FROM rulehub_local_identities WHERE user_id=$1 FOR SHARE", user).Scan(&disabled)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && disabled) {
		return missing()
	}
	return err
}

func (s *Server) platformUsers(rq *request, parts []string) (any, int, error) {
	ctx, method := rq.r.Context(), rq.r.Method
	if method == http.MethodGet && len(parts) <= 2 {
		filter := ""
		if len(parts) == 2 {
			filter = parts[1]
		}
		rows, err := s.store.db.Query(ctx, `
			SELECT i.user_id, i.issuer, i.subject, i.disabled,
			       ARRAY(SELECT tenant_id FROM rulehub_tenants WHERE state->'members' ? i.user_id ORDER BY tenant_id)
			FROM rulehub_local_identities i WHERE ($1='' OR i.user_id=$1) ORDER BY i.user_id`, filter)
		if err != nil {
			return nil, 0, err
		}
		defer rows.Close()
		items := []body{}
		for rows.Next() {
			var user, issuer, subject string
			var disabled bool
			var tenants []string
			if err := rows.Scan(&user, &issuer, &subject, &disabled, &tenants); err != nil {
				return nil, 0, err
			}
			status := "active"
			if disabled {
				status = "disabled"
			}
			items = append(items, body{"userId": user, "issuer": issuer, "subject": subject, "status": status, "tenantIds": tenants})
		}
		if err := rows.Err(); err != nil {
			return nil, 0, err
		}
		if len(parts) == 2 {
			if len(items) == 0 {
				return nil, 0, missing()
			}
			return items[0], 200, nil
		}
		return listing(items), 200, nil
	}

	if method != http.MethodPost || len(parts) != 3 || !includes([]string{"enable", "disable"}, parts[2]) {
		return nil, 0, missing()
	}
	disabled := parts[2] == "disable"
	if disabled && isPlatformAdmin(parts[1]) {
		return nil, 0, issue(409, "LAST_ADMIN_REQUIRED", "须保留有效的平台管理员", "")
	}
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockMembership(ctx, tx); err != nil {
		return nil, 0, err
	}
	if disabled {
		var orphan bool
		err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM rulehub_tenants t
			 WHERE state->>'status'='formal' AND state->'members'->>$1='tenant_admin'
			 AND NOT COALESCE((state->'memberDisabled'->>$1)::boolean,false)
			 AND NOT EXISTS (SELECT 1 FROM jsonb_each_text(state->'members') m
			                JOIN rulehub_local_identities i ON i.user_id=m.key
			                WHERE m.key<>$1 AND m.value='tenant_admin' AND NOT i.disabled
			                AND NOT COALESCE((state->'memberDisabled'->>m.key)::boolean,false)))`, parts[1]).Scan(&orphan)
		if err != nil {
			return nil, 0, err
		}
		if orphan {
			return nil, 0, issue(409, "LAST_ADMIN_REQUIRED", "请先为该用户管理的正式租户补设管理员", "")
		}
	}
	tag, err := tx.Exec(ctx, "UPDATE rulehub_local_identities SET disabled=$2 WHERE user_id=$1", parts[1], disabled)
	if err != nil {
		return nil, 0, err
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, missing()
	}
	if disabled {
		if _, err := tx.Exec(ctx, "DELETE FROM rulehub_sessions WHERE user_id=$1", parts[1]); err != nil {
			return nil, 0, err
		}
	}
	status := "active"
	if disabled {
		status = "disabled"
	}
	return body{"userId": parts[1], "status": status}, 200, tx.Commit(ctx)
}

type workspaceInvitation struct {
	ID, Issuer, Subject, Role string
	ExpiresAt                 time.Time
	RevokedAt                 *time.Time
	AcceptedBy                string
}

func invitationView(inv *workspaceInvitation) body {
	status := "active"
	switch {
	case inv.AcceptedBy != "":
		status = "accepted"
	case inv.RevokedAt != nil:
		status = "revoked"
	case !time.Now().Before(inv.ExpiresAt):
		status = "expired"
	}
	return body{"invitationId": inv.ID, "issuer": inv.Issuer, "subject": inv.Subject, "role": inv.Role,
		"expiresAt": inv.ExpiresAt, "status": status, "invitationPath": "/invitations/" + inv.ID}
}

func (s *Server) invitations(rq *request, parts []string) (any, int, error) {
	if !rq.admin() {
		return nil, 0, denied()
	}
	if rq.tenant.Status != "formal" {
		return nil, 0, formalRequired()
	}
	if len(parts) == 1 && rq.r.Method == http.MethodGet {
		items := []body{}
		for _, inv := range rq.tenant.Invitations {
			items = append(items, invitationView(inv))
		}
		return listing(items), 200, nil
	}
	if len(parts) == 1 && rq.r.Method == http.MethodPost {
		var input struct {
			Invitee struct {
				Issuer  string `json:"issuer"`
				Subject string `json:"subject"`
			} `json:"invitee"`
			Role      string    `json:"role"`
			ExpiresAt time.Time `json:"expiresAt"`
		}
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
		if input.Invitee.Issuer != localIssuer || !includes([]string{"primary", "secondary"}, input.Invitee.Subject) {
			return nil, 0, invalid("请选择本地登录替身可验证的账号", "/invitee/subject")
		}
		if !validRole(input.Role) {
			return nil, 0, invalid("请选择有效的成员角色", "/role")
		}
		if !input.ExpiresAt.After(time.Now()) {
			return nil, 0, invalid("邀请过期时间须晚于当前时间", "/expiresAt")
		}
		inv := &workspaceInvitation{ID: "invite_" + randomToken(), Issuer: input.Invitee.Issuer, Subject: input.Invitee.Subject, Role: input.Role, ExpiresAt: input.ExpiresAt}
		if rq.tenant.Invitations == nil {
			rq.tenant.Invitations = make(map[string]*workspaceInvitation)
		}
		rq.tenant.Invitations[inv.ID] = inv
		rq.audit("invitation.create", inv.ID)
		return invitationView(inv), 201, nil
	}
	if len(parts) == 3 && parts[2] == "revoke" && rq.r.Method == http.MethodPost {
		inv := rq.tenant.Invitations[parts[1]]
		if inv == nil {
			return nil, 0, missing()
		}
		if inv.AcceptedBy != "" {
			return nil, 0, issue(409, "INVITATION_ACCEPTED", "邀请已接受，请通过成员管理维护权限", "")
		}
		if inv.RevokedAt == nil {
			now := time.Now().UTC()
			inv.RevokedAt = &now
			rq.audit("invitation.revoke", inv.ID)
		}
		return invitationView(inv), 200, nil
	}
	return nil, 0, missing()
}

func (s *Server) acceptInvitation(rq *request, id string) (any, int, error) {
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockMembership(ctx, tx); err != nil {
		return nil, 0, err
	}
	var tenantID string
	err = tx.QueryRow(ctx, "SELECT tenant_id FROM rulehub_tenants WHERE state->'invitations' ? $1", id).Scan(&tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, missing()
	}
	if err != nil {
		return nil, 0, err
	}
	t, err := s.store.load(ctx, tx, tenantID, true)
	if err != nil {
		return nil, 0, err
	}
	inv := t.Invitations[id]
	if inv == nil {
		return nil, 0, missing()
	}
	if t.Status != "formal" {
		return nil, 0, denied()
	}
	var issuer, subject string
	err = tx.QueryRow(ctx, "SELECT issuer,subject FROM rulehub_local_identities WHERE user_id=$1 AND NOT disabled", rq.account.user).Scan(&issuer, &subject)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (issuer != inv.Issuer || subject != inv.Subject)) {
		return nil, 0, denied()
	}
	if err != nil {
		return nil, 0, err
	}
	user := rq.account.user
	if inv.AcceptedBy == user && memberRole(t, user) != "" {
		return body{"tenantId": tenantID, "role": memberRole(t, user)}, 200, nil
	}
	if inv.RevokedAt != nil || inv.AcceptedBy != "" || !time.Now().Before(inv.ExpiresAt) {
		return nil, 0, issue(410, "INVITATION_EXPIRED", "邀请已过期、已撤销或已使用", "")
	}
	if t.MemberDisabled[user] {
		return nil, 0, denied()
	}
	if t.Members[user] == "" {
		t.Members[user] = inv.Role
	}
	inv.AcceptedBy = user
	rq.tenant = t
	rq.audit("invitation.accept", id)
	if err := s.store.save(ctx, tx, t); err != nil {
		return nil, 0, err
	}
	return body{"tenantId": tenantID, "role": t.Members[user]}, 200, tx.Commit(ctx)
}
