-- ============================================================================
-- 000024_scene_menu_org_scope —— 场景菜单增加机构维度
--   来源：25 §三、29 §三（本编号登记）
--   口径来源：业务方 2026-10-02 后续项——"同一租户下不同机构可能需要看不同场景"。
--
-- 为什么需要：现有过滤只到"租户 + 权限"。但同一租户内不同机构（如不同院区）的业务场景
-- 可能不同：A 院区有"儿童档案"场景、B 院区没有。若只按租户展示，B 院区用户会看到一个
-- 点进去没数据的空入口。
--
-- 语义（明确写死，避免误解）：
--   - `org_unit_scope_ids` 为 NULL 或空数组 → **全租户可见**（默认，兼容既有数据与上报方不声明的情况）；
--   - 非空 → 仅当用户的机构范围与该数组有交集时可见；
--   - 用户机构范围为"全租户"（claims.OrgUnitScopes 为空）→ 视为可见（不因未分配机构而看不到菜单）。
-- ============================================================================

ALTER TABLE scene_menus
    ADD COLUMN IF NOT EXISTS org_unit_scope_ids BIGINT[];

COMMENT ON COLUMN scene_menus.org_unit_scope_ids IS
    '可见机构范围：NULL/空=全租户可见；非空=与用户机构范围有交集才可见（机构维度过滤）。';

-- 机构维度过滤为数组包含判断，用 GIN 索引支撑（菜单量小，但过滤发生在每次渲染）。
CREATE INDEX IF NOT EXISTS idx_scene_menus_org_scope
    ON scene_menus USING GIN (org_unit_scope_ids) WHERE org_unit_scope_ids IS NOT NULL;
