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
-- Grant the legacy bootstrap role only when upgrading a schema that predates roles.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'rulehub_local_identities'::regclass
                   AND attname = 'platform_admin' AND NOT attisdropped) THEN
        ALTER TABLE rulehub_local_identities ADD COLUMN platform_admin boolean NOT NULL DEFAULT false;
        UPDATE rulehub_local_identities SET platform_admin = true WHERE user_id = 'user_support_a';
    END IF;
END $$;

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

ALTER TABLE rulehub_api_keys ADD COLUMN IF NOT EXISTS expires_at timestamptz;
ALTER TABLE rulehub_api_keys ADD COLUMN IF NOT EXISTS bindings jsonb;
ALTER TABLE rulehub_api_keys ADD COLUMN IF NOT EXISTS username text;
ALTER TABLE rulehub_api_keys ADD COLUMN IF NOT EXISTS password_hash text;
ALTER TABLE rulehub_api_keys ADD COLUMN IF NOT EXISTS token_version integer NOT NULL DEFAULT 1;
-- 对外 MCP 使用的授权，所有 Haier 账号共用，同时最多一份有效。
ALTER TABLE rulehub_api_keys ADD COLUMN IF NOT EXISTS mcp_shared boolean NOT NULL DEFAULT false;
CREATE UNIQUE INDEX IF NOT EXISTS rulehub_api_keys_mcp_shared
    ON rulehub_api_keys (mcp_shared) WHERE mcp_shared AND revoked_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS rulehub_api_keys_username_unique
    ON rulehub_api_keys (username) WHERE username IS NOT NULL AND username <> '';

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

-- 失败的阶段、对外说明与内部原因，随调用日志长期保留，不依赖容器日志。
ALTER TABLE rulehub_api_key_calls ADD COLUMN IF NOT EXISTS error_stage text;
ALTER TABLE rulehub_api_key_calls ADD COLUMN IF NOT EXISTS error_message text;
ALTER TABLE rulehub_api_key_calls ADD COLUMN IF NOT EXISTS error_detail text;
-- 调用成功但改用了备用结论时的说明与原因。
ALTER TABLE rulehub_api_key_calls ADD COLUMN IF NOT EXISTS degraded text;
-- 对外 MCP 调用人的 Haier 账号。授权由所有账号共用，据此区分是谁调用。
ALTER TABLE rulehub_api_key_calls ADD COLUMN IF NOT EXISTS caller_account text;

CREATE INDEX IF NOT EXISTS rulehub_api_key_calls_key_time
    ON rulehub_api_key_calls (key_id, called_at DESC, request_id DESC);
CREATE INDEX IF NOT EXISTS rulehub_api_key_calls_time ON rulehub_api_key_calls (called_at DESC);

CREATE TABLE IF NOT EXISTS rulehub_token_lookup (
    digest text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id)
);

-- Clean up removed built-in ticket sample source checks and grants.
UPDATE rulehub_tenants
SET state = jsonb_set(
    state #- '{sources,src_ticket_details}'
          #- '{sources,src_ticket_daily}'
          #- '{sourceChecks,src_ticket_details}'
          #- '{sourceChecks,src_ticket_daily}',
    '{memberGrants}',
    COALESCE(
        (SELECT jsonb_object_agg(u, g - 'tbl_ticket_list' - 'tbl_ticket_daily')
         FROM jsonb_each(COALESCE(state->'memberGrants', '{}'::jsonb)) AS m(u, g)),
        '{}'::jsonb
    ),
    true
)
WHERE state->'sources' ?| ARRAY['src_ticket_details', 'src_ticket_daily']
   OR state->'sourceChecks' ?| ARRAY['src_ticket_details', 'src_ticket_daily']
   OR EXISTS (
       SELECT 1 FROM jsonb_each(COALESCE(state->'memberGrants', '{}'::jsonb)) AS m(u, g)
       WHERE g ?| ARRAY['tbl_ticket_list', 'tbl_ticket_daily']
   );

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

-- 链路执行记录：单元编排与对外调用，只存统计，不存业务数据与参数值。
CREATE TABLE IF NOT EXISTS rulehub_chain_runs (
    run_id text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('orchestrate', 'service')),
    scene_code text NOT NULL,
    topic_code text,
    actor text NOT NULL,
    actor_name text,
    request_id text NOT NULL,
    unit_version integer,
    chain_version integer,
    release_version integer,
    steps integer NOT NULL,
    source_rows integer NOT NULL,
    output_rows integer NOT NULL,
    error text,
    duration_ms bigint NOT NULL,
    started_at timestamptz NOT NULL
);

CREATE INDEX IF NOT EXISTS rulehub_chain_runs_tenant_time
    ON rulehub_chain_runs (tenant_id, started_at DESC, run_id);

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

