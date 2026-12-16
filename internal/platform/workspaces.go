package platform

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
)

const localAdminUserID = "user_support_a"

func memberRole(t *tenantState, user string) string {
	if t.MemberDisabled[user] {
		return ""
	}
	return t.Members[user]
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
		ownedByUser := map[string]body{}
		if tenantRows, tErr := s.store.db.Query(ctx, "SELECT state FROM rulehub_tenants"); tErr == nil {
			if scopes, cErr := pgx.CollectRows(tenantRows, pgx.RowTo[tenantState]); cErr == nil {
				counts := map[string]map[string]int{}
				bump := func(uid, k string) {
					if uid == "" {
						return
					}
					if counts[uid] == nil {
						counts[uid] = map[string]int{}
					}
					counts[uid][k]++
				}
				for i := range scopes {
					sc := &scopes[i]
					for _, src := range sc.Sources {
						bump(src.OwnerID, "sources")
					}
					for _, a := range sc.Datasets {
						bump(a.Owner, "datasets")
					}
					for _, param := range sc.ParameterAssets {
						bump(param.OwnerID, "parameters")
					}
					for _, kind := range []string{"scenes", ruleConfigurations, "topics"} {
						for _, obj := range sc.Resources[kind] {
							if obj != nil && obj.DeletedAt == nil {
								bump(obj.OwnerID, kind)
							}
						}
					}
				}
				for uid, m := range counts {
					total := m["datasets"] + m["sources"] + m["parameters"] + m["scenes"] + m[ruleConfigurations] + m["topics"]
					ownedByUser[uid] = body{
						"sources":            m["sources"],
						"datasets":           m["datasets"],
						"parameters":         m["parameters"],
						"scenes":             m["scenes"],
						"rules":              m[ruleConfigurations],
						"ruleConfigurations": m[ruleConfigurations],
						"topics":             m["topics"],
						"total":              total,
					}
				}
			}
		}
		filter := ""
		if len(parts) == 2 {
			filter = parts[1]
		}
		rows, err := s.store.db.Query(ctx, `
			SELECT i.user_id, i.subject, i.disabled, i.platform_admin, i.display_name
			FROM rulehub_local_identities i WHERE ($1='' OR i.user_id=$1) AND (i.issuer=$2 OR ($3 AND i.issuer='rulehub-local')) ORDER BY i.subject`, filter, iamIssuer, fixtureLoginEnabled)
		if err != nil {
			return nil, 0, err
		}
		defer rows.Close()
		items := []body{}
		for rows.Next() {
			var user, subject, displayName string
			var disabled, administrator bool
			if err := rows.Scan(&user, &subject, &disabled, &administrator, &displayName); err != nil {
				return nil, 0, err
			}
			status := "active"
			if disabled {
				status = "disabled"
			}
			role := "user"
			if administrator {
				role = "admin"
			}
			entry := body{"userId": user, "subject": subject, "displayName": displayName, "role": role, "status": status}
			if owned, ok := ownedByUser[user]; ok {
				entry["ownedAssets"] = owned
			}
			items = append(items, entry)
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

	if method != http.MethodPost || len(parts) != 3 || !includes([]string{"enable", "disable", "role"}, parts[2]) {
		return nil, 0, missing()
	}
	user, action := parts[1], parts[2]
	disabled := action == "disable"
	var input struct {
		Role string `json:"role"`
	}
	if action == "role" {
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
		if !includes([]string{"user", "admin"}, input.Role) {
			return nil, 0, invalid("请选择普通用户或管理员", "/role")
		}
	}
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockMembership(ctx, tx); err != nil {
		return nil, 0, err
	}
	// Serialize role/status changes with sign-in and verify the actor after acquiring the lock.
	activeIssuer := iamIssuer
	if fixtureLoginEnabled && s.haierIAM == nil {
		activeIssuer = "rulehub-local"
	}
	var authorized bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM rulehub_local_identities
		WHERE user_id=$1 AND issuer=$2 AND platform_admin AND NOT disabled)`, rq.account.user, activeIssuer).Scan(&authorized); err != nil {
		return nil, 0, err
	}
	if !authorized {
		return nil, 0, denied()
	}
	if disabled || input.Role == "user" {
		var removesLastAdmin bool
		if err := tx.QueryRow(ctx, `SELECT count(*) = 1 AND count(*) FILTER (WHERE user_id=$1) = 1
			FROM rulehub_local_identities WHERE issuer=$2 AND platform_admin AND NOT disabled`, user, activeIssuer).Scan(&removesLastAdmin); err != nil {
			return nil, 0, err
		}
		if removesLastAdmin {
			return nil, 0, issue(409, "LAST_ADMIN_REQUIRED", "须保留有效的平台管理员", "")
		}
	}
	scope, err := s.store.load(ctx, tx, defaultContentScope, true)
	if err != nil {
		return nil, 0, err
	}
	var changed int64
	var status string
	var role string
	if action == "role" {
		role = input.Role
		tag, err := tx.Exec(ctx, "UPDATE rulehub_local_identities SET platform_admin=$2 WHERE user_id=$1", user, role == "admin")
		if err != nil {
			return nil, 0, err
		}
		changed = tag.RowsAffected()
	} else {
		tag, err := tx.Exec(ctx, "UPDATE rulehub_local_identities SET disabled=$2 WHERE user_id=$1", user, disabled)
		if err != nil {
			return nil, 0, err
		}
		changed = tag.RowsAffected()
		status = "active"
		if disabled {
			status = "disabled"
		}
	}
	if changed == 0 {
		return nil, 0, missing()
	}
	if disabled {
		if _, err := tx.Exec(ctx, "DELETE FROM rulehub_sessions WHERE user_id=$1", user); err != nil {
			return nil, 0, err
		}
	}
	rq.tenant = scope
	rq.audit("user."+action, user)
	if err := s.store.save(ctx, tx, scope); err != nil {
		return nil, 0, err
	}
	return body{"userId": user, "status": status, "role": role}, 200, tx.Commit(ctx)
}
