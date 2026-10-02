-- ============================================================================
-- 000023_scene_menus —— 场景菜单（由 workflow 侧上报，按租户+权限动态展示）
--   来源：25 §三（菜单）、29 §三（本编号登记）
--   口径来源：业务方 2026-10-02——参考实现有"儿童采集/儿童回填/儿童质控结果"这类场景菜单，
--             这些场景由 python workflow（docker 侧）执行，故菜单也应由那边上报。
--
-- 安全设计（关键，写在最前面）：
--   1. `target_kind=internal_route` 的 target **必须是平台已注册路由白名单中的值**
--      （校验在服务层，见 scene_menu_service.go）——否则外部可往菜单里塞任意入口；
--   2. `external_url` 仅允许 https 且域名在白名单内，前端渲染时**标注"外部链接"**；
--   3. `permission_code` 必须是平台已存在的权限点，避免出现"谁都能点、点开 403"的空菜单；
--   4. 平台侧可停用/删除上报菜单（is_enabled / 删除），操作留审计。
--
-- 幂等：唯一键 (tenant_id, scene_code)；workflow 重复上报同一 scene_code 走 upsert
-- （部署时上报一次、变更时再报，都不会产生重复菜单）。
-- ============================================================================

CREATE TABLE IF NOT EXISTS scene_menus (
    id              BIGSERIAL PRIMARY KEY,
    tenant_id       BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    -- 场景编码（租户内唯一；workflow 侧稳定标识，重复上报据此 upsert）
    scene_code      VARCHAR(100) NOT NULL,
    title           VARCHAR(100) NOT NULL,
    -- 归属分组（如"儿童档案"）；为空时前端归入"业务场景"
    group_title     VARCHAR(100),
    icon            VARCHAR(50),
    -- internal_route=平台内路由（须在白名单内）| external_url=外部地址（须 https + 域名白名单）
    target_kind     VARCHAR(20) NOT NULL DEFAULT 'internal_route',
    target          VARCHAR(500) NOT NULL,
    -- 可见所需的权限点（必须是平台已存在权限点）
    permission_code VARCHAR(100),
    sort_order      INTEGER NOT NULL DEFAULT 0,
    is_enabled      BOOLEAN NOT NULL DEFAULT TRUE,
    -- 上报方标识（如 workflow_code），用于排查"这条菜单是谁报的"
    source          VARCHAR(100),
    reported_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT scene_menus_tenant_code_key UNIQUE (tenant_id, scene_code),
    CONSTRAINT scene_menus_target_kind_check CHECK (target_kind IN ('internal_route', 'external_url'))
);

COMMENT ON TABLE scene_menus IS '场景菜单：由 workflow 侧上报，平台按租户+权限动态展示（25 §三）。';
COMMENT ON COLUMN scene_menus.target IS 'internal_route 时须为平台已注册路由；external_url 时须为 https 且域名白名单内。';
COMMENT ON COLUMN scene_menus.source IS '上报方（workflow_code 等），便于追溯菜单来源。';

CREATE INDEX IF NOT EXISTS idx_scene_menus_tenant
    ON scene_menus (tenant_id, group_title, sort_order, id);
