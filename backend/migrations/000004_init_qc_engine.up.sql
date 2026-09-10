-- 迁移: 000004_init_qc_engine
-- 依据: 02 §5；修订: 15 §3.5/§4.1、21 §二.2
-- 目标: PostgreSQL 15
--
-- 范围（质控引擎模块 15 表，02 §5.1-§5.15）:
--   qc_rule_versions / qc_rule_group_versions / qc_rule_group_rules /
--   qc_template_versions / qc_template_asset_bindings / qc_template_rules /
--   qc_snapshots / qc_context_snapshots / qc_runs / qc_summaries / qc_issues /
--   qc_export_profile_versions / qc_export_jobs / dictionaries / dictionary_entries
--
-- 关键决策与规范:
--   1. 平台级对象唯一约束使用 PG15 的 `UNIQUE NULLS NOT DISTINCT`
--      （tenant_id IS NULL 的平台规则/组/模板/导出配置/字典同样参与去重，15 §4.1）:
--      qc_rule_versions / qc_rule_group_versions / qc_template_versions /
--      qc_export_profile_versions / dictionaries。
--   2. qc_issues 保持**非分区热表**（15 §3.5 / D-3）：被 remediation_items FK 引用，
--      分区化会破坏 FK 与唯一约束；终态行由 archive 作业归档到 qc_issues_arch_YYYYMM。
--      本迁移不含任何分区 DDL，也不含"按季度分区"注释。
--   3. qc_rule_versions / qc_rule_group_versions / qc_template_versions 三表纳入
--      21 §二.2/§六 生命周期字段: needs_verify / field_check_report / updated_by /
--      deprecated_at / deprecated_by / last_verified_at；状态注释统一
--      draft, published, deprecated（review 不落表，由 19 权限流程承担）。
--   4. qc_context_snapshots.plugin_versions 标注「已弃用（无插件体系）」，
--      仅保留列以兼容旧数据（26 §七 ①）。
--   5. 前置依赖（由 000001/000003 建立，本迁移不重复创建）:
--      tenants, org_units, capture_batches（000001）；org_institution_profiles（000003）。
--   6. 本迁移不写种子数据、不建 RLS 策略、不建分区（RLS 见 15 §4.2 对应迁移）。
--      object_change_logs（11 §4.2）不属于本迁移，归 000006。
--
-- 说明: 索引一律 CREATE INDEX IF NOT EXISTS；表一律 CREATE TABLE IF NOT EXISTS。

-- ============================================================================
-- 5.1 qc_rule_versions（质控规则版本）
-- ============================================================================
CREATE TABLE IF NOT EXISTS qc_rule_versions (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT REFERENCES tenants(id) ON DELETE CASCADE, -- NULL 表示平台规则
    rule_code VARCHAR(100) NOT NULL,
    rule_name VARCHAR(200) NOT NULL,
    version VARCHAR(50) NOT NULL,
    rule_type VARCHAR(50) NOT NULL,
    -- required, is_empty, eq, ne, range, regex, enum, not_in,
    -- compare, contains, conditional, date_check, custom_sql
    target_field_code VARCHAR(100),
    rule_config JSONB NOT NULL, -- 规则参数
    error_message_template VARCHAR(500),
    severity VARCHAR(20) NOT NULL DEFAULT 'error', -- error, warning, info
    category VARCHAR(50), -- completeness, accuracy, consistency, timeliness
    score_deduction DECIMAL(5,2) DEFAULT 0,
    remediation_strategy VARCHAR(50), -- ignore, manual_review, auto_fix, fill_candidate
    status VARCHAR(20) NOT NULL DEFAULT 'draft',
    -- draft, published, deprecated（review 不落表，见 21 §2.2/19 号权限流程）
    published_at TIMESTAMPTZ,
    published_by VARCHAR(150),
    deprecated_at TIMESTAMPTZ,                     -- 停用时间（21 生命周期）
    deprecated_by VARCHAR(150),                    -- 停用人（21 生命周期）
    last_verified_at TIMESTAMPTZ,                  -- 最近一次复核通过时间（12 §5.3.3 recheck 清位）
    needs_verify BOOLEAN NOT NULL DEFAULT FALSE,   -- 导入/字段核验未通过标记（12 §5.5 / 21 §2.2）
    field_check_report JSONB,                      -- 字段核验报告 {asset_code: [{field,status,reason,suggestion}]}（12 §5.5）
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_by VARCHAR(150),                       -- 更新人用户名（21 §2.2 补齐 01 标准字段）

    UNIQUE NULLS NOT DISTINCT (tenant_id, rule_code, version)  -- 平台规则(tenant_id=NULL)也参与去重（15 §4.1）
);

