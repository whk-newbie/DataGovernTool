-- ============================================================================
-- 000017_qc_parent_binding —— 质控配置严格父子绑定 + 目标资产维度
--   来源：02 §5（质控引擎表）、21 §二（版本生命周期）、29 §三（本编号登记）
--   口径来源：业务方 2026-10-01 拍板——「规则 → 规则组」必选、「规则组 → 模板」必选（严格父子）
--
-- 背景：
--   现状是**自由多对多**（qc_rule_group_rules / qc_template_rules 两张连接表），
--   一条规则可以挂任意多个组、一个组可以挂任意多个模板；业务方要求改为**父子层级**：
--   模板 ← 规则组 ← 规则，每一层只有一个父。
--
-- 设计（关键：单一写入口，两处一致）：
--   - 新增**权威父指针**列：qc_rule_versions.rule_group_version_id、
--     qc_rule_group_versions.template_version_id；
--   - **保留**既有连接表：21 §三 发布闸口的闭包检查与既有规则包导入路径读的是连接表，
--     故由服务层写入口同时维护两处（而不是让两个真相来源并存、各自被不同代码读写）；
--   - 同时补 target_asset_code（目标资产/表）：本平台表由契约驱动生成 capture_<asset_code>，
--     故"表"这一维即数据资产编码，供界面下拉选择（字段维度沿用已有的 target_field_code）。
--
-- 兼容与回填：
--   - 列可空（历史数据可能没有父），应用层在**创建时强制必选**；发布闸口另行校验层级完整；
--   - 历史行按连接表反推父指针（同一条规则挂多个组时取最小 id 的组，并在 30 号登记"多父历史数据"）。
-- ============================================================================

ALTER TABLE qc_rule_versions
    ADD COLUMN IF NOT EXISTS rule_group_version_id BIGINT REFERENCES qc_rule_group_versions(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS target_asset_code VARCHAR(100);

ALTER TABLE qc_rule_group_versions
    ADD COLUMN IF NOT EXISTS template_version_id BIGINT REFERENCES qc_template_versions(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS target_asset_code VARCHAR(100);

COMMENT ON COLUMN qc_rule_versions.rule_group_version_id IS
    '所属规则组（业务方口径：规则必须属于一个规则组，父子必选；历史数据可空）。';
COMMENT ON COLUMN qc_rule_group_versions.template_version_id IS
    '所属模板（业务方口径：规则组必须属于一个模板，父子必选；历史数据可空）。';
COMMENT ON COLUMN qc_rule_versions.target_asset_code IS
    '目标资产编码（等同于"表"：capture_<asset_code>；界面下拉选数据资产）。';
COMMENT ON COLUMN qc_rule_group_versions.target_asset_code IS
    '目标资产编码（字段级规则组所在表；界面下拉选数据资产）。';

CREATE INDEX IF NOT EXISTS idx_qrv_rule_group ON qc_rule_versions (rule_group_version_id);
CREATE INDEX IF NOT EXISTS idx_qrgv_template ON qc_rule_group_versions (template_version_id);
CREATE INDEX IF NOT EXISTS idx_qrv_target_asset ON qc_rule_versions (tenant_id, target_asset_code)
    WHERE target_asset_code IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_qrgv_target_asset ON qc_rule_group_versions (tenant_id, target_asset_code)
    WHERE target_asset_code IS NOT NULL;

-- 回填父指针（历史数据）：一条规则挂多个组时取最小 group id（多父情况在 30 号登记）。
UPDATE qc_rule_versions r
SET rule_group_version_id = g.min_group
FROM (
    SELECT rule_version_id, MIN(rule_group_version_id) AS min_group
    FROM qc_rule_group_rules GROUP BY rule_version_id
) g
WHERE g.rule_version_id = r.id AND r.rule_group_version_id IS NULL;

UPDATE qc_rule_group_versions grp
SET template_version_id = t.min_template
FROM (
    SELECT rule_group_version_id, MIN(template_version_id) AS min_template
    FROM qc_template_rules WHERE rule_group_version_id IS NOT NULL GROUP BY rule_group_version_id
) t
WHERE t.rule_group_version_id = grp.id AND grp.template_version_id IS NULL;
