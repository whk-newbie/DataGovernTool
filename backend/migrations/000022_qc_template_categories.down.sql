-- ============================================================================
-- 000022_qc_template_categories（回滚）
--   生产遵循 forward-only；本文件用于本地 up→down→up 往返演练。
--   模板上的 category 文本字段不受影响（本表只是类别的可管理来源）。
-- ============================================================================

DROP INDEX IF EXISTS idx_qc_template_categories_tenant;
DROP TABLE IF EXISTS qc_template_categories;
