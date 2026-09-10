-- =============================================================================
-- 迁移: 000003_init_asset_contract
-- 依据: 02 §4；说明: capture_* 动态表由 06/15 运行时创建，不在本迁移
-- =============================================================================
-- 范围：数据资产与契约模块 10 表（02 §4.1 ~ §4.10，严格按文档转写）
--   data_assets                        §4.1
--   data_contract_versions             §4.2
--   data_contract_version_fields       §4.3
--   data_asset_storage_bindings        §4.4
--   workflow_asset_bindings            §4.5
--   capture_mapping_profile_versions   §4.6
--   capture_mapping_entries            §4.7
--   tenant_asset_bindings              §4.8
--   capture_record_refs                §4.9
--   org_institution_profiles           §4.10
--
-- 依赖（由更早的迁移创建，本迁移只引用不重复定义）：
--   tenants          —— 000001，01 §2.2
--   org_units        —— 000001，01 §2.4
--   workflow_versions—— 000002，01 §3.2
--   task_results     —— 000002，01 §3.10
--
-- 不在本迁移内创建（治理边界）：
--   1) capture_{asset_code} 采集表：由 06 §四 / §十四 的发布流程（publish 触发
--      PublishAndApplyDDL）在运行时动态建表，15 §3.4 为权威模板；其 DDL 形如：
--        CREATE TABLE IF NOT EXISTS capture_{asset_code} (
--            id BIGSERIAL, tenant_id BIGINT NOT NULL, org_unit_id BIGINT,
--            capture_batch_id BIGINT NOT NULL, source_system VARCHAR(100) NOT NULL,
--            source_record_id VARCHAR(200) NOT NULL,
--            data_contract_version VARCHAR(50) NOT NULL,
--            capture_task_result_id BIGINT, content_hash VARCHAR(64),
--            captured_at TIMESTAMPTZ NOT NULL, ...
--            PRIMARY KEY (id, capture_batch_id),          -- PG15：分区表 PK 必须含分区键
--            UNIQUE (tenant_id, capture_batch_id, source_system, source_record_id)
--        ) PARTITION BY HASH (capture_batch_id);          -- 唯一约束含分区键，兼作 ON CONFLICT 目标
--      16 个 HASH 分区（MODULUS 16 / REMAINDER 0-15）、索引、RLS 与 qc_scope 视图
--      同由运行时创建（06 §4.1）；没有任何表以 FK 引用 capture_* 行，故本迁移中的
--      capture_record_refs.record_id / table_name 等均为普通列（15 §3.4 说明）。
--   2) 本迁移不写种子数据、不建 RLS 策略、不建分区（RLS 见 15 §4 与后续 008/009 迁移；
--      分区仅用于 capture_* 动态表）。
--   3) 文档中的角色/枚举（如 status、field_type、sensitivity_level 取值）以注释登记，
--      不落 CHECK/ENUM 约束（02 §4 未定义；受控枚举口径见 29 §四 ③）。
--
-- 语义引用（仅注释，见 06 §十~§十九 治理设计）：
--   §十一 契约唯一状态机 submitted → draft → review → published → deprecated，
--         DDL 仅在 published 触发；02 §4.2 列出的 draft/review/published/deprecated 即其落表态。
--   §十二 变更分级（patch/minor 自动合规，major 走 owner review），版本主语为
--         data_contract_versions.version，UNIQUE(data_asset_id, version) 为权威去重口径。
--   §十三/§4.8 契约 = 平台级版本链 + 租户绑定；tenant_asset_bindings 表达每租户启用
--         的契约版本与字段集（12 号"目标局点字段差异"由此表达，不改写全局契约）。
--   §十四 publish 触发 DDL / 运行期零影响；§十六 补齐 workflow_versions +
--         workflow_asset_bindings 引用链（T3）；§十七 字段核验以租户绑定的 published
--         契约字段集为基准（读 tenant_asset_bindings + data_contract_version_fields）。
--   §十九 验收：批次经 capture_batch_assets.contract_version_id 钉住版本，契约版本冻结。
-- =============================================================================

-- -----------------------------------------------------------------------------
-- §4.1 data_assets（数据资产）
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS data_assets (
    id BIGSERIAL PRIMARY KEY,
    code VARCHAR(100) NOT NULL UNIQUE,
    name VARCHAR(200) NOT NULL,
    category VARCHAR(50), -- basic_info, exam, followup, etc.
    description TEXT,
    business_domain VARCHAR(100), -- resident_archive, physical_exam
    is_system BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_by VARCHAR(150)
);

CREATE INDEX IF NOT EXISTS idx_data_assets_code ON data_assets(code);
CREATE INDEX IF NOT EXISTS idx_data_assets_category ON data_assets(category);

