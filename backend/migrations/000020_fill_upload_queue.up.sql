-- ============================================================================
-- 000020_fill_upload_queue —— 回填上传任务队列
--   来源：03 §6（回填）、29 §三（本编号登记）
--   口径来源：业务方 2026-10-02「回填也是一种采集的形式，只是上传的数据是根据质控
--             并生成的回填模板来的」；参考实现 `dangan_fill_task_queue` 的做法。
--
-- 参考实现（RPA_web_manage_template/dangan）：
--   CREATE TABLE dangan_fill_task_queue (
--     status pending|processing|completed|failed,
--     excel_data JSONB,        -- 导入行原始数据（整行）
--     batch_name, created_at, locked_by, locked_at, finished_at, last_error)
--
-- 设计取向（为什么照抄这个模型，而不是造"回填明细表"）：
--   1. **整行 JSONB 入队**：上传的是"按回填模板填好的行"，字段集合由模板决定，
--      不适合拆成固定列；JSONB 保留了原始行，便于回溯与重放；
--   2. **状态机 + 锁定**（pending→processing→completed/failed，locked_by/locked_at）：
--      支持多 worker 并发领取、超时重领、失败原因留痕（`last_error`），
--      且**不阻塞上传请求**（上传只入队，处理异步）；
--   3. **与批次解耦**：队列行只带 `capture_batch_id`（回填归并后数据落采集行），
--      原始 `remediation_batches` 仅作历史对照。
--
-- 与 background_jobs 的关系：background_jobs 是**作业级**调度（粗粒度、面向运维），
-- 本表是**数据行级**队列（细粒度、面向逐行写入与失败重试），职责不同故独立建表。
-- ============================================================================

CREATE TABLE IF NOT EXISTS fill_upload_queue (
    id                BIGSERIAL PRIMARY KEY,
    tenant_id         BIGINT NOT NULL,
    -- 目标采集批次（回填数据的落点：采集行 + *_回填 列）
    capture_batch_id  BIGINT,
    -- 来源质控运行（生成回填模板所依据的运行，用于追溯"这次回填来自哪次质控"）
    qc_run_id         BIGINT,
    -- 来源回填模板定义
    fill_template_definition_id BIGINT,
    -- 上传批次名（沿用参考实现命名，便于与导出文件名对应）
    batch_name        VARCHAR(100),
    -- 导入行原始数据（整行 JSONB）
    row_data          JSONB NOT NULL DEFAULT '{}'::jsonb,
    -- 该行在文件中的序号（报错时能指回第几行）
    row_no            INTEGER NOT NULL DEFAULT 0,
    status            VARCHAR(20) NOT NULL DEFAULT 'pending',
    -- worker 标识与锁定时间（支持并发领取与超时重领）
    locked_by         VARCHAR(100),
    locked_at         TIMESTAMPTZ,
    finished_at       TIMESTAMPTZ,
    -- 失败原因（留痕，便于定位是字段不匹配还是写入失败）
    last_error        TEXT,
    created_by        VARCHAR(100),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT fill_upload_queue_status_check
        CHECK (status IN ('pending', 'processing', 'completed', 'failed'))
);

COMMENT ON TABLE fill_upload_queue IS
    '回填上传任务队列：整行 JSONB 入队，worker 领取后写入采集行的回填列（03 §6）。';
COMMENT ON COLUMN fill_upload_queue.status IS '任务状态：pending/processing/completed/failed';
COMMENT ON COLUMN fill_upload_queue.row_data IS '导入行原始数据（按回填模板填写的整行）';
COMMENT ON COLUMN fill_upload_queue.locked_by IS '领取该任务的 worker 标识';
COMMENT ON COLUMN fill_upload_queue.last_error IS '失败原因（字段不匹配 / 写入失败等）';

-- 领取索引：worker 按 (status, id) 取 pending，并按 locked_at 做超时重领。
CREATE INDEX IF NOT EXISTS idx_fill_queue_claim
    ON fill_upload_queue (status, id) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS idx_fill_queue_stale
    ON fill_upload_queue (locked_at) WHERE status = 'processing';
CREATE INDEX IF NOT EXISTS idx_fill_queue_batch
    ON fill_upload_queue (tenant_id, capture_batch_id, id DESC);
