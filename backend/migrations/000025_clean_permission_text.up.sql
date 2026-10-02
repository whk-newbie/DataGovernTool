-- ============================================================================
-- 000025_clean_permission_text —— 清理权限目录文案里的设计文档引用
--   来源：29 §三（本编号登记）
--   口径来源：业务方 2026-10-02——界面不应出现章节引用这类内部文字。
--
-- 背景（为什么需要数据迁移而不只是改代码）：权限点的 `name` / `description` 存在**数据库**里
-- （000008/000014 等迁移 seed 写入），界面直接展示，故前端的文本清理扫不到它们。
-- 本次既修数据，也在 000014 里同步修正 seed 文案（新环境不再写入引用）。
--
-- 说明：**只清理用户可见文案里的引用**，不动 code/resource/action 等结构字段
-- （它们是被代码引用的标识，改了会断）。
-- ============================================================================

UPDATE permissions
SET description = '批准/驳回导出申请（含明文列或超机构范围的导出必经审批）'
WHERE code = 'export:approve'
  AND description LIKE '%§%';

-- 兜底：其他权限点若也含引用，统一去掉"（……§……）"形式的括号片段。
UPDATE permissions
SET description = regexp_replace(description, '（[^（）]*§[^（）]*）', '', 'g')
WHERE description LIKE '%§%';

UPDATE permissions
SET name = regexp_replace(name, '（[^（）]*§[^（）]*）', '', 'g')
WHERE name LIKE '%§%';
