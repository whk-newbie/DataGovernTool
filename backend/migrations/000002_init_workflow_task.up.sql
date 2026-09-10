-- 迁移: 000002_init_workflow_task
-- 依据: 01 §3；修订: 15 §3.5、11 §5.1、14 §4.8、08 §六
--
-- 范围：工作流与任务模块 01 §3.1-§3.12（12 表）+ 任务下发配置模板 08 §六（1 表）
--   workflow_definitions / workflow_versions / tenant_workflow_configs / business_batches /
--   capture_batches / capture_batch_assets / execution_batches / task_runs /
--   task_queue / task_results / agents / outbox_events / task_dispatch_templates
--
-- 口径与约束：
--   1) 全部 CREATE TABLE/INDEX IF NOT EXISTS，幂等；golang-migrate 单文件单事务执行（30 §4.4）；
--   2) task_queue / task_results 不做 PG 原生分区（15 §3.5 决策 D-3）：task_queue 保持单列
--      PK(id) 以支撑 FK 与 FOR UPDATE SKIP LOCKED；task_results 保留 FK → task_queue(id)；
--      终态行改由 archive 作业按月搬入 *_arch_YYYYMM 归档分区表，故本文件不写任何
--      PARTITION BY / 分区注释；
--   3) task_queue 含 task_name VARCHAR(200) 与部分索引 idx_task_queue_task_name
--      （11 §5.1：入队按业务键生成，前端显式传入优先）；
--   4) agents 按 14 §4.8 收敛 DDL 一次性建全扩展列（当前运行 / 资源 / 累计统计 / 心跳），
--      status 为单一枚举 idle|running|draining|offline|error，DEFAULT 'idle'；
--   5) 本迁移不写种子数据、不建 RLS 策略、不建分区、不建 outbox 消费逻辑；
--      agent_worker_stats / agent_metrics_history（14 §4.8 第 2、3 项）不在本文件范围内。

