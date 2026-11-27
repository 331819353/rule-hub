package engine

const (
	TicketListTable  = "tbl_ticket_list"
	TicketDailyTable = "tbl_ticket_daily"
)

func FixtureTables() []Table {
	return []Table{
		{
			ID: TicketListTable, SourceID: "src_ticket_details", Name: "工单明细", Kind: "table", MetadataRevision: 1,
			SortKeyFieldIDs: []string{"fld_ticket_id"}, OrganizationFieldID: "fld_org",
			Fields: []Field{
				{ID: "fld_ticket_id", Alias: "ticketId", ColumnName: "ticket_id", Type: "string"},
				{ID: "fld_org", Alias: "organizationId", ColumnName: "organization_id", Type: "string"},
				{ID: "fld_region", Alias: "regionCode", ColumnName: "region_code", Type: "string", Enum: []any{"east", "west"}},
				{ID: "fld_created_at", Alias: "createdAt", ColumnName: "created_at", Type: "timestamp"},
				{ID: "fld_priority", Alias: "priority", ColumnName: "priority", Type: "string", Enum: []any{"P1", "P2"}},
				{ID: "fld_is_test", Alias: "isTest", ColumnName: "is_test", Type: "boolean"},
			},
		},
		{
			ID: TicketDailyTable, SourceID: "src_ticket_daily", Name: "每日工单量", Kind: "table", MetadataRevision: 1,
			SortKeyFieldIDs:     []string{"fld_daily_stat_date", "fld_daily_org", "fld_daily_area", "fld_daily_is_test"},
			OrganizationFieldID: "fld_daily_org",
			Fields: []Field{
				{ID: "fld_daily_stat_date", Alias: "statDate", ColumnName: "stat_date", Type: "date"},
				{ID: "fld_daily_org", Alias: "organizationId", ColumnName: "organization_id", Type: "string"},
				{ID: "fld_daily_area", Alias: "area", ColumnName: "area", Type: "string", Enum: []any{"east", "west"}},
				{ID: "fld_daily_is_test", Alias: "isTest", ColumnName: "is_test", Type: "boolean"},
				{ID: "fld_daily_count", Alias: "ticketCount", ColumnName: "ticket_count", Type: "integer"},
			},
		},
	}
}

func FixtureRows(tableID string) []RawRow {
	switch tableID {
	case TicketListTable:
		return []RawRow{
			fixtureTicket("T100", "org_a", "east", "2026-11-03T10:15:00+08:00", "P1", false),
			fixtureTicket("T101", "org_a", "east", "2026-11-03T11:00:00+08:00", "P2", false),
			fixtureTicket("T102", "org_a", "west", "2026-11-03T12:00:00+08:00", "P1", false),
			fixtureTicket("T103", "org_a", "east", "2026-11-03T13:00:00+08:00", "P1", true),
			fixtureTicket("T104", "org_b", "east", "2026-11-03T14:00:00+08:00", "P1", false),
			fixtureTicket("T105", "org_a", "east", "2026-11-08T00:00:00+08:00", "P1", false),
			fixtureTicket("T106", "org_a", "east", "2026-11-01T00:00:00+08:00", "P2", false),
		}
	case TicketDailyTable:
		return []RawRow{
			fixtureDaily("2026-11-01", "org_a", "east", false, 1),
			fixtureDaily("2026-11-03", "org_a", "east", false, 2),
			fixtureDaily("2026-11-03", "org_a", "east", true, 1),
			fixtureDaily("2026-11-03", "org_a", "west", false, 1),
			fixtureDaily("2026-11-03", "org_b", "east", false, 1),
			fixtureDaily("2026-11-08", "org_a", "east", false, 1),
		}
	}
	return nil
}

func fixtureTicket(id, organization, region, createdAt, priority string, isTest bool) RawRow {
	return RawRow{
		"fld_ticket_id": id, "fld_org": organization, "fld_region": region,
		"fld_created_at": createdAt, "fld_priority": priority, "fld_is_test": isTest,
	}
}

