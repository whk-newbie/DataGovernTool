-- 迁移: 000001_init_identity
-- 依据: 01-database-schema-design.md §2；修订: 15 §4.1、19 §六
--
-- 回滚：按建表反序 DROP 身份与权限模块 9 张表（CASCADE 解除外键依赖）。
--   反序：user_role_bindings → role_permissions → permissions → roles →
--         org_unit_memberships → org_units → user_tenant_memberships → tenants → users
-- 说明：本迁移只建表，故回滚只删表；不 DROP EXTENSION pg_trgm
--   （扩展为库级共享对象，可能被其它迁移或表使用）。

DROP TABLE IF EXISTS user_role_bindings CASCADE;

DROP TABLE IF EXISTS role_permissions CASCADE;

DROP TABLE IF EXISTS permissions CASCADE;

DROP TABLE IF EXISTS roles CASCADE;

DROP TABLE IF EXISTS org_unit_memberships CASCADE;

DROP TABLE IF EXISTS org_units CASCADE;

DROP TABLE IF EXISTS user_tenant_memberships CASCADE;

DROP TABLE IF EXISTS tenants CASCADE;

DROP TABLE IF EXISTS users CASCADE;

