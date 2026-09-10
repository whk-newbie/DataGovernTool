-- ============================================================================
-- 000011_m3_agent_task —— M3：机器身份、心跳统计、下发幂等与收敛支撑
--   来源：16 §3.1（Agent 凭证扩展列）、14 §4.8（agents 收敛 DDL / agent_worker_stats）、
--         18 §5/§6（capture 派生、outbox relay、dispatch 幂等键）、
--         01 §3.9~3.12、29 §三（本编号登记）
--
-- 内容：
--   1. agents：凭证材料（auth_type/cert_*/api_key_*）与吊销字段；
--   2. agent_enrollment_tokens：一次性注册码（16 §3.1 引导接口防伪造注册）；
--   3. agent_worker_stats：按 (agent_id, run_id, worker_id) 的 worker 级心跳统计（14 §4.8）；
--   4. business_batches.idempotency_key + 唯一索引（18 §6.3 dispatch 幂等）；
--   5. task_runs：source_system（capture 去重键派生来源）、计数与失败原因、进度；
--   6. outbox_events：last_error/next_retry_at/updated_at（18 §6.2 relay 重试与退避）。
--
-- 说明：
--   - 全部为新增可空列或新表，向后兼容（15/17 forward-only 纪律）；
--   - agent_metrics_history（15 §3.3 分区表）随 M6 监控落地，本迁移不含（避免空跑月度分区）；
--   - api_key 只存哈希（bcrypt），明文仅注册时返回一次（16 §3.1 第 2 步）。
-- ============================================================================

-- ============================================================================
-- 1. agents：机器身份凭证与吊销
-- ============================================================================
ALTER TABLE agents
    ADD COLUMN IF NOT EXISTS auth_type VARCHAR(20) NOT NULL DEFAULT 'token',
    ADD COLUMN IF NOT EXISTS cert_serial VARCHAR(100),
    ADD COLUMN IF NOT EXISTS cert_fingerprint VARCHAR(64),
    ADD COLUMN IF NOT EXISTS cert_not_after TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS api_key_hash VARCHAR(255),
    ADD COLUMN IF NOT EXISTS api_key_prefix VARCHAR(16),
    ADD COLUMN IF NOT EXISTS api_key_expires_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS api_key_issued_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS revoked_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS revoked_by VARCHAR(150),
    ADD COLUMN IF NOT EXISTS revoke_reason VARCHAR(500),
    ADD COLUMN IF NOT EXISTS created_by VARCHAR(150);

CREATE INDEX IF NOT EXISTS idx_agents_auth
    ON agents(cert_fingerprint, api_key_prefix)
    WHERE status <> 'offline';

COMMENT ON COLUMN agents.auth_type IS '机器面凭证类型（16 §3.1）：mtls（生产主方案）| token（per-agent API Key，M3 已实现）';
COMMENT ON COLUMN agents.api_key_hash IS 'per-agent API Key 的 bcrypt 哈希（明文仅注册时返回一次，禁止落库/入日志）';
COMMENT ON COLUMN agents.api_key_prefix IS 'API Key 前缀（agentak_xxxxxxxx），用于快速定位候选行后再做 bcrypt 比对';
COMMENT ON COLUMN agents.revoked_at IS '凭证吊销时间（16 §3.3：吊销后仅 heartbeat 可用，用于排空状态机）';

