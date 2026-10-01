-- ============================================================================
-- 000019_qc_config_enabled_flag（回滚）
--   生产遵循 forward-only；本文件用于本地 up→down→up 往返演练。
-- ============================================================================

DROP INDEX IF EXISTS idx_qtv_disabled;
DROP INDEX IF EXISTS idx_qrgv_disabled;
DROP INDEX IF EXISTS idx_qrv_disabled;
ALTER TABLE qc_template_versions DROP COLUMN IF EXISTS is_enabled;
ALTER TABLE qc_rule_group_versions DROP COLUMN IF EXISTS is_enabled;
ALTER TABLE qc_rule_versions DROP COLUMN IF EXISTS is_enabled;
