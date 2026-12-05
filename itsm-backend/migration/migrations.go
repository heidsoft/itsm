package migration

// LegacyMigrations documents the pre-unified migration history. These versions
// were superseded by the Ent schema and must never be replayed by active
// migration entry points.
var LegacyMigrations = []Migration{
	{
		Version:     "001_initial_schema",
		Description: "Initial schema created by Ent (handled separately)",
		RollbackSQL: "",
	},
	{
		Version:     "002_add_notification_preferences",
		Description: "Add user notification preferences table",
		RollbackSQL: `DROP TABLE IF EXISTS user_notification_preferences;`,
	},
	{
		Version:     "003_add_audit_indexes",
		Description: "Add indexes for audit log queries",
		RollbackSQL: `DROP INDEX IF EXISTS idx_audit_tenant_created; DROP INDEX IF EXISTS idx_audit_entity;`,
	},
	{
		Version:     "004_add_sla_calendar",
		Description: "Add SLA business hours calendar",
		RollbackSQL: `DROP TABLE IF EXISTS sla_calendar;`,
	},
	{
		Version:     "005_add_external_id_mapping",
		Description: "Add external system ID mapping table",
		RollbackSQL: `DROP TABLE IF EXISTS external_id_mappings;`,
	},
	{
		Version:     "006_add_change_approvals",
		Description: "Add change approvals table for change workflow",
		RollbackSQL: `DROP TABLE IF EXISTS change_approvals;`,
	},
}

// RegisteredMigrations is the single canonical active migration stream used
// by bootstrap, migrate up, and migration status.
var RegisteredMigrations = []Migration{
	{
		Version:     "007_add_change_execution_tables",
		Description: "Add tenant-scoped change execution and rollback tables (irreversible; forward-fix only)",
		RollbackSQL: "",
	},
	{
		Version:     "008_add_initialization_ledger",
		Description: "Add production initialization installation, run, component-attempt, and managed-record ledgers",
		RollbackSQL: "",
	},
	{
		Version:     "009_enable_rls_tenant_isolation",
		Description: "Enable RLS row-level tenant isolation on all tenant-scoped tables",
		RollbackSQL: "",
	},
	{
		Version:     "010_add_ticket_types",
		Description: "Add ticket_types table for structured ticket type definitions with JSON config fields",
		RollbackSQL: "",
	},
	{
		Version:     "011_add_tool_invocation_tenant_id",
		Description: "Add tenant_id column to tool_invocations for cross-tenant IDOR isolation",
		RollbackSQL: "ALTER TABLE tool_invocations DROP COLUMN IF EXISTS tenant_id; DROP INDEX IF EXISTS idx_tool_invocations_tenant;",
	},
	{
		Version:     "012_deduplicate_active_process_bindings",
		Description: "Deduplicate active process bindings by the tenant-scoped routing business key (irreversible; forward-fix only)",
		RollbackSQL: "",
	},
	{
		Version:     "013_enforce_active_process_binding_route_key",
		Description: "Enforce one active process binding for each tenant-scoped routing business key",
		RollbackSQL: "DROP INDEX IF EXISTS uq_process_bindings_active_route_key;",
	},
	{
		Version:     "014_add_change_approval_quorum",
		Description: "Add approval_type and threshold columns to change_approval_chains to support OR/parallel/threshold-N quorum (engine-driven change approvals)",
		RollbackSQL: "ALTER TABLE change_approval_chains DROP COLUMN IF EXISTS approval_type; ALTER TABLE change_approval_chains DROP COLUMN IF EXISTS threshold;",
	},
	{
		Version:     "015_ticket_type_runtime_binding",
		Description: "Persist configured ticket type snapshots and dynamic form data; add runtime bindings",
		RollbackSQL: "",
	},
	{
		Version:     "016_add_ticket_type_permissions",
		Description: "Add tenant-scoped TicketType management permissions and backfill administrative role grants",
		RollbackSQL: "",
	},
	{
		Version:     "017_normalize_service_catalog_status",
		Description: "Normalize service_catalogs.status from legacy 'active'/'inactive' to API contract 'enabled'/'disabled' (fixes /service-catalog showing all services as 已停用)",
		RollbackSQL: "UPDATE service_catalogs SET status = 'active' WHERE status = 'enabled'; UPDATE service_catalogs SET status = 'inactive' WHERE status = 'disabled';",
	},
	{
		Version:     "018_backfill_ci_number",
		Description: "Backfill configuration_items.ci_number (CI-YYYYMM-NNNNNN) for rows created before the natural key was introduced; AI Agent uses ci_number to locate CIs stably",
		RollbackSQL: "",
	},
	{
		Version:     "019_align_rls_tenant_variable",
		Description: "Align legacy RLS policies with the runtime app.current_tenant session variable",
		RollbackSQL: "",
	},
	{
		Version:     "020_add_ai_vector_observability_storage",
		Description: "Create the pgvector and AI observability storage formerly created at application startup",
		RollbackSQL: "",
	},
	{
		Version:     "021_add_workflow_template_catalog",
		Description: "Add tenant-scoped, versioned AI business workflow template catalog",
		RollbackSQL: "DROP TABLE IF EXISTS workflow_templates;",
	},
	{
		// AI Audit accept/reject feedback loop.
		// ai_feedbacks.useful was overloaded: operator thumb on chat answers
		// vs operator accept/reject on AI audit suggestions. The new
		// accepted column is exclusive to item_type='ai_audit' and lets
		// operators flip a previously rejected audit row back to accepted
		// (PATCH /api/v1/ai/audit-logs/:id) without overwriting the
		// original useful verdict on a chat answer.
		Version:     "022_add_ai_feedback_accepted_column",
		Description: "Add nullable accepted column to ai_feedbacks so AI audit accept/reject decisions are first-class (was overloaded onto useful)",
		RollbackSQL: "ALTER TABLE ai_feedbacks DROP COLUMN IF EXISTS accepted;",
	},
	{
		// Skill 元数据持久层（AI-Native 计划批次 C）。新表无存量数据，
		// UNIQUE(tenant_id, code) 无存量冲突负担。运行时注册表仍是内存
		// 单源（Invoke 走内存）；本表负责：内置技能按 checksum 幂等 seed、
		// 租户自定义技能跨重启恢复。
		Version:     "023_add_skill_definitions",
		Description: "Add skill_definitions table for AI skill metadata persistence (builtin idempotent seed + tenant custom skill restore)",
		RollbackSQL: "DROP TABLE IF EXISTS skill_definitions;",
	},
	{
		// V3.0 §10：审批记录必须绑定执行身份。accepted 只记录「批没批」，
		// decided_by / decided_at 记录「谁在何时批的」。此前 PATCH
		// /ai/audit-logs/:id 只 SET accepted 一列，决策者身份完全不落库，
		// 事后审计无法回答「这条采纳是谁做的」。
		Version:     "024_add_ai_feedback_decision_binding",
		Description: "Add decided_by/decided_at columns to ai_feedbacks so accept/reject decisions record who decided and when (V3.0 §10 decision binding)",
		RollbackSQL: "ALTER TABLE ai_feedbacks DROP COLUMN IF EXISTS decided_by; ALTER TABLE ai_feedbacks DROP COLUMN IF EXISTS decided_at;",
	},
	{
		// V3.0 §10「审批记录必须绑定具体操作内容」+「如果审批后操作参数发生变化，
		// 必须重新评估并重新审批」：底账此前只存建议的元数据摘要（摘要长度、
		// 分类、计数），不存操作者实际审批的建议本体——审计无法回答「批的
		// 是哪一份内容」。suggestion_body 存建议本体，suggestion_fingerprint
		// 存该本体的稳定指纹（键序无关的规范化 JSON + SHA-256 截断），
		// 为「内容变化须重新审批」提供可重复计算的判据。
		Version:     "025_add_ai_feedback_suggestion_binding",
		Description: "Add suggestion_body/suggestion_fingerprint columns to ai_feedbacks so decisions bind the reviewed content itself, not only metadata (V3.0 §10 content binding)",
		RollbackSQL: "ALTER TABLE ai_feedbacks DROP COLUMN IF EXISTS suggestion_body; ALTER TABLE ai_feedbacks DROP COLUMN IF EXISTS suggestion_fingerprint;",
	},
}

