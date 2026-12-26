-- ============================================================================
-- 000028_vault_secret_ref.down —— 回滚 secret_ref 约束到 000027 口径（仅 env:/file://）
--
-- 失败保护（不静默丢数据）：
--   若 target_credentials 或 credential_versions 仍存在 vault:// 引用，down 直接报错中止，
--   并给出各类数量（事务回滚：约束与数据都保持原样，不会出现"半回滚"）。处理步骤：
--     1) 通过凭证管理把 vault:// 引用轮换/清理为 env: 或 file://（或 DROP/改写数据，自行备份）；
--     2) 注意 golang-migrate 在 down 失败时会把 schema_migrations 置为「version=27, dirty=true」
--        （即使迁移 SQL 已回滚）。清理完数据后先恢复版本记录，再重试 down：
--          UPDATE schema_migrations SET version = 28, dirty = false;
--          migrate -dsn "$DSN" down 1
--     3) 也可以备份数据后手工回滚 000027（会 DROP 凭证表，丢失登记与版本历史）。
--   回滚后 000028 可重新 up（up→down→up 往返安全；数据已清理时 down 幂等）。
-- ============================================================================

DO $$
DECLARE
    cred_count BIGINT := 0;
    ver_count  BIGINT := 0;
BEGIN
    IF to_regclass('target_credentials') IS NOT NULL THEN
        SELECT count(*) INTO cred_count FROM target_credentials WHERE secret_ref LIKE 'vault://%';
    END IF;
    IF to_regclass('credential_versions') IS NOT NULL THEN
        SELECT count(*) INTO ver_count FROM credential_versions WHERE secret_ref LIKE 'vault://%';
    END IF;
    IF cred_count > 0 OR ver_count > 0 THEN
        RAISE EXCEPTION '000028 down 拒绝：仍存在 vault:// 引用（target_credentials=% 条，credential_versions=% 条）；请先轮换/清理为 env: 或 file://（或备份后回滚 000027）再执行 down', cred_count, ver_count;
    END IF;
END $$;

ALTER TABLE target_credentials DROP CONSTRAINT IF EXISTS target_credentials_secret_ref_check;
ALTER TABLE target_credentials ADD CONSTRAINT target_credentials_secret_ref_check CHECK (
    secret_ref ~ '^(env:[A-Za-z_][A-Za-z0-9_]*|file:///[^[:space:][:cntrl:]]+)$'
);

ALTER TABLE credential_versions DROP CONSTRAINT IF EXISTS credential_versions_secret_ref_check;
ALTER TABLE credential_versions ADD CONSTRAINT credential_versions_secret_ref_check CHECK (
    secret_ref ~ '^(env:[A-Za-z_][A-Za-z0-9_]*|file:///[^[:space:][:cntrl:]]+)$'
);

COMMENT ON TABLE target_credentials IS '目标系统凭证登记（20 §七、25 §3.6）：只登记 secret 引用（env:/file://），不存明文；与 16 号 Agent 机器身份独立存储。';
COMMENT ON COLUMN target_credentials.secret_ref IS '当前生效的 secret 引用（env:VAR 或 file:///abs/path）；明文在外部 secret 存储，本平台不显示。';
COMMENT ON COLUMN credential_versions.secret_ref IS '该版本登记的 secret 引用（env:VAR 或 file:///abs/path）；只存引用，不存明文。';
