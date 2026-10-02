-- ============================================================================
-- 000021_drop_fill_implementation（回滚）
--   说明：本迁移是**删除性**的（回填流程已明确不做），down 只恢复结构、不恢复数据。
--   生产遵循 forward-only；本文件用于本地 up→down→up 结构往返演练。
-- ============================================================================

ALTER TABLE capture_batches
    ADD COLUMN IF NOT EXISTS stage VARCHAR(20) NOT NULL DEFAULT 'grab',
    ADD COLUMN IF NOT EXISTS fill_source_qc_run_id BIGINT,
    ADD COLUMN IF NOT EXISTS fill_template_definition_id BIGINT;

CREATE TABLE IF NOT EXISTS fill_upload_queue (
    id                BIGSERIAL PRIMARY KEY,
    tenant_id         BIGINT NOT NULL,
    capture_batch_id  BIGINT,
    qc_run_id         BIGINT,
    fill_template_definition_id BIGINT,
    batch_name        VARCHAR(100),
    row_data          JSONB NOT NULL DEFAULT '{}'::jsonb,
    row_no            INTEGER NOT NULL DEFAULT 0,
    status            VARCHAR(20) NOT NULL DEFAULT 'pending',
    locked_by         VARCHAR(100),
    locked_at         TIMESTAMPTZ,
    finished_at       TIMESTAMPTZ,
    last_error        TEXT,
    created_by        VARCHAR(100),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
