-- ============================================================================
-- 000021_drop_fill_implementation —— 移除"回填"实现（业务方 2026-10-02 口径）
--   来源：29 §三（本编号登记）
--   口径来源：业务方明确——「压根不需要回填流程，回填也是一种 work，我们平台不实现这部分」。
--
-- 本迁移做两件事：
--   1. 删除回填上传队列 `fill_upload_queue`（000020 为回填建的，平台不再实现该流程）；
--   2. 回滚 000018 引入的"回填批次"痕迹：删除由 remediation_batches 迁移而来的
--      stage='fill' 采集批次，并移除 stage / fill_source_qc_run_id / fill_template_definition_id
--      三列与相关索引（collecting 阶段之外没有其它用途）。
--
-- **保留但不再使用**（历史归档，待确认后另行 DROP）：
--   fill_template_definitions / remediation_batches / remediation_items /
--   recheck_runs / fill_execution_logs —— 这些表承载历史数据，
--   删除属不可逆操作，故本次只停用不删，登记于 30 号清理清单。
-- ============================================================================

-- 1) 回填上传队列
DROP INDEX IF EXISTS idx_fill_queue_batch;
DROP INDEX IF EXISTS idx_fill_queue_stale;
DROP INDEX IF EXISTS idx_fill_queue_claim;
DROP TABLE IF EXISTS fill_upload_queue;

-- 2) 回滚"回填即采集阶段"的痕迹
DELETE FROM capture_batches
WHERE stage = 'fill'
  AND scope_definition ->> 'migrated_from' = 'remediation_batches';

DROP INDEX IF EXISTS idx_capture_batches_fill_source;
DROP INDEX IF EXISTS idx_capture_batches_stage;
ALTER TABLE capture_batches DROP CONSTRAINT IF EXISTS capture_batches_stage_check;
ALTER TABLE capture_batches DROP COLUMN IF EXISTS fill_template_definition_id;
ALTER TABLE capture_batches DROP COLUMN IF EXISTS fill_source_qc_run_id;
ALTER TABLE capture_batches DROP COLUMN IF EXISTS stage;
