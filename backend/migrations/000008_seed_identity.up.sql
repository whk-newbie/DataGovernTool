-- ============================================================================
-- 000008_seed_identity —— 权限点、默认角色与演示租户种子
--   来源：19 §二（权限点目录单一权威）、19 §三（默认角色与职责分离矩阵）、
--         19 §六（seed 脚本：008 permissions / 009 roles / 010 role_permissions 合并为本文件）、
--         01 §2（身份表）、29 §三（本编号登记）
--
-- 内容：
--   1. permissions：65 个权限点（resource:action），带 group_code 供前端分组；
--   2. roles：platform_admin（tenant_id NULL 平台级）+ 7 个租户级角色；
--   3. role_permissions：按 19 §3.1 矩阵映射；
--   4. 演示数据：租户 demo、组织树（总部/质控科）、3 个用户与角色绑定
--      （sysadmin 平台管理员 / admin 租户管理员 / org_user 机构范围用户）。
--
-- 安全提示（20 §五、§十四）：
--   - 默认口令仅用于本地与演示环境，**首次登录后必须修改**；
--   - 口令以 bcrypt（cost=12）存储，明文不落库、不入日志；
--   - 生产环境应删除演示租户/用户，改由平台管理员 API 创建（M1 后续接口）。
--     默认口令：sysadmin=Platform@12345，admin=Admin@12345，org_user=Admin@12345。
--
-- 幂等：全部 INSERT ... ON CONFLICT DO NOTHING / DO UPDATE，可重复执行。
-- ============================================================================

-- 种子写入需要跨租户权限：显式声明为本会话的平台管理员（RLS WITH CHECK 放行）。
SELECT set_config('app.platform_admin', 'true', FALSE);