-- ============================================================
-- 3.1 workflow_definitions（工作流定义）
-- ============================================================
CREATE TABLE IF NOT EXISTS workflow_definitions (
    id BIGSERIAL PRIMARY KEY,
    code VARCHAR(100) NOT NULL UNIQUE,
    name VARCHAR(200) NOT NULL,
    description TEXT,
    category VARCHAR(50), -- resident_archive, elder_exam, etc.
    task_kind VARCHAR(20) NOT NULL, -- capture, fill
    is_system BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_workflow_defs_code ON workflow_definitions(code);
CREATE INDEX IF NOT EXISTS idx_workflow_defs_category ON workflow_definitions(category);

COMMENT ON COLUMN workflow_definitions.task_kind IS '任务类型：capture, fill';

-- ============================================================
-- 3.2 workflow_versions（工作流版本）
-- ============================================================
CREATE TABLE IF NOT EXISTS workflow_versions (
    id BIGSERIAL PRIMARY KEY,
    workflow_definition_id BIGINT NOT NULL REFERENCES workflow_definitions(id) ON DELETE CASCADE,
    version VARCHAR(50) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'draft', -- draft, published, deprecated
    input_schema JSONB NOT NULL DEFAULT '{}',
    queue_payload_schema JSONB NOT NULL DEFAULT '{}',
    output_schema JSONB, -- Agent 输出契约
    execution_mode VARCHAR(20) NOT NULL, -- browser, api
    browser_engine VARCHAR(20), -- playwright, selenium, none
    session_scope VARCHAR(20), -- task, run
    agent_capability JSONB,
    import_mode VARCHAR(50), -- default, python_custom
    retry_policy JSONB,
    timeout_policy JSONB,
    published_at TIMESTAMPTZ,
    published_by VARCHAR(150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(workflow_definition_id, version)
);

CREATE INDEX IF NOT EXISTS idx_wf_versions_definition ON workflow_versions(workflow_definition_id);
CREATE INDEX IF NOT EXISTS idx_wf_versions_status ON workflow_versions(status);

COMMENT ON COLUMN workflow_versions.status IS '版本状态枚举：draft, published, deprecated（默认 draft）';
COMMENT ON COLUMN workflow_versions.execution_mode IS '执行模式枚举：browser, api';
COMMENT ON COLUMN workflow_versions.browser_engine IS '浏览器引擎枚举：playwright, selenium, none';
COMMENT ON COLUMN workflow_versions.session_scope IS '会话作用域枚举：task, run';
COMMENT ON COLUMN workflow_versions.import_mode IS '导入模式枚举：default, python_custom';

-- ============================================================
-- 3.3 tenant_workflow_configs（租户工作流配置）
-- ============================================================
CREATE TABLE IF NOT EXISTS tenant_workflow_configs (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    workflow_version_id BIGINT NOT NULL REFERENCES workflow_versions(id) ON DELETE CASCADE,
    is_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    default_payload JSONB DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, workflow_version_id)
);

CREATE INDEX IF NOT EXISTS idx_twc_tenant ON tenant_workflow_configs(tenant_id);
CREATE INDEX IF NOT EXISTS idx_twc_workflow_version ON tenant_workflow_configs(workflow_version_id);

-- ============================================================
-- 3.4 business_batches（业务批次）
-- ============================================================
CREATE TABLE IF NOT EXISTS business_batches (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    org_unit_id BIGINT REFERENCES org_units(id),
    batch_no VARCHAR(100) NOT NULL,
    name VARCHAR(200) NOT NULL,
    description TEXT,
    source_file_id BIGINT, -- 关联到 artifacts 表
    created_by VARCHAR(150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, batch_no)
);

CREATE INDEX IF NOT EXISTS idx_biz_batches_tenant ON business_batches(tenant_id);
CREATE INDEX IF NOT EXISTS idx_biz_batches_org_unit ON business_batches(org_unit_id);

-- ============================================================
-- 3.5 capture_batches（抓取批次）
-- ============================================================
CREATE TABLE IF NOT EXISTS capture_batches (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    org_unit_id BIGINT REFERENCES org_units(id),
    business_batch_id BIGINT REFERENCES business_batches(id),
    capture_batch_no VARCHAR(100) NOT NULL,
    name VARCHAR(200) NOT NULL,
    scope_definition JSONB, -- 范围定义（时间、区域等）
    source_systems VARCHAR(200)[],
    status VARCHAR(20) NOT NULL DEFAULT 'draft',
    -- draft, capturing, capture_completed, sealing, sealed, failed
    started_at TIMESTAMPTZ,
    capture_completed_at TIMESTAMPTZ,
    sealed_at TIMESTAMPTZ,
    created_by VARCHAR(150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, capture_batch_no)
);

CREATE INDEX IF NOT EXISTS idx_cap_batches_tenant ON capture_batches(tenant_id);
CREATE INDEX IF NOT EXISTS idx_cap_batches_status ON capture_batches(status);
CREATE INDEX IF NOT EXISTS idx_cap_batches_biz_batch ON capture_batches(business_batch_id);

COMMENT ON COLUMN capture_batches.status IS
    '批次状态枚举：draft, capturing, capture_completed, sealing, sealed, failed（默认 draft）';

-- ============================================================
-- 3.6 capture_batch_assets（抓取批次资产关联）
-- ============================================================
CREATE TABLE IF NOT EXISTS capture_batch_assets (
    id BIGSERIAL PRIMARY KEY,
    capture_batch_id BIGINT NOT NULL REFERENCES capture_batches(id) ON DELETE CASCADE,
    asset_id BIGINT NOT NULL, -- 关联到 data_assets 表
    contract_version_id BIGINT NOT NULL,
    required_for_qc BOOLEAN NOT NULL DEFAULT TRUE,
    expected_task_count INT DEFAULT 0,
    succeeded_task_count INT DEFAULT 0,
    failed_task_count INT DEFAULT 0,
    captured_record_count INT DEFAULT 0,
    content_hash VARCHAR(64), -- 数据内容 hash，用于快速比对
    status VARCHAR(20) NOT NULL DEFAULT 'pending',
    -- pending, in_progress, completed, failed
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(capture_batch_id, asset_id)
);

CREATE INDEX IF NOT EXISTS idx_cba_batch ON capture_batch_assets(capture_batch_id);
CREATE INDEX IF NOT EXISTS idx_cba_asset ON capture_batch_assets(asset_id);

COMMENT ON COLUMN capture_batch_assets.status IS
    '资产抓取状态枚举：pending, in_progress, completed, failed（默认 pending）';

-- ============================================================
-- 3.7 execution_batches（执行批次）
-- ============================================================
CREATE TABLE IF NOT EXISTS execution_batches (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    capture_batch_id BIGINT NOT NULL REFERENCES capture_batches(id) ON DELETE CASCADE,
    workflow_version_id BIGINT NOT NULL REFERENCES workflow_versions(id),
    batch_no VARCHAR(100) NOT NULL,
    name VARCHAR(200),
    status VARCHAR(20) NOT NULL DEFAULT 'pending',
    -- pending, running, completed, failed, cancelled
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    created_by VARCHAR(150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, batch_no)
);

CREATE INDEX IF NOT EXISTS idx_exec_batches_tenant ON execution_batches(tenant_id);
CREATE INDEX IF NOT EXISTS idx_exec_batches_capture_batch ON execution_batches(capture_batch_id);
CREATE INDEX IF NOT EXISTS idx_exec_batches_status ON execution_batches(status);

COMMENT ON COLUMN execution_batches.status IS
    '执行批次状态枚举：pending, running, completed, failed, cancelled（默认 pending）';

-- ============================================================
-- 3.8 task_runs（任务运行）
-- ============================================================
CREATE TABLE IF NOT EXISTS task_runs (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    execution_batch_id BIGINT NOT NULL REFERENCES execution_batches(id) ON DELETE CASCADE,
    agent_id BIGINT NOT NULL, -- 关联到 agents 表
    run_no VARCHAR(100) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'pending',
    -- pending, accepted, running, completed, failed, cancelled
    accepted_at TIMESTAMPTZ,
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, run_no)
);

