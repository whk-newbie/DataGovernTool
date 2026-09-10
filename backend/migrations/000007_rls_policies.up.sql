-- ============================================================================
-- 000007_rls_policies —— 多租户行级安全（RLS）策略与数据库角色
--   来源：15 §4.2（平台行对租户可见）、15 §4.3（readonly_role 提示）、
--         20 §六（合规：越权防护）、01 §1.5、29 §三（本编号登记）
--
-- 目标：
--   1. 任何「按租户隔离」的读写都必须显式携带租户上下文；
--      未设置上下文时**只**能看到平台行（tenant_id IS NULL）——即默认拒绝（deny-by-default）；
--   2. 平台行（tenant_id IS NULL）对租户会话只读可见、不可写；
--   3. 平台管理员通过 app.platform_admin 显式放行（跨租户运维、种子写入）；
--   4. 数据库角色与特权最小化：应用读写角色 app_rw、只读角色 readonly_role。
--
-- 租户上下文的设置方式（与 internal/pkg/database.SetTenantScope 一致）：
--   SELECT set_config('app.tenant_id', '<tenant_id>', true);        -- 事务级
--   SELECT set_config('app.platform_admin', 'true', true);          -- 平台管理员会话
--
-- 说明：
--   - 本迁移不改表结构、不写业务种子数据（种子见 000008）；
--   - 分区的 RLS 策略统一建在**分区父表**上（PG 语义：经父表访问时按父表策略过滤），
--     故遍历时跳过 relispartition = true 的分区本体；
--   - 动态创建的 capture_{asset_code} 表由运行时调用 app_apply_tenant_rls()（06 §4.2 / 15 §3.4），
--     该函数与遍历逻辑共用同一策略定义；
--   - 幂等：函数 CREATE OR REPLACE、角色/策略先判存在再建。
-- ============================================================================

-- ============================================================================
-- 1. 上下文读取函数
-- ============================================================================

-- app_current_tenant 返回当前会话的租户 id；未设置或非法值一律返回 NULL（默认拒绝）。
CREATE OR REPLACE FUNCTION app_current_tenant() RETURNS BIGINT
    LANGUAGE plpgsql STABLE AS $$
DECLARE
    raw TEXT;
BEGIN
    raw := NULLIF(current_setting('app.tenant_id', TRUE), '');
    IF raw IS NULL THEN
        RETURN NULL;
    END IF;
    RETURN raw::BIGINT;
EXCEPTION
    -- 非法租户上下文不做“猜测”，直接视为无租户（仅平台行可见）。
    WHEN invalid_text_representation THEN
        RETURN NULL;
END;
$$;

COMMENT ON FUNCTION app_current_tenant() IS '当前会话租户 id（app.tenant_id）；未设置/非法返回 NULL，用于 RLS USINC 判定（15 §4.2）。';

-- app_is_platform_admin 返回当前会话是否为平台管理员（app.platform_admin = 'true'）。
CREATE OR REPLACE FUNCTION app_is_platform_admin() RETURNS BOOLEAN
    LANGUAGE plpgsql STABLE AS $$
DECLARE
    raw TEXT;
BEGIN
    raw := LOWER(NULLIF(current_setting('app.platform_admin', TRUE), ''));
    RETURN raw IN ('true', 't', '1', 'yes', 'on');
END;
$$;

COMMENT ON FUNCTION app_is_platform_admin() IS '当前会话是否平台管理员（app.platform_admin）；用于 RLS 放行跨租户运维与种子写入（15 §4.2）。';

-- ============================================================================
-- 2. 数据库角色（最小特权）
--     说明：角色默认 NOLOGIN，由部署侧按需 ALTER ROLE ... LOGIN PASSWORD（§十四 密钥管理）。
--     应用可先用属主账号连接（M1），待部署切到 app_rw 后即获得强制的 RLS 隔离。
-- ============================================================================
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'app_rw') THEN
        CREATE ROLE app_rw NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'readonly_role') THEN
        -- 只读角色显式禁止 BYPASSRLS：15 §4.3 指出的「可直读全租户 PHI」缺口在此闭合。
        CREATE ROLE readonly_role NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
    END IF;
END;
$$;

GRANT USAGE ON SCHEMA public TO app_rw;
GRANT USAGE ON SCHEMA public TO readonly_role;

-- 现有表/序列授权；后续新建对象由 ALTER DEFAULT PRIVILEGES 覆盖（同一属主创建即生效）。
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO app_rw;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO app_rw;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO readonly_role;

ALTER DEFAULT PRIVILEGES IN SCHEMA public
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO app_rw;
ALTER DEFAULT PRIVILEGES IN SCHEMA public
    GRANT USAGE, SELECT ON SEQUENCES TO app_rw;
ALTER DEFAULT PRIVILEGES IN SCHEMA public
    GRANT SELECT ON TABLES TO readonly_role;

-- ============================================================================
-- 3. 统一策略应用函数（表清单遍历与动态建表共用）
-- ============================================================================
CREATE OR REPLACE FUNCTION app_apply_tenant_rls(target REGCLASS) RETURNS VOID
    LANGUAGE plpgsql AS $$
BEGIN
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', target);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', target);

    -- 应用读写角色：平台管理员全权；普通会话仅本租户行，且不可写平台行。
    EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON %s', target);
    EXECUTE format($fmt$
        CREATE POLICY tenant_isolation ON %s
            FOR ALL
            TO app_rw
            USING (
                app_is_platform_admin()
                OR tenant_id IS NULL
                OR tenant_id = app_current_tenant()
            )
            WITH CHECK (
                app_is_platform_admin()
                OR tenant_id = app_current_tenant()
            )
    $fmt$, target);

    -- 只读角色：与租户策略同构，仅 SELECT。
    EXECUTE format('DROP POLICY IF EXISTS tenant_isolation_readonly ON %s', target);
    EXECUTE format($fmt$
        CREATE POLICY tenant_isolation_readonly ON %s
            FOR SELECT
            TO readonly_role
            USING (
                tenant_id IS NULL
                OR tenant_id = app_current_tenant()
            )
    $fmt$, target);
END;
$$;

COMMENT ON FUNCTION app_apply_tenant_rls(REGCLASS) IS '对指定租户表启用强制 RLS 并创建 app_rw/readonly_role 策略；动态 capture_* 建表后需调用（06 §4.2 / 15 §3.4）。';

-- ============================================================================
-- 4. 为所有含 tenant_id 的表应用策略
--    跳过分区本体（策略建在分区父表上）
-- ============================================================================
DO $$
DECLARE
    tbl RECORD;
    applied INT := 0;
BEGIN
    FOR tbl IN
        SELECT c.oid::regclass AS target, c.relname
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = 'public'
          AND c.relkind = 'r'
          AND NOT c.relispartition
          AND EXISTS (
              SELECT 1 FROM pg_attribute a
              WHERE a.attrelid = c.oid
                AND a.attname = 'tenant_id'
                AND a.attnum > 0
                AND NOT a.attisdropped
          )
        ORDER BY c.relname
    LOOP
        PERFORM app_apply_tenant_rls(tbl.target);
        applied := applied + 1;
    END LOOP;

    RAISE NOTICE '000007: 已应用租户 RLS 策略的表数量 = %', applied;
END;
$$;