CREATE INDEX IF NOT EXISTS idx_qrv_tenant ON qc_rule_versions(tenant_id);
CREATE INDEX IF NOT EXISTS idx_qrv_code ON qc_rule_versions(rule_code);
CREATE INDEX IF NOT EXISTS idx_qrv_status ON qc_rule_versions(status);

-- ============================================================================
-- 5.2 qc_rule_group_versions（规则组版本）
-- ============================================================================
CREATE TABLE IF NOT EXISTS qc_rule_group_versions (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT REFERENCES tenants(id) ON DELETE CASCADE,
    group_code VARCHAR(100) NOT NULL,
    group_name VARCHAR(200) NOT NULL,
    version VARCHAR(50) NOT NULL,
    logic_operator VARCHAR(10) NOT NULL DEFAULT 'AND', -- AND, OR
    group_score_deduction DECIMAL(5,2) DEFAULT 0,
    status VARCHAR(20) NOT NULL DEFAULT 'draft',
    -- draft, published, deprecated（review 不落表，见 21 §2.2/19 号权限流程）
    published_at TIMESTAMPTZ,
    published_by VARCHAR(150),
    deprecated_at TIMESTAMPTZ,                     -- 停用时间（21 生命周期）
    deprecated_by VARCHAR(150),                    -- 停用人（21 生命周期）
    last_verified_at TIMESTAMPTZ,                  -- 最近一次复核通过时间（12 §5.3.3 recheck 清位）
    needs_verify BOOLEAN NOT NULL DEFAULT FALSE,   -- 导入/字段核验未通过标记（12 §5.5 / 21 §2.2）
    field_check_report JSONB,                      -- 字段核验报告 {asset_code: [{field,status,reason,suggestion}]}（12 §5.5）
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_by VARCHAR(150),                       -- 更新人用户名（21 §2.2 补齐 01 标准字段）

    UNIQUE NULLS NOT DISTINCT (tenant_id, group_code, version)  -- 平台规则组(tenant_id=NULL)也参与去重（15 §4.1）
);

CREATE INDEX IF NOT EXISTS idx_qrgv_tenant ON qc_rule_group_versions(tenant_id);
CREATE INDEX IF NOT EXISTS idx_qrgv_code ON qc_rule_group_versions(group_code);

-- ============================================================================
-- 5.3 qc_rule_group_rules（规则组成员）
-- ============================================================================
-- 删除策略：组/规则引用均 ON DELETE CASCADE（成员随组/规则版本删除级联清除）；
-- 组内成员删除策略见实现，避免与 qc_template_rules 不一致（13 P2-3）
CREATE TABLE IF NOT EXISTS qc_rule_group_rules (
    id BIGSERIAL PRIMARY KEY,
    rule_group_version_id BIGINT NOT NULL REFERENCES qc_rule_group_versions(id) ON DELETE CASCADE,
    rule_version_id BIGINT NOT NULL REFERENCES qc_rule_versions(id) ON DELETE CASCADE,
    rule_order INT DEFAULT 0,
    is_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(rule_group_version_id, rule_version_id)
);

CREATE INDEX IF NOT EXISTS idx_qrgr_group ON qc_rule_group_rules(rule_group_version_id);
CREATE INDEX IF NOT EXISTS idx_qrgr_rule ON qc_rule_group_rules(rule_version_id);

-- ============================================================================
-- 5.4 qc_template_versions（质控模板版本）
-- ============================================================================
CREATE TABLE IF NOT EXISTS qc_template_versions (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT REFERENCES tenants(id) ON DELETE CASCADE,
    template_code VARCHAR(100) NOT NULL,
    template_name VARCHAR(200) NOT NULL,
    version VARCHAR(50) NOT NULL,
    category VARCHAR(50),
    description TEXT,
    status VARCHAR(20) NOT NULL DEFAULT 'draft',
    -- draft, published, deprecated（review 不落表，见 21 §2.2/19 号权限流程）
    published_at TIMESTAMPTZ,
    published_by VARCHAR(150),
    deprecated_at TIMESTAMPTZ,                     -- 停用时间（21 生命周期）
    deprecated_by VARCHAR(150),                    -- 停用人（21 生命周期）
    last_verified_at TIMESTAMPTZ,                  -- 最近一次复核通过时间（12 §5.3.3 recheck 清位）
    needs_verify BOOLEAN NOT NULL DEFAULT FALSE,   -- 导入/字段核验未通过标记（12 §5.5 / 21 §2.2）
    field_check_report JSONB,                      -- 字段核验报告 {asset_code: [{field,status,reason,suggestion}]}（12 §5.5）
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_by VARCHAR(150),                       -- 更新人用户名（21 §2.2 补齐 01 标准字段）

    UNIQUE NULLS NOT DISTINCT (tenant_id, template_code, version)  -- 平台模板(tenant_id=NULL)也参与去重（15 §4.1）
);

