-- ============================================================================
-- 000019_qc_config_enabled_flag —— 规则/规则组/模板启用开关
--   来源：21 §二（版本生命周期）、25 §三（配置页交互）、29 §三（本编号登记）
--   口径来源：业务方 2026-10-02——「规则、规则组、模板新增一个启用与否的字段，可在页面开关」。
--
-- 为什么**不复用 status**：status 是**版本生命周期**（draft→published→deprecated，只前进、
-- 影响发布闸口与审计），而"启用与否"是**运行期开关**（已发布的规则可临时停用而不废弃版本）。
-- 两者语义正交：把停用塞进 status 会让"想恢复"变成"重新发布"，且丢失"曾经发布过"的事实。
--
-- 与既有 is_enabled 的关系：
--   - `qc_rule_group_rules.is_enabled` / `qc_template_rules.is_enabled` 是**成员级**开关
--     （某个规则在某组里是否参与）——保留不变；
--   - 本迁移加的是**对象级**开关（这条规则/这个组/这个模板整体是否启用）。
--   执行时的有效状态 = 对象级启用 AND 成员级启用（父级停用即整体不参与，见 05 §四）。
--
-- 默认 TRUE：不改变任何既有行为（现网已发布对象继续参与执行）。
-- 历史 deprecated 数据默认置 FALSE：已停用版本不应因为加字段而"复活"参与执行。
-- ============================================================================

ALTER TABLE qc_rule_versions
    ADD COLUMN IF NOT EXISTS is_enabled BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE qc_rule_group_versions
    ADD COLUMN IF NOT EXISTS is_enabled BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE qc_template_versions
    ADD COLUMN IF NOT EXISTS is_enabled BOOLEAN NOT NULL DEFAULT TRUE;

COMMENT ON COLUMN qc_rule_versions.is_enabled IS
    '运行期启用开关（与 status 正交）：false 时该规则不参与质控执行，但仍保留版本与审计。';
COMMENT ON COLUMN qc_rule_group_versions.is_enabled IS
    '运行期启用开关：false 时该组下所有规则不参与执行（成员级 is_enabled 仍然生效，二者取与）。';
COMMENT ON COLUMN qc_template_versions.is_enabled IS
    '运行期启用开关：false 时该模板不参与下发与执行。';

-- 历史已停用版本置为未启用：避免"加了字段之后旧的 deprecated 规则被当成启用"。
UPDATE qc_rule_versions SET is_enabled = FALSE WHERE status = 'deprecated' AND is_enabled;
UPDATE qc_rule_group_versions SET is_enabled = FALSE WHERE status = 'deprecated' AND is_enabled;
UPDATE qc_template_versions SET is_enabled = FALSE WHERE status = 'deprecated' AND is_enabled;

-- 列表页需要"按启用状态筛选"，故建部分索引（只索引未启用的行，索引小且命中准）。
CREATE INDEX IF NOT EXISTS idx_qrv_disabled
    ON qc_rule_versions (tenant_id, id DESC) WHERE NOT is_enabled;
CREATE INDEX IF NOT EXISTS idx_qrgv_disabled
    ON qc_rule_group_versions (tenant_id, id DESC) WHERE NOT is_enabled;
CREATE INDEX IF NOT EXISTS idx_qtv_disabled
    ON qc_template_versions (tenant_id, id DESC) WHERE NOT is_enabled;
