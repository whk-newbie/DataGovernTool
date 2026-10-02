-- ============================================================================
-- 000022_qc_template_categories —— 规则模板类别（可管理字典）
--   来源：25 §三（质控配置页）、29 §三（本编号登记）
--   口径来源：业务方 2026-10-02——「只要模板类型」（即参考实现的 RuleTemplateCategory）。
--
-- 参考实现：`RuleTemplateCategory` 是一张独立的类别表，规则模板以外键引用；
-- 本项目此前只有 `qc_template_versions.category` 这个**自由文本**，问题：
--   1. 同一类别会被写成多种写法（"居民档案" / "居民健康档案"），筛选与统计对不上；
--   2. 无法维护类别的说明与排序，也无法停用某个类别。
--
-- 设计：类别独立成表（按租户隔离），模板仍保留 category 文本字段以便兼容，
-- 但界面改为**下拉选择**；本迁移把既有文本值去重回填为类别记录，保证历史模板不丢类别。
-- ============================================================================

CREATE TABLE IF NOT EXISTS qc_template_categories (
    id          BIGSERIAL PRIMARY KEY,
    tenant_id   BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    code        VARCHAR(50) NOT NULL,
    name        VARCHAR(100) NOT NULL,
    description VARCHAR(500),
    -- 排序值（越小越前）：界面按下拉展示顺序稳定，不依赖创建时间
    sort_order  INTEGER NOT NULL DEFAULT 0,
    -- 启停：停用的类别不再出现在新建下拉里，但历史模板仍可显示其名称
    is_enabled  BOOLEAN NOT NULL DEFAULT TRUE,
    created_by  VARCHAR(100),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- 同租户内编码唯一（名称允许重复，避免"重名即报错"的过度约束）
    CONSTRAINT qc_template_categories_tenant_code_key UNIQUE (tenant_id, code)
);

COMMENT ON TABLE qc_template_categories IS '规则模板类别（参考实现 RuleTemplateCategory）：模板的类别从此下拉选择。';
COMMENT ON COLUMN qc_template_categories.code IS '类别编码（租户内唯一，稳定标识，用于导入导出）。';
COMMENT ON COLUMN qc_template_categories.is_enabled IS '是否启用：停用后不再出现在新建/编辑下拉，历史模板仍显示。';

CREATE INDEX IF NOT EXISTS idx_qc_template_categories_tenant
    ON qc_template_categories (tenant_id, sort_order, id);

-- 历史数据回填：把既有模板里出现过的类别文本去重后登记为类别记录（编码自动生成 C###）。
WITH distinct_categories AS (
    SELECT DISTINCT tenant_id, BTRIM(category) AS name
    FROM qc_template_versions
    WHERE COALESCE(BTRIM(category), '') <> ''
), numbered AS (
    SELECT tenant_id, name,
           ROW_NUMBER() OVER (PARTITION BY tenant_id ORDER BY name) AS seq
    FROM distinct_categories
)
INSERT INTO qc_template_categories (tenant_id, code, name, description, sort_order)
SELECT tenant_id,
       'CAT' || LPAD(seq::text, 3, '0'),
       name,
       '由历史模板类别自动登记（000022 回填）',
       seq::int
FROM numbered
ON CONFLICT (tenant_id, code) DO NOTHING;
