-- 迁移: 000006_init_audit_logs
-- 依据: 03 §7.4、11 §4.2；修订: 15 §3.1/§3.2
-- 目标: PostgreSQL 15
--
-- greenfield 初始化迁移（含 15 号修订）：审计与对象变更日志两表，均按月 RANGE 分区。
--
-- 范围（2 表）:
--   audit_logs          HTTP 请求级审计（03 §7.4；PK/分区键修订见 15 §3.1）
--   object_change_logs  业务对象级变更审计（11 §4.2；PK/分区键修订见 15 §3.2）
--   两表通过 object_change_logs.trace_id 关联（一次请求 = 一个 trace_id，
--   一次保存可产生 1 条 HTTP 审计 + 1 条对象变更审计，11 §4.2）。
--
-- 关键决策与规范:
--   1. PG15 硬约束（15 §一 P0-3）：分区表的主键/唯一约束**必须包含全部分区键**，
--      否则建表即失败。故两表统一写法：
--        id BIGSERIAL,                  -- 不带 PRIMARY KEY 声明，仅占用全局序列
--        … 业务列 …
--        PRIMARY KEY (id, created_at)   -- 末尾联合主键，含分区键 created_at
--      ) PARTITION BY RANGE (created_at);
--      id 取自全局序列，跨分区唯一；PK(id, created_at) 满足 PG15 分区键约束。
--      15 §3.1 提到的"分区内唯一索引 CREATE UNIQUE INDEX ON audit_logs(id)"
--      为可选项（防手工插入同 id 不同 created_at），本迁移默认不建。
--   2. 字段以 15 §3.1/§3.2 的"权威修订版本"为准（15 §一 D-5：15 号为权威修订源）：
--      - 两表字段与 03 §7.4 / 11 §4.2 完全一致；
--      - object_change_logs.tenant_id **不写** REFERENCES tenants(id)（15 §3.2 修订）：
--        NULL 表示平台级对象（11 §4.2 注释），租户归属由服务层 + RLS（000008/000009）
--        承担；平台级对象不该被租户外键约束卡住，故本表只保留 import_batch_id 一个 FK；
--      - 说明：needs_verify 不属于本表——该列归 qc 版本表
--        （02 §5.1-5.4 / 12 §5.5 / 21 §二.2，由 000004 承载）；
--        object_change_logs 的完整字段清单见下方建表语句（含 import_batch_id /
--        trace_id / prev_log_hash / log_hash）。
--   3. 分区创建（两表均按月 RANGE）:
--      a) 提供可复用函数 create_monthly_partitions(base_table, from_month, months)，
--         内部用 EXECUTE format() 动态建分区，运维按需扩展后续月份；
--      b) 用 DO $$ … $$ 块逐月创建 2025-01 ~ 2026-12 共 24 个月 × 2 表 = 48 个分区，
--         分区名 audit_logs_YYYY_MM / object_change_logs_YYYY_MM，统一形式：
--           CREATE TABLE IF NOT EXISTS audit_logs_2025_01 PARTITION OF audit_logs
--               FOR VALUES FROM ('2025-01-01 00:00:00+00') TO ('2025-02-01 00:00:00+00');
--         表/分区/索引用 IF NOT EXISTS，函数用 CREATE OR REPLACE，故这一部分可重复执行。
--         例外：文件末尾的 FK 走 ALTER TABLE ADD CONSTRAINT（PG 无 IF NOT EXISTS 形式），
--         重复执行会报 constraint already exists——迁移按版本号各执行一次，属预期。
--      分区边界一律显式写成 UTC 零点（… +00）：若不同会话在不同 TimeZone 下建分区，
--      边界会错位数小时，导致 "no partition of relation found for row"。
--   4. import_batch_id 与 FK（12 §11.1 回写点 / 13 号 E2 项）:
--      本迁移建列 + 索引 idx_ocl_import（11 §4.2 / 15 §3.2 规定的部分索引
--      WHERE import_batch_id IS NOT NULL），并在文件末尾实际补建 FK：
--        ALTER TABLE object_change_logs
--            ADD CONSTRAINT fk_ocl_import_batch
--            FOREIGN KEY (import_batch_id) REFERENCES qc_config_import_batches(id);
--      前置：qc_config_import_batches 由 000005_init_fill_platform 创建
--      （12 §11.1，id BIGSERIAL PRIMARY KEY），先于本迁移执行，故 FK 可直接建立。
--      语法说明：PG15 允许**从**分区表向外建 FK——约束在父表声明后自动下发给各分区
--      （每个分区各自持有触发器，违规行在分区级报错）；真正受限的是"外键指向分区表"，
--      本场景不涉及。分区表上 FK 的校验开销落在写入路径，审计为追加写，影响可接受。
--      索引保留：PG 不要求引用侧建索引，idx_ocl_import 仅服务"按导入批次查审计"，
--      与 FK 并存、不重复。
--   5. 分区覆盖范围外的行（created_at < 2025-01-01 或 >= 2027-01-01）因无匹配分区而
--      插入失败（PG 未建 DEFAULT 分区时的固有行为）。故:
--        - 本迁移**不建 DEFAULT 分区**：DEFAULT 分区被写入后，再挂载新的月度分区需扫描/
--          搬迁冲突行，反而阻碍按月滚动；
--        - 运维须在每月到来前调用 create_monthly_partitions 预建后续月份（建议提前 ≥3 个月，
--          或接入定时任务；示例见函数注释与 §5）。
--   6. 本迁移不写种子数据、不建 RLS 策略（RLS 见 000008/000009）。
--
-- 说明: 表一律 CREATE TABLE IF NOT EXISTS；索引一律 CREATE INDEX IF NOT EXISTS。

