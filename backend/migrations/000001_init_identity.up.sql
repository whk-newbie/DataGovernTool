-- 迁移: 000001_init_identity
-- 依据: 01-database-schema-design.md §2；修订: 15 §4.1、19 §六
--
-- 内容：身份与权限模块基表（01 §2.1-§2.9，共 9 张）
--   users / tenants / user_tenant_memberships / org_units / org_unit_memberships
--   roles / permissions / role_permissions / user_role_bindings
--
-- 说明：
--   1) 本迁移只建表与索引，不建 RLS 策略（RLS 在后续迁移，见 15 §4.2、29 §三 008/009）；
--      含 tenant_id 的表为 user_tenant_memberships / org_units / roles，其 RLS 见 15 §4.2；
--      其余表无 tenant_id，租户隔离经外键链保证，不适用租户 RLS 策略。
--   2) roles 唯一约束按 15 §4.1 采用 PG15 的 UNIQUE NULLS NOT DISTINCT (tenant_id, code)，
--      使平台级角色（tenant_id IS NULL）同 code 也被去重拦截。
--   3) permissions 增加分组列 group_code（19 §六 分组用；文档原字段名 group 为 SQL 保留字）。
--   4) 本迁移不写种子数据（seed 008-010 见 19 §六）、不建分区。
--   5) 01 §2.1-§2.9 未定义任何 CHECK 约束（status 等取值仅以注释说明），故此处不加 CHECK。

-- org_units.path 的 GiST 索引使用 gist_trgm_ops，需 pg_trgm 扩展（01 §2.4）
CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- ===========================================================================
-- 2.1 users（用户）
-- ===========================================================================
CREATE TABLE IF NOT EXISTS users (
    id                BIGSERIAL    PRIMARY KEY,
    username          VARCHAR(150) NOT NULL UNIQUE,
    email             VARCHAR(255) NOT NULL UNIQUE,
    password_hash     VARCHAR(255) NOT NULL,
    full_name         VARCHAR(100),
    phone             VARCHAR(20),
    is_active         BOOLEAN      NOT NULL DEFAULT TRUE,
    is_platform_admin BOOLEAN      NOT NULL DEFAULT FALSE,
    last_login_at     TIMESTAMPTZ,
    created_at        TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_users_username ON users(username);
CREATE INDEX IF NOT EXISTS idx_users_email ON users(email);
CREATE INDEX IF NOT EXISTS idx_users_active ON users(is_active) WHERE is_active = TRUE;

COMMENT ON TABLE users IS '用户（全局身份表，无 tenant_id；租户归属见 user_tenant_memberships）。RLS 见 15 §4.2：本表不含 tenant_id，不建租户隔离策略（本迁移不建 RLS 策略）。';

-- ===========================================================================
-- 2.2 tenants（租户）
-- ===========================================================================
CREATE TABLE IF NOT EXISTS tenants (
    id           BIGSERIAL    PRIMARY KEY,
    code         VARCHAR(50)  NOT NULL UNIQUE,
    name         VARCHAR(200) NOT NULL,
    display_name VARCHAR(200),
    description  TEXT,
    status       VARCHAR(20)  NOT NULL DEFAULT 'active', -- active, suspended, archived
    settings     JSONB                 DEFAULT '{}',
    max_users    INT                   DEFAULT 100,
    max_agents   INT                   DEFAULT 50,
    created_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    created_by   VARCHAR(150)
);

CREATE INDEX IF NOT EXISTS idx_tenants_code ON tenants(code);
CREATE INDEX IF NOT EXISTS idx_tenants_status ON tenants(status);

COMMENT ON TABLE tenants IS '租户。RLS 见 15 §4.2：本表以 id 即租户标识，不含 tenant_id 列，不建租户隔离策略（本迁移不建 RLS 策略）。';

-- ===========================================================================
-- 2.3 user_tenant_memberships（用户租户关系）
-- ===========================================================================
CREATE TABLE IF NOT EXISTS user_tenant_memberships (
    id         BIGSERIAL   PRIMARY KEY,
    user_id    BIGINT      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    tenant_id  BIGINT      NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    status     VARCHAR(20) NOT NULL DEFAULT 'active', -- active, suspended, revoked
    joined_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(user_id, tenant_id)
);

CREATE INDEX IF NOT EXISTS idx_utm_user_tenant ON user_tenant_memberships(user_id, tenant_id);
CREATE INDEX IF NOT EXISTS idx_utm_status ON user_tenant_memberships(status);

COMMENT ON TABLE user_tenant_memberships IS '用户租户关系（tenant_id NOT NULL，租户行）。RLS 见 15 §4.2（本迁移不建策略，策略迁移见 15 §4.2、29 §三 008/009）。';

-- ===========================================================================
-- 2.4 org_units（组织单元）
-- ===========================================================================
CREATE TABLE IF NOT EXISTS org_units (
    id         BIGSERIAL    PRIMARY KEY,
    tenant_id  BIGINT       NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    parent_id  BIGINT       REFERENCES org_units(id) ON DELETE CASCADE,
    code       VARCHAR(100) NOT NULL,
    name       VARCHAR(200) NOT NULL,
    path       VARCHAR(1000) NOT NULL, -- 层级路径，如 /1/2/5
    level      INT          NOT NULL DEFAULT 0,
    sort_order INT                   DEFAULT 0,
    org_type   VARCHAR(50),            -- group, hospital, department, team
    status     VARCHAR(20)  NOT NULL DEFAULT 'active',
    created_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, code)
);

