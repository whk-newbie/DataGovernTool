-- ============================================================================
-- 000017_qc_parent_binding（回滚）
--   生产遵循 forward-only；本文件用于本地演练（up→down→up 往返）。
-- ============================================================================

DROP INDEX IF EXISTS idx_qrgv_target_asset;
DROP INDEX IF EXISTS idx_qrv_target_asset;
DROP INDEX IF EXISTS idx_qrgv_template;
DROP INDEX IF EXISTS idx_qrv_rule_group;
ALTER TABLE qc_rule_group_versions DROP COLUMN IF EXISTS target_asset_code;
ALTER TABLE qc_rule_group_versions DROP COLUMN IF EXISTS template_version_id;
ALTER TABLE qc_rule_versions DROP COLUMN IF EXISTS target_asset_code;
ALTER TABLE qc_rule_versions DROP COLUMN IF EXISTS rule_group_version_id;
