-- ============================================================================
-- 000011_m3_agent_task（回滚）
--   删除 M3 引入的表与列（本地演练用；生产遵循 forward-only）。
--   顺序：先删表（含 FK 依赖），再删列与索引。
-- ============================================================================

-- 6. outbox_events
DROP INDEX IF EXISTS idx_outbox_pending_retry;
ALTER TABLE outbox_events
    DROP COLUMN IF EXISTS last_error,
    DROP COLUMN IF EXISTS next_retry_at,
    DROP COLUMN IF EXISTS updated_at;

-- 5. task_runs
ALTER TABLE task_runs
    DROP COLUMN IF EXISTS source_system,
    DROP COLUMN IF EXISTS error_message,
    DROP COLUMN IF EXISTS completed_count,
    DROP COLUMN IF EXISTS failed_count,
    DROP COLUMN IF EXISTS progress,
    DROP COLUMN IF EXISTS convergence_note;

-- 4. business_batches
DROP INDEX IF EXISTS uq_business_batches_idempotency;
ALTER TABLE business_batches DROP COLUMN IF EXISTS idempotency_key;
ALTER TABLE business_batches DROP COLUMN IF EXISTS task_run_id;

-- 3. agent_worker_stats
DROP TABLE IF EXISTS agent_worker_stats;

-- 2. agent_enrollment_tokens（先解除对 agents 的引用再删表）
DROP TABLE IF EXISTS agent_enrollment_tokens;

-- 1. agents
DROP INDEX IF EXISTS idx_agents_auth;
ALTER TABLE agents
    DROP COLUMN IF EXISTS auth_type,
    DROP COLUMN IF EXISTS cert_serial,
    DROP COLUMN IF EXISTS cert_fingerprint,
    DROP COLUMN IF EXISTS cert_not_after,
    DROP COLUMN IF EXISTS api_key_hash,
    DROP COLUMN IF EXISTS api_key_prefix,
    DROP COLUMN IF EXISTS api_key_expires_at,
    DROP COLUMN IF EXISTS api_key_issued_at,
    DROP COLUMN IF EXISTS revoked_at,
    DROP COLUMN IF EXISTS revoked_by,
    DROP COLUMN IF EXISTS revoke_reason,
    DROP COLUMN IF EXISTS created_by;
