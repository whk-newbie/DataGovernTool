-- ============================================================================
-- 000009_audit_trace_id —— audit_logs 增加 trace_id（链路追踪关联）
--   来源：24 §四（统一响应包络含 trace_id）、11 §4.2（object_change_logs 已有 trace_id）、
--         29 §三（本编号登记）
--
-- 背景：
--   请求级审计需要与访问日志/响应包络的 trace_id（X-Request-ID）关联，
--   才能在“用户投诉某次操作”时把 HTTP 审计、变更日志与应用日志串成一条链。
--   object_change_logs 建表时已含 trace_id（000006），audit_logs 缺失，本迁移补齐。
--
-- 说明：
--   - audit_logs 为按月 RANGE 分区表，ALTER TABLE 在父表执行后自动下发给全部分区；
--   - 部分索引只覆盖非空值（绝大多数旧记录为空，避免无谓索引膨胀）；
--   - 纯增列，向后兼容，符合 15/17 的 forward-only 与“加列不加约束”要求。
-- ============================================================================

ALTER TABLE audit_logs ADD COLUMN IF NOT EXISTS trace_id VARCHAR(64);

COMMENT ON COLUMN audit_logs.trace_id IS '链路追踪号（X-Request-ID / middleware.ContextTraceID），用于与访问日志、变更日志关联（24 §四）。';

CREATE INDEX IF NOT EXISTS idx_audit_logs_trace
    ON audit_logs (trace_id)
    WHERE trace_id IS NOT NULL;