CREATE TABLE IF NOT EXISTS rulehub_effect_preview_history (
    tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id) ON DELETE CASCADE,
    kind text NOT NULL,
    object_code text NOT NULL,
    -- actor 只记录最近一次生成的操作人，不参与识别。
    actor text NOT NULL,
    grant_scope text NOT NULL,
    -- config_digest 标识生成时的配置，params_digest 标识参数。
    config_digest text NOT NULL DEFAULT '',
    params_digest text NOT NULL DEFAULT '',
    result jsonb NOT NULL CHECK (jsonb_typeof(result) = 'object'),
    meta jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(meta) = 'object'),
    generated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT rulehub_effect_preview_history_pkey PRIMARY KEY (tenant_id, kind, object_code, config_digest, params_digest, grant_scope)
);

-- 早期以操作人为主键，同一对象每人只有一份结论。改为按配置、参数与数据授权保存；旧记录全部保留，
-- 其参数摘要写入操作人以避免互相覆盖。
ALTER TABLE rulehub_effect_preview_history ADD COLUMN IF NOT EXISTS config_digest text NOT NULL DEFAULT '';
ALTER TABLE rulehub_effect_preview_history ADD COLUMN IF NOT EXISTS params_digest text NOT NULL DEFAULT '';
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint c JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = ANY (c.conkey)
        WHERE c.conrelid = 'rulehub_effect_preview_history'::regclass AND c.contype = 'p' AND a.attname = 'config_digest'
    ) THEN
        UPDATE rulehub_effect_preview_history
            SET config_digest = COALESCE(meta->>'chainDigest', ''), params_digest = 'actor:' || actor;
        ALTER TABLE rulehub_effect_preview_history DROP CONSTRAINT rulehub_effect_preview_history_pkey;
        ALTER TABLE rulehub_effect_preview_history ADD CONSTRAINT rulehub_effect_preview_history_pkey
            PRIMARY KEY (tenant_id, kind, object_code, config_digest, params_digest, grant_scope);
    END IF;
END $$;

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
        -- 算子检索的向量，按算子版本保存；每个账号的算子数量有限，按余弦距离精确比较，不建近似索引。
        CREATE TABLE IF NOT EXISTS rulehub_operator_embeddings (
            tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id) ON DELETE CASCADE,
            owner_id text NOT NULL,
            code text NOT NULL,
            version integer NOT NULL,
            model text NOT NULL,
            embedding vector NOT NULL,
            created_at timestamptz NOT NULL DEFAULT now(),
            PRIMARY KEY (tenant_id, owner_id, code, version, model)
        );
    END IF;
END $$;

CREATE TABLE IF NOT EXISTS rulehub_agent_windows (
  key_id text PRIMARY KEY REFERENCES rulehub_api_keys(key_id) ON DELETE CASCADE,
  window_start timestamptz NOT NULL DEFAULT now(),
  calls integer NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS rulehub_agent_leases (
  lease_id text PRIMARY KEY,
  key_id text NOT NULL REFERENCES rulehub_api_keys(key_id) ON DELETE CASCADE,
  expires_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS rulehub_agent_leases_key ON rulehub_agent_leases(key_id, expires_at);
CREATE TABLE IF NOT EXISTS rulehub_agent_executions (
  execution_id text PRIMARY KEY,
  key_id text NOT NULL REFERENCES rulehub_api_keys(key_id) ON DELETE CASCADE,
  scope_id text NOT NULL, topic_code text NOT NULL, service_kind text NOT NULL,
  service_code text NOT NULL, service_version integer NOT NULL,
  authorization_digest text NOT NULL, dependencies jsonb NOT NULL, result jsonb NOT NULL,
  expires_at timestamptz NOT NULL DEFAULT now() + interval '24 hours'
);
CREATE INDEX IF NOT EXISTS rulehub_agent_execution_expiry ON rulehub_agent_executions(expires_at);
-- 数据接口一次执行的完整结果，翻页时按行号读取，随执行记录删除。
CREATE TABLE IF NOT EXISTS rulehub_result_rows (
  execution_id text NOT NULL REFERENCES rulehub_agent_executions(execution_id) ON DELETE CASCADE,
  result_id text NOT NULL, row_no integer NOT NULL, cells jsonb NOT NULL,
  PRIMARY KEY (execution_id, result_id, row_no)
);

CREATE TABLE IF NOT EXISTS rulehub_agent_jobs (
  job_id text PRIMARY KEY, key_id text NOT NULL REFERENCES rulehub_api_keys(key_id) ON DELETE CASCADE,
  scope_id text NOT NULL, topic_code text NOT NULL, operation text NOT NULL, service_version integer NOT NULL,
  service_code text NOT NULL, payload jsonb NOT NULL, payload_digest text NOT NULL, status text NOT NULL DEFAULT 'queued',
  idempotency_key text, attempt_id text, execution_id text, error_code text,
  available_at timestamptz NOT NULL DEFAULT now(), expires_at timestamptz NOT NULL DEFAULT now() + interval '24 hours',
  UNIQUE(key_id, idempotency_key)
);
-- 失败的对外说明，与错误码一起返回给查询任务的调用方。
ALTER TABLE rulehub_agent_jobs ADD COLUMN IF NOT EXISTS error_message text;
CREATE INDEX IF NOT EXISTS rulehub_agent_jobs_available ON rulehub_agent_jobs(available_at) WHERE status IN ('queued','running');
CREATE INDEX IF NOT EXISTS rulehub_agent_jobs_expiry ON rulehub_agent_jobs(expires_at);

CREATE TABLE IF NOT EXISTS rulehub_audit_events (
  event_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  scope_id text NOT NULL, request_id text NOT NULL, actor text NOT NULL,
  action text NOT NULL, object_code text NOT NULL, occurred_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS rulehub_audit_events_scope ON rulehub_audit_events(scope_id, occurred_at DESC, event_id DESC);
CREATE INDEX IF NOT EXISTS rulehub_audit_events_request ON rulehub_audit_events(request_id);

-- 审核候选按用户隔离，只存结构定义和校验摘要，试跑数据不入库。
CREATE TABLE IF NOT EXISTS rulehub_compilation_candidates (
    tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id),
    actor text NOT NULL, code text NOT NULL, digest text NOT NULL,
    payload jsonb NOT NULL, expires_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, actor, code, digest)
);
CREATE INDEX IF NOT EXISTS rulehub_compilation_expiry ON rulehub_compilation_candidates(expires_at);

-- 自定义算子目录仅保存经过试算的声明式定义和审批摘要。版本单调递增，停用不会改写已发布的规则。
CREATE TABLE IF NOT EXISTS rulehub_operator_versions (
    tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id),
    owner_id text NOT NULL, code text NOT NULL, version integer NOT NULL CHECK (version > 0),
    definition jsonb NOT NULL, digest text NOT NULL, verification text NOT NULL,
    published_at timestamptz NOT NULL DEFAULT now(), retired_at timestamptz,
    PRIMARY KEY (tenant_id,owner_id,code,version)
);

