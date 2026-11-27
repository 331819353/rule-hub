\connect rulehub_ticket_details

INSERT INTO fixture.ticket_details (ticket_id, organization_id, region_code, created_at, priority, is_test)
SELECT sample.ticket_prefix || src.ticket_id, sample.organization_id, src.region_code,
       src.created_at, src.priority, src.is_test
FROM fixture.ticket_details AS src
CROSS JOIN (VALUES ('org_local_a', 'LA-'), ('org_local_b', 'LB-')) AS sample(organization_id, ticket_prefix)
WHERE src.organization_id = 'org_a'
ON CONFLICT (ticket_id) DO NOTHING;

\connect rulehub_ticket_daily

INSERT INTO fixture.ticket_daily (stat_date, organization_id, area, is_test, ticket_count)
SELECT src.stat_date, sample.organization_id, src.area, src.is_test, src.ticket_count
FROM fixture.ticket_daily AS src
CROSS JOIN (VALUES ('org_local_a'), ('org_local_b')) AS sample(organization_id)
WHERE src.organization_id = 'org_a'
ON CONFLICT (stat_date, organization_id, area, is_test) DO NOTHING;
