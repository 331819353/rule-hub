package platform

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

func migrateOutputServices(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT state FROM rulehub_tenants WHERE COALESCE((state->>'outputServicePolicy')::int,0) < 1 FOR UPDATE`)
	if err != nil {
		return err
	}
	var tenants []tenantState
	for rows.Next() {
		var raw []byte
		var tenant tenantState
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return err
		}
		if err := json.Unmarshal(raw, &tenant); err != nil {
			rows.Close()
			return err
		}
		tenants = append(tenants, tenant)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, tenant := range tenants {
		if err := splitOutputServices(&tenant); err != nil {
			return err
		}
		if err := (store{}).save(ctx, tx, &tenant); err != nil {
			return err
		}
	}
	return nil
}

func splitOutputServices(tenant *tenantState) error {
	if tenant.OutputServicePolicy >= 1 {
		return nil
	}
	tenant.OutputServicePolicy = 1
	if len(tenant.Resources["data-services"]) == 0 {
		return nil
	}
	if tenant.Resources["conclusion-services"] == nil {
		tenant.Resources["conclusion-services"] = map[string]*object{}
	}
	for code, data := range tenant.Resources["data-services"] {
		if data.DeletedAt != nil || data.CurrentVersion == nil || tenant.Resources["conclusion-services"][code] != nil {
			continue
		}
		versions := map[int]*version{}
		for number, original := range data.Versions {
			raw, err := conclusionServiceConfig(original.Config)
			if err != nil {
				return err
			}
			if raw == nil {
				continue
			}
			release := *original
			release.Config = raw
			versions[number] = &release
		}
		current := versions[*data.CurrentVersion]
		if current == nil || current.Retired {
			continue
		}
		draft, err := conclusionServiceConfig(data.Config)
		if err != nil {
			return err
		}
		if draft == nil {
			draft = current.Config
		}
		number := current.Version
		tenant.Resources["conclusion-services"][code] = &object{Code: code, CurrentVersion: &number, DraftRevision: 1,
			Config: draft, Versions: versions, Disabled: data.Disabled, Grants: maps.Clone(data.Grants), Publications: map[string]publication{}}
		dataDraft, err := configDecode[serviceConfig](data.Config)
		if err == nil {
			name := strings.NewReplacer("数据与结论", "数据", "数据和结论", "数据").Replace(dataDraft.Name)
			if name != dataDraft.Name {
				dataDraft.Name = name
				data.Config, err = json.Marshal(dataDraft)
				if err != nil {
					return err
				}
				data.DraftRevision++
			}
		}
		tenant.ReleaseRevision++
		for _, caller := range tenant.Callers {
			dataKey, conclusionKey := "dataService/"+code, "conclusionService/"+code
			allowed, granted := caller.Services[dataKey]
			_, narrow := caller.Outputs[dataKey]
			if !granted || narrow {
				continue
			}
			eligible := slices.DeleteFunc(slices.Clone(allowed), func(number int) bool { return versions[number] == nil || versions[number].Retired })
			if len(allowed) == 0 || len(eligible) > 0 {
				caller.Services[conclusionKey] = eligible
			}
		}
	}
	return nil
}

func conclusionServiceConfig(raw json.RawMessage) (json.RawMessage, error) {
	cfg, err := configDecode[serviceConfig](raw)
	if err != nil || len(cfg.Sections) == 0 {
		return nil, nil
	}
	for i := range cfg.Sections {
		if len(cfg.Sections[i].Datasets) == 0 {
			return nil, nil
		}
		cfg.Sections[i].Fields = nil
	}
	name := strings.NewReplacer("数据与结论", "结论", "数据和结论", "结论").Replace(cfg.Name)
	if name == cfg.Name {
		name += " · 结论"
	}
	cfg.Name = name
	cfg.Description = "按已发布规则和校验数据生成分析结论。"
	cfg.pinOutputSkills("conclusion-services")
	return json.Marshal(cfg)
}
