CREATE TABLE IF NOT EXISTS rulehub_tenants (
    tenant_id text PRIMARY KEY,
    state jsonb NOT NULL CHECK (jsonb_typeof(state) = 'object')
);

CREATE TABLE IF NOT EXISTS rulehub_local_identities (
    issuer text NOT NULL,
    subject text NOT NULL,
    user_id text NOT NULL UNIQUE,
    temporary_tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id),
    default_tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id),
    PRIMARY KEY (issuer, subject)
);

CREATE TABLE IF NOT EXISTS rulehub_sessions (
    digest text PRIMARY KEY,
    user_id text NOT NULL REFERENCES rulehub_local_identities(user_id),
    active_tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id),
    csrf text NOT NULL,
    expires_at timestamptz NOT NULL
);

ALTER TABLE rulehub_sessions ADD COLUMN IF NOT EXISTS login_issuer text NOT NULL DEFAULT 'rulehub-local';
ALTER TABLE rulehub_local_identities ADD COLUMN IF NOT EXISTS display_name text NOT NULL DEFAULT '';
ALTER TABLE rulehub_local_identities ADD COLUMN IF NOT EXISTS disabled boolean NOT NULL DEFAULT false;
ALTER TABLE rulehub_local_identities ADD COLUMN IF NOT EXISTS platform_admin boolean NOT NULL DEFAULT false;
UPDATE rulehub_local_identities SET platform_admin = true WHERE user_id = 'user_support_a' AND NOT platform_admin;

CREATE TABLE IF NOT EXISTS rulehub_iam_login_states (
    state_hash text PRIMARY KEY,
    browser_hash text NOT NULL,
    return_path text NOT NULL,
    expires_at timestamptz NOT NULL
);

CREATE TABLE IF NOT EXISTS rulehub_api_keys (
    key_id text PRIMARY KEY,
    secret_digest text NOT NULL UNIQUE,
    key_prefix text NOT NULL,
    label text NOT NULL,
    topic_scopes jsonb NOT NULL CHECK (jsonb_typeof(topic_scopes) = 'object'),
    created_by text NOT NULL REFERENCES rulehub_local_identities(user_id),
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz
);

CREATE TABLE IF NOT EXISTS rulehub_api_key_calls (
    request_id text PRIMARY KEY,
    key_id text NOT NULL REFERENCES rulehub_api_keys(key_id),
    topic_code text NOT NULL,
    operation text NOT NULL,
    method text NOT NULL,
    service_version integer,
    topic_version integer,
    status integer NOT NULL,
    error_code text,
    duration_ms bigint NOT NULL,
    called_at timestamptz NOT NULL
);

CREATE INDEX IF NOT EXISTS rulehub_api_key_calls_key_time
    ON rulehub_api_key_calls (key_id, called_at DESC, request_id DESC);

CREATE TABLE IF NOT EXISTS rulehub_token_lookup (
    digest text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id)
);

-- Re-scope grants created by earlier local builds of the ticket fixture.
DO $$
DECLARE
    fixture_table text;
BEGIN
    FOREACH fixture_table IN ARRAY ARRAY['tbl_ticket_list', 'tbl_ticket_daily']
    LOOP
        UPDATE rulehub_tenants AS tenant
        SET state = jsonb_set(state, ARRAY['memberGrants', entry.user_id, fixture_table, 'organizationIds'],
                              jsonb_build_array(entry.org_id), false)
        FROM (VALUES ('tenant_local_a', 'user_support_a', 'org_local_a'),
                     ('tenant_local_b', 'user_support_b', 'org_local_b')) AS entry(tenant_id, user_id, org_id)
        WHERE tenant.tenant_id = entry.tenant_id
          AND state #> ARRAY['memberGrants', entry.user_id, fixture_table, 'organizationIds'] = '["org_a"]'::jsonb;
    END LOOP;
END $$;

CREATE TABLE IF NOT EXISTS rulehub_call_logs (
    request_id text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id),
    service_type text NOT NULL,
    service_code text NOT NULL,
    caller_id text NOT NULL,
    service_version integer,
    section_code text,
    status integer NOT NULL,
    error_code text,
    row_count integer NOT NULL,
    duration_ms bigint NOT NULL,
    called_at timestamptz NOT NULL
);

CREATE INDEX IF NOT EXISTS rulehub_call_logs_tenant_time
    ON rulehub_call_logs (tenant_id, called_at DESC, request_id);

CREATE TABLE IF NOT EXISTS rulehub_local_settings (
    name text PRIMARY KEY,
    value bytea NOT NULL
);

CREATE TABLE IF NOT EXISTS rulehub_connection_credentials (
    tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id),
    source_id text NOT NULL,
    sealed_password bytea NOT NULL,
    PRIMARY KEY (tenant_id, source_id)
);

CREATE TABLE IF NOT EXISTS rulehub_topic_attachments (
    tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id) ON DELETE CASCADE,
    topic_code text NOT NULL,
    attachment_id text NOT NULL,
    content bytea NOT NULL,
    PRIMARY KEY (tenant_id, topic_code, attachment_id)
);

CREATE TABLE IF NOT EXISTS rulehub_scene_effect_cards (
    tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id) ON DELETE CASCADE,
    scene_code text NOT NULL,
    scene_version integer NOT NULL CHECK (scene_version >= 0),
    dataset_id text NOT NULL,
    config_hash text NOT NULL,
    scope_hash text NOT NULL,
    card jsonb NOT NULL CHECK (jsonb_typeof(card) = 'object'),
    saved_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, scene_code, scene_version, config_hash, dataset_id, scope_hash)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'vector') THEN
        CREATE TABLE IF NOT EXISTS rulehub_scene_embeddings (
            tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id) ON DELETE CASCADE,
            scene_code text NOT NULL,
            draft_revision integer NOT NULL,
            model text NOT NULL,
            embedding vector NOT NULL,
            PRIMARY KEY (tenant_id, scene_code, draft_revision, model)
        );
    END IF;
END $$;
