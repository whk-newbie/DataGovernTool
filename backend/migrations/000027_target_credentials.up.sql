-- ============================================================================
-- 000027_target_credentials —— 目标系统凭证登记（secret 引用，不存明文）
--   来源：20 §七（凭证管理：统一 secret 引用）、25 §3.6（/system/credentials，权限 setting:manage）、
--         16 §三/§四（机器身份与目标系统凭证的边界）、11（审计）、29 §三（本编号登记）
--
-- 背景与边界（关键，写在最前面）：
--   1. 本表**只登记 secret 引用**（env:VAR / file:///abs/path），**永不存储明文**；
--      明文放外部 secret 存储（Vault/KMS 或挂载的 secret 文件，20 §七）。
--   2. 与 16 号的「Agent↔Backend 机器身份」独立存储：16 号管 Agent 的 mTLS/Token，
--      本表管「平台/Agent↔目标业务系统」的凭证（两者不要混用，也不要互相替代）。
--   3. 本迁移**不接入 Vault**：vault:// 引用语法尚未有解析器，服务层会明确拒绝登记；
--      数据库约束也只放行当前已支持的前缀（env:、file://）。待 Vault 真正接入时，
--      随新迁移放宽约束，不在本期伪造「已接入」。
--   4. 租户级数据：同一租户内「凭证名称唯一」「密钥引用唯一（含历史版本）」；
--      轮换保留旧版本记录（status=retired），吊销保留记录与审计痕迹且不可恢复。
--   5. RLS 复用 000007 的 app_apply_tenant_rls（强制行级安全 + app_rw/readonly_role 策略）。
--
-- 格式校验（DB 层兜底，服务层更严格且错误信息不回显输入）：
--   env:VAR_NAME                环境变量名：[A-Za-z_][A-Za-z0-9_]*
--   file:///abs/path/to/secret  必须是绝对路径，且不含空白/控制字符（防止写错把明文粘进来）
--   其它任何形式（含裸字符串/明文）一律拒绝——避免把口令误存进引用字段。
-- ============================================================================

CREATE TABLE IF NOT EXISTS target_credentials (
    id               BIGSERIAL PRIMARY KEY,
    tenant_id        BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    -- 凭证名称（租户内唯一，界面展示与审计用）
    name             VARCHAR(150) NOT NULL,
    -- 目标业务系统（如 gz_jcws / 某业务系统名；可空，便于按系统筛选）
    target_system    VARCHAR(100) NOT NULL DEFAULT '',
    description      VARCHAR(500),
    -- 当前生效的 secret 引用（只存引用，不存明文）
    secret_ref       VARCHAR(500) NOT NULL,
    -- active=可用 | revoked=已吊销（不可恢复）
    status           VARCHAR(20) NOT NULL DEFAULT 'active',
    -- 当前版本号（1 起；每次轮换 +1）
    current_version  INTEGER NOT NULL DEFAULT 1,
    -- 最近一次轮换时间（初始登记不算轮换，故可空）
    last_rotated_at  TIMESTAMPTZ,
    -- 下次计划轮换时间（运维提醒用，可空；不是自动轮换任务）
    next_rotation_at TIMESTAMPTZ,
    revoked_at       TIMESTAMPTZ,
    revoked_by       VARCHAR(150),
    revoke_reason    VARCHAR(500),
    created_by       VARCHAR(150),
    updated_by       VARCHAR(150),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT target_credentials_status_check CHECK (status IN ('active', 'revoked')),
    CONSTRAINT target_credentials_current_version_check CHECK (current_version >= 1),
    -- 引用前缀与形态校验：只允许已支持的两类引用，杜绝明文/字面量落库。
    CONSTRAINT target_credentials_secret_ref_check CHECK (
        secret_ref ~ '^(env:[A-Za-z_][A-Za-z0-9_]*|file:///[^[:space:][:cntrl:]]+)$'
    ),
    CONSTRAINT target_credentials_tenant_name_key UNIQUE (tenant_id, name)
);

