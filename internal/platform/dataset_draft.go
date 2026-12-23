package platform

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

var (
	datasetCodeSeparators = regexp.MustCompile("[^a-z0-9]+")
	datasetUnitLabel      = regexp.MustCompile(`(?i)(?:[(（\[]|单位\s*[:：])\s*(亿元|万元|千元|元|美元|万元人民币|%|％|人次|人|件|次|个|天|日|床日|小时|分钟|秒|毫秒|平方米|㎡|吨|千克|kg|g|km|m²|m|ms|USD|CNY|EUR)\s*(?:[)）\],，。]|$)`)
)

// draftIdentifier 在长度限制内给重名项追加序号，按字符截断中文名称，给序号留足空间。
func draftIdentifier(label string, limit int, used map[string]bool) string {
	base := []rune(label)
	for i := 1; ; i++ {
		suffix := ""
		if i > 1 {
			suffix = "_" + strconv.Itoa(i)
		}
		value := strings.TrimSpace(string(base[:min(len(base), limit-len(suffix))])) + suffix
		if !used[value] {
			used[value] = true
			return value
		}
	}
}

// draftCategory 优先按表的业务名称归类。没有明确主题时采用来源名称，避免为技术表编造业务含义。
func draftCategory(name, source string) string {
	name = strings.ToLower(name)
	for _, group := range []struct{ category, terms string }{
		{"采购", "采购|採購|供应商|供應商|purchase|procurement|supplier"},
		{"销售", "销售|銷售|门店|订单|訂單|sales|order"},
		{"财务", "财务|財務|利润|利潤|收入|成本|费用|profit|revenue|cost"},
		{"医疗", "患者|住院|出院|床日|门诊|醫療|病区|patient"},
		{"库存", "库存|庫存|仓储|inventory|stock"},
	} {
		for _, word := range strings.Split(group.terms, "|") {
			if strings.Contains(name, word) {
				return group.category
			}
		}
	}
	return source
}

// draftFieldUnit 只对数值字段推测单位。先采用明示的计量单位，再识别常见命名，空值表示没有足够依据。
// 推测结果仅供确认，不对源数据做币种、比例或量纲换算。
func draftFieldUnit(f engine.Field, tableName, comment string) string {
	if f.Type != "integer" && f.Type != "decimal" {
		return ""
	}
	for _, label := range []string{comment, f.Alias, f.ColumnName} {
		if match := datasetUnitLabel.FindStringSubmatch(label); len(match) > 1 {
			return match[1]
		}
	}
	for _, label := range []string{f.ColumnName, f.Alias} {
		name := strings.ToLower(strings.TrimSpace(label))
		switch {
		case strings.HasSuffix(name, "id"), strings.HasSuffix(name, "code"), strings.HasSuffix(name, "编号"):
			return ""
		case strings.HasSuffix(name, "_usd"), strings.HasSuffix(name, "_eur"), strings.HasSuffix(name, "_cny"):
			return strings.ToUpper(name[len(name)-3:])
		case strings.HasSuffix(name, "pct"), strings.HasSuffix(name, "percent"), strings.HasSuffix(name, "%"), strings.HasSuffix(name, "百分比"):
			return "%"
		case strings.HasSuffix(name, "人数"), strings.HasSuffix(name, "customercount"), strings.HasSuffix(name, "customer_count"), strings.HasSuffix(name, "headcount"):
			return "人"
		case strings.HasSuffix(name, "人次"):
			return "人次"
		case strings.HasSuffix(name, "天数"), strings.HasSuffix(name, "days"):
			return "天"
		case name == "count", strings.HasSuffix(name, "_count"), strings.HasSuffix(label, "Count"), strings.HasSuffix(name, "数量"):
			return "个"
		case strings.HasSuffix(name, "金额"), strings.HasSuffix(name, "销售额"), strings.HasSuffix(name, "amount"), strings.HasSuffix(name, "amt"):
			switch {
			case strings.Contains(tableName, "人次"):
				return "人次"
			case strings.Contains(tableName, "床日"):
				return "床日"
			}
			return "元"
		// 带小数的 sales、revenue 是金额；整数可能是销量，不作推测。
		case f.Type == "decimal" && (strings.HasSuffix(name, "sales") || strings.HasSuffix(name, "revenue")):
			return "元"
		}
	}
	return ""
}

// draftComments 只在物理来源上获取最新目录注释。未配置注释的数据库和接口沿用登记字段，不调用业务接口。
func (s *Server) draftComments(rq *request, b registeredTable) (dbconnection.DatasetComments, error) {
	if b.Asset != nil || b.Registration == nil || b.Registration.API != nil {
		return dbconnection.DatasetComments{}, nil
	}
	target, password, err := s.localResultCredentials(rq, b.Table.SourceID)
	if err != nil {
		return dbconnection.DatasetComments{}, err
	}
	ctx, cancel := context.WithTimeout(rq.r.Context(), 5*time.Second)
	defer cancel()
	comments, err := target.DatasetComments(ctx, password, b.Registration.Relation.Relation)
	if err != nil {
		return dbconnection.DatasetComments{}, resultSourceError(ctx, err)
	}
	return comments, nil
}