-- ============================================================================
-- 7.4 audit_logs（HTTP 请求级审计，按 created_at 月度 RANGE 分区）
--     15 §3.1 修订：PK 为 (id, created_at)，id 由全局序列生成、跨分区唯一
-- ============================================================================
CREATE TABLE IF NOT EXISTS audit_logs (
    -- 分区键约束（PG15）：id 不作独立主键，改由末尾 (id, created_at) 联合主键承担
    id BIGSERIAL,
    tenant_id BIGINT,
    user_id BIGINT,
    username VARCHAR(150),
    action VARCHAR(100) NOT NULL,
    -- auth.login, workflow.execute, batch.seal, qc.run,
    -- asset.publish, export.download, fill.submit, permission.grant
    resource_type VARCHAR(100),
    resource_id BIGINT,
    resource_name VARCHAR(500),
    action_result VARCHAR(20), -- success, failure, denied
    request_method VARCHAR(10),
    request_path VARCHAR(500),
    request_ip VARCHAR(50),
    request_user_agent VARCHAR(500),
    request_payload JSONB,
    response_status INT,
    error_message TEXT,
    execution_time_ms INT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- 分区键 created_at 并入 PK（PG15 强约束：PK 必须包含全部分区键；15 §3.1）
    PRIMARY KEY (id, created_at)
) PARTITION BY RANGE (created_at);

-- ============================================================================
-- 11 §4.2 object_change_logs（业务对象级变更审计，按 created_at 月度 RANGE 分区）
--     15 §3.2 修订：PK 为 (id, created_at)；tenant_id 不再 REFERENCES tenants(id)
-- ============================================================================
CREATE TABLE IF NOT EXISTS object_change_logs (
    -- 分区键约束（PG15）：同 audit_logs，PK 于末尾声明
    id BIGSERIAL,

    -- 租户与操作者：tenant_id 为 NULL 表示平台级对象（RLS 放行见 15 §4.2）
    tenant_id BIGINT,
    user_id BIGINT,
    username VARCHAR(150) NOT NULL, -- 冗余操作人（含系统账号: system:import 等）
    user_agent VARCHAR(500),
    request_ip VARCHAR(50),

    -- 对象标识
    obj_type VARCHAR(50) NOT NULL,
    -- qc_rule, qc_rule_group, qc_template, qc_export_profile,
    -- dictionary, workflow_version, task_dispatch_template
    obj_code VARCHAR(100) NOT NULL,        -- rule_code / group_code / template_code
    obj_version_id BIGINT,                 -- qc_rule_versions.id 等（可为 NULL）
    obj_version VARCHAR(50),               -- 冗余版本号，便于展示
    obj_name VARCHAR(500),                 -- 变更时刻的对象名（冗余快照）

    -- 动作与结果（action 枚举见 11 §4.1：qc.rule.create/update/publish/…）
    action VARCHAR(100) NOT NULL,
    action_result VARCHAR(20) NOT NULL DEFAULT 'success', -- success, failure, denied
    error_message TEXT,

    -- 变更内容：before/after 快照 + 可读 diff（diff 生成规则见 11 §4.3）
    before_snapshot JSONB,                 -- 变更前对象整行快照（关键列）
    after_snapshot JSONB,                  -- 变更后对象整行快照
    diff JSONB,                            -- [{field, before, after}] 字段级差异
    change_reason VARCHAR(500),            -- 用户填写的变更原因（可选）

    -- 来源与关联
    source VARCHAR(20) NOT NULL DEFAULT 'ui', -- ui, api, import, system
    import_batch_id BIGINT,                -- Excel/YAML 批量导入批次（source=import 时）
    trace_id VARCHAR(64),                  -- 关联 audit_logs（HTTP 请求级）

    -- 防篡改（11 §4.6：哈希链为可选特性，默认不启用，字段先预留）
    prev_log_hash VARCHAR(64),             -- 上一条哈希
    log_hash VARCHAR(64),                  -- SHA256(上一条hash || 本条内容)

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    -- 分区键 created_at 并入 PK（PG15 强约束；15 §3.2）
    PRIMARY KEY (id, created_at)
) PARTITION BY RANGE (created_at);

