-- 迁移: 000006_init_audit_logs
-- 依据: 03 §7.4、11 §4.2；修订: 15 §3.1/§3.2
-- 目标: PostgreSQL 15
--
-- 回滚 000006_init_audit_logs：按创建反序清理外键、分区运维函数与两张分区表。
--
-- 反序原则（= 000006 up 的倒序）:
--   1) 先删外键 fk_ocl_import_batch（up 中最后创建；显式 DROP CONSTRAINT，
--      不依赖 DROP TABLE 的隐式连带，回滚轨迹与 up 一一对应）；
--   2) 再删函数 create_monthly_partitions（分区运维函数，必须先于分区表删除）；
--   3) 最后删分区父表 object_change_logs → audit_logs。
--      DROP TABLE 父表会连带删除其**全部分区**（含 2025-01 ~ 2026-12 的 48 个分区、
--      运维后续用函数补建的月份分区）、分区上的全部索引、以及 id BIGSERIAL 的所属序列，
--      故分区无需逐一 DROP。
--
-- 刻意不使用 CASCADE（与 000004/000005 的 down 同风格）:
--   若日后有其它迁移的对象引用本模块，DROP 应显式报错而非静默级联删除；
--   跨模块依赖（如 qc_config_import_batches 的反向引用）由各自迁移的 down 负责。
--
-- 说明: 一律 IF EXISTS，回滚幂等。

-- 1) 外键（引用 000005 的 qc_config_import_batches；表删除前显式清理）
ALTER TABLE IF EXISTS object_change_logs
    DROP CONSTRAINT IF EXISTS fk_ocl_import_batch;

-- 2) 分区运维函数（分区表删除前先删，避免遗留指向已删父表的调用入口）
DROP FUNCTION IF EXISTS create_monthly_partitions(text, date, int);

-- 3) 分区父表（连带 *_YYYY_MM 分区、分区索引与 id 序列）
DROP TABLE IF EXISTS object_change_logs;
DROP TABLE IF EXISTS audit_logs;
