-- ============================================================================
-- 000015_platform_settings —— 平台配置中心（审批策略 + 导出脱敏策略）
--   来源：19 §二（`setting:manage` "平台配置"权限点，此前无任何落地）、
--         20 §4.2（导出审批）/§4.3（掩码策略，**已改为可配置**）、
--         24 §三（配置管理：密钥走 *_ref，业务策略走本表）、29 §三（本编号登记）
--
-- 背景：
--   "导出是否需要审批""变更是否需要审批""导出的机密/绝密字段是否脱敏"过去是**写死在代码里**的
--   合规策略：导出审批必走（20 §4.2）、契约不兼容变更必走 review（06 §十五）、
--   掩码"不能豁免"（20 §4.3）。业务方要求这些改为**系统管理员可配置**：
--   关闭审批时"直接下一步、默认通过审核"，关闭脱敏时"不脱敏"（含绝密字段，已按业务要求接受该风险）。
--
-- 设计：
--   - 键值表 + 元数据（类型/分类/显示名/说明），界面据此自动渲染，避免"新增配置要改前端"；
--   - `tenant_id IS NULL` 为**平台级**设置（本期唯一使用的层级）：复用 000007 的 RLS 语义——
--     平台行对租户会话只读可见、仅平台管理员可写；
--   - 预留租户级覆盖（tenant_id 非空），唯一索引用 COALESCE(tenant_id,0) 规避 NULL 不相等的问题；
--   - 预置默认值**保持既有行为**：导出需审批=true、契约变更需审批=true、规则变更需审批=false
--     （规则变更此前无审批流）、脱敏总开关=true、默认策略=mask_confidential。
--   - forward-only：IF NOT EXISTS + ON CONFLICT DO NOTHING。
-- ============================================================================

CREATE TABLE IF NOT EXISTS platform_settings (
    id           BIGSERIAL PRIMARY KEY,
    tenant_id    BIGINT,                                  -- NULL = 平台级（默认层级）
    setting_key  VARCHAR(100) NOT NULL,
    setting_value JSONB NOT NULL,
    value_type   VARCHAR(20) NOT NULL DEFAULT 'bool',     -- bool | int | string | json | enum
    category     VARCHAR(30)  NOT NULL DEFAULT 'general', -- approval | masking | general
    display_name VARCHAR(100) NOT NULL,
    description  VARCHAR(500),
    enum_options JSONB,                                   -- value_type=enum 时的候选项（label/value）
    updated_by   VARCHAR(150),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE platform_settings IS '平台配置中心（19 §二 setting:manage）：审批策略与导出脱敏策略等可配置项；platform_settings 的平台行（tenant_id IS NULL）对所有租户只读可见，仅平台管理员可写。';
COMMENT ON COLUMN platform_settings.setting_value IS '配置值（JSONB）：bool/int/string/json 按 value_type 解释。';
COMMENT ON COLUMN platform_settings.enum_options IS 'enum 类型的候选项：[{label,value}]，前端据此渲染下拉。';

-- 唯一键：NULL 在唯一约束里互不相等，故用 COALESCE 建函数索引。
CREATE UNIQUE INDEX IF NOT EXISTS uq_platform_settings_key
    ON platform_settings (COALESCE(tenant_id, 0), setting_key);

CREATE INDEX IF NOT EXISTS idx_platform_settings_category
    ON platform_settings (category, setting_key);

-- 行级安全：平台行（tenant_id IS NULL）租户只读可见，写入需平台管理员（000007 统一策略）。
SELECT app_apply_tenant_rls('platform_settings'::regclass);

-- ---- 预置配置项（默认值 = 变更前的既有行为，避免"升级即改行为"）----
INSERT INTO platform_settings (tenant_id, setting_key, setting_value, value_type, category, display_name, description)
VALUES
    (NULL, 'approval.export.required',          'true'::jsonb,  'bool', 'approval',
     '数据导出是否需要审批',
     '关闭后：提交导出申请直接下一步并默认通过（记为"策略免审批"），不再需要审批人操作；审批记录仍完整留痕。'),
    (NULL, 'approval.contract_change.required', 'true'::jsonb,  'bool', 'approval',
     '契约/字段变更是否需要审批',
     '关闭后：不兼容（Major）变更不再进入待审，直接按"批准"路径自动通过并执行变更（等价于管理员批准）。'),
    (NULL, 'approval.qc_rule_change.required',  'false'::jsonb, 'bool', 'approval',
     '质控规则修改是否需要审批',
     '默认关闭（与变更前一致：规则发布只需 qc_rule:publish 权限）。开启后规则发布需先提交变更申请并获批。'),
    (NULL, 'masking.export.enabled',            'true'::jsonb,  'bool', 'masking',
     '导出脱敏功能开关',
     '开启时：提交导出申请可选择脱敏策略（或选择不脱敏）；关闭时：导出申请一律不脱敏（mask_policy=none），不再提供脱敏选项。'),
    (NULL, 'masking.export.default_policy',     '"mask_confidential"'::jsonb, 'enum', 'masking',
     '导出默认脱敏策略',
     '总开关开启时的默认值。注意：选择 none 表示明文导出（含绝密字段），此为本项目按业务要求接受的风险项（20 §4.3 已同步）。')
ON CONFLICT DO NOTHING;

-- enum 候选值单独补写（避免 INSERT 里塞长 JSON 影响可读性）。
UPDATE platform_settings
SET enum_options = '[{"label":"不脱敏（明文）","value":"none"},{"label":"掩码机密","value":"mask_confidential"},{"label":"全部掩码","value":"mask_all"},{"label":"剔除绝密","value":"strip_secret"}]'::jsonb
WHERE setting_key = 'masking.export.default_policy' AND enum_options IS NULL;
