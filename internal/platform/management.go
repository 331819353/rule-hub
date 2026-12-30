package platform

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// safeVersionView 返回当前操作人可见的版本快照。没有配置查看权限时只保留名称，
// 单个资源的版本列表与批量读取共用此处，权限口径保持一致。
func (s *Server) safeVersionView(rq *request, kind string, o *object, v *version) body {
	if kind == "scenes" {
		v = rq.tenant.unitSnapshot(o, v)
	}
	view := versionView(o, v)
	if kind == "scenes" {
		view["chain"] = o.chainStateView()
	}
	if !s.canViewConfig(rq, kind, v.Config) {
		view["config"] = body{"name": nameOf(v.Config)}
		delete(view, "rulePackage")
		return view
	}
	if kind == "scenes" {
		if params := rq.tenant.versionChainParameters(v); len(params) > 0 {
			view["chainParameters"] = params
		}
		// 仅向有权编辑的人展示该版本发布时确认的规则口径。
		if v.RuleReview != nil && rq.objectAccess(o) == "edit" {
			view["ruleReview"] = v.RuleReview
		}
	}
	visible := []reference{}
	for _, ref := range references(kind, v.Config) {
		if rq.canAccessReference(ref) {
			visible = append(visible, ref)
		}
	}
	view["dependencies"] = visible
	return view
}

// versionNumbers 按从新到旧返回资源的全部版本号。
func versionNumbers(o *object) []int {
	keys := make([]int, 0, len(o.Versions))
	for n := range o.Versions {
		keys = append(keys, n)
	}
	slices.Sort(keys)
	slices.Reverse(keys)
	return keys
}

// listPublishedVersions 一次返回同类资源中已发布项的全部未下线版本，供选择器使用，
// 避免页面按资源数量逐个请求。只包含当前操作人可访问的资源；停用的资源以 disabled 标明，
// 供旧引用回显，由调用方决定能否新增引用。
func (s *Server) listPublishedVersions(rq *request, kind string, items map[string]*object) body {
	codes := make([]string, 0, len(items))
	for code, o := range items {
		if o != nil && o.CurrentVersion != nil && rq.objectAccess(o) != "" {
			codes = append(codes, code)
		}
	}
	slices.Sort(codes)
	views := []body{}
	for _, code := range codes {
		o := items[code]
		for _, n := range versionNumbers(o) {
			if o.Versions[n].Retired {
				continue
			}
			view := s.safeVersionView(rq, kind, o, o.Versions[n])
			view["kind"], view["disabled"] = kind, o.Disabled
			views = append(views, view)
		}
	}
	return listing(views)
}

