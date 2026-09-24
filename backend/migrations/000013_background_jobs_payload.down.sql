-- ============================================================================
-- 000013_background_jobs_payload（回滚）
--   删除 payload 列（生产遵循 forward-only，本文件用于本地演练）。
-- ============================================================================

ALTER TABLE background_jobs DROP COLUMN IF EXISTS payload;
