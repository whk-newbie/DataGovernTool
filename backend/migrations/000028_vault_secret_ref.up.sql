-- ============================================================================
-- 000028_vault_secret_ref —— 凭证 secret_ref 约束放宽：允许 vault:// KV v2 引用
--   来源：20 §七（凭证管理：统一 secret 引用，明文放 Vault/KMS）、
--         24 §三/§十四（密钥与配置管理）、30 号 M7 缺口（vault:// 解析器）。
--
-- 背景：
--   000027 只允许 env:VAR 与 file:///abs/path 两类引用（当时 vault:// 解析器未接入）。
--   本次接入 Vault KV v2 解析器后，放宽 target_credentials / credential_versions 的
--   secret_ref CHECK，允许合法的 vault:// 引用；env:/file:// 的校验口径保持不变。
--
-- vault:// 引用语法（与 internal/pkg/secret.ParseVaultRef、service.ValidateSecretRef、
-- 前端 credentials.ts、Vault KV v2 路径口径保持一致）：
--
--   vault://<mount>/<path>#<field>
--     → GET {vault.address}/v1/<mount>/data/<path>，取响应 data.data[<field>]（字符串）
--
--   约束：
--     - mount：单段 [A-Za-z0-9._-]+，不能是 . 或 ..；
--     - path ：一个或多个段，每段同上，不能是 . 或 ..，不能有空段/结尾 /；
--     - field：必填，不含空白、控制字符、#、/、?、&。
--
-- 安全说明（不变量不变）：
--   1. 本表仍**只登记引用，永不存储明文**；解析后的值不进入 DB/响应/审计/日志。
--   2. 本迁移不做任何数据改写；已存在的 env:/file:// 行原样保留。
--   3. down 不会静默删除或改写 vault:// 数据：存在 vault:// 引用时显式报错并中止，
--      需先把引用轮换/清理为 env: 或 file://（或备份并回滚 000027）后再回滚。
--   4. RLS/索引/唯一约束沿用 000027，不变。
-- ============================================================================

ALTER TABLE target_credentials DROP CONSTRAINT IF EXISTS target_credentials_secret_ref_check;
ALTER TABLE target_credentials ADD CONSTRAINT target_credentials_secret_ref_check CHECK (
    secret_ref ~ '^(env:[A-Za-z_][A-Za-z0-9_]*|file:///[^[:space:][:cntrl:]]+|vault://[A-Za-z0-9._-]*[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9._-]*[A-Za-z0-9_-][A-Za-z0-9._-]*)+#[^[:space:]#/?&[:cntrl:]]+)$'
);

ALTER TABLE credential_versions DROP CONSTRAINT IF EXISTS credential_versions_secret_ref_check;
ALTER TABLE credential_versions ADD CONSTRAINT credential_versions_secret_ref_check CHECK (
    secret_ref ~ '^(env:[A-Za-z_][A-Za-z0-9_]*|file:///[^[:space:][:cntrl:]]+|vault://[A-Za-z0-9._-]*[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9._-]*[A-Za-z0-9_-][A-Za-z0-9._-]*)+#[^[:space:]#/?&[:cntrl:]]+)$'
);

COMMENT ON TABLE target_credentials IS '目标系统凭证登记（20 §七、25 §3.6）：只登记 secret 引用（env:/file:///vault://），不存明文；与 16 号 Agent 机器身份独立存储。';
COMMENT ON COLUMN target_credentials.secret_ref IS '当前生效的 secret 引用（env:VAR / file:///abs/path / vault://<mount>/<path>#<field>）；明文在外部 secret 存储，本平台不显示、不落库。';
COMMENT ON COLUMN credential_versions.secret_ref IS '该版本登记的 secret 引用（env:VAR / file:///abs/path / vault://<mount>/<path>#<field>）；只存引用，不存明文。';
