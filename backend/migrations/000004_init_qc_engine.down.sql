-- 迁移: 000004_init_qc_engine
-- 依据: 02 §5；修订: 15 §3.5/§4.1、21 §二.2
-- 目标: PostgreSQL 15
--
-- 回滚 000004_init_qc_engine：按依赖反序 DROP 质控引擎模块 15 表。
--
-- 反序原则：先删被引用方（叶子/关联表），后删被引用方（版本表/字典表），
-- 保证每一步都不存在指向待删表的存活外键：
--   qc_context_snapshots → qc_snapshots → qc_runs/qc_summaries/qc_issues
--     → qc_export_jobs → qc_template_* → qc_rule_group_rules → 版本表 → dictionaries
--
-- 刻意不使用 CASCADE：若 000003/000006 等其它迁移的对象
-- （如 remediation_items → qc_issues、object_change_logs.obj_version_id）仍引用本模块，
-- DROP 应显式报错而非静默级联删除，避免误删跨模块数据与约束。

DROP TABLE IF EXISTS dictionary_entries;
DROP TABLE IF EXISTS dictionaries;
DROP TABLE IF EXISTS qc_export_jobs;
DROP TABLE IF EXISTS qc_export_profile_versions;
DROP TABLE IF EXISTS qc_issues;
DROP TABLE IF EXISTS qc_summaries;
DROP TABLE IF EXISTS qc_runs;
DROP TABLE IF EXISTS qc_context_snapshots;
DROP TABLE IF EXISTS qc_snapshots;
DROP TABLE IF EXISTS qc_template_rules;
DROP TABLE IF EXISTS qc_template_asset_bindings;
DROP TABLE IF EXISTS qc_template_versions;
DROP TABLE IF EXISTS qc_rule_group_rules;
DROP TABLE IF EXISTS qc_rule_group_versions;
DROP TABLE IF EXISTS qc_rule_versions;