-- -----------------------------------------------------------------------------
-- §4.2 data_contract_versions（数据契约版本）
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS data_contract_versions (
    id BIGSERIAL PRIMARY KEY,
    data_asset_id BIGINT NOT NULL REFERENCES data_assets(id) ON DELETE CASCADE,
    version VARCHAR(50) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'draft',
    -- draft, review, published, deprecated
    -- Agent 上报仅产生 draft；DDL 仅在 publish 触发；submitted/review 等完整生命周期与仲裁见 06 号文档
    change_summary TEXT,
    published_at TIMESTAMPTZ,
    published_by VARCHAR(150),
    deprecated_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(data_asset_id, version)
);

CREATE INDEX IF NOT EXISTS idx_dcv_asset ON data_contract_versions(data_asset_id);
CREATE INDEX IF NOT EXISTS idx_dcv_status ON data_contract_versions(status);

-- -----------------------------------------------------------------------------
-- §4.3 data_contract_version_fields（契约字段）
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS data_contract_version_fields (
    id BIGSERIAL PRIMARY KEY,
    contract_version_id BIGINT NOT NULL REFERENCES data_contract_versions(id) ON DELETE CASCADE,
    field_code VARCHAR(100) NOT NULL,
    field_name VARCHAR(200) NOT NULL,
    field_type VARCHAR(50) NOT NULL, -- string, integer, float, date, datetime, boolean, json
    physical_column_name VARCHAR(100) NOT NULL,
    max_length INT,
    precision_scale VARCHAR(20), -- 如 "10,2"
    is_nullable BOOLEAN NOT NULL DEFAULT TRUE,
    is_natural_key BOOLEAN NOT NULL DEFAULT FALSE,
    default_value TEXT,
    validation_rules JSONB, -- {pattern, min, max, enum}
    dictionary_code VARCHAR(100), -- 关联数据字典
    sensitivity_level VARCHAR(20), -- public, internal, confidential, secret
    is_indexed BOOLEAN NOT NULL DEFAULT FALSE,
    is_qc_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    is_exportable BOOLEAN NOT NULL DEFAULT TRUE,
    is_fillable BOOLEAN NOT NULL DEFAULT FALSE,
    fill_strategy VARCHAR(50), -- overwrite, append_if_empty
    field_order INT DEFAULT 0,
    description TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(contract_version_id, field_code)
);

CREATE INDEX IF NOT EXISTS idx_dcvf_contract ON data_contract_version_fields(contract_version_id);
CREATE INDEX IF NOT EXISTS idx_dcvf_code ON data_contract_version_fields(field_code);

-- -----------------------------------------------------------------------------
-- §4.4 data_asset_storage_bindings（资产存储绑定）
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS data_asset_storage_bindings (
    id BIGSERIAL PRIMARY KEY,
    data_asset_id BIGINT NOT NULL REFERENCES data_assets(id) ON DELETE CASCADE,
    contract_version_id BIGINT NOT NULL REFERENCES data_contract_versions(id),
    storage_type VARCHAR(50) NOT NULL DEFAULT 'postgres_table',
    table_name VARCHAR(100) NOT NULL,
    partition_strategy VARCHAR(50), -- none, hash, range
    partition_key VARCHAR(100),
    retention_days INT, -- 数据保留天数，NULL 表示永久
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(data_asset_id, contract_version_id)
);

CREATE INDEX IF NOT EXISTS idx_dasb_asset ON data_asset_storage_bindings(data_asset_id);

-- -----------------------------------------------------------------------------
-- §4.5 workflow_asset_bindings（工作流资产绑定）
-- 引用链闭环（06 §十六 T3）：workflow_versions → 本表 → 契约版本 → capture 表
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS workflow_asset_bindings (
    id BIGSERIAL PRIMARY KEY,
    workflow_version_id BIGINT NOT NULL REFERENCES workflow_versions(id) ON DELETE CASCADE,
    data_asset_id BIGINT NOT NULL REFERENCES data_assets(id),
    contract_version_id BIGINT NOT NULL REFERENCES data_contract_versions(id),
    binding_type VARCHAR(20) NOT NULL, -- produce, consume
    is_required BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(workflow_version_id, data_asset_id, binding_type)
);

CREATE INDEX IF NOT EXISTS idx_wab_workflow ON workflow_asset_bindings(workflow_version_id);
CREATE INDEX IF NOT EXISTS idx_wab_asset ON workflow_asset_bindings(data_asset_id);