COMMENT ON TABLE target_credentials IS '目标系统凭证登记（20 §七、25 §3.6）：只登记 secret 引用（env:/file://），不存明文；与 16 号 Agent 机器身份独立存储。';
COMMENT ON COLUMN target_credentials.name IS '凭证名称（租户内唯一）：界面展示与审计定位用。';
COMMENT ON COLUMN target_credentials.secret_ref IS '当前生效的 secret 引用（env:VAR 或 file:///abs/path）；明文在外部 secret 存储，本平台不显示。';
COMMENT ON COLUMN target_credentials.status IS 'active=可用；revoked=已吊销（不可恢复，保留记录与审计痕迹）。';
COMMENT ON COLUMN target_credentials.current_version IS '当前版本号（从 1 起），每次轮换 +1；历史版本见 credential_versions。';
COMMENT ON COLUMN target_credentials.last_rotated_at IS '最近一次轮换时间；初始登记不算轮换，为空。';
COMMENT ON COLUMN target_credentials.next_rotation_at IS '计划下次轮换时间（仅提醒，不触发自动轮换）。';

-- 同一租户内「当前生效引用」唯一（吊销记录保留占位；历史版本由 credential_versions 兜底唯一）。
CREATE UNIQUE INDEX IF NOT EXISTS uq_target_credentials_active_ref
    ON target_credentials (tenant_id, secret_ref)
    WHERE status = 'active';

CREATE INDEX IF NOT EXISTS idx_target_credentials_tenant_status
    ON target_credentials (tenant_id, status, updated_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_target_credentials_tenant_target
    ON target_credentials (tenant_id, target_system);

-- ---------------------------------------------------------------------------
-- 版本历史：轮换只登记新引用并推进版本，旧版本置 retired 保留（不删除）。
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS credential_versions (
    id            BIGSERIAL PRIMARY KEY,
    tenant_id     BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    credential_id BIGINT NOT NULL REFERENCES target_credentials(id) ON DELETE CASCADE,
    -- 版本号（同一凭证内唯一，1 起）
    version       INTEGER NOT NULL,
    -- 该版本登记的 secret 引用（只存引用，不存明文）
    secret_ref    VARCHAR(500) NOT NULL,
    -- active=当前生效 | retired=已退役（轮换或吊销后保留，供审计追溯）
    status        VARCHAR(20) NOT NULL DEFAULT 'active',
    -- 登记/轮换说明（如轮换原因）
    note          VARCHAR(500),
    created_by    VARCHAR(150),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    retired_at    TIMESTAMPTZ,
    retired_by    VARCHAR(150),
    retire_reason VARCHAR(500),
    CONSTRAINT credential_versions_status_check CHECK (status IN ('active', 'retired')),
    CONSTRAINT credential_versions_version_check CHECK (version >= 1),
    CONSTRAINT credential_versions_credential_version_key UNIQUE (credential_id, version),
    -- 同一租户内引用唯一（含历史版本）：避免同一引用被两条凭证/两个版本重复登记而难以追溯。
    CONSTRAINT credential_versions_tenant_ref_key UNIQUE (tenant_id, secret_ref),
    CONSTRAINT credential_versions_secret_ref_check CHECK (
        secret_ref ~ '^(env:[A-Za-z_][A-Za-z0-9_]*|file:///[^[:space:][:cntrl:]]+)$'
    )
);

COMMENT ON TABLE credential_versions IS '目标系统凭证版本历史：轮换/吊销时旧版本置 retired 保留（不删除），供审计追溯；只存 secret 引用，不存明文。';
COMMENT ON COLUMN credential_versions.status IS 'active=当前生效版本；retired=已退役（轮换或吊销后保留）。';
COMMENT ON COLUMN credential_versions.note IS '登记/轮换说明（轮换原因）。';
COMMENT ON COLUMN credential_versions.retire_reason IS '退役原因（轮换原因或吊销原因）。';

CREATE INDEX IF NOT EXISTS idx_credential_versions_credential
    ON credential_versions (tenant_id, credential_id, version DESC);

-- 每个凭证同一时刻只应有一个 active 版本（服务层保证；部分唯一索引兜底）。
CREATE UNIQUE INDEX IF NOT EXISTS uq_credential_versions_active_one
    ON credential_versions (credential_id)
    WHERE status = 'active';

-- 行级安全：与 000007 统一策略（未设置租户上下文即拒绝；平台管理员可跨租户运维）。
SELECT app_apply_tenant_rls('target_credentials'::regclass);
SELECT app_apply_tenant_rls('credential_versions'::regclass);
