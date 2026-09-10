-- 迁移: 000005_init_fill_platform
-- 依据: 03 §6/§7、12 §十一（原 22 号）
-- 目标: PostgreSQL 15
--
-- greenfield 初始化迁移：新环境直接落最终 DDL，**已内含 15 号（分区/RLS 修订）
-- 与 21 号（QC 版本生命周期）的修订语义**，不采用"基表 + 后续 ALTER"的两段式
-- （29 号 §三 编号表随后统一重编号回写）。
--
-- 范围（导出回填 + 平台能力，共 11 表）:
--   03 §6.1-§6.6 导出与回填（6 表）:
--     fill_template_definitions / remediation_batches / remediation_items /
--     recheck_runs / fill_execution_logs / import_runs
--   03 §7.1-§7.3 平台能力（3 表）:
--     background_jobs / background_job_attempts / artifacts
--   12 §11.1-§11.2（原 22 号并入）规则包导入/导出承载表（2 表）:
--     qc_config_import_batches / qc_config_export_jobs
--
-- 关键决策与规范:
--   1. 03 §7 标题为"平台能力模块（4 表）"，其中 §7.4 audit_logs 为按 created_at 的
--      RANGE 分区表（15 §3.1 修订 PK 为 (id, created_at)），**不属本迁移**：
--      其基表归 000001-000003、分区键修正归 000007（29 号 §三 登记）。
--      本迁移 §7 只落 §7.1-§7.3 三张非分区表。
--   2. 本批表**均不使用** `UNIQUE NULLS NOT DISTINCT`：15 §4.1 的 NULLS NOT DISTINCT
--      仅适用于 qc_rule_versions / qc_rule_group_versions / qc_template_versions /
--      qc_export_profile_versions / dictionaries / roles 六张平台级对象表（已由 000004 承载）。
--      本批表的 tenant_id 除 background_jobs/artifacts 可空外均为 NOT NULL，
--      且唯一约束语义为"租户内唯一"，保持文档原生 `UNIQUE(...)` 写法。
--   3. 本迁移**不含任何分区 DDL**（无 PARTITION BY）：15 §3.5 / D-3 决策，
--      qc_issues / task_results 等保持非分区热表，终态行由 archive 作业迁入
--      *_arch_YYYYMM 归档分区表（000014 模板）。
--   4. `background_jobs.job_type` 枚举注释按 12 §7.1 回写点补
--      `qc_config_import, qc_config_export`（规则包导入/导出作业，承载表见 12 §十一）。
--   5. 依赖（由既有迁移建立，本迁移不重复创建）:
--      000001: tenants / org_units / users 及身份权限表；
--      000002: workflow_versions / business_batches / task_results；
--      000003: 数据资产表；
--      000004: qc_runs / qc_snapshots / qc_issues（03 §6 的 remediation_batches.qc_run_id、
--              remediation_items.qc_issue_id、recheck_runs.qc_snapshot_id 引用它们）。
--   6. 表内建序按依赖前置排列：fill_template_definitions → remediation_batches →
--      remediation_items → recheck_runs → fill_execution_logs → import_runs →
--      background_jobs → background_job_attempts → artifacts → 12 §十一 两表
--      （qc_config_import_batches/artifact_id 与 qc_config_export_jobs/output_artifact_id
--       均 FK → artifacts，故 artifacts 必须在二者之前）。
--   7. 本迁移不写种子数据、不建 RLS 策略、不建分区（RLS 见 15 §4.2 对应迁移）。
--      同批 RLS 启用由 000008/000009 承担；本迁移不复制 03 §11.2 的 DO 块。
--
-- 说明: 索引一律 CREATE INDEX IF NOT EXISTS；表一律 CREATE TABLE IF NOT EXISTS。

-- ============================================================================
-- 6.1 fill_template_definitions（回填模板定义）
-- ============================================================================
CREATE TABLE IF NOT EXISTS fill_template_definitions (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    template_code VARCHAR(100) NOT NULL,
    template_name VARCHAR(200) NOT NULL,
    asset_code VARCHAR(100) NOT NULL,
    fill_workflow_code VARCHAR(100) NOT NULL,
    field_configs JSONB NOT NULL,
    -- [{field_code, is_readonly, is_required, validation}]
    version VARCHAR(50) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'draft',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, template_code, version)
);

CREATE INDEX IF NOT EXISTS idx_ftd_tenant ON fill_template_definitions(tenant_id);
CREATE INDEX IF NOT EXISTS idx_ftd_asset ON fill_template_definitions(asset_code);

