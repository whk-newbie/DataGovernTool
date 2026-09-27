-- ============================================================================
-- 000014_export_approvals —— 合规导出审批流（20 §4.2）
--   来源：20 §4.2（导出审批状态机）、20 §4.3（掩码强制与签名 URL）、
--         29 §三 +7（本表登记）、29 §三（实现期补充权限点 export:approve）
--
-- 背景：
--   "包含明文列 / 超机构范围"的导出必须先经审批（20 §4.2），审批记录本身是合规证据，
--   必须可检索（谁申请、导出范围、涉及哪些敏感级别、谁批的、意见、时间）。
--   此前导出（运行日志导出、规则包导出）直接下发，缺少审批环节与留痕表。
--
-- 状态机：pending → approved（生成产物 + 短时签名 URL）
--                 → rejected（通知提交人并审计）
--         到期未审 → expired（72 小时，惰性判定，见 service 层）
--         提交人撤回 → cancelled
--
-- 说明：
--   - RLS 复用 000007 的 app_apply_tenant_rls（强制行级安全 + app_rw/readonly_role 策略）；
--   - 产物走 artifacts（03 §7.3）；对象存储未接入前 artifact_id 为空、下载由接口显式拒绝（诚实登记）；
--   - 新增权限点 export:approve（20 §4.2 approver）并授予租户管理员角色；
--   - forward-only：全部 IF NOT EXISTS / ON CONFLICT DO NOTHING。
-- ============================================================================

CREATE TABLE IF NOT EXISTS export_approvals (
    id               BIGSERIAL PRIMARY KEY,
    tenant_id        BIGINT NOT NULL,
    requester        VARCHAR(150) NOT NULL,
    resource_type    VARCHAR(50) NOT NULL,           -- qc_run | task_log | rule_package | artifact | other
    resource_id      BIGINT,
    resource_name    VARCHAR(200),
    scope            JSONB NOT NULL DEFAULT '{}'::jsonb,
    sensitive_levels TEXT[] NOT NULL DEFAULT '{}',   -- 本次导出涉及的敏感级别清单（20 §4.1）
    mask_policy      VARCHAR(30) NOT NULL DEFAULT 'mask_confidential',
    reason           VARCHAR(500),
    status           VARCHAR(20) NOT NULL DEFAULT 'pending',
    approver         VARCHAR(150),
    decision_comment VARCHAR(500),
    artifact_id      BIGINT,                          -- 批准后产物（对象存储未接入时为空）
    expires_at       TIMESTAMPTZ NOT NULL,
    decided_at       TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT export_approvals_status_check CHECK (
        status IN ('pending', 'approved', 'rejected', 'expired', 'cancelled')
    )
);

COMMENT ON TABLE export_approvals IS '合规导出审批（20 §4.2）：含明文列或超机构范围的导出必须经 approver 审批，记录范围/敏感级别/意见，作为合规证据。';
COMMENT ON COLUMN export_approvals.scope IS '导出范围（JSONB）：如 {capture_batch_ids:[], template_codes:[], time_from, time_to, fields:[]}。';
COMMENT ON COLUMN export_approvals.sensitive_levels IS '涉及敏感级别清单（20 §4.1：public/internal/confidential/secret）。';
COMMENT ON COLUMN export_approvals.mask_policy IS '掩码策略：mask_confidential（默认掩码机密）/ mask_all / strip_secret（绝密剔除）。';
COMMENT ON COLUMN export_approvals.expires_at IS '审批时限（默认 72h，20 §4.2）：超期未审由服务层惰性置 expired。';

CREATE INDEX IF NOT EXISTS idx_export_approvals_tenant_status
    ON export_approvals (tenant_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_export_approvals_requester
    ON export_approvals (tenant_id, requester, created_at DESC);

-- 行级安全（复用 000007 的统一策略：未设置租户上下文即拒绝）。
SELECT app_apply_tenant_rls('export_approvals'::regclass);

-- 权限点：导出审批（20 §4.2 approver）。resource=export、action=approve。
INSERT INTO permissions (code, name, resource, action, group_code, description)
VALUES ('export:approve', '导出审批', 'export', 'approve', 'audit',
        '批准/驳回导出申请（含明文列或超机构范围的导出必经审批，20 §4.2）')
ON CONFLICT (code) DO NOTHING;

-- 授予既有管理员角色：租户管理员（tenant_admin）与平台管理员（platform_admin）。
INSERT INTO role_permissions (role_id, permission_id)
SELECT r.id, p.id
FROM roles r
JOIN permissions p ON p.code = 'export:approve'
WHERE r.code IN ('tenant_admin', 'platform_admin')
ON CONFLICT (role_id, permission_id) DO NOTHING;