CREATE INDEX IF NOT EXISTS idx_task_runs_tenant ON task_runs(tenant_id);
CREATE INDEX IF NOT EXISTS idx_task_runs_exec_batch ON task_runs(execution_batch_id);
CREATE INDEX IF NOT EXISTS idx_task_runs_agent ON task_runs(agent_id);
CREATE INDEX IF NOT EXISTS idx_task_runs_status ON task_runs(status);

COMMENT ON COLUMN task_runs.status IS
    'run 状态枚举：pending, accepted, running, completed, failed, cancelled（默认 pending）';

-- ============================================================
-- 3.9 task_queue（统一任务队列）
-- 热表（非原生分区）：终态行由 archive 作业月度归档到 task_queue_arch_YYYYMM
-- （归档表保留 task_run_id，可按 run 维度过滤历史，见 14 §4.4 / 15 §3.5）
-- ============================================================
CREATE TABLE IF NOT EXISTS task_queue (
    id BIGSERIAL PRIMARY KEY, -- 单列主键（不做原生分区；存在 FK 引用）
    tenant_id BIGINT NOT NULL,
    org_unit_id BIGINT,
    capture_batch_id BIGINT NOT NULL,
    workflow_code VARCHAR(100) NOT NULL,
    workflow_version VARCHAR(50) NOT NULL,
    business_batch_id BIGINT,
    execution_batch_id BIGINT,
    task_run_id BIGINT,
    payload JSONB NOT NULL,
    source_file_id BIGINT,
    source_row_number INT,
    task_name VARCHAR(200), -- 任务名（11 §5.1/14 §4.4 TaskItem.TaskName）：入队时按业务键生成，前端显式传入则优先，供日志/结果带名关联
    status VARCHAR(20) NOT NULL DEFAULT 'pending',
    -- pending, leased, running, succeeded, failed, cancelled
    priority INT DEFAULT 0,
    attempt_count INT DEFAULT 0,
    max_attempts INT DEFAULT 3,
    lease_token UUID,
    lease_agent_id BIGINT,
    lease_run_id BIGINT,
    lease_expires_at TIMESTAMPTZ,
    error_message TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_task_queue_task_name ON task_queue(tenant_id, task_name) WHERE task_name IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_task_queue_tenant_status ON task_queue(tenant_id, status);
CREATE INDEX IF NOT EXISTS idx_task_queue_capture_batch ON task_queue(capture_batch_id);
CREATE INDEX IF NOT EXISTS idx_task_queue_workflow ON task_queue(workflow_code, workflow_version);
CREATE INDEX IF NOT EXISTS idx_task_queue_lease ON task_queue(lease_expires_at) WHERE status = 'leased';
CREATE INDEX IF NOT EXISTS idx_task_queue_pending ON task_queue(tenant_id, capture_batch_id, priority DESC)
    WHERE status = 'pending';

COMMENT ON COLUMN task_queue.task_name IS
    '任务名（11 §5.1）：入队时按业务键模板生成；前端显式传入则优先；供日志/结果按任务名关联';
COMMENT ON COLUMN task_queue.status IS
    '队列状态枚举：pending, leased, running, succeeded, failed, cancelled（默认 pending）';

-- ============================================================
-- 3.10 task_results（任务结果）
-- 热表（非原生分区）：终态行由 archive 作业月度归档到 task_results_arch_YYYYMM
-- 提交幂等：以 (queue_item_id, attempt_no) 幂等 upsert + is_final 显式规则，见 18 号（§四）
-- （task_run_id 说明：run 隔离走 task_queue.task_run_id/lease_run_id，结果侧以 run_id 关联，已存在不再重复加列）
-- ============================================================
CREATE TABLE IF NOT EXISTS task_results (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    org_unit_id BIGINT,
    capture_batch_id BIGINT NOT NULL,
    queue_item_id BIGINT NOT NULL REFERENCES task_queue(id),
    run_id BIGINT,
    agent_id BIGINT,
    attempt_no INT NOT NULL,
    is_final BOOLEAN NOT NULL DEFAULT FALSE,
    outcome VARCHAR(20) NOT NULL, -- succeeded, failed, skipped
    execution_detail JSONB,
    error_code VARCHAR(50),
    error_message TEXT,
    artifact_ids BIGINT[],
    captured_record_refs JSONB, -- [{asset_code, record_id}]
    persist_source VARCHAR(20), -- api, outbox
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(queue_item_id, attempt_no)
);

-- 01 §3.10 写作表内约束 `UNIQUE(queue_item_id) WHERE is_final = TRUE`（部分唯一），
-- 该写法不是合法表约束语法，等价改写为部分唯一索引（语义完全一致）：
CREATE UNIQUE INDEX IF NOT EXISTS uq_task_results_queue_item_final
    ON task_results(queue_item_id) WHERE is_final = TRUE;

CREATE INDEX IF NOT EXISTS idx_task_results_tenant ON task_results(tenant_id);
CREATE INDEX IF NOT EXISTS idx_task_results_capture_batch ON task_results(capture_batch_id);
CREATE INDEX IF NOT EXISTS idx_task_results_queue_item ON task_results(queue_item_id);
CREATE INDEX IF NOT EXISTS idx_task_results_outcome ON task_results(outcome) WHERE is_final = TRUE;

COMMENT ON COLUMN task_results.outcome IS '结果枚举：succeeded, failed, skipped';
COMMENT ON COLUMN task_results.persist_source IS '落库通道枚举：api, outbox';

-- ============================================================
-- 3.11 agents（Agent 注册）
-- 01 §3.11 基表 + 14 §4.8 收敛扩展列（一次性建全，替代 07 §5 / 09 §2 的两套 ALTER）
-- ============================================================
CREATE TABLE IF NOT EXISTS agents (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    agent_name VARCHAR(100) NOT NULL,
    display_name VARCHAR(200),
    status VARCHAR(20) NOT NULL DEFAULT 'idle',
    -- idle, running, draining, offline, error（14 §4.8 单一枚举；默认 idle）
    agent_capabilities JSONB,
    runtime_profile JSONB,
    image_version VARCHAR(50),
    registered_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- 14 §4.8 收敛扩展列：当前运行
    current_run_id BIGINT,
    current_workflow_code VARCHAR(100),
    current_process_count INT DEFAULT 0,
    run_started_at TIMESTAMPTZ,

    -- 14 §4.8 收敛扩展列：系统资源
    cpu_usage_percent DECIMAL(5,2),
    memory_usage_mb BIGINT,
    memory_total_mb BIGINT,
    disk_usage_percent DECIMAL(5,2),
    network_rx_bytes BIGINT,
    network_tx_bytes BIGINT,
    browser_process_count INT DEFAULT 0,

    -- 14 §4.8 收敛扩展列：累计统计
    total_runs_executed INT DEFAULT 0,
    total_runs_succeeded INT DEFAULT 0,
    total_runs_failed INT DEFAULT 0,
    total_tasks_executed INT DEFAULT 0,
    total_tasks_succeeded INT DEFAULT 0,
    total_tasks_failed INT DEFAULT 0,
    avg_task_duration_seconds DECIMAL(10,2),

    -- 14 §4.8 收敛扩展列：心跳
    last_heartbeat_at TIMESTAMPTZ,
    last_heartbeat_data JSONB,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, agent_name)
);

