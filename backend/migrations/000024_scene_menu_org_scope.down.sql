-- ============================================================================
-- 000024_scene_menu_org_scope（回滚）
--   生产遵循 forward-only；本文件用于本地 up→down→up 往返演练。
-- ============================================================================

DROP INDEX IF EXISTS idx_scene_menus_org_scope;
ALTER TABLE scene_menus DROP COLUMN IF EXISTS org_unit_scope_ids;
