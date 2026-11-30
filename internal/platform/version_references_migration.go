package platform

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
)

func migrateVersionReferences(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT state FROM rulehub_tenants
		WHERE NOT (state ? 'versionReferencePolicy') FOR UPDATE`)
	if err != nil {
		return err
	}
	tenants, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (tenantState, error) {
		var tenant tenantState
		err := row.Scan(&tenant)
		return tenant, err
	})
	if err != nil {
		return err
	}
	for i := range tenants {
		tenant := &tenants[i]
		for _, topic := range tenant.Resources["topics"] {
			if topic.DeletedAt != nil {
				continue
			}
			changed, err := migrateTopicVersionReferences(tenant, &topic.Config)
			if err != nil {
				return err
			}
			if changed {
				topic.DraftRevision++
			}
			for _, v := range topic.Versions {
				if _, err := migrateTopicVersionReferences(tenant, &v.Config); err != nil {
					return err
				}
			}
		}
		tenant.VersionReferencePolicy = 1
		if err := (store{}).save(ctx, tx, tenant); err != nil {
			return err
		}
	}
	return nil
}

// The old zero-valued selection was only a drafting shortcut. Keep its
// effective version as a fixed reference when enabling follow at runtime.
func migrateTopicVersionReferences(tenant *tenantState, raw *json.RawMessage) (bool, error) {
	cfg, err := configDecode[topicConfig](*raw)
	if err != nil {
		return false, err
	}
	changed := false
	for i := range cfg.Sections {
		unit := &cfg.Sections[i]
		if unit.FollowCurrent || unit.Version != 0 {
			continue
		}
		if v := unit.reference().storedSnapshot(tenant); v != nil {
			unit.Version = v.Version
			changed = true
		}
	}
	if changed {
		*raw, err = json.Marshal(cfg)
	}
	return changed, err
}
