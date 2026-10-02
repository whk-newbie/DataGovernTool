-- ============================================================================
-- 000020_fill_upload_queue（回滚）
--   生产遵循 forward-only；本文件用于本地 up→down→up 往返演练。
-- ============================================================================

DROP INDEX IF EXISTS idx_fill_queue_batch;
DROP INDEX IF EXISTS idx_fill_queue_stale;
DROP INDEX IF EXISTS idx_fill_queue_claim;
DROP TABLE IF EXISTS fill_upload_queue;