-- ============================================================================
-- 1. 权限点（19 §二，resource:action 单一权威）
-- ============================================================================
INSERT INTO permissions (code, name, resource, action, group_code, description)
SELECT code, name, resource, action, group_code, description
FROM (VALUES
    -- system：用户/角色/租户管理
    ('system:user.manage',      '用户管理',        'system',   'user.manage',      'system',   '用户的增删改与状态管理'),
    ('system:role.manage',      '角色管理',        'system',   'role.manage',      'system',   '角色与权限点分配'),
    ('system:tenant.manage',    '租户管理',        'system',   'tenant.manage',    'system',   '租户开通/停用/配额'),
    -- org：组织树
    ('org:view',                '组织查看',        'org',      'view',             'org',      '查看组织树'),
    ('org:manage',              '组织管理',        'org',      'manage',           'org',      '组织单元维护'),
    -- workflow：工作流版本（17 联动）
    ('workflow:view',           '工作流查看',      'workflow', 'view',             'workflow', '查看工作流版本'),
    ('workflow:create',         '工作流创建',      'workflow', 'create',           'workflow', '创建/编辑工作流草稿'),
    ('workflow:publish',        '工作流发布',      'workflow', 'publish',          'workflow', '发布工作流版本（高风险）'),
    ('workflow:deprecate',      '工作流停用',      'workflow', 'deprecate',        'workflow', '停用工作流版本（高风险）'),
    -- agent：Agent 管理（16 联动）
    ('agent:view',              'Agent 查看',       'agent',    'view',             'agent',    '查看 Agent 列表与状态'),
    ('agent:manage',            'Agent 管理',       'agent',    'manage',           'agent',    'Agent 配置维护'),
    ('agent:register',          'Agent 注册',       'agent',    'register',         'agent',    '签发注册令牌/证书'),
    ('agent:dispatch',          'Agent 调度',       'agent',    'dispatch',         'agent',    '下发任务给指定 Agent'),
    ('agent:revoke',            'Agent 吊销',       'agent',    'revoke',           'agent',    '吊销 Agent 凭证（高风险）'),
    -- asset：资产与契约生命周期（17 仲裁）
    ('asset:view',              '资产查看',        'asset',    'view',             'asset',    '查看资产与契约'),
    ('asset:create',            '资产创建',        'asset',    'create',           'asset',    '登记资产/采集契约'),
    ('asset:contract.review',   '契约复核',        'asset',    'contract.review',  'asset',    '契约变更复核'),
    ('asset:contract.publish',  '契约发布',        'asset',    'contract.publish', 'asset',    '契约发布（高风险）'),
    ('asset:contract.deprecate','契约停用',        'asset',    'contract.deprecate','asset',   '契约停用（高风险）'),
    -- task：任务下发/取消（14）
    ('task:view',               '任务查看',        'task',     'view',             'task',     '查看任务与批次'),
    ('task:dispatch',           '任务下发',        'task',     'dispatch',         'task',     '下发采集/回填任务（关键动作）'),
    ('task:cancel',             '任务取消',        'task',     'cancel',           'task',     '取消未完成任务'),
    -- batch：批次封存（18 finalizer 联动）
    ('batch:view',              '批次查看',        'batch',    'view',             'batch',    '查看批次与收敛状态'),
    ('batch:seal',              '批次封存',        'batch',    'seal',             'batch',    '封存批次（关键动作）'),
    ('batch:unseal',            '批次解封',        'batch',    'unseal',           'batch',    '解封批次（高风险）'),
    -- qc_rule：规则（职责分离核心，12）
    ('qc_rule:view',            '规则查看',        'qc_rule',  'view',             'qc',       '查看规则与版本'),
    ('qc_rule:create',          '规则新建',        'qc_rule',  'create',           'qc',       '新建规则草稿'),
    ('qc_rule:edit',            '规则编辑',        'qc_rule',  'edit',             'qc',       '编辑规则草稿（仅 draft）'),
    ('qc_rule:test',            '规则试跑',        'qc_rule',  'test',             'qc',       '沙盒试跑规则 SQL'),
    ('qc_rule:publish',         '规则发布',        'qc_rule',  'publish',          'qc',       '发布规则版本（后端强校验）'),
    ('qc_rule:deprecate',       '规则停用',        'qc_rule',  'deprecate',        'qc',       '停用/删除规则版本（高风险）'),
    ('qc_rule:import',          '规则导入',        'qc_rule',  'import',           'qc',       'Excel/YAML 批量导入'),
    ('qc_rule:export',          '规则导出',        'qc_rule',  'export',           'qc',       '导出规则配置'),
    -- qc_rule_group：规则组
    ('qc_rule_group:view',      '规则组查看',      'qc_rule_group', 'view',        'qc',       '查看规则组'),
    ('qc_rule_group:edit',      '规则组编辑',      'qc_rule_group', 'edit',        'qc',       '编辑规则组与成员关系'),
    ('qc_rule_group:publish',   '规则组发布',      'qc_rule_group', 'publish',     'qc',       '发布规则组版本'),
    ('qc_rule_group:import',    '规则组导入',      'qc_rule_group', 'import',      'qc',       '导入规则组'),
    ('qc_rule_group:export',    '规则组导出',      'qc_rule_group', 'export',      'qc',       '导出规则组'),
    -- qc_template：模板与绑定
    ('qc_template:view',        '模板查看',        'qc_template', 'view',          'qc',       '查看质控模板'),
    ('qc_template:edit',        '模板编辑',        'qc_template', 'edit',          'qc',       '编辑模板草稿'),
    ('qc_template:publish',     '模板发布',        'qc_template', 'publish',       'qc',       '发布模板版本'),
    ('qc_template:import',      '模板导入',        'qc_template', 'import',        'qc',       '导入模板'),
    ('qc_template:export',      '模板导出',        'qc_template', 'export',        'qc',       '导出模板'),
    ('qc_template:bind',        '模板绑定',        'qc_template', 'bind',          'qc',       '绑定规则/规则组到模板'),
    -- qc_run：质控运行
    ('qc_run:view',             '质控查看',        'qc_run',   'view',             'qc',       '查看质控运行与结果'),
    ('qc_run:execute',          '质控执行',        'qc_run',   'execute',          'qc',       '发起质控运行'),
    ('qc_run:cancel',           '质控取消',        'qc_run',   'cancel',           'qc',       '取消质控运行'),
    -- qc_issue：问题处理
    ('qc_issue:view',           '问题查看',        'qc_issue', 'view',             'qc',       '查看质控问题'),
    ('qc_issue:resolve',        '问题处理',        'qc_issue', 'resolve',          'qc',       '标记问题已处理'),
    ('qc_issue:waive',          '问题豁免',        'qc_issue', 'waive',            'qc',       '豁免质控问题（高风险）'),
    -- qc_export_profile
    ('qc_export_profile:view',  '导出配置查看',    'qc_export_profile', 'view',     'qc',       '查看导出配置'),
    ('qc_export_profile:edit',  '导出配置编辑',    'qc_export_profile', 'edit',     'qc',       '编辑导出配置'),
    -- qc_package：规则包（12 §5.7）
    ('qc_package:import',       '规则包导入',      'qc_package', 'import',         'qc',       '导入规则包（关键动作）'),
    ('qc_package:preview',      '规则包预览',      'qc_package', 'preview',        'qc',       '导入前预览差异'),
    ('qc_package:recheck',      '规则包复核',      'qc_package', 'recheck',        'qc',       '复核规则包'),
    ('qc_package:export',       '规则包导出',      'qc_package', 'export',         'qc',       '导出规则包（关键动作）'),
    -- dictionary
    ('dictionary:view',         '字典查看',        'dictionary', 'view',           'dictionary', '查看数据字典'),
    ('dictionary:manage',       '字典管理',        'dictionary', 'manage',         'dictionary', '维护数据字典'),
    -- audit（11）
    ('audit:view',              '审计查看',        'audit',    'view',             'audit',    '检索操作审计与变更日志'),
    ('audit:export',            '审计导出',        'audit',    'export',           'audit',    '导出审计记录（关键动作）'),
    -- task_log（11）
    ('task_log:view',           '运行日志查看',    'task_log', 'view',             'log',      '查看任务运行日志'),
    ('task_log:export',         '运行日志导出',    'task_log', 'export',           'log',      '导出任务运行日志'),
    -- artifact
    ('artifact:download',       '文件下载',        'artifact', 'download',         'artifact', '下载产物/截图/导出文件'),
    ('artifact:manage',         '文件管理',        'artifact', 'manage',           'artifact', '产物清理与生命周期'),
    -- setting
    ('setting:manage',          '平台配置',        'setting',  'manage',           'setting',  '平台级配置维护')
) AS seed(code, name, resource, action, group_code, description)
ON CONFLICT (code) DO UPDATE
    SET name        = EXCLUDED.name,
        resource    = EXCLUDED.resource,
        action      = EXCLUDED.action,
        group_code  = EXCLUDED.group_code;

