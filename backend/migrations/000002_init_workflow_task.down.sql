-- 迁移: 000002_init_workflow_task (down)
-- 依据: 01 §3；修订: 15 §3.5、11 §5.1、14 §4.8、08 §六
--
-- 回滚 000002_init_workflow_task.up.sql：按建表反序 DROP TABLE IF EXISTS ... CASCADE。
-- 说明：DDL 无种子数据、无 RLS、无分区，无需清理策略或归档数据；CASCADE 用于解除
--       workflow_versions → workflow_definitions、task_results → task_queue、
--       capture_batches → business_batches 等表间 FK 依赖。

-- 08 §六 任务下发配置模板
DROP TABLE IF EXISTS task_dispatch_templates CASCADE;

-- 3.12 outbox_events（事务发件箱）
DROP TABLE IF EXISTS outbox_events CASCADE;

-- 3.11 agents（Agent 注册）
DROP TABLE IF EXISTS agents CASCADE;

-- 3.10 task_results（任务结果）
DROP TABLE IF EXISTS task_results CASCADE;

-- 3.9 task_queue（统一任务队列）
DROP TABLE IF EXISTS task_queue CASCADE;

-- 3.8 task_runs（任务运行）
DROP TABLE IF EXISTS task_runs CASCADE;

-- 3.7 execution_batches（执行批次）
DROP TABLE IF EXISTS execution_batches CASCADE;

-- 3.6 capture_batch_assets（抓取批次资产关联）
DROP TABLE IF EXISTS capture_batch_assets CASCADE;

-- 3.5 capture_batches（抓取批次）
DROP TABLE IF EXISTS capture_batches CASCADE;

-- 3.4 business_batches（业务批次）
DROP TABLE IF EXISTS business_batches CASCADE;

-- 3.3 tenant_workflow_configs（租户工作流配置）
DROP TABLE IF EXISTS tenant_workflow_configs CASCADE;

-- 3.2 workflow_versions（工作流版本）
DROP TABLE IF EXISTS workflow_versions CASCADE;

-- 3.1 workflow_definitions（工作流定义）
DROP TABLE IF EXISTS workflow_definitions CASCADE;