// PostSchemaMigrations returns a defensive copy of the canonical active stream.
func PostSchemaMigrations() []Migration {
	result := make([]Migration, len(RegisteredMigrations))
	copy(result, RegisteredMigrations)
	return result
}

// GetMigrationSQL returns the SQL for a specific migration
func GetMigrationSQL(version string) string {
	switch version {
	case "002_add_notification_preferences":
		return `
CREATE TABLE IF NOT EXISTS user_notification_preferences (
    id SERIAL PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    tenant_id INTEGER NOT NULL REFERENCES tenant(id) ON DELETE CASCADE,
    notification_type VARCHAR(50) NOT NULL,
    channel VARCHAR(20) NOT NULL DEFAULT 'email',
    enabled BOOLEAN NOT NULL DEFAULT true,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(user_id, notification_type, channel)
);

CREATE INDEX IF NOT EXISTS idx_notification_prefs_user ON user_notification_preferences(user_id);
CREATE INDEX IF NOT EXISTS idx_notification_prefs_tenant ON user_notification_preferences(tenant_id);
`
	case "003_add_audit_indexes":
		return `
CREATE INDEX IF NOT EXISTS idx_audit_tenant_created ON audit_log(tenant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_audit_entity ON audit_log(entity_type, entity_id);
`
	case "004_add_sla_calendar":
		return `
CREATE TABLE IF NOT EXISTS sla_calendar (
    id SERIAL PRIMARY KEY,
    tenant_id INTEGER NOT NULL REFERENCES tenant(id) ON DELETE CASCADE,
    name VARCHAR(100) NOT NULL,
    description TEXT,
    timezone VARCHAR(50) NOT NULL DEFAULT 'UTC',
    working_days VARCHAR(20) NOT NULL DEFAULT '1,2,3,4,5',
    working_hours_start TIME NOT NULL DEFAULT '09:00',
    working_hours_end TIME NOT NULL DEFAULT '18:00',
    holidays JSONB,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_sla_calendar_tenant ON sla_calendar(tenant_id);
`
	case "005_add_external_id_mapping":
		return `
CREATE TABLE IF NOT EXISTS external_id_mappings (
    id SERIAL PRIMARY KEY,
    tenant_id INTEGER NOT NULL REFERENCES tenant(id) ON DELETE CASCADE,
    entity_type VARCHAR(50) NOT NULL,
    entity_id INTEGER NOT NULL,
    external_system VARCHAR(100) NOT NULL,
    external_id VARCHAR(255) NOT NULL,
    metadata JSONB,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(entity_type, entity_id, external_system)
);

CREATE INDEX IF NOT EXISTS idx_ext_mapping_tenant ON external_id_mappings(tenant_id);
CREATE INDEX IF NOT EXISTS idx_ext_mapping_external ON external_id_mappings(external_system, external_id);
`
	case "006_add_change_approvals":
		return `
CREATE TABLE IF NOT EXISTS change_approvals (
    id SERIAL PRIMARY KEY,
    change_id INTEGER NOT NULL REFERENCES changes(id) ON DELETE CASCADE,
    approver_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    status VARCHAR(20) NOT NULL DEFAULT 'pending',
    comment TEXT,
    approved_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_change_approvals_change ON change_approvals(change_id);
CREATE INDEX IF NOT EXISTS idx_change_approvals_approver ON change_approvals(approver_id);
CREATE INDEX IF NOT EXISTS idx_change_approvals_status ON change_approvals(status);
`
	case "020_add_ai_vector_observability_storage":
		return `
CREATE EXTENSION IF NOT EXISTS vector;

CREATE TABLE IF NOT EXISTS vectors (
    id BIGSERIAL PRIMARY KEY,
    tenant_id INT NOT NULL,
    object_type TEXT NOT NULL,
    object_id INT NOT NULL,
    embedding VECTOR(1536) NOT NULL,
    content TEXT,
    source TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (tenant_id, object_type, object_id)
);
CREATE INDEX IF NOT EXISTS vectors_embedding_idx
    ON vectors USING ivfflat (embedding vector_cosine_ops) WITH (lists = 100);

CREATE TABLE IF NOT EXISTS ai_feedbacks (
    id BIGSERIAL PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    tenant_id INT NOT NULL,
    user_id INT NOT NULL,
    request_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    query TEXT,
    item_type TEXT,
    item_id INT,
    useful BOOLEAN NOT NULL,
    score INT,
    notes TEXT
);
CREATE INDEX IF NOT EXISTS ai_feedbacks_tenant_idx ON ai_feedbacks(tenant_id);
CREATE INDEX IF NOT EXISTS ai_feedbacks_created_idx ON ai_feedbacks(created_at);

CREATE TABLE IF NOT EXISTS ai_llm_calls (
    id BIGSERIAL PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    provider TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    tokens INT NOT NULL DEFAULT 0,
    latency_ms INT NOT NULL DEFAULT 0,
    success BOOLEAN NOT NULL DEFAULT TRUE
);
CREATE INDEX IF NOT EXISTS ai_llm_calls_created_idx ON ai_llm_calls(created_at);
`
	case "021_add_workflow_template_catalog":
		return `
CREATE TABLE IF NOT EXISTS workflow_templates (
    id SERIAL PRIMARY KEY,
    key VARCHAR(120) NOT NULL,
    name VARCHAR(200) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    domain VARCHAR(40) NOT NULL DEFAULT 'it',
    form_schema JSONB NOT NULL DEFAULT '{}'::jsonb,
    approval_policy JSONB NOT NULL DEFAULT '{}'::jsonb,
    ontology_bindings JSONB NOT NULL DEFAULT '{}'::jsonb,
    sla_config JSONB NOT NULL DEFAULT '{}'::jsonb,
    bpmn_xml JSONB NOT NULL DEFAULT 'null'::jsonb,
    version VARCHAR(40) NOT NULL DEFAULT '1.0.0',
    status VARCHAR(20) NOT NULL DEFAULT 'draft',
    is_public BOOLEAN NOT NULL DEFAULT FALSE,
    tenant_id INTEGER NOT NULL REFERENCES tenants(id),
    created_by INTEGER NOT NULL REFERENCES users(id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (tenant_id, key, version)
);
CREATE INDEX IF NOT EXISTS idx_workflow_templates_domain ON workflow_templates(tenant_id, domain, status);
CREATE INDEX IF NOT EXISTS idx_workflow_templates_public ON workflow_templates(tenant_id, is_public);
`
	case "007_add_change_execution_tables":
		return `
CREATE TABLE IF NOT EXISTS change_approvals (
    id BIGSERIAL PRIMARY KEY,
    change_id BIGINT NOT NULL REFERENCES changes(id) ON DELETE CASCADE,
    tenant_id BIGINT NOT NULL,
    approver_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    status TEXT NOT NULL DEFAULT 'pending',
    comment TEXT,
    approved_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE change_approvals ADD COLUMN IF NOT EXISTS tenant_id BIGINT NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS change_approval_chains (
    id BIGSERIAL PRIMARY KEY,
    change_id BIGINT NOT NULL REFERENCES changes(id) ON DELETE CASCADE,
    tenant_id BIGINT NOT NULL,
    level INTEGER NOT NULL,
    approver_id BIGINT NOT NULL,
    role TEXT DEFAULT 'approver',
    status TEXT DEFAULT 'pending',
    is_required BOOLEAN DEFAULT true,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS change_risk_assessments (
    id BIGSERIAL PRIMARY KEY,
    change_id BIGINT NOT NULL REFERENCES changes(id) ON DELETE CASCADE,
    tenant_id BIGINT NOT NULL,
    risk_level TEXT NOT NULL DEFAULT 'medium',
    risk_description TEXT,
    impact_analysis TEXT,
    mitigation_measures TEXT,
    contingency_plan TEXT,
    risk_owner TEXT,
    risk_review_date TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS change_rollback_plans (
    id BIGSERIAL PRIMARY KEY,
    change_id BIGINT NOT NULL REFERENCES changes(id) ON DELETE CASCADE,
    tenant_id BIGINT NOT NULL,
    trigger_conditions JSONB,
    rollback_steps JSONB,
    responsible TEXT,
    estimated_time INTEGER,
    communication_plan TEXT,
    test_plan TEXT,
    approval_required BOOLEAN DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS change_rollback_executions (
    id BIGSERIAL PRIMARY KEY,
    change_id BIGINT NOT NULL REFERENCES changes(id) ON DELETE CASCADE,
    tenant_id BIGINT NOT NULL,
    rollback_plan_id BIGINT NOT NULL REFERENCES change_rollback_plans(id) ON DELETE CASCADE,
    trigger_reason TEXT,
    initiated_by BIGINT,
    status TEXT NOT NULL DEFAULT 'initiated',
    start_time TIMESTAMPTZ,
    end_time TIMESTAMPTZ,
    result TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS change_implementation_plans (
    id BIGSERIAL PRIMARY KEY,
    change_id BIGINT NOT NULL REFERENCES changes(id) ON DELETE CASCADE,
    tenant_id BIGINT NOT NULL,
    phase TEXT,
    description TEXT,
    tasks JSONB,
    responsible TEXT,
    start_date TIMESTAMPTZ,
    end_date TIMESTAMPTZ,
    prerequisites JSONB,
    dependencies JSONB,
    success_criteria TEXT,
    status TEXT NOT NULL DEFAULT 'pending',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE change_approval_chains ADD COLUMN IF NOT EXISTS tenant_id BIGINT;
ALTER TABLE change_risk_assessments ADD COLUMN IF NOT EXISTS tenant_id BIGINT;
ALTER TABLE change_rollback_plans ADD COLUMN IF NOT EXISTS tenant_id BIGINT;
ALTER TABLE change_rollback_executions ADD COLUMN IF NOT EXISTS tenant_id BIGINT;
ALTER TABLE change_implementation_plans ADD COLUMN IF NOT EXISTS tenant_id BIGINT;

UPDATE change_approvals ca
SET tenant_id = c.tenant_id
FROM changes c
WHERE ca.change_id = c.id AND (ca.tenant_id IS NULL OR ca.tenant_id = 0);

UPDATE change_approval_chains t SET tenant_id = c.tenant_id
FROM changes c WHERE t.change_id = c.id AND (t.tenant_id IS NULL OR t.tenant_id = 0);
UPDATE change_risk_assessments t SET tenant_id = c.tenant_id
FROM changes c WHERE t.change_id = c.id AND (t.tenant_id IS NULL OR t.tenant_id = 0);
UPDATE change_rollback_plans t SET tenant_id = c.tenant_id
FROM changes c WHERE t.change_id = c.id AND (t.tenant_id IS NULL OR t.tenant_id = 0);
UPDATE change_rollback_executions t SET tenant_id = c.tenant_id
FROM changes c WHERE t.change_id = c.id AND (t.tenant_id IS NULL OR t.tenant_id = 0);
UPDATE change_implementation_plans t SET tenant_id = c.tenant_id
FROM changes c WHERE t.change_id = c.id AND (t.tenant_id IS NULL OR t.tenant_id = 0);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM change_approvals WHERE tenant_id IS NULL OR tenant_id = 0)
       OR EXISTS (SELECT 1 FROM change_approval_chains WHERE tenant_id IS NULL OR tenant_id = 0)
       OR EXISTS (SELECT 1 FROM change_risk_assessments WHERE tenant_id IS NULL OR tenant_id = 0)
       OR EXISTS (SELECT 1 FROM change_rollback_plans WHERE tenant_id IS NULL OR tenant_id = 0)
       OR EXISTS (SELECT 1 FROM change_rollback_executions WHERE tenant_id IS NULL OR tenant_id = 0)
       OR EXISTS (SELECT 1 FROM change_implementation_plans WHERE tenant_id IS NULL OR tenant_id = 0) THEN
        RAISE EXCEPTION 'change execution tables contain rows without a resolvable tenant';
    END IF;
END $$;

ALTER TABLE change_approvals ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE change_approvals ALTER COLUMN tenant_id DROP DEFAULT;
ALTER TABLE change_approval_chains ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE change_approval_chains ALTER COLUMN tenant_id DROP DEFAULT;
ALTER TABLE change_risk_assessments ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE change_risk_assessments ALTER COLUMN tenant_id DROP DEFAULT;
ALTER TABLE change_rollback_plans ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE change_rollback_plans ALTER COLUMN tenant_id DROP DEFAULT;
ALTER TABLE change_rollback_executions ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE change_rollback_executions ALTER COLUMN tenant_id DROP DEFAULT;
ALTER TABLE change_implementation_plans ALTER COLUMN tenant_id SET NOT NULL;
ALTER TABLE change_implementation_plans ALTER COLUMN tenant_id DROP DEFAULT;

CREATE INDEX IF NOT EXISTS idx_change_approvals_tenant_id ON change_approvals(tenant_id);
CREATE INDEX IF NOT EXISTS idx_change_approval_chains_change_id ON change_approval_chains(change_id);
CREATE INDEX IF NOT EXISTS idx_change_approval_chains_tenant_id ON change_approval_chains(tenant_id);
CREATE INDEX IF NOT EXISTS idx_change_risk_assessments_change_id ON change_risk_assessments(change_id);
CREATE INDEX IF NOT EXISTS idx_change_risk_assessments_tenant_id ON change_risk_assessments(tenant_id);
CREATE INDEX IF NOT EXISTS idx_change_rollback_plans_change_id ON change_rollback_plans(change_id);
CREATE INDEX IF NOT EXISTS idx_change_rollback_plans_tenant_id ON change_rollback_plans(tenant_id);
CREATE INDEX IF NOT EXISTS idx_change_rollback_executions_change_id ON change_rollback_executions(change_id);
CREATE INDEX IF NOT EXISTS idx_change_rollback_executions_tenant_id ON change_rollback_executions(tenant_id);
CREATE INDEX IF NOT EXISTS idx_change_rollback_executions_plan_id ON change_rollback_executions(rollback_plan_id);
CREATE INDEX IF NOT EXISTS idx_change_implementation_plans_change_id ON change_implementation_plans(change_id);
CREATE INDEX IF NOT EXISTS idx_change_implementation_plans_tenant_id ON change_implementation_plans(tenant_id);
`
	case "008_add_initialization_ledger":
		return `
CREATE TABLE IF NOT EXISTS initialization_installations (
    id BIGSERIAL PRIMARY KEY,
    scope_type VARCHAR(16) NOT NULL CHECK (scope_type IN ('platform', 'tenant')),
    scope_id BIGINT NOT NULL,
    component VARCHAR(100) NOT NULL,
    installed_version VARCHAR(64) NOT NULL DEFAULT '',
    source_checksum VARCHAR(128) NOT NULL DEFAULT '',
    status VARCHAR(24) NOT NULL CHECK (status IN ('pending', 'running', 'succeeded', 'failed', 'rolling_back')),
    fencing_token BIGINT NOT NULL DEFAULT 0,
    lease_owner VARCHAR(255) NOT NULL DEFAULT '',
    heartbeat_at TIMESTAMPTZ,
    lease_expires_at TIMESTAMPTZ,
    last_run_id BIGINT,
    error_code VARCHAR(100) NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    result_summary JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(scope_type, scope_id, component)
);

CREATE TABLE IF NOT EXISTS initialization_runs (
    id BIGSERIAL PRIMARY KEY,
    scope_type VARCHAR(16) NOT NULL CHECK (scope_type IN ('platform', 'tenant', 'batch')),
    scope_id BIGINT NOT NULL,
    target_version VARCHAR(64) NOT NULL,
    release_version VARCHAR(64) NOT NULL,
    requested_by VARCHAR(255) NOT NULL,
    executor_id VARCHAR(255) NOT NULL,
    status VARCHAR(24) NOT NULL CHECK (status IN ('pending', 'running', 'succeeded', 'failed', 'partial')),
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    completed_at TIMESTAMPTZ,
    result_summary JSONB NOT NULL DEFAULT '{}'::jsonb,
    error_message TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS initialization_component_attempts (
    id BIGSERIAL PRIMARY KEY,
    run_id BIGINT NOT NULL REFERENCES initialization_runs(id) ON DELETE CASCADE,
    scope_type VARCHAR(16) NOT NULL,
    scope_id BIGINT NOT NULL,
    component VARCHAR(100) NOT NULL,
    attempt INTEGER NOT NULL,
    from_version VARCHAR(64) NOT NULL DEFAULT '',
    target_version VARCHAR(64) NOT NULL,
    source_checksum VARCHAR(128) NOT NULL,
    fencing_token BIGINT NOT NULL,
    status VARCHAR(24) NOT NULL CHECK (status IN ('pending', 'running', 'succeeded', 'failed', 'rolling_back')),
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    completed_at TIMESTAMPTZ,
    error_code VARCHAR(100) NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    result_summary JSONB NOT NULL DEFAULT '{}'::jsonb,
    rollback_metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(run_id, component, attempt)
);

CREATE TABLE IF NOT EXISTS initialization_managed_records (
    id BIGSERIAL PRIMARY KEY,
    scope_type VARCHAR(16) NOT NULL,
    scope_id BIGINT NOT NULL,
    component VARCHAR(100) NOT NULL,
    source_key VARCHAR(255) NOT NULL,
    source_version VARCHAR(64) NOT NULL,
    manifest_checksum VARCHAR(128) NOT NULL,
    ownership_mode VARCHAR(24) NOT NULL DEFAULT 'managed',
    managed_fields JSONB NOT NULL DEFAULT '[]'::jsonb,
    last_applied_values JSONB NOT NULL DEFAULT '{}'::jsonb,
    local_modified_at TIMESTAMPTZ,
    deprecated BOOLEAN NOT NULL DEFAULT false,
    stable_key_aliases JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(scope_type, scope_id, component, source_key)
);

CREATE INDEX IF NOT EXISTS idx_init_installations_status_lease
    ON initialization_installations(status, lease_expires_at);
CREATE INDEX IF NOT EXISTS idx_init_runs_scope_started
    ON initialization_runs(scope_type, scope_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_init_attempts_run_component
    ON initialization_component_attempts(run_id, component, attempt);
CREATE INDEX IF NOT EXISTS idx_init_managed_scope_component
    ON initialization_managed_records(scope_type, scope_id, component);
`
	case "009_enable_rls_tenant_isolation":
		return `
-- Enable RLS on all tenant-scoped tables
-- Policy: users can only see rows where tenant_id matches current_setting('app.current_tenant_id')

-- Helper function to get current tenant_id safely
CREATE OR REPLACE FUNCTION get_current_tenant_id() RETURNS INTEGER AS $$
BEGIN
    RETURN NULLIF(current_setting('app.current_tenant_id', true)::INTEGER, 0);
END;
$$ LANGUAGE plpgsql STABLE;

-- Teams
ALTER TABLE teams ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_teams ON teams;
CREATE POLICY tenant_isolation_teams ON teams
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- Roles
ALTER TABLE roles ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_roles ON roles;
CREATE POLICY tenant_isolation_roles ON roles
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- Users
ALTER TABLE users ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_users ON users;
CREATE POLICY tenant_isolation_users ON users
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- SLA Policies
ALTER TABLE sla_policies ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_sla_policies ON sla_policies;
CREATE POLICY tenant_isolation_sla_policies ON sla_policies
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- Service Catalogs
ALTER TABLE service_catalogs ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_service_catalogs ON service_catalogs;
CREATE POLICY tenant_isolation_service_catalogs ON service_catalogs
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- CI Types
ALTER TABLE ci_types ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_ci_types ON ci_types;
CREATE POLICY tenant_isolation_ci_types ON ci_types
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- Standard Changes
ALTER TABLE standard_changes ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_standard_changes ON standard_changes;
CREATE POLICY tenant_isolation_standard_changes ON standard_changes
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- Known Errors
ALTER TABLE known_errors ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_known_errors ON known_errors;
CREATE POLICY tenant_isolation_known_errors ON known_errors
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- SLA Alert Rules
ALTER TABLE sla_alert_rules ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_sla_alert_rules ON sla_alert_rules;
CREATE POLICY tenant_isolation_sla_alert_rules ON sla_alert_rules
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- Tags
ALTER TABLE tags ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_tags ON tags;
CREATE POLICY tenant_isolation_tags ON tags
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- Departments
ALTER TABLE departments ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_departments ON departments;
CREATE POLICY tenant_isolation_departments ON departments
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- Ticket Categories
ALTER TABLE ticket_categories ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_ticket_categories ON ticket_categories;
CREATE POLICY tenant_isolation_ticket_categories ON ticket_categories
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- Process Bindings
ALTER TABLE process_bindings ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_process_bindings ON process_bindings;
CREATE POLICY tenant_isolation_process_bindings ON process_bindings
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- Process Definitions
ALTER TABLE process_definitions ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_process_definitions ON process_definitions;
CREATE POLICY tenant_isolation_process_definitions ON process_definitions
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- Process Deployments
ALTER TABLE process_deployments ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_process_deployments ON process_deployments;
CREATE POLICY tenant_isolation_process_deployments ON process_deployments
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- Approval Workflows
ALTER TABLE approval_workflows ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_approval_workflows ON approval_workflows;
CREATE POLICY tenant_isolation_approval_workflows ON approval_workflows
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- Ticket Views
ALTER TABLE ticket_views ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_ticket_views ON ticket_views;
CREATE POLICY tenant_isolation_ticket_views ON ticket_views
    USING (tenant_id = get_current_tenant_id())
    WITH CHECK (tenant_id = get_current_tenant_id());

-- Force role to bypass RLS for system operations (e.g., itsm-backend service account)
-- The itsm_backend_role is the service account used by the application
-- Uncomment if you need a superuser role to bypass RLS:
-- ALTER TABLE teams FORCE ROW LEVEL SECURITY;
-- ALTER TABLE roles FORCE ROW LEVEL SECURITY;
-- etc. for other tables

COMMENT ON FUNCTION get_current_tenant_id() IS
    'Returns the current tenant ID from session settings, used by RLS policies for tenant isolation';
`
	case "019_align_rls_tenant_variable":
		return `
-- Migration 009 policies call this helper, while the production RLS driver
-- injects app.current_tenant. Keep the existing policies and forward-fix the
-- helper so already deployed databases retain an immutable migration history.
CREATE OR REPLACE FUNCTION get_current_tenant_id() RETURNS INTEGER AS $$
BEGIN
    RETURN NULLIF(current_setting('app.current_tenant', true), '')::INTEGER;
EXCEPTION
    WHEN invalid_text_representation THEN
        RETURN NULL;
END;
$$ LANGUAGE plpgsql STABLE;

COMMENT ON FUNCTION get_current_tenant_id() IS
    'Returns app.current_tenant for tenant RLS; missing/invalid context fails closed';
`
	case "010_add_ticket_types":
		return `
CREATE TABLE IF NOT EXISTS ticket_types (
    id BIGSERIAL PRIMARY KEY,
    code VARCHAR(50) NOT NULL,
    name VARCHAR(100) NOT NULL,
    description TEXT,
    icon VARCHAR(50),
    color VARCHAR(20),
    status VARCHAR(20) NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'inactive', 'archived')),
    custom_fields JSONB DEFAULT '{}',
    approval_enabled BOOLEAN NOT NULL DEFAULT false,
    approval_workflow_id BIGINT,
    approval_chain JSONB DEFAULT '[]',
    sla_enabled BOOLEAN NOT NULL DEFAULT false,
    default_sla_id BIGINT,
    auto_assign_enabled BOOLEAN NOT NULL DEFAULT false,
    assignment_rules JSONB DEFAULT '[]',
    notification_config JSONB DEFAULT '{}',
    permission_config JSONB DEFAULT '{}',
    created_by BIGINT NOT NULL REFERENCES users(id),
    tenant_id BIGINT NOT NULL REFERENCES tenant(id) ON DELETE CASCADE,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_by BIGINT REFERENCES users(id),
    usage_count INTEGER NOT NULL DEFAULT 0,
    UNIQUE(code, tenant_id)
);

CREATE INDEX IF NOT EXISTS idx_ticket_types_tenant ON ticket_types(tenant_id);
CREATE INDEX IF NOT EXISTS idx_ticket_types_code ON ticket_types(code);
CREATE INDEX IF NOT EXISTS idx_ticket_types_status ON ticket_types(status);
`
	case "011_add_tool_invocation_tenant_id":
		return `
-- P0-1: Add tenant_id to tool_invocations for IDOR protection
-- Step 1: Add column with temporary default so existing rows are backfilled
ALTER TABLE tool_invocations ADD COLUMN IF NOT EXISTS tenant_id BIGINT NOT NULL DEFAULT 0;

-- Step 2: Backfill from conversations table where possible
UPDATE tool_invocations ti
SET tenant_id = c.tenant_id
FROM conversations c
WHERE ti.conversation_id = c.id
  AND ti.tenant_id = 0
  AND c.tenant_id IS NOT NULL AND c.tenant_id > 0;

-- Step 3: Index for efficient tenant-scoped queries
CREATE INDEX IF NOT EXISTS idx_tool_invocations_tenant ON tool_invocations(tenant_id);

-- NOTE: rows with tenant_id = 0 are orphan records (conversation_id=0 or conversation
-- without a valid tenant). They will only be accessible via system-bypass queries.
`
	case "012_deduplicate_active_process_bindings":
		return `
-- Keep the most operationally relevant active binding for each route. The
-- deleted rows are duplicate routing configuration, not workflow instances.
WITH ranked AS (
    SELECT id,
           ROW_NUMBER() OVER (
               PARTITION BY tenant_id,
                            business_type,
                            COALESCE(business_sub_type, ''),
                            department_id,
                            team_id,
                            scenario,
                            category
               ORDER BY is_default DESC,
                        priority DESC,
                        process_version DESC,
                        updated_at DESC,
                        id DESC
           ) AS route_rank
    FROM process_bindings
    WHERE is_active = TRUE
)
DELETE FROM process_bindings target
USING ranked duplicate
WHERE target.id = duplicate.id
  AND duplicate.route_rank > 1;
`
	case "013_enforce_active_process_binding_route_key":
		return `
CREATE UNIQUE INDEX uq_process_bindings_active_route_key
ON process_bindings (
    tenant_id,
    business_type,
    COALESCE(business_sub_type, ''),
    department_id,
    team_id,
    scenario,
    category
)
WHERE is_active = TRUE;
`
	case "014_add_change_approval_quorum":
		return `
ALTER TABLE change_approval_chains
  ADD COLUMN IF NOT EXISTS approval_type TEXT NOT NULL DEFAULT 'serial',
  ADD COLUMN IF NOT EXISTS threshold INTEGER NOT NULL DEFAULT 1;
`
	case "015_ticket_type_runtime_binding":
		return `
ALTER TABLE tickets ADD COLUMN IF NOT EXISTS ticket_type_id BIGINT REFERENCES ticket_types(id) ON DELETE RESTRICT;
ALTER TABLE tickets ADD COLUMN IF NOT EXISTS ticket_type_code_snapshot VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE tickets ADD COLUMN IF NOT EXISTS ticket_type_name_snapshot VARCHAR(128) NOT NULL DEFAULT '';
ALTER TABLE tickets ADD COLUMN IF NOT EXISTS form_fields JSONB NOT NULL DEFAULT '{}'::jsonb;
CREATE INDEX IF NOT EXISTS idx_tickets_tenant_ticket_type ON tickets(tenant_id, ticket_type_id);

ALTER TABLE ticket_types ADD COLUMN IF NOT EXISTS category_id BIGINT REFERENCES ticket_categories(id) ON DELETE RESTRICT;
ALTER TABLE ticket_types ADD COLUMN IF NOT EXISTS default_priority VARCHAR(20) NOT NULL DEFAULT 'medium';
ALTER TABLE ticket_types ADD COLUMN IF NOT EXISTS sort_order INTEGER NOT NULL DEFAULT 0;
ALTER TABLE ticket_types ADD COLUMN IF NOT EXISTS workflow_definition_key VARCHAR(128) NOT NULL DEFAULT '';
ALTER TABLE ticket_types ADD COLUMN IF NOT EXISTS assignment_rule_id BIGINT REFERENCES ticket_assignment_rules(id) ON DELETE RESTRICT;
ALTER TABLE ticket_types ADD COLUMN IF NOT EXISTS archived_at TIMESTAMPTZ;
ALTER TABLE ticket_types ADD COLUMN IF NOT EXISTS archived_by BIGINT;
CREATE INDEX IF NOT EXISTS idx_ticket_types_tenant_sort ON ticket_types(tenant_id, sort_order);

-- 修复历史脏数据：旧 seeder 误将 custom_fields 写成 JSON 数组 '[]'，
-- 但 ent schema 定义为 object(map[string]interface{})，会导致查询列表时 unmarshal 失败 500。
UPDATE ticket_types SET custom_fields = '{}'::jsonb WHERE jsonb_typeof(custom_fields) = 'array';
`
	case "016_add_ticket_type_permissions":
		return `
INSERT INTO permissions (code, name, description, resource, action, tenant_id, created_at, updated_at)
SELECT permission.code, permission.name, permission.description, 'ticket_type', permission.action, tenant.id, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
FROM tenants tenant
CROSS JOIN (VALUES
  ('ticket_type:manage', '管理工单类型', '创建、编辑、启停、克隆和恢复工单类型', 'manage'),
  ('ticket_type:install_preset', '安装工单类型预设', '从预设库安装工单类型', 'install_preset'),
  ('ticket_type:archive', '归档工单类型', '归档租户工单类型', 'archive')
) AS permission(code, name, description, action)
WHERE NOT EXISTS (
  SELECT 1 FROM permissions existing
  WHERE existing.tenant_id = tenant.id AND existing.code = permission.code
);

INSERT INTO role_permissions (role_id, permission_id, tenant_id)
SELECT role.id, permission.id, role.tenant_id
FROM roles role
JOIN permissions permission ON permission.tenant_id = role.tenant_id
WHERE role.code IN ('sysadmin', 'it_director', 'ops_director', 'ops_manager', 'sd_manager', 'service_catalog_admin')
  AND permission.code IN ('ticket_type:manage', 'ticket_type:install_preset', 'ticket_type:archive')
  AND NOT EXISTS (
    SELECT 1 FROM role_permissions existing
    WHERE existing.role_id = role.id AND existing.permission_id = permission.id AND existing.tenant_id = role.tenant_id
  );
`
	case "017_normalize_service_catalog_status":
		return `
-- 修复服务目录状态词汇不一致：
-- 背景：ent schema 默认写入 'active'，后端 API 契约及前端 service-catalog-api.ts
-- 都使用 'enabled'/'disabled'。结果所有服务被前端显示为“已停用”（retired），
-- 因为 toFrontendStatus 只识别 'enabled'。
-- 修复：把所有 'active' → 'enabled'，'inactive' → 'disabled'。
-- 1）active -> enabled
UPDATE service_catalogs SET status = 'enabled' WHERE status = 'active';
-- 2）inactive -> disabled
UPDATE service_catalogs SET status = 'disabled' WHERE status = 'inactive';
-- 3）保持 is_active 与 status 一致：
--    enabled/active => is_active=true；disabled/inactive => is_active=false。
UPDATE service_catalogs SET is_active = (status = 'enabled');
`
	case "018_backfill_ci_number":
		return `
-- 回填 configuration_items.ci_number（P0-3 CMDB AI-Native 自然键）：
-- 既有 CI 无业务编号，Agent 只能靠自增 id 定位。按 created_at 年月 + 行号发号：
-- 格式 CI-YYYYMM-NNNNNN，与运行时发号器（generateCINumber）保持一致。
-- 幂等：仅处理 ci_number IS NULL 的行；唯一索引在 ent auto migration 中创建，
-- NULL 互不冲突，回填前不会撞唯一约束。若候选号与已有编号冲突（理论上仅当
-- 历史数据里已有同格式手工编号），整体回退到带随机后缀的分支兜底。
WITH backfill AS (
  SELECT id,
         'CI-' || to_char(created_at, 'YYYYMM') || '-' || lpad((row_number() OVER (PARTITION BY to_char(created_at, 'YYYYMM') ORDER BY id))::text, 6, '0') AS candidate
  FROM configuration_items
  WHERE ci_number IS NULL
), conflicts AS (
  SELECT b.id
  FROM backfill b
  JOIN configuration_items c ON c.ci_number = b.candidate AND c.id != b.id
)
UPDATE configuration_items ci
SET ci_number = CASE
      WHEN EXISTS (SELECT 1 FROM conflicts f WHERE f.id = b.id)
        THEN 'CI-' || to_char(ci.created_at, 'YYYYMM') || '-' || substr(md5(random()::text || ci.id::text), 1, 6)
      ELSE b.candidate
    END
FROM backfill b
WHERE ci.id = b.id;
`
	case "022_add_ai_feedback_accepted_column":
		return `
ALTER TABLE ai_feedbacks ADD COLUMN IF NOT EXISTS accepted BOOLEAN;
CREATE INDEX IF NOT EXISTS ai_feedbacks_accepted_idx
    ON ai_feedbacks (tenant_id, item_type, accepted)
    WHERE accepted IS NOT NULL;
`
	case "023_add_skill_definitions":
		return `
CREATE TABLE IF NOT EXISTS skill_definitions (
    id BIGSERIAL PRIMARY KEY,
    code VARCHAR(100) NOT NULL,
    version VARCHAR(20) NOT NULL,
    title VARCHAR(200) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    category VARCHAR(50) NOT NULL DEFAULT '',
    tags JSONB NOT NULL DEFAULT '[]'::jsonb,
    capabilities JSONB NOT NULL DEFAULT '[]'::jsonb,
    required_permissions JSONB NOT NULL DEFAULT '[]'::jsonb,
    input_schema JSONB NOT NULL DEFAULT '{}'::jsonb,
    output_schema JSONB NOT NULL DEFAULT '{}'::jsonb,
    executor JSONB NOT NULL DEFAULT '{}'::jsonb,
    provider VARCHAR(100) NOT NULL DEFAULT '',
    author VARCHAR(100) NOT NULL DEFAULT '',
    checksum VARCHAR(80) NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    tenant_id BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (tenant_id, code)
);
CREATE INDEX IF NOT EXISTS idx_skill_definitions_tenant ON skill_definitions(tenant_id);
CREATE INDEX IF NOT EXISTS idx_skill_definitions_checksum ON skill_definitions(checksum);
`
	case "024_add_ai_feedback_decision_binding":
		return `
ALTER TABLE ai_feedbacks ADD COLUMN IF NOT EXISTS decided_by INT;
ALTER TABLE ai_feedbacks ADD COLUMN IF NOT EXISTS decided_at TIMESTAMPTZ;
`
	case "025_add_ai_feedback_suggestion_binding":
		return `
ALTER TABLE ai_feedbacks ADD COLUMN IF NOT EXISTS suggestion_body TEXT;
ALTER TABLE ai_feedbacks ADD COLUMN IF NOT EXISTS suggestion_fingerprint VARCHAR(64);
`
	default:
		return ""
	}
}