-- -----------------------------------------------------------------------------
-- §4.6 capture_mapping_profile_versions（来源映射配置版本）
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS capture_mapping_profile_versions (
    id BIGSERIAL PRIMARY KEY,
    data_asset_id BIGINT NOT NULL REFERENCES data_assets(id) ON DELETE CASCADE,
    contract_version_id BIGINT NOT NULL REFERENCES data_contract_versions(id),
    source_system VARCHAR(100) NOT NULL,
    profile_version VARCHAR(50) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'draft',
    description TEXT,
    published_at TIMESTAMPTZ,
    published_by VARCHAR(150),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(data_asset_id, source_system, profile_version)
);

CREATE INDEX IF NOT EXISTS idx_cmpv_asset ON capture_mapping_profile_versions(data_asset_id);
CREATE INDEX IF NOT EXISTS idx_cmpv_source ON capture_mapping_profile_versions(source_system);

-- -----------------------------------------------------------------------------
-- §4.7 capture_mapping_entries（字段映射条目）
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS capture_mapping_entries (
    id BIGSERIAL PRIMARY KEY,
    profile_version_id BIGINT NOT NULL REFERENCES capture_mapping_profile_versions(id) ON DELETE CASCADE,
    target_field_code VARCHAR(100) NOT NULL, -- 标准字段
    source_field_key VARCHAR(200) NOT NULL, -- 来源技术键
    transform_type VARCHAR(50), -- direct, date_format, enum_map, unit_convert
    transform_config JSONB,
    default_value TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(profile_version_id, target_field_code)
);

CREATE INDEX IF NOT EXISTS idx_cme_profile ON capture_mapping_entries(profile_version_id);

-- -----------------------------------------------------------------------------
-- §4.8 tenant_asset_bindings（租户资产启用）
-- 语义（06 §13.1 C-3 / 02 §4.8 注）：契约 = 平台级版本链 + 租户绑定；本表表达每租户
-- 选择/启用特定契约版本与字段集，12 号字段核验以本表绑定的 published 契约字段集为基准。
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS tenant_asset_bindings (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    data_asset_id BIGINT NOT NULL REFERENCES data_assets(id),
    contract_version_id BIGINT NOT NULL REFERENCES data_contract_versions(id),
    is_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, data_asset_id)
);

CREATE INDEX IF NOT EXISTS idx_tab_tenant ON tenant_asset_bindings(tenant_id);
CREATE INDEX IF NOT EXISTS idx_tab_asset ON tenant_asset_bindings(data_asset_id);

-- -----------------------------------------------------------------------------
-- §4.9 capture_record_refs（采集记录引用）
-- 说明（15 §3.4）：record_id 指向 capture_{asset_code}.id，但平台不建 FK —— 动态采集表
-- 运行时创建且 PK 为 (id, capture_batch_id)，故 tenant_id/capture_batch_id/record_id 均为
-- 普通列（capture_batch_id 与 15 §3.4 分区键对齐，仅作裁剪与关联用）。
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS capture_record_refs (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    capture_batch_id BIGINT NOT NULL,
    task_result_id BIGINT NOT NULL REFERENCES task_results(id),
    asset_code VARCHAR(100) NOT NULL,
    table_name VARCHAR(100) NOT NULL,
    record_id BIGINT NOT NULL,
    source_record_id VARCHAR(200),
    natural_key_hash VARCHAR(64),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_crr_tenant_batch ON capture_record_refs(tenant_id, capture_batch_id);
CREATE INDEX IF NOT EXISTS idx_crr_task_result ON capture_record_refs(task_result_id);
CREATE INDEX IF NOT EXISTS idx_crr_asset_record ON capture_record_refs(asset_code, record_id);

-- -----------------------------------------------------------------------------
-- §4.10 org_institution_profiles（组织机构资料）
-- -----------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS org_institution_profiles (
    id BIGSERIAL PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    org_unit_id BIGINT NOT NULL REFERENCES org_units(id) ON DELETE CASCADE,
    source_system VARCHAR(100) NOT NULL,
    profile_version VARCHAR(50) NOT NULL,
    institution_name VARCHAR(200) NOT NULL,
    institution_code VARCHAR(100),
    source_institution_names TEXT[], -- 别名列表
    source_institution_codes TEXT[], -- 编码别名
    effective_from DATE NOT NULL,
    effective_to DATE,
    status VARCHAR(20) NOT NULL DEFAULT 'active',
    checksum VARCHAR(64),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    UNIQUE(tenant_id, org_unit_id, source_system, profile_version)
);

CREATE INDEX IF NOT EXISTS idx_oip_tenant_org ON org_institution_profiles(tenant_id, org_unit_id);
CREATE INDEX IF NOT EXISTS idx_oip_source_system ON org_institution_profiles(source_system);
CREATE INDEX IF NOT EXISTS idx_oip_effective ON org_institution_profiles(effective_from, effective_to);

-- =============================================================================
-- 迁移结束：000003_init_asset_contract（10 表 + 20 索引，不含主键/唯一约束的隐含索引）
-- =============================================================================