CREATE INDEX IF NOT EXISTS idx_qtv_tenant ON qc_template_versions(tenant_id);
CREATE INDEX IF NOT EXISTS idx_qtv_code ON qc_template_versions(template_code);
CREATE INDEX IF NOT EXISTS idx_qtv_status ON qc_template_versions(status);

-- ============================================================================
-- 5.5 qc_template_asset_bindings（模板资产绑定）
-- ============================================================================
CREATE TABLE IF NOT EXISTS qc_template_asset_bindings (
    id BIGSERIAL PRIMARY KEY,
    template_version_id BIGINT NOT NULL REFERENCES qc_template_versions(id) ON DELETE CASCADE,
    asset_code VARCHAR(100) NOT NULL,
    asset_alias VARCHAR(100) NOT NULL, -- SQL 中使用的别名
    required_for_run BOOLEAN NOT NULL DEFAULT TRUE,
    join_conditions JSONB, -- [{left_field, right_field, operator}]
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(template_version_id, asset_alias)
);

CREATE INDEX IF NOT EXISTS idx_qtab_template ON qc_template_asset_bindings(template_version_id);
CREATE INDEX IF NOT EXISTS idx_qtab_asset ON qc_template_asset_bindings(asset_code);

-- ============================================================================
-- 5.6 qc_template_rules（模板规则关联）
-- ============================================================================
-- 删除策略：template_version_id 为 CASCADE；rule/rule_group 引用无 ON DELETE（默认 RESTRICT，防误删被模板引用的规则）；
-- 模板成员删除策略见实现，避免与 qc_rule_group_rules 不一致（13 P2-3）
CREATE TABLE IF NOT EXISTS qc_template_rules (
    id BIGSERIAL PRIMARY KEY,
    template_version_id BIGINT NOT NULL REFERENCES qc_template_versions(id) ON DELETE CASCADE,
    rule_version_id BIGINT REFERENCES qc_rule_versions(id),
    rule_group_version_id BIGINT REFERENCES qc_rule_group_versions(id),
    rule_order INT DEFAULT 0,
    is_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CHECK (
        (rule_version_id IS NOT NULL AND rule_group_version_id IS NULL) OR
        (rule_version_id IS NULL AND rule_group_version_id IS NOT NULL)
    )
);

CREATE INDEX IF NOT EXISTS idx_qtr_template ON qc_template_rules(template_version_id);
CREATE INDEX IF NOT EXISTS idx_qtr_rule ON qc_template_rules(rule_version_id);
CREATE INDEX IF NOT EXISTS idx_qtr_group ON qc_template_rules(rule_group_version_id);

-- ============================================================================
-- 5.7 qc_snapshots（质控快照）
-- ============================================================================
CREATE TABLE IF NOT EXISTS qc_snapshots (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    capture_batch_id BIGINT NOT NULL REFERENCES capture_batches(id),
    template_version_id BIGINT NOT NULL REFERENCES qc_template_versions(id),
    snapshot_no VARCHAR(100) NOT NULL,
    asset_manifests JSONB NOT NULL,
    -- [{asset_code, table_name, row_count, content_hash, primary_keys_sample}]
    storage_uri VARCHAR(500), -- 对象存储中的完整快照
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, snapshot_no)
);

CREATE INDEX IF NOT EXISTS idx_qcs_tenant ON qc_snapshots(tenant_id);
CREATE INDEX IF NOT EXISTS idx_qcs_capture_batch ON qc_snapshots(capture_batch_id);
CREATE INDEX IF NOT EXISTS idx_qcs_template ON qc_snapshots(template_version_id);