// versions 处理单个资源的版本列表、快照、差异、恢复、切换与下线。
func (s *Server) versions(rq *request, kind string, o *object, parts []string) (any, int, error) {
	method := rq.r.Method
	if len(parts) == 0 && method == http.MethodGet {
		items := []body{}
		for _, n := range versionNumbers(o) {
			items = append(items, s.safeVersionView(rq, kind, o, o.Versions[n]))
		}
		return listing(items), 200, nil
	}
	if kind == "scenes" && len(parts) == 2 && parts[1] == "conclusion" && method == http.MethodGet {
		number, ok := positive(parts[0])
		if !ok || o.Versions[number] == nil {
			return nil, 0, missing()
		}
		if !s.canViewConfig(rq, kind, o.Versions[number].Config) {
			return nil, 0, denied()
		}
		return s.versionConclusion(rq, o, o.Versions[number])
	}
	if len(parts) == 1 && parts[0] == "compare" && method == http.MethodGet {
		values := make([]json.RawMessage, 0, 2)
		for _, side := range []string{"left", "right"} {
			key := rq.r.URL.Query().Get(side)
			cfg := o.Config
			if key != "draft" {
				number, ok := positive(key)
				if !ok || o.Versions[number] == nil {
					return nil, 0, missing()
				}
				cfg = o.Versions[number].Config
			}
			if !s.canViewConfig(rq, kind, cfg) {
				return nil, 0, denied()
			}
			values = append(values, cfg)
		}
		var left, right map[string]json.RawMessage
		_ = json.Unmarshal(values[0], &left)
		_ = json.Unmarshal(values[1], &right)
		keys := []string{}
		for key := range left {
			keys = append(keys, key)
		}
		for key := range right {
			if _, ok := left[key]; !ok {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		changes := []body{}
		for _, key := range keys {
			if string(left[key]) == string(right[key]) {
				continue
			}
			op := "replace"
			if left[key] == nil {
				op = "add"
			}
			if right[key] == nil {
				op = "remove"
			}
			changes = append(changes, body{"path": "/config/" + key, "op": op, "before": left[key], "after": right[key]})
		}
		return body{"left": values[0], "right": values[1], "draftRevision": o.DraftRevision, "changes": changes}, 200, nil
	}
	if len(parts) == 0 {
		return nil, 0, missing()
	}
	num, ok := positive(parts[0])
	v := o.Versions[num]
	if !ok || v == nil {
		return nil, 0, missing()
	}
	if len(parts) == 1 && method == http.MethodGet {
		return s.safeVersionView(rq, kind, o, v), 200, nil
	}
	if len(parts) == 2 && parts[1] == "switch" && (kind == "scenes" || kind == "topics") {
		return s.switchVersion(rq, kind, o, v)
	}
	if len(parts) != 2 || method != http.MethodPost {
		return nil, 0, missing()
	}
	switch parts[1] {
	case "restore":
		if rq.objectAccess(o) != "edit" || !s.editableConfig(rq, kind, o.Config) || !s.editableConfig(rq, kind, v.Config) {
			return nil, 0, denied()
		}
		var input struct {
			DraftRevision int  `json:"draftRevision"`
			Apply         bool `json:"apply"`
		}
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
		if err := checkRevision(o, input.DraftRevision); err != nil {
			return nil, 0, err
		}
		config := v.Config
		if kind == "topics" {
			var err error
			config, err = topicDraftConfig(config)
			if err != nil {
				return nil, 0, err
			}
		}
		// 旧版自然语言规则不再进入草稿，恢复时只带回基本信息与数据集设置。
		if kind == "scenes" {
			var err error
			if config, _, err = withoutLegacyRules(config); err != nil {
				return nil, 0, err
			}
		}
		if !input.Apply {
			return body{"config": config, "draftRevision": o.DraftRevision, "restoredFromVersion": v.Version, "issues": s.diagnostics(rq, kind, config)}, 200, nil
		}
		if kind == "topics" {
			if err := pruneTopicAttachments(rq, o, v.Config); err != nil {
				return nil, 0, err
			}
		}
		o.Config, o.RestoredFrom = config, &v.Version
		o.DraftRevision++
		rq.audit(objectTypes[kind]+".restore", o.Code)
		view := s.objectView(rq, kind, o)
		view["restoredFromVersion"] = v.Version
		return view, 200, nil
	case "retire":
		if !rq.canManageObject(kind, o) {
			return nil, 0, denied()
		}
		if o.CurrentVersion != nil && *o.CurrentVersion == num {
			return nil, 0, issue(409, "DEPENDENCY_CONFLICT", "当前发布版本无法下线", "")
		}
		if locking := releasesLocking(rq.tenant, kind, o.Code, num); len(locking) > 0 {
			return nil, 0, issue(409, "DEPENDENCY_CONFLICT", fmt.Sprintf("该版本已被 %d 个发行版锁定，不能下线", len(locking)), "")
		}
		for candidateKind, objects := range rq.tenant.Resources {
			for _, candidate := range objects {
				if candidate.Disabled || candidate.DeletedAt != nil || (candidate.ManagedTopic != "" && candidate.ManagedTopic == resourceSubject(kind, o.Code)) {
					continue
				}
				for _, published := range candidate.Versions {
					if !published.Retired && includes(references(candidateKind, published.Config), reference{kind, o.Code, num}) {
						return nil, 0, issue(409, "DEPENDENCY_CONFLICT", "仍有可用的发布版本引用此版本", "")
					}
				}
			}
		}
		v.Retired = true
		rq.tenant.ReleaseRevision++
		rq.audit(objectTypes[kind]+".retire", o.Code)
		return s.safeVersionView(rq, kind, o, v), 200, nil
	}
	return nil, 0, missing()
}

func (s *Server) objectGrants(rq *request, kind string, o *object, parts []string) (any, int, error) {
	if isService(kind) {
		return nil, 0, missing()
	}
	if !rq.admin() {
		return nil, 0, denied()
	}
	if len(parts) == 0 && rq.r.Method == http.MethodGet {
		rows := []body{}
		for user, access := range o.Grants {
			if rq.tenant.Members[user] != "" {
				rows = append(rows, body{"userId": user, "access": access})
			}
		}
		return listing(rows), 200, nil
	}
	if len(parts) != 1 || rq.tenant.Members[parts[0]] == "" {
		return nil, 0, missing()
	}
	user := parts[0]
	switch rq.r.Method {
	case http.MethodPut:
		var input struct {
			Access string `json:"access"`
		}
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
		if input.Access != "read" && input.Access != "edit" {
			return nil, 0, invalid("授权必须是 read 或 edit", "/access")
		}
		o.Grants[user] = input.Access
		rq.audit(objectTypes[kind]+".grant", o.Code)
		return body{"userId": user, "access": input.Access}, 200, nil
	case http.MethodDelete:
		delete(o.Grants, user)
		rq.audit(objectTypes[kind]+".revoke", o.Code)
		return body{"userId": user}, 200, nil
	}
	return nil, 0, missing()
}

func callerView(c *caller) body { return body{"callerId": c.ID, "name": c.Name, "status": c.Status} }

func (s *Server) callers(rq *request, parts []string) (any, int, error) {
	if !rq.admin() {
		return nil, 0, denied()
	}
	if rq.tenant.Status != "formal" && !rq.ownerMode {
		return nil, 0, formalRequired()
	}
	method := rq.r.Method
	if len(parts) == 1 {
		switch method {
		case http.MethodGet:
			items := []body{}
			for _, c := range rq.tenant.Callers {
				items = append(items, callerView(c))
			}
			slices.SortFunc(items, func(a, b body) int {
				x, y := a["name"].(string), b["name"].(string)
				if x < y {
					return -1
				}
				if x > y {
					return 1
				}
				return 0
			})
			return listing(items), 200, nil
		case http.MethodPost:
			var input struct {
				Name string `json:"name"`
			}
			if err := rq.decode(&input); err != nil {
				return nil, 0, err
			}
			if input.Name == "" {
				return nil, 0, invalid("请输入调用方名称", "/name")
			}
			c := &caller{ID: "caller_" + randomToken()[:16], Name: input.Name, Status: "active", Services: map[string][]int{}, Data: map[string]grant{}}
			rq.tenant.Callers[c.ID] = c
			rq.audit("caller.create", c.ID)
			return callerView(c), 201, nil
		}
	}
	if len(parts) < 2 {
		return nil, 0, missing()
	}
	c := rq.tenant.Callers[parts[1]]
	if c == nil {
		return nil, 0, missing()
	}
	if len(parts) == 2 {
		switch method {
		case http.MethodGet:
			return callerView(c), 200, nil
		case http.MethodDelete:
			keys := make([]string, 0)
			for key, token := range rq.tenant.Tokens {
				if token.CallerID == c.ID {
					keys = append(keys, key)
				}
			}
			if len(keys) > 0 {
				if _, err := rq.tx.Exec(rq.r.Context(), "DELETE FROM rulehub_token_lookup WHERE tenant_id=$1 AND digest=ANY($2)", rq.tenant.ID, keys); err != nil {
					return nil, 0, err
				}
				for _, key := range keys {
					delete(rq.tenant.Tokens, key)
				}
			}
			delete(rq.tenant.Callers, c.ID)
			rq.audit("caller.delete", c.ID)
			return body{"callerId": c.ID}, 200, nil
		case http.MethodPatch:
			var input struct {
				Name   *string `json:"name"`
				Status *string `json:"status"`
			}
			if err := rq.decode(&input); err != nil {
				return nil, 0, err
			}
			if input.Name != nil {
				if *input.Name == "" {
					return nil, 0, invalid("请输入调用方名称", "/name")
				}
				c.Name = *input.Name
			}
			if input.Status != nil {
				if !includes([]string{"active", "disabled"}, *input.Status) {
					return nil, 0, invalid("调用方状态无效", "/status")
				}
				c.Status = *input.Status
			}
			rq.audit("caller.edit", c.ID)
			return callerView(c), 200, nil
		}
		return nil, 0, missing()
	}
	switch parts[2] {
	case "tokens":
		return s.tokens(rq, c, parts[3:])
	case "grants":
		return s.serviceGrants(rq, c, parts[3:])
	case "data-grants":
		return s.dataGrants(rq, parts[3:], c.Data)
	}
	return nil, 0, missing()
}

func tokenView(now time.Time, t *tokenRecord) body {
	status := "active"
	if t.RevokedAt != nil {
		status = "revoked"
	} else if !now.Before(t.ExpiresAt) {
		status = "expired"
	}
	result := body{"tokenId": t.ID, "createdAt": t.CreatedAt, "expiresAt": t.ExpiresAt, "status": status}
	if t.RevokedAt != nil {
		result["revokedAt"] = t.RevokedAt
	}
	if status == "active" && t.ExpiresAt.Sub(now) <= 7*24*time.Hour {
		result["rotationDue"] = true
	}
	return result
}

func (s *Server) tokens(rq *request, c *caller, parts []string) (any, int, error) {
	now := time.Now().UTC()
	switch {
	case len(parts) == 0 && rq.r.Method == http.MethodGet:
		items := []body{}
		for _, t := range rq.tenant.Tokens {
			if t.CallerID == c.ID {
				items = append(items, tokenView(now, t))
			}
		}
		return listing(items), 200, nil
	case len(parts) == 0 && rq.r.Method == http.MethodPost:
		var input struct {
			ExpiresAt string `json:"expiresAt"`
		}
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
		exp, err := time.Parse(time.RFC3339, input.ExpiresAt)
		if err != nil || !exp.After(now) || exp.Sub(now) > 90*24*time.Hour {
			return nil, 0, invalid("过期时间须在签发后 90 天以内", "/expiresAt")
		}
		secret := randomToken()
		key := digest(secret)
		token := &tokenRecord{ID: "token_" + randomToken()[:16], CallerID: c.ID, CreatedAt: now, ExpiresAt: exp.UTC()}
		if _, err := rq.tx.Exec(rq.r.Context(), "INSERT INTO rulehub_token_lookup VALUES ($1,$2)", key, rq.tenant.ID); err != nil {
			return nil, 0, err
		}
		rq.tenant.Tokens[key] = token
		rq.audit("caller.issueToken", token.ID)
		return body{"tokenId": token.ID, "token": secret, "expiresAt": token.ExpiresAt}, 201, nil
	case len(parts) == 1 && rq.r.Method == http.MethodDelete:
		for _, t := range rq.tenant.Tokens {
			if t.ID != parts[0] || t.CallerID != c.ID {
				continue
			}
			if t.RevokedAt == nil {
				t.RevokedAt = &now
				rq.audit("caller.revokeToken", t.ID)
			}
			return body{"tokenId": t.ID, "status": "revoked", "revokedAt": t.RevokedAt}, 200, nil
		}
	}
	return nil, 0, missing()
}

func (s *Server) serviceGrants(rq *request, c *caller, parts []string) (any, int, error) {
	switch {
	case len(parts) == 0 && rq.r.Method == http.MethodGet:
		items := []body{}
		for key, versions := range c.Services {
			serviceType, serviceCode, _ := strings.Cut(key, "/")
			items = append(items, body{"serviceType": serviceType, "serviceCode": serviceCode, "allowedVersions": versions,
				"outputTypes": subscriptionOutputs(c, key, serviceType)})
		}
		return listing(items), 200, nil
	case len(parts) == 2 && (rq.r.Method == http.MethodPut || rq.r.Method == http.MethodDelete):
		kind := map[string]string{"conclusionService": "conclusion-services"}[parts[0]]
		if kind == "" && rq.r.Method == http.MethodPut {
			return nil, 0, missing()
		}
		obj := rq.tenant.Resources[kind][parts[1]]
		if rq.r.Method == http.MethodPut && (obj == nil || obj.DeletedAt != nil) {
			return nil, 0, missing()
		}
		key := parts[0] + "/" + parts[1]
		if rq.r.Method == http.MethodDelete {
			delete(c.Services, key)
			delete(c.Outputs, key)
			rq.audit("caller.revokeService", c.ID)
			return body{"serviceType": parts[0], "serviceCode": parts[1]}, 200, nil
		}
		var input struct {
			AllowedVersions []int           `json:"allowedVersions"`
			OutputTypes     []serviceOutput `json:"outputTypes"`
		}
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
		if input.AllowedVersions != nil && len(input.AllowedVersions) == 0 {
			return nil, 0, invalid("指定的版本范围不能为空", "/allowedVersions")
		}
		seen := map[int]bool{}
		for _, number := range input.AllowedVersions {
			if v := obj.Versions[number]; v == nil || v.Retired || seen[number] {
				return nil, 0, invalid("指定版本无效或重复", "/allowedVersions")
			}
			seen[number] = true
		}
		if _, exists := c.Services[key]; !exists && input.OutputTypes == nil {
			input.OutputTypes = availableOutputs(parts[0])
		}
		if input.OutputTypes != nil {
			allowed := availableOutputs(parts[0])
			if len(input.OutputTypes) == 0 {
				return nil, 0, invalid("请至少选择一种输出", "/outputTypes")
			}
			for i, output := range input.OutputTypes {
				if !slices.Contains(allowed, output) || slices.Contains(input.OutputTypes[:i], output) {
					return nil, 0, invalid("输出类型不适用于该服务或出现重复", "/outputTypes")
				}
			}
			if c.Outputs == nil {
				c.Outputs = map[string][]serviceOutput{}
			}
			c.Outputs[key] = input.OutputTypes
		}
		c.Services[key] = input.AllowedVersions
		rq.audit("caller.grantService", c.ID)
		return body{"serviceType": parts[0], "serviceCode": parts[1], "allowedVersions": input.AllowedVersions,
			"outputTypes": subscriptionOutputs(c, key, parts[0])}, 200, nil
	}
	return nil, 0, missing()
}

func (s *Server) dataGrants(rq *request, parts []string, grants map[string]grant) (any, int, error) {
	if len(parts) == 0 && rq.r.Method == http.MethodGet {
		rows := []body{}
		for id, g := range grants {
			rows = append(rows, body{"tableId": id, "organizationIds": g.Organizations, "usableFieldIds": g.Usable, "readableFieldIds": g.Readable})
		}
		return listing(rows), 200, nil
	}
	if len(parts) != 1 {
		return nil, 0, missing()
	}
	id := parts[0]
	binding, ok := s.resolveTable(rq.tenant, id)
	table := binding.Table
	if !ok {
		return nil, 0, missing()
	}
	if rq.r.Method == http.MethodDelete {
		delete(grants, id)
		rq.audit("data.revoke", id)
		return body{"tableId": id}, 200, nil
	}
	if rq.r.Method != http.MethodPut {
		return nil, 0, missing()
	}
	var input grant
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	outOfScope := denied()
	outOfScope.Details = body{"reason": "DATA_GRANT_OUT_OF_SCOPE"}
	if input.Revoked || input.Readable == nil || input.Usable == nil || (table.OrganizationFieldID == "") != (len(input.Organizations) == 0) {
		return nil, 0, outOfScope
	}
	var ceiling []string
	if binding.Registration != nil {
		ceiling = binding.Registration.Organizations
	}
	seenOrgs := map[string]bool{}
	for _, org := range input.Organizations {
		if seenOrgs[org] || !includes(ceiling, org) {
			return nil, 0, outOfScope
		}
		seenOrgs[org] = true
	}
	for _, fields := range [][]string{input.Usable, input.Readable} {
		seen := map[string]bool{}
		for _, field := range fields {
			if seen[field] || !slices.ContainsFunc(table.Fields, func(f engine.Field) bool { return f.ID == field }) {
				return nil, 0, outOfScope
			}
			seen[field] = true
		}
	}
	grants[id] = input
	rq.audit("data.grant", id)
	return body{"tableId": id, "organizationIds": input.Organizations, "usableFieldIds": input.Usable, "readableFieldIds": input.Readable}, 200, nil
}

func (s *Server) allVersions(rq *request) (any, int, error) {
	if rq.r.Method != http.MethodGet {
		return nil, 0, missing()
	}
	params := rq.r.URL.Query()
	var items []body
	for kind, objects := range rq.tenant.Resources {
		objectType := objectTypes[kind]
		if (isService(kind) && !rq.admin()) || (params.Has("objectType") && params.Get("objectType") != objectType) {
			continue
		}
		for _, o := range objects {
			if isService(kind) && o.ManagedTopic != "" && !params.Has("objectType") {
				continue
			}
			access := rq.objectAccess(o)
			if access == "" || (params.Has("code") && params.Get("code") != o.Code) {
				continue
			}
			for _, v := range o.Versions {
				if (params.Has("status") && params.Get("status") != versionStatus(o, v)) ||
					(params.Has("publishedBy") && params.Get("publishedBy") != releaseActor(o, v)) {
					continue
				}
				view := versionView(o, v)
				delete(view, "config")
				view["objectType"] = objectType
				view["name"] = nameOf(v.Config)
				items = append(items, view)
			}
		}
	}
	if err := resolveHistoricalPublishers(rq, items); err != nil {
		return nil, 0, err
	}
	slices.SortFunc(items, func(a, b body) int {
		return b["publishedAt"].(time.Time).Compare(a["publishedAt"].(time.Time))
	})
	if items == nil {
		items = []body{}
	}
	return listing(items), 200, nil
}
