-- ============================================================================
-- 000014_export_approvals（回滚）
--   生产遵循 forward-only；本文件用于本地演练（up→down→up 往返，26 号要求）。
-- ============================================================================

-- 权限点与其角色授予一并回收。
DELETE FROM role_permissions
WHERE permission_id IN (SELECT id FROM permissions WHERE code = 'export:approve');
DELETE FROM permissions WHERE code = 'export:approve';

DROP TABLE IF EXISTS export_approvals;
