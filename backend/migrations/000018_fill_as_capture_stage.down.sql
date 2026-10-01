-- ============================================================================
-- 000018_fill_as_capture_stage（回滚）
--   仅回滚本迁移**新增**的部分：
--     - 删除由 remediation_batches 迁移而来的 fill 批次（按 scope_definition 标记识别，
--       不误删原生回填批次）；
--     - 删除索引与新增列。
--   生产遵循 forward-only；本文件用于本地 up→down→up 往返演练。
-- ============================================================================

DELETE FROM capture_batches
WHERE stage = 'fill'
  AND scope_definition ->> 'migrated_from' = 'remediation_batches';

DROP INDEX IF EXISTS idx_capture_batches_fill_source;
DROP INDEX IF EXISTS idx_capture_batches_stage;
ALTER TABLE capture_batches DROP CONSTRAINT IF EXISTS capture_batches_stage_check;
ALTER TABLE capture_batches DROP COLUMN IF EXISTS fill_template_definition_id;
ALTER TABLE capture_batches DROP COLUMN IF EXISTS fill_source_qc_run_id;
ALTER TABLE capture_batches DROP COLUMN IF EXISTS stage;