-- ============================================================================
-- 分区运维函数：create_monthly_partitions(base_table, from_month, months)
--   用途: 为指定分区父表批量创建从 from_month 起连续 months 个月的月度分区；
--         幂等（IF NOT EXISTS），可反复调用，供运维/定时任务滚动预建分区。
--   示例:
--     SELECT create_monthly_partitions('audit_logs',        DATE '2027-01-01', 12);
--     SELECT create_monthly_partitions('object_change_logs', DATE '2027-01-01', 12);
--     -- 运维按需扩展：新增分区父表（如 15 §3.3 的 agent_metrics_history）时，
--     -- 只要它是 RANGE(月度时间列) 分区表，即可直接复用本函数，无需改函数体。
--   约定:
--     - 分区名 = <base_table>_YYYY_MM，边界为 UTC 零点，与其它迁移建立的分区一致；
--     - base_table 不接受外部不可信输入（仅运维/迁移调用）；标识符经 format %I 引用，
--       字面量经 %L 引用。
--   注意: 该函数建出的分区属于"无 DEFAULT 分区"的滚动方案，见文件头 §5。
-- ============================================================================
CREATE OR REPLACE FUNCTION create_monthly_partitions(
    base_table text,
    from_month date,
    months     int
) RETURNS void
LANGUAGE plpgsql
AS $$
DECLARE
    v_start     date;
    v_from      date;
    v_to        date;
    v_part_name text;
    v_from_txt  text;
    v_to_txt    text;
    i           int;
BEGIN
    IF base_table IS NULL OR base_table = '' THEN
        RAISE EXCEPTION 'create_monthly_partitions: base_table 不能为空';
    END IF;
    IF from_month IS NULL THEN
        RAISE EXCEPTION 'create_monthly_partitions: from_month 不能为空';
    END IF;
    IF months IS NULL OR months <= 0 THEN
        RAISE EXCEPTION 'create_monthly_partitions: months 必须为正整数（当前 %）', months;
    END IF;

    -- 父表必须已存在且确为分区表（防止误传普通表/视图；relkind='p' 即 partitioned table）
    IF to_regclass(base_table) IS NULL THEN
        RAISE EXCEPTION 'create_monthly_partitions: 父表 % 不存在（检查名称大小写与 search_path）',
            base_table;
    END IF;
    IF (SELECT relkind FROM pg_class WHERE oid = to_regclass(base_table)) <> 'p' THEN
        RAISE EXCEPTION 'create_monthly_partitions: % 不是分区表（relkind <> ''p''）', base_table;
    END IF;

    -- 对齐到月初：容忍传入月中任意日期（如 2027-03-15 → 2027-03-01）
    v_start := date_trunc('month', from_month)::date;

    FOR i IN 0 .. months - 1 LOOP
        v_from := (v_start + make_interval(months => i))::date;
        v_to   := (v_from + INTERVAL '1 month')::date;

        v_part_name := base_table || '_' || to_char(v_from, 'YYYY_MM');
        -- 显式 UTC 零点字面量，避免会话 TimeZone 不同导致的边界错位
        v_from_txt  := to_char(v_from, 'YYYY-MM-DD') || ' 00:00:00+00';
        v_to_txt    := to_char(v_to,   'YYYY-MM-DD') || ' 00:00:00+00';

        -- 同名对象已存在但不是该父表的分区 → 显式报错，避免 IF NOT EXISTS 静默跳过
        IF to_regclass(v_part_name) IS NOT NULL
           AND NOT EXISTS (
                SELECT 1
                  FROM pg_inherits inh
                 WHERE inh.inhrelid  = to_regclass(v_part_name)
                   AND inh.inhparent = to_regclass(base_table)
           ) THEN
            RAISE EXCEPTION 'create_monthly_partitions: % 已存在但不是 % 的分区，请人工核对',
                v_part_name, base_table;
        END IF;

        EXECUTE format(
            'CREATE TABLE IF NOT EXISTS %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)',
            v_part_name,
            base_table,
            v_from_txt,
            v_to_txt
        );
    END LOOP;
END;
$$;

COMMENT ON FUNCTION create_monthly_partitions(text, date, int) IS
    '为 RANGE(时间列) 分区父表按 UTC 月度创建连续分区；幂等，可反复调用（000006 建立，运维滚动预建分区用）';

