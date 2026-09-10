-- 迁移: 000005_init_fill_platform
-- 依据: 03 §6/§7、12 §十一（原 22 号）
-- 目标: PostgreSQL 15
--
-- greenfield 初始化迁移的回滚侧（新环境一次性建表，无"基表 + ALTER"两段式）。
--
-- 回滚 000005_init_fill_platform：按依赖反序 DROP 导出回填 + 平台能力 11 表。
--
-- 反序原则：先删引用方（叶子表），后删被引用方，保证每一步都不存在
-- 指向待删表的存活外键；同层级按 up 建序倒置：
--   qc_config_export_jobs / qc_config_import_batches   （→ artifacts, background_jobs）
--     → artifacts                                       （→ tenants）
--     → background_job_attempts                         （→ background_jobs）
--     → background_jobs
--     → import_runs                                     （→ workflow_versions 等）
--     → fill_execution_logs                             （→ remediation_items, task_results）
--     → recheck_runs                                    （→ remediation_batches, qc_snapshots）
--     → remediation_items                               （→ remediation_batches, qc_issues）
--     → remediation_batches                             （→ qc_runs, fill_template_definitions）
--     → fill_template_definitions                       （→ tenants）
--
-- 刻意不使用 CASCADE：若其它迁移的对象仍引用本模块
-- （如 object_change_logs.import_batch_id → qc_config_import_batches(id)，11 §4.2 回写点），
-- DROP 应显式报错而非静默级联删除，避免误删跨模块数据与约束。

DROP TABLE IF EXISTS qc_config_export_jobs;
DROP TABLE IF EXISTS qc_config_import_batches;
DROP TABLE IF EXISTS artifacts;
DROP TABLE IF EXISTS background_job_attempts;
DROP TABLE IF EXISTS background_jobs;
DROP TABLE IF EXISTS import_runs;
DROP TABLE IF EXISTS fill_execution_logs;
DROP TABLE IF EXISTS recheck_runs;
DROP TABLE IF EXISTS remediation_items;
DROP TABLE IF EXISTS remediation_batches;
DROP TABLE IF EXISTS fill_template_definitions;
