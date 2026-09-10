-- ============================================================================
-- 000010_contract_lifecycle —— 契约生命周期元数据与 qc_executor 角色
--   来源：06 §十一（唯一状态机 submitted→draft→review→published→deprecated）、
--         06 §十二（变更分级落库）、§十三.3（owner 与职责分离）、
--         02 §4.2（契约版本表）、03 §9（qc_scope 视图授权对象）、
--         20 §六（org 级越权 DB 兜底）、29 §三（本编号登记）
--
-- 背景：
--   000003 建表时 data_contract_versions 只有 status 与 published/deprecated 时间戳，
--   M2 落地完整状态机后需要记录“谁提交/谁评审/评审意见/变更分级/上一版本”，
--   否则 review 环节与职责分离（19 §3.2）无法审计。
--
-- 说明：
--   - 全部为**新增可空列**，向后兼容，符合 forward-only 与“加列不加约束”纪律（15/17）；
--   - status 取值扩展到 submitted/review（02 §4.2 未建 CHECK，无需改约束）；
--   - previous_version_id 记录版本链，支持“新 Major 版本 + 旧版本继续服务存量批次”（C-1）。
-- ============================================================================

ALTER TABLE data_contract_versions
    ADD COLUMN IF NOT EXISTS change_grade VARCHAR(20),         -- patch | minor | major（06 §十二）
    ADD COLUMN IF NOT EXISTS submitted_by VARCHAR(150),
    ADD COLUMN IF NOT EXISTS submitted_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS reviewed_by VARCHAR(150),
    ADD COLUMN IF NOT EXISTS reviewed_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS review_comment TEXT,
    ADD COLUMN IF NOT EXISTS deprecated_by VARCHAR(150),
    ADD COLUMN IF NOT EXISTS previous_version_id BIGINT REFERENCES data_contract_versions(id);

CREATE INDEX IF NOT EXISTS idx_dcv_grade ON data_contract_versions(change_grade);
CREATE INDEX IF NOT EXISTS idx_dcv_previous ON data_contract_versions(previous_version_id);

COMMENT ON COLUMN data_contract_versions.change_grade IS
    '变更分级（06 §十二）：patch/minor 兼容可自动发布，major 必须人工 review（06 §十一）。';
COMMENT ON COLUMN data_contract_versions.previous_version_id IS
    '上一契约版本（版本链）；Major 演进时旧版本继续服务存量批次（06 §十一 C-1）。';

-- ============================================================================
-- qc_executor 角色：qc_scope 视图的唯一访问者（03 §9 / 20 §六）
--   说明：角色默认 NOLOGIN（部署侧按需 ALTER ROLE ... LOGIN），且显式 NOBYPASSRLS，
--   与 000007 的 app_rw / readonly_role 保持同一最小特权口径。
-- ============================================================================
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qc_executor') THEN
        CREATE ROLE qc_executor NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
    END IF;
    -- qc_scope schema 由发布流程在首次建 capture 表时创建（000007 的
    -- app_apply_tenant_rls 只负责 public 表策略），故此处判存在再授权。
    IF EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'qc_scope') THEN
        EXECUTE 'GRANT USAGE ON SCHEMA qc_scope TO qc_executor';
    END IF;
END;
$$;