CREATE INDEX IF NOT EXISTS idx_agents_tenant ON agents(tenant_id);
CREATE INDEX IF NOT EXISTS idx_agents_status ON agents(status);
CREATE INDEX IF NOT EXISTS idx_agents_heartbeat ON agents(last_heartbeat_at);
CREATE INDEX IF NOT EXISTS idx_agents_status_heartbeat ON agents(status, last_heartbeat_at);

COMMENT ON COLUMN agents.status IS
    'Agent 状态枚举（14 §4.8 单一权威源）：idle | running | draining | offline | error；默认 idle';

-- ============================================================
-- 3.12 outbox_events（事务发件箱）
-- 仅建表与索引；relay/消费逻辑见 18 §6.2，不在 DDL 范围
-- ============================================================
CREATE TABLE IF NOT EXISTS outbox_events (
    id BIGSERIAL PRIMARY KEY,
    aggregate_type VARCHAR(100) NOT NULL, -- execution_batch, task_run
    aggregate_id BIGINT NOT NULL,
    event_type VARCHAR(100) NOT NULL, -- run.start, task.completed
    payload JSONB NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'pending',
    -- pending, published, failed
    retry_count INT DEFAULT 0,
    published_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_outbox_status ON outbox_events(status, created_at);
CREATE INDEX IF NOT EXISTS idx_outbox_aggregate ON outbox_events(aggregate_type, aggregate_id);

COMMENT ON COLUMN outbox_events.status IS
    '发件箱状态枚举：pending, published, failed（默认 pending）';

-- ============================================================
-- 08 §六 task_dispatch_templates（任务下发配置模板）
-- ============================================================
CREATE TABLE IF NOT EXISTS task_dispatch_templates (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    template_name VARCHAR(200) NOT NULL,
    workflow_code VARCHAR(100) NOT NULL,
    agent_execution_config JSONB NOT NULL,
    workflow_runtime_config JSONB NOT NULL,
    data_source_type VARCHAR(50),
    created_by VARCHAR(150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, template_name)
);