func fixtureDaily(date, organization, area string, isTest bool, count int64) RawRow {
	return RawRow{
		"fld_daily_stat_date": date, "fld_daily_org": organization, "fld_daily_area": area,
		"fld_daily_is_test": isTest, "fld_daily_count": count,
	}
}

func FixtureConfig(tableID string) Config {
	switch tableID {
	case TicketListTable:
		return Config{
			Name: "工单明细", Description: "按地区和业务日期查看工单，并识别紧急工单。",
			AnalysisNotes: []AnalysisNote{{Title: "排除测试工单"}, {Title: "根据优先级识别紧急工单"}},
			Tags:          []string{"工单"},
			DataScope: Scope{
				TableID: TicketListTable, BusinessTimeZone: "Asia/Shanghai",
				FixedFilter: &Condition{FieldID: "fld_is_test", Operator: "eq", Value: false},
			},
			ParameterBindings:    fixtureBindings("fld_region", "fld_created_at", "dateStartOfDay"),
			ParameterConstraints: fixtureConstraints(),
			DerivedFields:        []DerivedField{{FieldID: "derived_urgency", Alias: "urgency", Type: "string", Default: "normal"}},
			Columns: []ConfigColumn{
				{FieldID: "fld_ticket_id", Label: "工单号", Visible: true},
				{FieldID: "fld_priority", Label: "优先级", Visible: true},
				{FieldID: "derived_urgency", Label: "紧急程度", Visible: true},
			},
			LogicRules: []Rule{{
				RuleID: "logic_urgency", Name: "识别紧急工单", Enabled: true, Order: 1,
				Condition: Condition{FieldID: "fld_priority", Operator: "eq", Value: "P1"},
				Action:    Action{Type: "setField", FieldID: "derived_urgency", Value: "high"},
			}},
			StyleRules: []Rule{{
				RuleID: "style_urgency", Name: "高亮紧急程度", Enabled: true, Order: 1,
				Condition: Condition{FieldID: "derived_urgency", Operator: "eq", Value: "high"},
				Action:    Action{Type: "setCellStyle", FieldID: "derived_urgency", Style: Highlight{Highlight: "warning"}},
			}},
		}
	case TicketDailyTable:
		return Config{
			Name: "每日工单量", Description: "以统计结果表查看地区的每日正式工单量。",
			AnalysisNotes: []AnalysisNote{{Title: "按统计日期查看每日工单量"}},
			Tags:          []string{"工单"},
			DataScope: Scope{
				TableID:     TicketDailyTable,
				FixedFilter: &Condition{FieldID: "fld_daily_is_test", Operator: "eq", Value: false},
			},
			ParameterBindings:    fixtureBindings("fld_daily_area", "fld_daily_stat_date", ""),
			ParameterConstraints: fixtureConstraints(),
			DerivedFields:        []DerivedField{},
			Columns: []ConfigColumn{
				{FieldID: "fld_daily_stat_date", Label: "统计日期", Visible: true},
				{FieldID: "fld_daily_count", Label: "工单量", Visible: true},
			},
			LogicRules: []Rule{}, StyleRules: []Rule{},
		}
	}
	return Config{}
}

func fixtureBindings(regionID, dateID, dateTransform string) []ParameterBinding {
	return []ParameterBinding{
		{Parameter: Parameter{Name: "region", Type: "string", Required: true, Enum: []any{"east", "west"}}, FieldID: regionID, Operator: "eq"},
		{Parameter: Parameter{Name: "startDate", Type: "date", Required: true}, FieldID: dateID, Operator: "gte", Transform: dateTransform},
		{Parameter: Parameter{Name: "endDateExclusive", Type: "date", Required: true}, FieldID: dateID, Operator: "lt", Transform: dateTransform},
	}
}

func fixtureConstraints() []Constraint {
	return []Constraint{{Left: "startDate", Operator: "lt", Right: "endDateExclusive"}}
}
