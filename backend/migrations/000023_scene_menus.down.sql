-- ============================================================================
-- 000023_scene_menus（回滚）
--   生产遵循 forward-only；本文件用于本地 up→down→up 往返演练。
-- ============================================================================

DROP INDEX IF EXISTS idx_scene_menus_tenant;
DROP TABLE IF EXISTS scene_menus;