CREATE INDEX IF NOT EXISTS idx_org_units_tenant ON org_units(tenant_id);
CREATE INDEX IF NOT EXISTS idx_org_units_parent ON org_units(parent_id);
CREATE INDEX IF NOT EXISTS idx_org_units_path ON org_units USING GIST(path gist_trgm_ops);

COMMENT ON TABLE org_units IS '组织单元（tenant_id NOT NULL，租户行）。RLS 见 15 §4.2（本迁移不建策略，策略迁移见 15 §4.2、29 §三 008/009）。';

-- ===========================================================================
-- 2.5 org_unit_memberships（组织成员关系）
-- ===========================================================================
CREATE TABLE IF NOT EXISTS org_unit_memberships (
    id                          BIGSERIAL   PRIMARY KEY,
    user_tenant_membership_id   BIGINT      NOT NULL REFERENCES user_tenant_memberships(id) ON DELETE CASCADE,
    org_unit_id                 BIGINT      NOT NULL REFERENCES org_units(id) ON DELETE CASCADE,
    is_primary                  BOOLEAN     NOT NULL DEFAULT FALSE,
    joined_at                   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at                  TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(user_tenant_membership_id, org_unit_id)
);

CREATE INDEX IF NOT EXISTS idx_oum_membership ON org_unit_memberships(user_tenant_membership_id);
CREATE INDEX IF NOT EXISTS idx_oum_org_unit ON org_unit_memberships(org_unit_id);

COMMENT ON TABLE org_unit_memberships IS '组织成员关系（无 tenant_id，经 user_tenant_memberships/org_units 外键链隔离）。RLS 见 15 §4.2：本表不含 tenant_id，不建租户隔离策略（本迁移不建 RLS 策略）。';

-- ===========================================================================
-- 2.6 roles（角色）
-- ===========================================================================
CREATE TABLE IF NOT EXISTS roles (
    id          BIGSERIAL    PRIMARY KEY,
    tenant_id   BIGINT       REFERENCES tenants(id) ON DELETE CASCADE, -- NULL 表示平台级角色
    code        VARCHAR(100) NOT NULL,
    name        VARCHAR(200) NOT NULL,
    description TEXT,
    is_system   BOOLEAN      NOT NULL DEFAULT FALSE,
    created_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),

    UNIQUE NULLS NOT DISTINCT (tenant_id, code)  -- 平台级角色(tenant_id=NULL)也参与去重（15 §4.1）
);

CREATE INDEX IF NOT EXISTS idx_roles_tenant ON roles(tenant_id);

COMMENT ON TABLE roles IS '角色（tenant_id 可空：NULL 为平台级角色，平台行对租户只读）。RLS 见 15 §4.2：需放行平台行 tenant_id IS NULL 的读（本迁移不建策略，策略迁移见 15 §4.2、29 §三 009）。';

-- ===========================================================================
-- 2.7 permissions（权限）
-- ===========================================================================
CREATE TABLE IF NOT EXISTS permissions (
    id          BIGSERIAL    PRIMARY KEY,
    code        VARCHAR(100) NOT NULL UNIQUE,
    name        VARCHAR(200) NOT NULL,
    resource    VARCHAR(100) NOT NULL, -- workflow, batch, qc, asset
    action      VARCHAR(50)  NOT NULL, -- create, read, update, delete, execute
    description TEXT,
    group_code  VARCHAR(50),           -- 19 §六 分组用（文档原字段名 group 为 SQL 保留字）
    created_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_permissions_resource ON permissions(resource);

COMMENT ON TABLE permissions IS '权限点（无 tenant_id，平台级目录）。RLS 见 15 §4.2：本表不含 tenant_id，不建租户隔离策略（本迁移不建 RLS 策略）；group_code 为 19 §六 分组用列。';

-- ===========================================================================
-- 2.8 role_permissions（角色权限关系）
-- ===========================================================================
CREATE TABLE IF NOT EXISTS role_permissions (
    id            BIGSERIAL   PRIMARY KEY,
    role_id       BIGINT      NOT NULL REFERENCES roles(id) ON DELETE CASCADE,
    permission_id BIGINT      NOT NULL REFERENCES permissions(id) ON DELETE CASCADE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(role_id, permission_id)
);

CREATE INDEX IF NOT EXISTS idx_rp_role ON role_permissions(role_id);

COMMENT ON TABLE role_permissions IS '角色权限关系（无 tenant_id，经 roles 外键链隔离）。RLS 见 15 §4.2：本表不含 tenant_id，不建租户隔离策略（本迁移不建 RLS 策略）。';

-- ===========================================================================
-- 2.9 user_role_bindings（用户角色绑定）
-- ===========================================================================
CREATE TABLE IF NOT EXISTS user_role_bindings (
    id                         BIGSERIAL   PRIMARY KEY,
    user_tenant_membership_id  BIGINT      NOT NULL REFERENCES user_tenant_memberships(id) ON DELETE CASCADE,
    role_id                    BIGINT      NOT NULL REFERENCES roles(id) ON DELETE CASCADE,
    org_unit_scope_ids         BIGINT[],              -- 组织范围限制，NULL 表示全租户
    created_at                 TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_by                 VARCHAR(150),

    UNIQUE(user_tenant_membership_id, role_id)
);

CREATE INDEX IF NOT EXISTS idx_urb_membership ON user_role_bindings(user_tenant_membership_id);
CREATE INDEX IF NOT EXISTS idx_urb_role ON user_role_bindings(role_id);

COMMENT ON TABLE user_role_bindings IS '用户角色绑定（无 tenant_id，经 user_tenant_memberships/roles 外键链隔离；org_unit_scope_ids NULL 表示全租户）。RLS 见 15 §4.2：本表不含 tenant_id，不建租户隔离策略（本迁移不建 RLS 策略）。';

