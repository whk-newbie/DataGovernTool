-- ============================================================================
-- 000016_qc_config_editable（回滚）
--   生产遵循 forward-only；本文件用于本地演练（up→down→up 往返）。
-- ============================================================================

DROP INDEX IF EXISTS idx_qrgv_target_field;
ALTER TABLE qc_template_versions DROP COLUMN IF EXISTS is_locked;
ALTER TABLE qc_rule_group_versions DROP COLUMN IF EXISTS target_field_code;
