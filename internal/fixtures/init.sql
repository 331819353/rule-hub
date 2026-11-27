CREATE ROLE rulehub LOGIN PASSWORD 'rulehub-local';
CREATE ROLE ticket_details_reader LOGIN PASSWORD 'ticket-details-local';
CREATE ROLE ticket_daily_reader LOGIN PASSWORD 'ticket-daily-local';

CREATE EXTENSION vector;
ALTER DATABASE rulehub OWNER TO rulehub;
CREATE DATABASE rulehub_ticket_details;
CREATE DATABASE rulehub_ticket_daily;

REVOKE CONNECT ON DATABASE postgres, template1 FROM PUBLIC;
REVOKE ALL ON DATABASE rulehub, rulehub_ticket_details, rulehub_ticket_daily FROM PUBLIC;
GRANT CONNECT ON DATABASE rulehub_ticket_details TO ticket_details_reader;
GRANT CONNECT ON DATABASE rulehub_ticket_daily TO ticket_daily_reader;
ALTER ROLE ticket_details_reader SET default_transaction_read_only = on;
ALTER ROLE ticket_daily_reader SET default_transaction_read_only = on;

\connect rulehub_ticket_details

CREATE SCHEMA fixture;
CREATE TABLE fixture.ticket_details (
    ticket_id text PRIMARY KEY,
    organization_id text NOT NULL,
    region_code text NOT NULL,
    created_at timestamptz NOT NULL,
    priority text NOT NULL,
    is_test boolean NOT NULL
);

INSERT INTO fixture.ticket_details VALUES
    ('T100', 'org_a', 'east', '2026-11-03 10:15:00+08', 'P1', false),
    ('T101', 'org_a', 'east', '2026-11-03 11:00:00+08', 'P2', false),
    ('T102', 'org_a', 'west', '2026-11-03 12:00:00+08', 'P1', false),
    ('T103', 'org_a', 'east', '2026-11-03 13:00:00+08', 'P1', true),
    ('T104', 'org_b', 'east', '2026-11-03 14:00:00+08', 'P1', false),
    ('T105', 'org_a', 'east', '2026-11-08 00:00:00+08', 'P1', false),
    ('T106', 'org_a', 'east', '2026-11-01 00:00:00+08', 'P2', false);

GRANT USAGE ON SCHEMA fixture TO ticket_details_reader;
GRANT SELECT ON fixture.ticket_details TO ticket_details_reader;

\connect rulehub_ticket_daily

CREATE SCHEMA fixture;
CREATE TABLE fixture.ticket_daily (
    stat_date date NOT NULL,
    organization_id text NOT NULL,
    area text NOT NULL,
    is_test boolean NOT NULL,
    ticket_count bigint NOT NULL CHECK (ticket_count > 0),
    PRIMARY KEY (stat_date, organization_id, area, is_test)
);

INSERT INTO fixture.ticket_daily VALUES
    ('2026-11-01', 'org_a', 'east', false, 1),
    ('2026-11-03', 'org_a', 'east', false, 2),
    ('2026-11-03', 'org_a', 'east', true, 1),
    ('2026-11-03', 'org_a', 'west', false, 1),
    ('2026-11-03', 'org_b', 'east', false, 1),
    ('2026-11-08', 'org_a', 'east', false, 1);

GRANT USAGE ON SCHEMA fixture TO ticket_daily_reader;
GRANT SELECT ON fixture.ticket_daily TO ticket_daily_reader;