-- ============================================================================
-- 5.8 qc_context_snapshots（质控上下文快照）
-- ============================================================================
CREATE TABLE IF NOT EXISTS qc_context_snapshots (
    id BIGSERIAL PRIMARY KEY,
    qc_snapshot_id BIGINT NOT NULL REFERENCES qc_snapshots(id) ON DELETE CASCADE,
    institution_profile_version_id BIGINT REFERENCES org_institution_profiles(id),
    dict_versions JSONB, -- {dict_code: version}
    plugin_versions JSONB, -- 已弃用（无插件体系），仅兼容旧数据（26 §七 ①）
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_qcs_snapshot ON qc_context_snapshots(qc_snapshot_id);

-- ============================================================================
-- 5.9 qc_runs（质控运行）
-- ============================================================================
CREATE TABLE IF NOT EXISTS qc_runs (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    org_unit_id BIGINT REFERENCES org_units(id),
    qc_snapshot_id BIGINT NOT NULL REFERENCES qc_snapshots(id),
    run_no VARCHAR(100) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'queued',
    -- queued, running, completed, failed, cancelled, timeout
    execution_mode VARCHAR(20) DEFAULT 'async', -- async, sandbox
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    timeout_seconds INT DEFAULT 300,
    max_issues INT DEFAULT 10000,
    created_by VARCHAR(150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, run_no)
);

CREATE INDEX IF NOT EXISTS idx_qr_tenant ON qc_runs(tenant_id);
CREATE INDEX IF NOT EXISTS idx_qr_snapshot ON qc_runs(qc_snapshot_id);
CREATE INDEX IF NOT EXISTS idx_qr_status ON qc_runs(status);
CREATE INDEX IF NOT EXISTS idx_qr_created_at ON qc_runs(created_at);

-- ============================================================================
-- 5.10 qc_summaries（质控汇总）
-- ============================================================================
CREATE TABLE IF NOT EXISTS qc_summaries (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    qc_run_id BIGINT NOT NULL REFERENCES qc_runs(id) ON DELETE CASCADE,
    rule_version_id BIGINT REFERENCES qc_rule_versions(id),
    rule_group_version_id BIGINT REFERENCES qc_rule_group_versions(id),
    total_checked INT DEFAULT 0,
    issue_count INT DEFAULT 0,
    pass_count INT DEFAULT 0,
    pass_rate DECIMAL(5,2),
    total_score_deduction DECIMAL(10,2) DEFAULT 0,
    execution_time_ms INT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_qs_tenant ON qc_summaries(tenant_id);
CREATE INDEX IF NOT EXISTS idx_qs_run ON qc_summaries(qc_run_id);
CREATE INDEX IF NOT EXISTS idx_qs_rule ON qc_summaries(rule_version_id);

-- ============================================================================
-- 5.11 qc_issues（质控问题）
-- ============================================================================
CREATE TABLE IF NOT EXISTS qc_issues (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    org_unit_id BIGINT,
    qc_run_id BIGINT NOT NULL REFERENCES qc_runs(id) ON DELETE CASCADE,
    qc_summary_id BIGINT REFERENCES qc_summaries(id),
    issue_no VARCHAR(100) NOT NULL,
    asset_code VARCHAR(100) NOT NULL,
    record_id BIGINT NOT NULL,
    natural_key_value VARCHAR(500),
    rule_version_id BIGINT REFERENCES qc_rule_versions(id),
    rule_group_version_id BIGINT REFERENCES qc_rule_group_versions(id),
    field_code VARCHAR(100),
    field_value TEXT,
    error_message VARCHAR(500),
    severity VARCHAR(20),
    category VARCHAR(50),
    score_deduction DECIMAL(5,2),
    status VARCHAR(20) NOT NULL DEFAULT 'open',
    -- open, exported_for_fill, queued_for_fill, filling,
    -- pending_recheck, resolved, waived, stale
    remediation_strategy VARCHAR(50),
    resolved_at TIMESTAMPTZ,
    resolved_by VARCHAR(150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, issue_no)
);

-- 热表（非原生分区）：终态行由 archive 作业归档到 qc_issues_arch_YYYYMM
-- （qc_issues 被 remediation_items FK 引用，保持非分区以保留 FK/唯一约束，见 15 §3.5）
CREATE INDEX IF NOT EXISTS idx_qi_tenant ON qc_issues(tenant_id);
CREATE INDEX IF NOT EXISTS idx_qi_run ON qc_issues(qc_run_id);
CREATE INDEX IF NOT EXISTS idx_qi_asset_record ON qc_issues(asset_code, record_id);
CREATE INDEX IF NOT EXISTS idx_qi_status ON qc_issues(status);
CREATE INDEX IF NOT EXISTS idx_qi_severity ON qc_issues(severity);

-- ============================================================================
-- 5.12 qc_export_profile_versions（导出配置版本）
-- ============================================================================
CREATE TABLE IF NOT EXISTS qc_export_profile_versions (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT REFERENCES tenants(id) ON DELETE CASCADE,
    profile_code VARCHAR(100) NOT NULL,
    profile_name VARCHAR(200) NOT NULL,
    version VARCHAR(50) NOT NULL,
    export_format VARCHAR(20) NOT NULL DEFAULT 'xlsx', -- xlsx, csv
    include_summary BOOLEAN NOT NULL DEFAULT TRUE,
    include_issues BOOLEAN NOT NULL DEFAULT TRUE,
    include_raw_data BOOLEAN NOT NULL DEFAULT FALSE,
    field_masks JSONB, -- 脱敏规则
    sheet_configs JSONB,
    status VARCHAR(20) NOT NULL DEFAULT 'draft',
    -- draft, published, deprecated（review 不落表，见 21 §2.2/19 号权限流程）
    deprecated_at TIMESTAMPTZ,                     -- 停用时间（21 生命周期同构）
    deprecated_by VARCHAR(150),                    -- 停用人（21 生命周期同构）
    last_verified_at TIMESTAMPTZ,                  -- 最近一次复核通过时间（12 §5.3.3 recheck 清位）
    needs_verify BOOLEAN NOT NULL DEFAULT FALSE,   -- 导入/字段核验未通过标记（12 §5.5 / 21 §2.2）
    field_check_report JSONB,                      -- 字段核验报告 {asset_code: [{field,status,reason,suggestion}]}（12 §5.5）
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_by VARCHAR(150),                       -- 更新人用户名（21 §2.2 补齐 01 标准字段）

    UNIQUE NULLS NOT DISTINCT (tenant_id, profile_code, version)  -- 平台配置(tenant_id=NULL)也参与去重（15 §4.1）
);

CREATE INDEX IF NOT EXISTS idx_qepv_tenant ON qc_export_profile_versions(tenant_id);

-- ============================================================================
-- 5.13 qc_export_jobs（导出作业）
-- ============================================================================
CREATE TABLE IF NOT EXISTS qc_export_jobs (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    org_unit_id BIGINT,
    qc_run_id BIGINT NOT NULL REFERENCES qc_runs(id),
    export_profile_version_id BIGINT REFERENCES qc_export_profile_versions(id),
    job_no VARCHAR(100) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'queued',
    -- queued, running, completed, failed
    output_artifact_id BIGINT,
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    created_by VARCHAR(150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, job_no)
);

CREATE INDEX IF NOT EXISTS idx_qej_tenant ON qc_export_jobs(tenant_id);
CREATE INDEX IF NOT EXISTS idx_qej_run ON qc_export_jobs(qc_run_id);
CREATE INDEX IF NOT EXISTS idx_qej_status ON qc_export_jobs(status);

-- ============================================================================
-- 5.14 dictionaries（数据字典）
-- ============================================================================
CREATE TABLE IF NOT EXISTS dictionaries (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT REFERENCES tenants(id) ON DELETE CASCADE,
    dict_code VARCHAR(100) NOT NULL,
    dict_name VARCHAR(200) NOT NULL,
    dict_type VARCHAR(50), -- static, dynamic
    version VARCHAR(50) NOT NULL DEFAULT '1.0',
    description TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE NULLS NOT DISTINCT (tenant_id, dict_code, version)  -- 平台字典(tenant_id=NULL)也参与去重（15 §4.1）
);

CREATE INDEX IF NOT EXISTS idx_dict_tenant ON dictionaries(tenant_id);
CREATE INDEX IF NOT EXISTS idx_dict_code ON dictionaries(dict_code);

-- ============================================================================
-- 5.15 dictionary_entries（字典条目）
-- ============================================================================
CREATE TABLE IF NOT EXISTS dictionary_entries (
    id BIGSERIAL PRIMARY KEY,
    dictionary_id BIGINT NOT NULL REFERENCES dictionaries(id) ON DELETE CASCADE,
    entry_code VARCHAR(100) NOT NULL,
    entry_value VARCHAR(500) NOT NULL,
    entry_label VARCHAR(200),
    parent_code VARCHAR(100),
    sort_order INT DEFAULT 0,
    is_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    metadata JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(dictionary_id, entry_code)
);

CREATE INDEX IF NOT EXISTS idx_de_dict ON dictionary_entries(dictionary_id);
CREATE INDEX IF NOT EXISTS idx_de_parent ON dictionary_entries(parent_code);