-- ============================================================================
-- 2. 演示租户与组织树
-- ============================================================================
INSERT INTO tenants (code, name, display_name, description, status, created_by)
VALUES ('demo', '演示租户', '演示租户', '本地/演示环境默认租户（生产环境请删除）', 'active', 'seed:000008')
ON CONFLICT (code) DO NOTHING;

-- 组织树：总部（root）→ 质控科（child）。path 依赖自增 id，故先插入再回填。
INSERT INTO org_units (tenant_id, code, name, path, level, sort_order, org_type, status)
SELECT t.id, 'HQ', '总部', '/', 0, 1, 'group', 'active'
FROM tenants t WHERE t.code = 'demo'
ON CONFLICT (tenant_id, code) DO NOTHING;

UPDATE org_units SET path = '/' || id
WHERE tenant_id = (SELECT id FROM tenants WHERE code = 'demo') AND code = 'HQ' AND path = '/';

INSERT INTO org_units (tenant_id, code, name, path, level, sort_order, org_type, status)
SELECT root.tenant_id, 'QC', '质控科', root.path || '/' || 'QC', 1, 1, 'department', 'active'
FROM org_units root
WHERE root.code = 'HQ'
  AND root.tenant_id = (SELECT id FROM tenants WHERE code = 'demo')
