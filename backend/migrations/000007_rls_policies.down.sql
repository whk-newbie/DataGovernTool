-- ============================================================================
-- 000007_rls_policies（回滚）
--   说明：仅回滚本迁移引入的策略/角色/函数；不改表结构与业务数据。
--   forward-only 原则下生产不回滚（15/17 冻结语义），本文件供本地开发与演练。
-- ============================================================================

-- ============================================================================
-- 1. 移除所有含 tenant_id 表的策略并关闭 RLS
-- ============================================================================
DO $$
DECLARE
    tbl RECORD;
    reverted INT := 0;
BEGIN
    FOR tbl IN
        SELECT c.oid::regclass AS target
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
        EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON %s', tbl.target);
        EXECUTE format('DROP POLICY IF EXISTS tenant_isolation_readonly ON %s', tbl.target);
        EXECUTE format('ALTER TABLE %s NO FORCE ROW LEVEL SECURITY', tbl.target);
        EXECUTE format('ALTER TABLE %s DISABLE ROW LEVEL SECURITY', tbl.target);
        reverted := reverted + 1;
    END LOOP;

    RAISE NOTICE '000007 down: 已回滚 RLS 策略的表数量 = %', reverted;
END;
$$;

-- ============================================================================
-- 2. 撤销授权并删除角色
-- ============================================================================
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'app_rw') THEN
        EXECUTE 'REVOKE ALL ON ALL TABLES IN SCHEMA public FROM app_rw';
        EXECUTE 'REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM app_rw';
        EXECUTE 'REVOKE ALL ON SCHEMA public FROM app_rw';
        EXECUTE 'ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE ALL ON TABLES FROM app_rw';
        EXECUTE 'ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE ALL ON SEQUENCES FROM app_rw';
        EXECUTE 'DROP ROLE app_rw';
    END IF;

    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'readonly_role') THEN
        EXECUTE 'REVOKE ALL ON ALL TABLES IN SCHEMA public FROM readonly_role';
        EXECUTE 'REVOKE ALL ON SCHEMA public FROM readonly_role';
        EXECUTE 'ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE ALL ON TABLES FROM readonly_role';
        EXECUTE 'DROP ROLE readonly_role';
    END IF;
END;
$$;

-- ============================================================================
-- 3. 删除函数
-- ============================================================================
DROP FUNCTION IF EXISTS app_apply_tenant_rls(REGCLASS);
DROP FUNCTION IF EXISTS app_is_platform_admin();
DROP FUNCTION IF EXISTS app_current_tenant();