-- ============================================================================
-- 6.2 remediation_batches（补救批次）
-- ============================================================================
CREATE TABLE IF NOT EXISTS remediation_batches (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    org_unit_id BIGINT REFERENCES org_units(id),
    qc_run_id BIGINT NOT NULL REFERENCES qc_runs(id),
    batch_no VARCHAR(100) NOT NULL,
    name VARCHAR(200),
    fill_template_definition_id BIGINT REFERENCES fill_template_definitions(id),
    status VARCHAR(20) NOT NULL DEFAULT 'draft',
    -- draft, exported, uploaded, validating, queued, filling, completed
    exported_at TIMESTAMPTZ,
    uploaded_at TIMESTAMPTZ,
    created_by VARCHAR(150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, batch_no)
);

CREATE INDEX IF NOT EXISTS idx_rb_tenant ON remediation_batches(tenant_id);
CREATE INDEX IF NOT EXISTS idx_rb_qc_run ON remediation_batches(qc_run_id);
CREATE INDEX IF NOT EXISTS idx_rb_status ON remediation_batches(status);

-- ============================================================================
-- 6.3 remediation_items（补救项）
-- ============================================================================
CREATE TABLE IF NOT EXISTS remediation_items (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    remediation_batch_id BIGINT NOT NULL REFERENCES remediation_batches(id) ON DELETE CASCADE,
    qc_issue_id BIGINT NOT NULL REFERENCES qc_issues(id),
    asset_code VARCHAR(100) NOT NULL,
    source_record_id VARCHAR(200) NOT NULL,
    source_version VARCHAR(50) NOT NULL, -- 源记录版本，用于检测数据变更
    natural_key_value VARCHAR(500),
    original_values JSONB, -- 原始字段值
    fill_values JSONB, -- 回填值
    validation_errors JSONB,
    status VARCHAR(20) NOT NULL DEFAULT 'pending',
    -- pending, validated, queued, filling, succeeded, failed, stale
    filled_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_ri_tenant ON remediation_items(tenant_id);
CREATE INDEX IF NOT EXISTS idx_ri_batch ON remediation_items(remediation_batch_id);
CREATE INDEX IF NOT EXISTS idx_ri_issue ON remediation_items(qc_issue_id);
CREATE INDEX IF NOT EXISTS idx_ri_status ON remediation_items(status);

-- ============================================================================
-- 6.4 recheck_runs（复检运行）
-- ============================================================================
CREATE TABLE IF NOT EXISTS recheck_runs (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    remediation_batch_id BIGINT NOT NULL REFERENCES remediation_batches(id),
    qc_snapshot_id BIGINT NOT NULL REFERENCES qc_snapshots(id),
    run_no VARCHAR(100) NOT NULL,
    scope_definition JSONB, -- 复检范围：特定记录或全表
    status VARCHAR(20) NOT NULL DEFAULT 'queued',
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    resolved_issue_count INT DEFAULT 0,
    remaining_issue_count INT DEFAULT 0,
    created_by VARCHAR(150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, run_no)
);

CREATE INDEX IF NOT EXISTS idx_rr_tenant ON recheck_runs(tenant_id);
CREATE INDEX IF NOT EXISTS idx_rr_remediation_batch ON recheck_runs(remediation_batch_id);
CREATE INDEX IF NOT EXISTS idx_rr_status ON recheck_runs(status);

-- ============================================================================
-- 6.5 fill_execution_logs（回填执行日志）
-- ============================================================================
CREATE TABLE IF NOT EXISTS fill_execution_logs (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    remediation_item_id BIGINT NOT NULL REFERENCES remediation_items(id),
    task_result_id BIGINT REFERENCES task_results(id),
    execution_no VARCHAR(100),
    status VARCHAR(20) NOT NULL,
    error_message TEXT,
    screenshot_artifact_id BIGINT,
    executed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_fel_tenant ON fill_execution_logs(tenant_id);
CREATE INDEX IF NOT EXISTS idx_fel_item ON fill_execution_logs(remediation_item_id);
CREATE INDEX IF NOT EXISTS idx_fel_task_result ON fill_execution_logs(task_result_id);

-- ============================================================================
-- 6.6 import_runs（导入运行）
-- ============================================================================
CREATE TABLE IF NOT EXISTS import_runs (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    org_unit_id BIGINT REFERENCES org_units(id),
    workflow_version_id BIGINT NOT NULL REFERENCES workflow_versions(id),
    business_batch_id BIGINT REFERENCES business_batches(id),
    run_no VARCHAR(100) NOT NULL,
    source_file_id BIGINT NOT NULL,
    import_mode VARCHAR(50) NOT NULL, -- default, python_custom
    status VARCHAR(20) NOT NULL DEFAULT 'queued',
    -- queued, parsing, parsed, validating, validated, importing,
    -- completed, failed, partial
    parsed_row_count INT DEFAULT 0,
    valid_row_count INT DEFAULT 0,
    invalid_row_count INT DEFAULT 0,
    imported_row_count INT DEFAULT 0,
    validation_errors JSONB,
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    created_by VARCHAR(150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, run_no)
);

CREATE INDEX IF NOT EXISTS idx_ir_tenant ON import_runs(tenant_id);
CREATE INDEX IF NOT EXISTS idx_ir_workflow ON import_runs(workflow_version_id);
CREATE INDEX IF NOT EXISTS idx_ir_status ON import_runs(status);

-- ============================================================================
-- 7.1 background_jobs（后台作业）
-- ============================================================================
CREATE TABLE IF NOT EXISTS background_jobs (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT,
    job_type VARCHAR(50) NOT NULL,
    -- import, qc_run, qc_export, fill_export, fill_import, recheck, archive,
    -- qc_config_import, qc_config_export（规则包导入/导出作业，承载表见 12 §十一）
    job_name VARCHAR(200),
    aggregate_type VARCHAR(100) NOT NULL, -- import_run, qc_run, export_job, etc.
    aggregate_id BIGINT NOT NULL,
    pool_name VARCHAR(50) NOT NULL, -- importPool, qcPool, exportPool, fillPool
    status VARCHAR(20) NOT NULL DEFAULT 'queued',
    -- queued, running, succeeded, retry_wait, failed, cancelled, timed_out
    priority INT DEFAULT 0,
    retry_count INT DEFAULT 0,
    max_retries INT DEFAULT 3,
    timeout_seconds INT DEFAULT 300,
    lease_token UUID,
    lease_expires_at TIMESTAMPTZ,
    error_message TEXT,
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_bj_tenant ON background_jobs(tenant_id);
CREATE INDEX IF NOT EXISTS idx_bj_type ON background_jobs(job_type);
CREATE INDEX IF NOT EXISTS idx_bj_status_priority ON background_jobs(status, priority DESC) WHERE status = 'queued';
CREATE INDEX IF NOT EXISTS idx_bj_pool_status ON background_jobs(pool_name, status);
CREATE INDEX IF NOT EXISTS idx_bj_lease ON background_jobs(lease_expires_at) WHERE status = 'running';
CREATE INDEX IF NOT EXISTS idx_bj_aggregate ON background_jobs(aggregate_type, aggregate_id);

-- ============================================================================
-- 7.2 background_job_attempts（作业执行尝试）
-- ============================================================================
CREATE TABLE IF NOT EXISTS background_job_attempts (
    id BIGSERIAL PRIMARY KEY,
    background_job_id BIGINT NOT NULL REFERENCES background_jobs(id) ON DELETE CASCADE,
    attempt_no INT NOT NULL,
    status VARCHAR(20) NOT NULL,
    error_message TEXT,
    execution_log TEXT, -- 执行日志摘要；详细执行日志链路见 11 号（task_logs）与 11 号（Redis Stream + Mongo 归档）
    started_at TIMESTAMPTZ NOT NULL,
    completed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(background_job_id, attempt_no)
);

CREATE INDEX IF NOT EXISTS idx_bja_job ON background_job_attempts(background_job_id);

-- ============================================================================
-- 7.3 artifacts（附件/文件）
-- ============================================================================
CREATE TABLE IF NOT EXISTS artifacts (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT REFERENCES tenants(id) ON DELETE CASCADE,
    artifact_type VARCHAR(50) NOT NULL,
    -- import_file, screenshot, export_file, qc_snapshot, fill_template, log_archive
    file_name VARCHAR(500) NOT NULL,
    original_name VARCHAR(500),
    file_size BIGINT NOT NULL,
    mime_type VARCHAR(100),
    storage_uri VARCHAR(1000) NOT NULL, -- s3://bucket/tenant/xxx
    checksum VARCHAR(64),
    metadata JSONB,
    uploaded_by VARCHAR(150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ -- 过期时间，用于自动清理
);

CREATE INDEX IF NOT EXISTS idx_artifacts_tenant ON artifacts(tenant_id);
CREATE INDEX IF NOT EXISTS idx_artifacts_type ON artifacts(artifact_type);
CREATE INDEX IF NOT EXISTS idx_artifacts_expires ON artifacts(expires_at) WHERE expires_at IS NOT NULL;

-- ============================================================================
-- 11.1 qc_config_import_batches（规则包导入批次）— 12 §11.1（原 22 号 §2.1）
-- ============================================================================
CREATE TABLE IF NOT EXISTS qc_config_import_batches (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id),
    org_unit_id BIGINT,
    created_by VARCHAR(150) NOT NULL,

    -- 来源文件与解析状态
    artifact_id BIGINT NOT NULL REFERENCES artifacts(id),   -- 03 §7.3 上传文件
    source_format VARCHAR(10) NOT NULL,                     -- yaml | xlsx
    format_version VARCHAR(20),
    package_name VARCHAR(200),
    file_size_bytes BIGINT,

    -- 解析/校验中间态（不入 object_change_logs 的包级数据）
    parse_status VARCHAR(20) NOT NULL DEFAULT 'parsing',
    -- parsing, parsed, parse_failed
    parse_error TEXT,

    -- 统计（解析后）
    total_rules INT DEFAULT 0, total_rule_groups INT DEFAULT 0, total_templates INT DEFAULT 0,
    total_dictionaries INT DEFAULT 0,
    referenced_asset_codes JSONB,                           -- 资产引用清单（供 §5.3 字段核验）
    field_dependencies JSONB,                               -- §3.2 提取的字段依赖清单

    -- 校验结论（§5.3 结果汇总）
    static_check_status VARCHAR(20),                        -- passed | failed | not_run
    field_check_status VARCHAR(20),                         -- verified | missing_fields | asset_missing | not_run
    field_check_report JSONB,                               -- 逐对象明细（与版本表同构副本，便于批次级查看）
    conflict_analysis JSONB,                                -- 逐对象 will_create/new_version/skip/...

    -- 导入执行（§5.5 后台作业承接）
    background_job_id BIGINT REFERENCES background_jobs(id), -- 03 §7.1 对应 qc_config_import 作业
    apply_status VARCHAR(20) NOT NULL DEFAULT 'pending',
    -- pending | confirmed | applying | applied | partial_failed | failed | cancelled
    apply_stats JSONB,                                      -- {created, new_version, skipped, overwritten, failed}
    allow_partial BOOLEAN NOT NULL DEFAULT FALSE,
    strict_field_check BOOLEAN NOT NULL DEFAULT FALSE,      -- §5.3.1 硬校验开关

    -- 预览令牌（指向 §12.1 Redis，落库仅存引用便于追溯）
    preview_token VARCHAR(64),
    preview_expires_at TIMESTAMPTZ,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, artifact_id)
);

CREATE INDEX IF NOT EXISTS idx_qcib_tenant_time ON qc_config_import_batches(tenant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_qcib_created_by ON qc_config_import_batches(created_by);
CREATE INDEX IF NOT EXISTS idx_qcib_bg_job ON qc_config_import_batches(background_job_id) WHERE background_job_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_qcib_status ON qc_config_import_batches(apply_status, created_at);

-- 注: `object_change_logs.import_batch_id` 增补 FK → qc_config_import_batches(id)
-- 属 11 §4.2 回写点，object_change_logs 不在本迁移（归 000006），故此处不建该 FK。

-- ============================================================================
-- 11.2 qc_config_export_jobs（规则包导出作业——与 QC 结果导出解耦）— 12 §11.2
-- ============================================================================
CREATE TABLE IF NOT EXISTS qc_config_export_jobs (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id),
    org_unit_id BIGINT,
    created_by VARCHAR(150) NOT NULL,

    scope VARCHAR(20) NOT NULL,                             -- package | by_template | by_group
    template_codes JSONB, group_codes JSONB,                -- 选择范围
    include_dicts BOOLEAN NOT NULL DEFAULT FALSE,
    version_strategy VARCHAR(20) NOT NULL DEFAULT 'published_only',
    format VARCHAR(10) NOT NULL DEFAULT 'yaml',             -- yaml | xlsx
    include_field_dependencies BOOLEAN NOT NULL DEFAULT TRUE,

    background_job_id BIGINT REFERENCES background_jobs(id), -- qc_config_export 作业
    status VARCHAR(20) NOT NULL DEFAULT 'queued',
    -- queued | running | succeeded | failed | cancelled
    output_artifact_id BIGINT REFERENCES artifacts(id),      -- 导出产物
    error_message TEXT,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_qcej_tenant_time ON qc_config_export_jobs(tenant_id, created_at DESC);