ON CONFLICT (tenant_id, code) DO NOTHING;

-- 回填子节点 path（用 id 构成层级路径，便于 GIST 前缀检索）
UPDATE org_units child
SET path = parent.path || '/' || child.id
FROM org_units parent
WHERE child.code = 'QC'
  AND parent.code = 'HQ'
  AND child.tenant_id = parent.tenant_id
  AND child.path NOT LIKE parent.path || '/%';

-- ============================================================================
-- 3. 默认角色（19 §3.1）
--    平台级：tenant_id NULL；租户级：租户 demo 下
-- ============================================================================
INSERT INTO roles (tenant_id, code, name, description, is_system)
SELECT NULL, 'platform_admin', '平台管理员', '平台级系统/租户/审计管理（tenant_id NULL，平台行）', TRUE
ON CONFLICT (tenant_id, code) DO NOTHING;

INSERT INTO roles (tenant_id, code, name, description, is_system)
SELECT t.id, seed.code, seed.name, seed.description, TRUE
FROM tenants t
CROSS JOIN (VALUES
    ('tenant_admin', '租户管理员', '租户内全权（不含平台系统管理）'),
    ('qc_manager',   '质控管理员', '质控配置负责人：规则/模板/规则组 编辑与发布'),
    ('qc_reviewer',  '质控复核人', '复核人：与编辑职责分离，负责复核与契约审阅'),
    ('qc_operator',  '质控操作员', '执行质控运行并处理问题'),
    ('data_operator','数据操作员', '任务下发与批次操作'),
    ('auditor',      '审计员',     '只读审计与运行日志，无写权限'),
    ('org_qc_user',  '机构质控用户', '机构范围内数据操作员（org_unit_scope_ids 裁剪）')
) AS seed(code, name, description)
WHERE t.code = 'demo'
ON CONFLICT (tenant_id, code) DO NOTHING;

-- ============================================================================
-- 4. 角色-权限映射（19 §3.1 矩阵）
-- ============================================================================

-- 4.1 platform_admin：system:* + org:* + audit:* + setting:manage + dictionary:*
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id
FROM roles r
JOIN permissions p ON (
       p.resource IN ('system', 'org', 'audit', 'dictionary') OR p.code = 'setting:manage'
     )
WHERE r.code = 'platform_admin' AND r.tenant_id IS NULL
ON CONFLICT (role_id, permission_id) DO NOTHING;

-- 4.2 tenant_admin：除平台级 system:tenant.manage 与 setting:manage 外的全部权限
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id
FROM roles r
JOIN tenants t ON t.id = r.tenant_id AND t.code = 'demo'
JOIN permissions p ON p.code NOT IN ('system:tenant.manage', 'setting:manage')
WHERE r.code = 'tenant_admin'
ON CONFLICT (role_id, permission_id) DO NOTHING;

-- 4.3 qc_manager：质控配置全流程（含 test/publish/deprecate/import/export）
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id
FROM roles r
JOIN tenants t ON t.id = r.tenant_id AND t.code = 'demo'
JOIN permissions p ON (
       p.resource IN ('qc_rule', 'qc_rule_group', 'qc_template')
    OR p.code IN (
        'qc_export_profile:view', 'qc_export_profile:edit',
        'qc_run:view',
        'qc_package:import', 'qc_package:preview', 'qc_package:export',
        'dictionary:view', 'asset:view', 'audit:view'
    )
)
WHERE r.code = 'qc_manager'
ON CONFLICT (role_id, permission_id) DO NOTHING;

