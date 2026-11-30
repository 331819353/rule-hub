package platform

import "strings"

// The publication idempotency key is scoped to the authenticated actor. Older
// imports may lack the actor field but retain this record for the exact version.
func releaseActor(o *object, v *version) string {
	if v.By != "" {
		return v.By
	}
	var actor string
	for key, p := range o.Publications {
		if p.Version != v.Version {
			continue
		}
		id, _, ok := strings.Cut(key, ":")
		if !ok || id == "" {
			continue
		}
		if actor != "" && actor != id {
			return ""
		}
		actor = id
	}
	return actor
}

func resolveHistoricalPublishers(rq *request, items []body) error {
	byActor := make(map[string][]body)
	var ids []string
	for _, item := range items {
		id, _ := item["publishedBy"].(string)
		if id == "" || item["publishedByAccount"] != nil || item["publishedByName"] != nil {
			continue
		}
		if _, seen := byActor[id]; !seen {
			ids = append(ids, id)
		}
		byActor[id] = append(byActor[id], item)
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := rq.tx.Query(rq.r.Context(), "SELECT user_id, issuer, subject, display_name FROM rulehub_local_identities WHERE user_id=ANY($1)", ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, issuer, account, name string
		if err := rows.Scan(&id, &issuer, &account, &name); err != nil {
			return err
		}
		for _, item := range byActor[id] {
			if id == localAdminUserID && issuer == iamIssuer {
				// This ID was transferred from the local bootstrap login to IAM.
				// The present binding alone cannot identify a historical human.
				item["publisherCurrentBinding"] = body{"account": account, "name": name}
			} else {
				item["publishedByAccount"], item["publishedByName"] = account, name
			}
		}
	}
	return rows.Err()
}
