-- ============================================================================
-- 000012_agent_metrics_history —— Agent 资源指标历史（分钟级）
--   来源：09 §2.3（数据模型）、15 §3.3（分区与分钟级唯一修订）、14 §4.8（心跳字段）、
--         29 §三（本编号登记）
--
-- 内容：
--   1. agent_metrics_history：按 metric_time 月度 RANGE 分区；
--      PK 含分区键（id, metric_time），minute 级唯一索引 (agent_id, metric_time)
--      使心跳可按分钟 upsert，避免“每次心跳 INSERT”产生重复行；
--   2. 复用 000006 的 create_monthly_partitions() 预建 2025-01 ~ 2026-12 共 24 个月分区；
--   3. agent_worker_stats 补 browser_process_count 之外的聚合便于监控？——不加列，
--      worker 聚合由查询侧完成（保持 14 §4.8 契约不变）。
--
-- 说明：本迁移不写业务种子、不建 RLS 策略（agent_id 维度按租户经 agents 关联过滤）。
-- ============================================================================

CREATE TABLE IF NOT EXISTS agent_metrics_history (
    id BIGSERIAL,
    agent_id BIGINT NOT NULL,
    cpu_usage_percent DECIMAL(5,2),
    memory_usage_mb BIGINT,
    worker_count INT DEFAULT 0,      -- 14 §4.8：当前 worker 数（替代已废弃的 active_tasks_count）
    active_tasks_count INT,          -- 废弃列：保留以兼容旧数据，不再由心跳写入
    metric_time TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- PG15：分区表主键必须包含分区键（15 §3.1/§3.3）
    PRIMARY KEY (id, metric_time)
) PARTITION BY RANGE (metric_time);

COMMENT ON COLUMN agent_metrics_history.worker_count IS '当前 worker 数（14 §4.8）；active_tasks_count 已废弃仅兼容旧数据';

-- 分钟级唯一：按 (agent_id, metric_time) 幂等 upsert（含分区键 → 合法）
CREATE UNIQUE INDEX IF NOT EXISTS idx_amh_agent_metric_time
    ON agent_metrics_history(agent_id, metric_time);

CREATE INDEX IF NOT EXISTS idx_amh_agent_time
    ON agent_metrics_history(agent_id, metric_time DESC);

-- 预建 2025-01 ~ 2026-12 共 24 个月分区（函数由 000006 提供）。
SELECT create_monthly_partitions('agent_metrics_history', DATE '2025-01-01', 24);