-- 4.4 qc_reviewer：只读质控 + 复核/预览 + 契约复核（无 publish/edit）
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id
FROM roles r
JOIN tenants t ON t.id = r.tenant_id AND t.code = 'demo'
JOIN permissions p ON p.code IN (
    'qc_rule:view', 'qc_rule_group:view', 'qc_template:view', 'qc_run:view',
    'qc_package:preview', 'qc_package:recheck',
    'asset:view', 'asset:contract.review',
    'audit:view', 'dictionary:view'
)
WHERE r.code = 'qc_reviewer'
ON CONFLICT (role_id, permission_id) DO NOTHING;

-- 4.5 qc_operator：执行质控与处理问题
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id
FROM roles r
JOIN tenants t ON t.id = r.tenant_id AND t.code = 'demo'
JOIN permissions p ON p.code IN (
    'qc_run:view', 'qc_run:execute', 'qc_run:cancel',
    'qc_issue:view', 'qc_issue:resolve', 'qc_issue:waive',
    'qc_rule:view', 'qc_template:view', 'task_log:view',
    'asset:view', 'dictionary:view'
)
WHERE r.code = 'qc_operator'
ON CONFLICT (role_id, permission_id) DO NOTHING;

-- 4.6 data_operator：任务下发与批次操作
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id
FROM roles r
JOIN tenants t ON t.id = r.tenant_id AND t.code = 'demo'
JOIN permissions p ON p.code IN (
    'task:view', 'task:dispatch', 'task:cancel',
    'batch:view', 'batch:seal',
    'agent:view', 'agent:dispatch',
    'workflow:view', 'asset:view', 'task_log:view', 'artifact:download'
)
WHERE r.code = 'data_operator'
ON CONFLICT (role_id, permission_id) DO NOTHING;

-- 4.7 auditor：只读审计与日志（无任何写权限）
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id
FROM roles r
JOIN tenants t ON t.id = r.tenant_id AND t.code = 'demo'
JOIN permissions p ON p.code IN (
    'audit:view', 'audit:export',
    'task_log:view', 'task_log:export',
    'artifact:download', 'task:view', 'batch:view', 'qc_run:view'
)
WHERE r.code = 'auditor'
ON CONFLICT (role_id, permission_id) DO NOTHING;

-- 4.8 org_qc_user：机构范围内的最小读写（数据范围由 org_unit_scope_ids 再裁剪）
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id
FROM roles r
JOIN tenants t ON t.id = r.tenant_id AND t.code = 'demo'
JOIN permissions p ON p.code IN (
    'task:view', 'batch:view', 'task_log:view',
    'qc_issue:view', 'qc_run:view',
    'asset:view', 'dictionary:view'
)
WHERE r.code = 'org_qc_user'
ON CONFLICT (role_id, permission_id) DO NOTHING;

-- ============================================================================
-- 5. 演示用户（口令为 bcrypt cost=12；首次登录后必须修改）
-- ============================================================================
--    sysadmin / Platform@12345  平台管理员（users.is_platform_admin = TRUE）
--    admin    / Admin@12345     演示租户管理员
--    org_user / Admin@12345     机构范围用户（org_unit_scope_ids = 质控科）
INSERT INTO users (username, email, password_hash, full_name, is_active, is_platform_admin)
VALUES
    ('sysadmin', 'sysadmin@example.com', '$2a$12$rEkWyC94vE9vquVVGZKHBOD0lLi.lxOmQucN5oYMzlNmzVtAz2bSu', '平台管理员', TRUE, TRUE),
    ('admin', 'admin@example.com', '$2a$12$N5CuySCG5Hng2mc/zfeX6uCjUa2dZc7kN.1iD5/ApfFvKJ/j/OHUe', '演示租户管理员', TRUE, FALSE),
    ('org_user', 'org_user@example.com', '$2a$12$N5CuySCG5Hng2mc/zfeX6uCjUa2dZc7kN.1iD5/ApfFvKJ/j/OHUe', '机构质控用户', TRUE, FALSE)
ON CONFLICT (username) DO NOTHING;

