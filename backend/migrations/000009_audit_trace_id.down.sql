-- ============================================================================
-- 000009_audit_trace_id（回滚）
--   删除 trace_id 列与其部分索引（生产遵循 forward-only，本文件用于本地演练）。
-- ============================================================================

DROP INDEX IF EXISTS idx_audit_logs_trace;

ALTER TABLE audit_logs DROP COLUMN IF EXISTS trace_id;