-- ============================================================================
-- 分区创建：2025-01 ~ 2026-12（24 个月 × 2 表）
--   逐月调用上面的函数（每月 1 个分区/表），生成形如：
--     audit_logs_2025_01 … audit_logs_2026_12
--     object_change_logs_2025_01 … object_change_logs_2026_12
--   如需 2027 年起的分区，迁移执行后由运维调用 create_monthly_partitions（见函数注释）。
-- ============================================================================
DO $$
DECLARE
    v_base       text;
    v_month      date;
    v_part_count int := 0;
BEGIN
    FOREACH v_base IN ARRAY ARRAY['audit_logs', 'object_change_logs'] LOOP
        FOR v_month IN
            SELECT gs::date
              FROM generate_series(DATE '2025-01-01', DATE '2026-12-01', INTERVAL '1 month') AS gs
        LOOP
            PERFORM create_monthly_partitions(v_base, v_month, 1);
            v_part_count := v_part_count + 1;
        END LOOP;
    END LOOP;

    RAISE NOTICE '000006_init_audit_logs: 分区就绪 % 个（audit_logs / object_change_logs，2025-01 ~ 2026-12）',
        v_part_count;
END $$;

-- ============================================================================
-- 业务索引（追加写场景；清单见 15 §3.1 / 15 §3.2 = 03 §7.4 / 11 §4.2）
--   分区表上的 CREATE INDEX 会建立"分区索引"，并自动落到每个现有分区；
--   之后由 create_monthly_partitions 新建的分区也会自动继承这些索引定义。
-- ============================================================================

-- audit_logs（15 §3.1 / 03 §7.4）
CREATE INDEX IF NOT EXISTS idx_al_tenant     ON audit_logs(tenant_id);
CREATE INDEX IF NOT EXISTS idx_al_user       ON audit_logs(user_id);
CREATE INDEX IF NOT EXISTS idx_al_action     ON audit_logs(action);
CREATE INDEX IF NOT EXISTS idx_al_resource   ON audit_logs(resource_type, resource_id);
CREATE INDEX IF NOT EXISTS idx_al_result     ON audit_logs(action_result);
CREATE INDEX IF NOT EXISTS idx_al_created_at ON audit_logs USING BRIN(created_at);

-- object_change_logs（15 §3.2 / 11 §4.2 的 idx_ocl_* 清单）
CREATE INDEX IF NOT EXISTS idx_ocl_tenant_time ON object_change_logs(tenant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_ocl_obj         ON object_change_logs(tenant_id, obj_type, obj_code, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_ocl_user        ON object_change_logs(user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_ocl_action      ON object_change_logs(action, created_at DESC);
-- import_batch_id 索引（11 §4.2 原样：部分索引，绝大多数 UI 变更行为 NULL 不入索引）
-- 说明: 与下方 fk_ocl_import_batch 并存——PG 不要求引用侧建索引，本部分索引仅服务
--       "按导入批次查审计"（批次中断恢复时以批次审计生成已导入清单，12 §14）。
CREATE INDEX IF NOT EXISTS idx_ocl_import      ON object_change_logs(import_batch_id)
    WHERE import_batch_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_ocl_created_at  ON object_change_logs USING BRIN(created_at);

-- ============================================================================
-- 外键：object_change_logs.import_batch_id → qc_config_import_batches(id)
--   （12 §11.1 回写点 / 13 号 E2 项；被引用表由 000005_init_fill_platform 创建）
--   PG15：从分区表向外建 FK 合法，约束在父表声明后自动下发到每个分区；
--   已有分区时加约束会对分区做一次校验扫描（本迁移此刻无数据，成本为 0）。
--   注意: 该 ALTER 依赖 000005 已执行（qc_config_import_batches 存在）。
--   幂等：PG 的 ADD CONSTRAINT 无 IF NOT EXISTS，故用 DO 块按 pg_constraint 守卫，
--         保证迁移文件整体可重复执行（与其余 CREATE ... IF NOT EXISTS 一致）。
-- ============================================================================
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint
        WHERE conname = 'fk_ocl_import_batch'
          AND conrelid = 'object_change_logs'::regclass
    ) THEN
        ALTER TABLE object_change_logs
            ADD CONSTRAINT fk_ocl_import_batch
            FOREIGN KEY (import_batch_id) REFERENCES qc_config_import_batches(id);
    END IF;
END $$;

-- 未建索引说明（与 11/15 清单一致，刻意不扩）:
--   - trace_id：11 §4.2 仅作 audit_logs ↔ object_change_logs 关联列，未要求索引；
--     若上线后"按 trace_id 反查"成为高频查询，再由后续迁移补
--     CREATE INDEX ON object_change_logs(trace_id)。本迁移不预建。
