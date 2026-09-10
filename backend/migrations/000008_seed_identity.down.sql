-- ============================================================================
-- 000008_seed_identity（回滚）
--   仅删除本迁移写入的种子数据（演示租户/用户/角色/权限点），不动其它数据。
--   说明：生产遵循 forward-only，本文件用于本地重放与演练。
--   删除顺序按外键依赖自底向上：绑定 → 成员 → 用户/角色 → 组织 → 租户 → 权限点。
-- ============================================================================

SELECT set_config('app.platform_admin', 'true', FALSE);

-- 1. 角色绑定与成员关系（仅限演示用户）
DELETE FROM user_role_bindings urb
USING user_tenant_memberships utm, users u
WHERE urb.user_tenant_membership_id = utm.id
  AND utm.user_id = u.id
  AND u.username IN ('sysadmin', 'admin', 'org_user')
  AND urb.created_by = 'seed:000008';

DELETE FROM org_unit_memberships oum
USING user_tenant_memberships utm, users u
WHERE oum.user_tenant_membership_id = utm.id
  AND utm.user_id = u.id
  AND u.username IN ('sysadmin', 'admin', 'org_user');

-- 2. 角色-权限映射（演示租户下角色 + 平台级默认角色）
DELETE FROM role_permissions rp
USING roles r
WHERE rp.role_id = r.id
  AND (r.tenant_id IS NULL AND r.code = 'platform_admin')
  OR (r.tenant_id = (SELECT id FROM tenants WHERE code = 'demo')
      AND r.code IN ('tenant_admin', 'qc_manager', 'qc_reviewer', 'qc_operator',
                     'data_operator', 'auditor', 'org_qc_user'));

-- 3. 演示用户与成员关系
DELETE FROM user_tenant_memberships utm
USING users u, tenants t
WHERE utm.user_id = u.id
  AND utm.tenant_id = t.id
  AND t.code = 'demo'
  AND u.username IN ('sysadmin', 'admin', 'org_user');

DELETE FROM users WHERE username IN ('sysadmin', 'admin', 'org_user');

-- 4. 角色、组织、租户
DELETE FROM roles
WHERE (tenant_id IS NULL AND code = 'platform_admin')
   OR (tenant_id = (SELECT id FROM tenants WHERE code = 'demo')
       AND code IN ('tenant_admin', 'qc_manager', 'qc_reviewer', 'qc_operator',
                    'data_operator', 'auditor', 'org_qc_user'));

DELETE FROM org_units WHERE tenant_id = (SELECT id FROM tenants WHERE code = 'demo');
DELETE FROM tenants WHERE code = 'demo';

-- 5. 权限点目录（平台级、无租户归属）
DELETE FROM permissions
WHERE code IN (
    'system:user.manage', 'system:role.manage', 'system:tenant.manage',
    'org:view', 'org:manage',
    'workflow:view', 'workflow:create', 'workflow:publish', 'workflow:deprecate',
    'agent:view', 'agent:manage', 'agent:register', 'agent:dispatch', 'agent:revoke',
    'asset:view', 'asset:create', 'asset:contract.review', 'asset:contract.publish', 'asset:contract.deprecate',
    'task:view', 'task:dispatch', 'task:cancel',
    'batch:view', 'batch:seal', 'batch:unseal',
    'qc_rule:view', 'qc_rule:create', 'qc_rule:edit', 'qc_rule:test', 'qc_rule:publish',
    'qc_rule:deprecate', 'qc_rule:import', 'qc_rule:export',
    'qc_rule_group:view', 'qc_rule_group:edit', 'qc_rule_group:publish', 'qc_rule_group:import', 'qc_rule_group:export',
    'qc_template:view', 'qc_template:edit', 'qc_template:publish', 'qc_template:import', 'qc_template:export', 'qc_template:bind',
    'qc_run:view', 'qc_run:execute', 'qc_run:cancel',
    'qc_issue:view', 'qc_issue:resolve', 'qc_issue:waive',
    'qc_export_profile:view', 'qc_export_profile:edit',
    'qc_package:import', 'qc_package:preview', 'qc_package:recheck', 'qc_package:export',
    'dictionary:view', 'dictionary:manage',
    'audit:view', 'audit:export',
    'task_log:view', 'task_log:export',
    'artifact:download', 'artifact:manage',
    'setting:manage'
);
