package fixtures

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

const (
	fixtureLimit = 1000
	queryTimeout = 3 * time.Second
)

// Postgres reads the two pre-registered synthetic result tables within the
// organization's allowed scope. The platform also checks tenant and field access.
type Postgres struct {
	details *pgx.ConnConfig
	daily   *pgx.ConnConfig
}

func Open(detailsURL, dailyURL string) (*Postgres, error) {
	if detailsURL == "" || dailyURL == "" {
		return nil, errors.New("both PostgreSQL fixture source URLs are required")
	}
	details, err := pgx.ParseConfig(detailsURL)
	if err != nil {
		return nil, errors.New("invalid ticket details fixture connection")
	}
	daily, err := pgx.ParseConfig(dailyURL)
	if err != nil {
		return nil, errors.New("invalid ticket daily fixture connection")
	}
	return &Postgres{details: details, daily: daily}, nil
}

func (p *Postgres) ConnectionConfig(tableID string) (dbconnection.Config, bool) {
	var cfg *pgx.ConnConfig
	switch tableID {
	case engine.TicketListTable:
		cfg = p.details
	case engine.TicketDailyTable:
		cfg = p.daily
	default:
		return dbconnection.Config{}, false
	}
	return dbconnection.Config{
		ConnectorType: "postgresql", Host: cfg.Host, Port: int(cfg.Port), Database: cfg.Database, Username: cfg.User,
	}, true
}

func (p *Postgres) Check(ctx context.Context, tableID string) error {
	_, err := p.read(ctx, tableID, nil, 0)
	return err
}

func (p *Postgres) Rows(ctx context.Context, tableID string, organizations []string) ([]engine.RawRow, error) {
	return p.read(ctx, tableID, organizations, fixtureLimit+1)
}

func (p *Postgres) read(ctx context.Context, tableID string, organizations []string, limit int) ([]engine.RawRow, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows := []engine.RawRow{}
	err := p.scan(ctx, tableID, organizations, limit, func(row engine.RawRow) error {
		if len(rows) == fixtureLimit {
			return errors.New("sample exceeds the PostgreSQL fixture row limit")
		}
		rows = append(rows, row)
		return nil
	})
	return rows, err
}

func (p *Postgres) ScanRows(ctx context.Context, tableID string, organizations []string, visit func(engine.RawRow) error) error {
	// PostgreSQL LIMIT NULL reads the entire ordered result.
	return p.scan(ctx, tableID, organizations, nil, visit)
}

func (p *Postgres) scan(ctx context.Context, tableID string, organizations []string, limit any, visit func(engine.RawRow) error) error {
	var config *pgx.ConnConfig
	var query string
	var scan func(pgx.Rows) (engine.RawRow, error)
	switch tableID {
	case engine.TicketListTable:
		config, scan = p.details, scanDetails
		query = `SELECT ticket_id, organization_id, region_code, created_at, priority, is_test
		         FROM fixture.ticket_details WHERE organization_id = ANY($2)
		         ORDER BY ticket_id LIMIT $1`
	case engine.TicketDailyTable:
		config, scan = p.daily, scanDaily
		query = `SELECT stat_date, organization_id, area, is_test, ticket_count
		         FROM fixture.ticket_daily WHERE organization_id = ANY($2)
		         ORDER BY stat_date, organization_id, area, is_test LIMIT $1`
	default:
		return errors.New("unknown PostgreSQL fixture table")
	}

	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return sourceError(ctx, "connect")
	}
	defer conn.Close(ctx)
	results, err := conn.Query(ctx, query, limit, organizations)
	if err != nil {
		return sourceError(ctx, "query")
	}
	defer results.Close()
	for results.Next() {
		row, err := scan(results)
		if err != nil {
			return sourceError(ctx, "decode a row from")
		}
		if err := visit(row); err != nil {
			return err
		}
	}
	if err := results.Err(); err != nil {
		return sourceError(ctx, "read")
	}
	return nil
}

func sourceError(ctx context.Context, operation string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fmt.Errorf("could not %s the PostgreSQL fixture", operation)
}

func scanDetails(rows pgx.Rows) (engine.RawRow, error) {
	var ticketID, organization, region, priority string
	var createdAt time.Time
	var isTest bool
	if err := rows.Scan(&ticketID, &organization, &region, &createdAt, &priority, &isTest); err != nil {
		return nil, err
	}
	return engine.RawRow{
		"fld_ticket_id":  ticketID,
		"fld_org":        organization,
		"fld_region":     region,
		"fld_created_at": createdAt.UTC().Format(time.RFC3339Nano),
		"fld_priority":   priority,
		"fld_is_test":    isTest,
	}, nil
}

func scanDaily(rows pgx.Rows) (engine.RawRow, error) {
	var statDate time.Time
	var organization, area string
	var isTest bool
	var count int64
	if err := rows.Scan(&statDate, &organization, &area, &isTest, &count); err != nil {
		return nil, err
	}
	return engine.RawRow{
		"fld_daily_stat_date": statDate.Format(time.DateOnly),
		"fld_daily_org":       organization,
		"fld_daily_area":      area,
		"fld_daily_is_test":   isTest,
		"fld_daily_count":     count,
	}, nil
}
