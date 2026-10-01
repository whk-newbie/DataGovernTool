-- ============================================================================
-- 000016_qc_config_editable —— 质控配置"可新增/可编辑"所需的两个列
--   来源：02 §5（质控引擎表）、21 §二（版本生命周期）、29 §三（本编号登记）
--   经验来源：参考实现 `RPA_web_manage_template/qc_rules/models.py`
--             （FieldRuleGroup 字段级规则组、RuleTemplate.is_locked）
--
-- 背景：
--   现状质控配置**只能通过规则包导入产生**（前端三页均为只读、后端无 POST 创建接口），
--   业务方无法在界面上新增规则组/规则模板/规则。补齐 CRUD 时发现两处建模缺口：
--
--   1) 规则组缺少"目标字段"：参考实现里规则组是**字段级**的（一个字段一个组，组内多条子规则
--      以 AND/OR 组合，组有统一扣分与失败提示），这样"组"才有明确的失败落点与回填语义；
--      我们只有 group_code/name/logic/score，缺少 target_field_code，导致组级提示与扣分
--      "不知道该指向哪个字段"。补列后：不填 = 跨字段组合规则（保持兼容），填了 = 字段级规则组。
--
--   2) 模板缺少"锁定"：已发布/上线的模板被误改会直接影响存量批次的质控口径。
--      参考实现用 is_locked 在写入侧硬拦（比只靠权限点更可靠）。
--
-- 说明：forward-only、可空/带默认值，历史行不受影响；不新增表、不改唯一约束。
-- ============================================================================

ALTER TABLE qc_rule_group_versions
    ADD COLUMN IF NOT EXISTS target_field_code VARCHAR(100);

COMMENT ON COLUMN qc_rule_group_versions.target_field_code IS
    '规则组的目标字段编码（字段级规则组，02 §5；参考实现 FieldRuleGroup 经验）：组内规则默认校验该字段，组级扣分与失败提示指向该字段；为空表示跨字段组合规则。';

ALTER TABLE qc_template_versions
    ADD COLUMN IF NOT EXISTS is_locked BOOLEAN NOT NULL DEFAULT FALSE;

COMMENT ON COLUMN qc_template_versions.is_locked IS
    '是否锁定（参考实现 RuleTemplate.is_locked 经验）：锁定后模板不可编辑/不可增删成员，需先解锁（写审计），避免在用模板被误改。';

CREATE INDEX IF NOT EXISTS idx_qrgv_target_field
    ON qc_rule_group_versions (tenant_id, target_field_code)
    WHERE target_field_code IS NOT NULL;