-- 脚本算子的草稿。发布后保留，作为下一版本的编辑起点；test 为编辑者自己填写的测试输入。
CREATE TABLE IF NOT EXISTS rulehub_script_drafts (
    tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id) ON DELETE CASCADE,
    owner_id text NOT NULL, code text NOT NULL,
    definition jsonb NOT NULL, test jsonb NOT NULL DEFAULT '{}'::jsonb,
    revision integer NOT NULL CHECK (revision > 0),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id,owner_id,code)
);
-- 与 Agent 的修改记录，随草稿保存，再次打开时可以接着改。
ALTER TABLE rulehub_script_drafts ADD COLUMN IF NOT EXISTS history jsonb NOT NULL DEFAULT '[]'::jsonb;

-- 每次执行的角色只能先预留一次。失败和超时也保留记录，禁止重试引起重复支出。
CREATE TABLE IF NOT EXISTS rulehub_plan_calls (
    tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id),
    execution_id text NOT NULL, role text NOT NULL, digest text NOT NULL,
    usage_info jsonb, created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY(tenant_id, execution_id, role)
);

-- 编排时核对过的输出计划，按设计思路、单元版本与链路的摘要保存；内容不变时直接沿用，不修改已保存的计划。
CREATE TABLE IF NOT EXISTS rulehub_output_plans (
    tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id) ON DELETE CASCADE,
    plan_key text NOT NULL, plan jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, plan_key)
);

-- 发行版的结论成品：同一发行版、参数与数据授权只保留一份，对外调用优先读取它，不再每次重新撰写。
-- data_digest 是撰写所依据的加工结果摘要；数据没有变化时只更新 verified_at，不调用模型。
CREATE TABLE IF NOT EXISTS rulehub_release_products (
    tenant_id text NOT NULL REFERENCES rulehub_tenants(tenant_id) ON DELETE CASCADE,
    service_code text NOT NULL, release_version integer NOT NULL,
    product_key text NOT NULL,
    topic_code text NOT NULL, key_id text NOT NULL, request jsonb NOT NULL,
    payload jsonb NOT NULL, data_digest text NOT NULL, degraded text,
    generated_at timestamptz NOT NULL DEFAULT now(),
    verified_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz NOT NULL DEFAULT now(),
    refresh_at timestamptz,
    PRIMARY KEY (tenant_id, service_code, release_version, product_key)
);
CREATE INDEX IF NOT EXISTS rulehub_release_products_used ON rulehub_release_products(last_used_at);
-- purpose 区分调用方提交的任务与平台生成成品的任务，两者由不同的执行进程领取，互不占用。
ALTER TABLE rulehub_agent_jobs ADD COLUMN IF NOT EXISTS purpose text NOT NULL DEFAULT 'call';
-- 同一主题同时只有一个生成成品的任务，发版时其余待生成的参数组合记在这里，任务结束后逐个接续（见 release_products.go）。
ALTER TABLE rulehub_agent_jobs ADD COLUMN IF NOT EXISTS followups jsonb NOT NULL DEFAULT '[]';