-- ============================================================================
-- 2. agent_enrollment_tokens：一次性注册码
-- ============================================================================
CREATE TABLE IF NOT EXISTS agent_enrollment_tokens (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    agent_name VARCHAR(100) NOT NULL,
    auth_type VARCHAR(20) NOT NULL DEFAULT 'token',
    -- 只存哈希：注册码本身是引导凭证，泄露即等于可冒名注册（16 §3.1）
    token_hash VARCHAR(255) NOT NULL,
    token_prefix VARCHAR(16) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'pending', -- pending, used, expired, revoked
    expires_at TIMESTAMPTZ NOT NULL,
    used_at TIMESTAMPTZ,
    used_by_agent_id BIGINT REFERENCES agents(id) ON DELETE SET NULL,
    created_by VARCHAR(150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_enroll_prefix ON agent_enrollment_tokens(token_prefix) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS idx_enroll_tenant ON agent_enrollment_tokens(tenant_id, status);

COMMENT ON TABLE agent_enrollment_tokens IS
    '一次性 Agent 注册码（16 §3.1）：TTL 默认 15 分钟、单次使用；仅存 bcrypt 哈希';

-- ============================================================================
-- 3. agent_worker_stats：worker 级心跳统计（14 §4.8）
-- ============================================================================
CREATE TABLE IF NOT EXISTS agent_worker_stats (
    id BIGSERIAL PRIMARY KEY,
    agent_id BIGINT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    run_id BIGINT NOT NULL,
    worker_id INT NOT NULL,
    status VARCHAR(20) NOT NULL,
    cpu_percent DECIMAL(5,2),
    memory_mb BIGINT,
    browser_process_count INT DEFAULT 0,
    tasks_executed INT DEFAULT 0,
    tasks_succeeded INT DEFAULT 0,
    tasks_failed INT DEFAULT 0,
    avg_task_duration_seconds DECIMAL(10,2),
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    reported_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(agent_id, run_id, worker_id)
);

CREATE INDEX IF NOT EXISTS idx_aws_agent_run ON agent_worker_stats(agent_id, run_id);

COMMENT ON COLUMN agent_worker_stats.status IS 'worker 状态枚举：running | completed | failed（14 §4.8）';

-- ============================================================================
-- 4. business_batches：下发幂等键（18 §6.3 F7）
-- ============================================================================
ALTER TABLE business_batches ADD COLUMN IF NOT EXISTS idempotency_key VARCHAR(100);
-- 下发结果指针：同键重复下发时直接返回首次 run（18 §6.3）
ALTER TABLE business_batches ADD COLUMN IF NOT EXISTS task_run_id BIGINT;

CREATE UNIQUE INDEX IF NOT EXISTS uq_business_batches_idempotency
    ON business_batches(tenant_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL;

COMMENT ON COLUMN business_batches.idempotency_key IS
    '客户端幂等键（14 §4.1 / 18 §6.3）：同租户同键重复下发返回首次结果，不重复建批次与队列';

-- ============================================================================
-- 5. task_runs：capture 派生来源、计数与进度
-- ============================================================================
ALTER TABLE task_runs
    ADD COLUMN IF NOT EXISTS source_system VARCHAR(100),
    ADD COLUMN IF NOT EXISTS error_message TEXT,
    ADD COLUMN IF NOT EXISTS completed_count INT DEFAULT 0,
    ADD COLUMN IF NOT EXISTS failed_count INT DEFAULT 0,
    ADD COLUMN IF NOT EXISTS progress JSONB,
    ADD COLUMN IF NOT EXISTS convergence_note VARCHAR(500);

COMMENT ON COLUMN task_runs.source_system IS
    'capture_* 去重键 source_system 的派生来源（18 §5.1：服务端强制非空，不信任请求体）';
COMMENT ON COLUMN task_runs.convergence_note IS
    '收敛执行器写入的处置说明（18 §3.1：租约回收/孤儿 run 收敛，供运维与审计回溯）';

-- ============================================================================
-- 6. outbox_events：relay 重试与退避（18 §6.2 F6）
-- ============================================================================
ALTER TABLE outbox_events
    ADD COLUMN IF NOT EXISTS last_error TEXT,
    ADD COLUMN IF NOT EXISTS next_retry_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

CREATE INDEX IF NOT EXISTS idx_outbox_pending_retry
    ON outbox_events(status, next_retry_at, id)
    WHERE status IN ('pending', 'failed');

COMMENT ON COLUMN outbox_events.next_retry_at IS
    '下次可重试时间（指数退避：2^n 秒，上限 5 分钟）；NULL 表示立即可发（18 §6.2）';