-- 5.1 用户-租户关系（平台管理员也落在演示租户，便于统一走成员关系绑定角色）
INSERT INTO user_tenant_memberships (user_id, tenant_id, status)
SELECT u.id, t.id, 'active'
FROM users u
JOIN tenants t ON t.code = 'demo'
WHERE u.username IN ('sysadmin', 'admin', 'org_user')
ON CONFLICT (user_id, tenant_id) DO NOTHING;

-- 5.2 组织成员关系：admin → 总部；org_user → 质控科（is_primary）
INSERT INTO org_unit_memberships (user_tenant_membership_id, org_unit_id, is_primary)
SELECT utm.id, ou.id, TRUE
FROM user_tenant_memberships utm
JOIN users u ON u.id = utm.user_id
JOIN tenants t ON t.id = utm.tenant_id AND t.code = 'demo'
JOIN org_units ou ON ou.tenant_id = t.id
WHERE (u.username = 'admin' AND ou.code = 'HQ')
   OR (u.username = 'org_user' AND ou.code = 'QC')
ON CONFLICT (user_tenant_membership_id, org_unit_id) DO NOTHING;

-- 5.3 角色绑定：sysadmin→platform_admin；admin→tenant_admin；org_user→org_qc_user（限质控科）
INSERT INTO user_role_bindings (user_tenant_membership_id, role_id, org_unit_scope_ids, created_by)
SELECT utm.id, r.id, NULL, 'seed:000008'
FROM user_tenant_memberships utm
JOIN users u ON u.id = utm.user_id
JOIN roles r ON r.code = 'platform_admin' AND r.tenant_id IS NULL
WHERE u.username = 'sysadmin'
ON CONFLICT (user_tenant_membership_id, role_id) DO NOTHING;

INSERT INTO user_role_bindings (user_tenant_membership_id, role_id, org_unit_scope_ids, created_by)
SELECT utm.id, r.id, NULL, 'seed:000008'
FROM user_tenant_memberships utm
JOIN users u ON u.id = utm.user_id
JOIN roles r ON r.code = 'tenant_admin' AND r.tenant_id = utm.tenant_id
WHERE u.username = 'admin'
ON CONFLICT (user_tenant_membership_id, role_id) DO NOTHING;

-- org_user 的数据范围限制为质控科（org_unit_scope_ids 非 NULL → 服务端强制裁剪，19 §4.2）
INSERT INTO user_role_bindings (user_tenant_membership_id, role_id, org_unit_scope_ids, created_by)
SELECT utm.id, r.id, ARRAY[ou.id]::BIGINT[], 'seed:000008'
FROM user_tenant_memberships utm
JOIN users u ON u.id = utm.user_id
JOIN roles r ON r.code = 'org_qc_user' AND r.tenant_id = utm.tenant_id
JOIN org_units ou ON ou.tenant_id = utm.tenant_id AND ou.code = 'QC'
WHERE u.username = 'org_user'
ON CONFLICT (user_tenant_membership_id, role_id) DO NOTHING;

-- ============================================================================
-- 6. 种子自检（写入失败时让迁移直接失败，避免"静默半成品"）
-- ============================================================================
DO $$
DECLARE
    perm_count INT;
    role_count INT;
    user_count INT;
BEGIN
    SELECT COUNT(*) INTO perm_count FROM permissions;
    SELECT COUNT(*) INTO role_count FROM roles;
    SELECT COUNT(*) INTO user_count FROM users;

    IF perm_count < 65 THEN
        RAISE EXCEPTION '000008: 权限点种子不足，期望 >= 65，实际 %', perm_count;
    END IF;
    IF role_count < 8 THEN
        RAISE EXCEPTION '000008: 角色种子不足，期望 >= 8，实际 %', role_count;
    END IF;
    IF user_count < 3 THEN
        RAISE EXCEPTION '000008: 演示用户种子不足，期望 >= 3，实际 %', user_count;
    END IF;

    RAISE NOTICE '000008: 权限点=%，角色=%，用户=%', perm_count, role_count, user_count;
END;
$$;