// draftFieldDescription 用已登记的字段名、物理列名及数据类型解释字段，业务含义不明确时保留可追溯的原列名。
func draftFieldDescription(f engine.Field, name string) string {
	column := strings.ToLower(strings.ReplaceAll(f.ColumnName, "_", ""))
	switch {
	case column == "period" || column == "periodkey" || column == "periodmonth":
		return "记录所属的统计期间"
	case column == "region":
		return "记录所属的业务区域"
	case column == "scenario":
		return "记录所属的业务场景"
	case column == "actualamt":
		return "当前统计期间的实际值"
	case column == "baseamt":
		return "用于对比的基期值"
	case strings.HasSuffix(column, "id") || strings.HasSuffix(column, "code") || strings.HasSuffix(column, "key"):
		return name + " 的标识，用于区分或关联记录"
	case f.Type == "boolean":
		return "标记是否满足“" + name + "”"
	case f.Type == "date" || f.Type == "timestamp":
		return "记录“" + name + "”的日期或时间"
	}
	if f.ColumnName != "" && f.ColumnName != name {
		return name + "（来源列 " + f.ColumnName + "）"
	}
	return "来源字段“" + name + "”的原始值"
}

// datasetDraft 仅读取当前授权的结构。新建时按事务内的目录重新分配名称和编码，防止同时建集产生冲突。
// 过滤修订继承上游确认的字段资料，字段标识始终沿用来源，避免修改别名后条件失效。
func (s *Server) datasetDraft(rq *request, parent string) (assetSpec, error) {
	t := rq.tenant
	b, ok := s.resolveTable(t, parent)
	g, granted := rq.userDataGrants()[parent]
	if !ok || !granted || g.Revoked || b.Disabled || b.Asset == nil && b.Registration == nil {
		return assetSpec{}, denied()
	}
	comments, err := s.draftComments(rq, b)
	if err != nil {
		return assetSpec{}, err
	}
	src := t.Sources[b.Table.SourceID]
	source := strings.TrimSpace(src.Name)
	if source == "" {
		source = b.Table.SourceID
	}
	title := strings.TrimSpace(b.Table.Name)
	// 已有业务名称优先。自动加载时沿用物理表名的对象优先采用数据库提供的业务说明。
	if comments.Table != "" && b.Registration != nil {
		r := b.Registration.Relation
		if title == "" || title == r.Table || title == r.Schema+"."+r.Table {
			title = comments.Table
		}
	}
	if title == "" {
		title = source
	}
	settings, _ := s.sourceSettings(src)
	spec := assetSpec{Kind: "base", Parent: parent, Category: draftCategory(title, source),
		Tags:        strings.TrimSpace("直取数据集 " + strings.ToUpper(settings.connectorType())),
		Description: fmt.Sprintf("从“%s”读取“%s”的业务明细。", source, title)}
	inherited := map[string]assetField{}
	stem := ""
	if a := b.Asset; a != nil {
		spec.Kind = "filtered"
		if a.Category != "" {
			spec.Category = a.Category
		}
		spec.Tags = "定制数据集 " + a.Code
		spec.Description = fmt.Sprintf("保留“%s”第 %d 版中符合本次过滤条件的记录。", a.Name, a.Revision)
		runes := []rune(title)
		title = string(runes[:min(len(runes), 35)]) + " · 筛选"
		stem = a.Code + "_filtered"
		for _, col := range a.Fields {
			inherited[col.ID] = col
		}
	} else {
		stem = b.Registration.Relation.Table
		if stem == "" {
			stem = src.ID
		}
		stem = "ds_" + stem
	}
	stem = strings.Trim(datasetCodeSeparators.ReplaceAllString(strings.ToLower(stem), "_"), "_")
	if stem == "ds" || stem == "" {
		stem = "ds_" + jsonFingerprint(parent)[:10]
	}
	names, codes := map[string]bool{}, map[string]bool{}
	for _, a := range t.Datasets {
		names[a.Name], codes[a.Code] = true, true
	}
	spec.Name = draftIdentifier(title, 40, names)
	spec.Code = draftIdentifier(stem, 64, codes)
	aliases := map[string]bool{"__rowKey": true}
	for _, f := range b.Table.Fields {
		if !slices.Contains(g.Usable, f.ID) || !slices.Contains(g.Readable, f.ID) {
			continue
		}
		name := strings.TrimSpace(f.Alias)
		if name == "" {
			name = f.ColumnName
		}
		if name == "" {
			name = f.ID
		}
		name = draftIdentifier(name, 80, aliases)
		col, exists := inherited[f.ID]
		if !exists {
			comment := comments.Columns[f.ColumnName]
			col = assetField{ID: f.ID, Unit: draftFieldUnit(f, title, comment), Description: comment}
		}
		col.Name = name
		if col.Description == "" {
			col.Description = draftFieldDescription(f, name)
		}
		spec.Fields = append(spec.Fields, col)
	}
	if len(spec.Fields) == 0 {
		return assetSpec{}, invalid("当前来源没有可读取的业务字段", "/parent")
	}
	return spec, nil
}
