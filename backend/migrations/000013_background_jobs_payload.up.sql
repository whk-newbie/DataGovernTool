-- ============================================================================
-- 000013_background_jobs_payload —— background_jobs 增加 payload（作业入参）
--   来源：03 §7.1（本列已回写文档）、12 §5.5（异步导入执行需要携带包体与令牌）、
--         29 §三（本编号登记）
--
-- 背景：
--   `background_jobs` 建表（000005）只登记了聚合指针（aggregate_type/aggregate_id），
--   没有承载作业入参的列。M6 落地“规则包导入异步执行”时，作业需要在领取后拿到
--   import_batch_id / preview_token / 包体内容，才能在无人值守的调度线程中执行；
--   若不入库，入参只存在于触发进程内存中，实例重启即丢失（18 §3.3 崩溃收敛要求
--   作业状态与入参一起可恢复）。
--
-- 说明：
--   - 纯增列 + 默认空对象，向后兼容（15/17 forward-only：加列不加破坏性约束）；
--   - NOT NULL DEFAULT '{}'::jsonb 让历史行合法，避免三值逻辑进入查询；
--   - 包体体积上限由接口侧 100MiB 限制（12 §5.2）；大体积包后续接入对象存储后
--     仅存 artifact_id（12 §5.5 已登记该演进方向）。
-- ============================================================================

ALTER TABLE background_jobs ADD COLUMN IF NOT EXISTS payload JSONB NOT NULL DEFAULT '{}'::jsonb;

COMMENT ON COLUMN background_jobs.payload IS '作业入参（JSONB）：如 qc_config_import 的 import_batch_id/preview_token/content（03 §7.1 / 12 §5.5）。';
