-- ============================================================================
-- 000010_contract_lifecycle（回滚）
--   删除生命周期元数据列与索引，并回收 qc_executor 角色（本地演练用）。
--   生产遵循 forward-only：已发布契约的数据完整性优先于回滚便利（15/17）。
-- ============================================================================

DROP INDEX IF EXISTS idx_dcv_grade;
DROP INDEX IF EXISTS idx_dcv_previous;

ALTER TABLE data_contract_versions
    DROP COLUMN IF EXISTS change_grade,
    DROP COLUMN IF EXISTS submitted_by,
    DROP COLUMN IF EXISTS submitted_at,
    DROP COLUMN IF EXISTS reviewed_by,
    DROP COLUMN IF EXISTS reviewed_at,
    DROP COLUMN IF EXISTS review_comment,
    DROP COLUMN IF EXISTS deprecated_by,
    DROP COLUMN IF EXISTS previous_version_id;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qc_executor') THEN
        IF EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'qc_scope') THEN
            EXECUTE 'REVOKE ALL ON SCHEMA qc_scope FROM qc_executor';
        END IF;
        EXECUTE 'DROP ROLE qc_executor';
    END IF;
END;
$$;
