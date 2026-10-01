-- ============================================================================
-- 000018_fill_as_capture_stage —— 回填归并为采集的一个阶段（stage）
--   来源：03 §6（回填）、02 §5（采集批次）、29 §三（本编号登记）
--   口径来源：业务方 2026-10-02——「回填也是一种采集的形式，只是上传的数据
--             是根据质控并生成的回填模板来的」；处置方式选 **A：历史数据保留迁移**。
--
-- 参考实现依据（RPA_web_manage_template/dangan）：
--   DanganBatch.STAGE_CHOICES = [('grab','采集'),('fill','回填')]
--   —— 采集与回填**共用同一张批次表**，用 stage 区分；回填上传走任务队列
--   （dangan_fill_task_queue），结果落在质控结果行同一份 JSONB 的 *_回填 字段上。
--
-- 本迁移做三件事：
--   1. capture_batches 增 stage（grab|fill）+ 回填溯源两列
--      （来源质控运行、来源回填模板定义），使"回填批次"在采集体系内可追溯；
--   2. 把既有 remediation_batches（183 条）**迁移为 stage=fill 的采集批次**，
--      按 (tenant_id, capture_batch_no) 幂等去重，可重复执行；
--   3. 建索引支持"按阶段筛选"与"按来源质控运行回溯"。
--
-- 保留策略：remediation_* 表本轮**继续保留**（停止写入与下线放到后续迁移），
-- 以便迁移结果与原表逐条核对；核对通过后再另行 DROP（分步、可回滚）。
-- ============================================================================

ALTER TABLE capture_batches
    ADD COLUMN IF NOT EXISTS stage VARCHAR(20) NOT NULL DEFAULT 'grab',
    ADD COLUMN IF NOT EXISTS fill_source_qc_run_id BIGINT,
    ADD COLUMN IF NOT EXISTS fill_template_definition_id BIGINT;

-- 阶段取值约束（grab=采集 / fill=回填）；已在约束存在时跳过，保证可重复执行。
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'capture_batches_stage_check'
    ) THEN
        ALTER TABLE capture_batches
            ADD CONSTRAINT capture_batches_stage_check CHECK (stage IN ('grab', 'fill'));
    END IF;
END
$$;

COMMENT ON COLUMN capture_batches.stage IS
    '批次阶段：grab=采集（默认）/ fill=回填。回填是采集的一种形式，数据按质控生成的回填模板上传。';
COMMENT ON COLUMN capture_batches.fill_source_qc_run_id IS
    '回填批次专用：生成回填模板所依据的质控运行（溯源"这次回填来自哪次质控"）。';
COMMENT ON COLUMN capture_batches.fill_template_definition_id IS
    '回填批次专用：使用的回填模板定义（fill_template_definitions.id）。';

-- 历史数据迁移：remediation_batches → capture_batches(stage='fill')
--   - 幂等：同租户下 capture_batch_no 相同则跳过（该表有 (tenant_id, capture_batch_no) 唯一约束）
--   - 溯源：带上来源质控运行与模板定义；创建人/创建时间原样保留，便于审计对齐
--   - 状态映射：exported/completed 等回填状态不搬到采集状态机（采集有自己的 status），
--     批次语义以 stage + 溯源信息表达；原状态仍在 remediation_batches 中可查
INSERT INTO capture_batches (
    tenant_id, org_unit_id, capture_batch_no, name, scope_definition, source_systems,
    status, created_by, created_at, updated_at, stage,
    fill_source_qc_run_id, fill_template_definition_id
)
SELECT
    r.tenant_id,
    r.org_unit_id,
    r.batch_no,
    COALESCE(NULLIF(r.name, ''), r.batch_no),
    jsonb_build_object('migrated_from', 'remediation_batches', 'source_batch_id', r.id,
                       'source_status', r.status),
    ARRAY['fill']::text[],
    'sealed',
    r.created_by,
    r.created_at,
    r.updated_at,
    'fill',
    r.qc_run_id,
    r.fill_template_definition_id
FROM remediation_batches r
WHERE NOT EXISTS (
    SELECT 1 FROM capture_batches c
    WHERE c.tenant_id = r.tenant_id AND c.capture_batch_no = r.batch_no
);

CREATE INDEX IF NOT EXISTS idx_capture_batches_stage
    ON capture_batches (tenant_id, stage, id DESC);
CREATE INDEX IF NOT EXISTS idx_capture_batches_fill_source
    ON capture_batches (fill_source_qc_run_id) WHERE fill_source_qc_run_id IS NOT NULL;
