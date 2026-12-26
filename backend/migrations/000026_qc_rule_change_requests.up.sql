-- ============================================================================
-- 000026_qc_rule_change_requests —— 质控规则变更审批流（19 §二 setting:manage、21 §二/§三、29 §三）
--   来源：approval.qc_rule_change.required（000015 预置，默认 false）此前只有配置与界面提示，
--         "提交规则变更申请 → 审批/驳回 → 获批后自动发布"的链路未落地（30 号计划 M9 登记缺口）。
--
-- 语义（与 21 号状态机、19 号职责分离一致）：
--   - 申请单只针对**规则版本**（rule_version_id），审批通过后复用发布闸口（21 §3.1）把
--     draft → published；闸口未通过时申请保持 pending，由审批人看到逐项明细后再处理；
--   - 状态机：pending → approved（获批并已发布，published_at 落库）
--                    → rejected（驳回，需填写原因）
--                    → cancelled（提交人撤回自己的待审申请）
--   - 禁止提交人审批自己的申请（后端强制，tenant_admin 等其它有 publish 权限的用户可审）；
--   - 每个规则版本同时最多一条 pending 申请（部分唯一索引兜底并发提交）。
--
-- 说明：
--   - RLS 复用 000007 的 app_apply_tenant_rls（强制行级安全 + app_rw/readonly_role 策略）；
--   - 不新增权限点：提交/撤回用既有 qc_rule:edit，审批/驳回用既有 qc_rule:publish（19 §二）；
--   - forward-only：全部 IF NOT EXISTS / 幂等。
-- ============================================================================

CREATE TABLE IF NOT EXISTS qc_rule_change_requests (
    id                BIGSERIAL PRIMARY KEY,
    tenant_id         BIGINT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    rule_version_id   BIGINT NOT NULL,               -- qc_rule_versions.id（不建 FK：保留申请历史）
    rule_code         VARCHAR(100) NOT NULL,
    rule_name         VARCHAR(200),                  -- 提交时刻的规则名快照
    rule_version      VARCHAR(50),                   -- 提交时刻的版本号快照
    status            VARCHAR(20) NOT NULL DEFAULT 'pending',
    reason            VARCHAR(500) NOT NULL,         -- 提交原因（必填）
    submitted_by      VARCHAR(150) NOT NULL,         -- 提交人用户名
    submitted_by_id   BIGINT,                        -- 提交人 user id（职责分离按 id 判定）
    submitted_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    reviewed_by       VARCHAR(150),                  -- 审批人/驳回人用户名
    reviewed_by_id    BIGINT,
    reviewed_at       TIMESTAMPTZ,
    review_comment    VARCHAR(500),                  -- 批准意见/驳回原因（必填）
    published_at      TIMESTAMPTZ,                   -- 获批后规则实际发布时间
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT qc_rule_change_requests_status_check
        CHECK (status IN ('pending', 'approved', 'rejected', 'cancelled'))
);

COMMENT ON TABLE qc_rule_change_requests IS '质控规则变更审批申请（approval.qc_rule_change.required=true 时规则发布必须经审批；19 §二/21 §二）。';
COMMENT ON COLUMN qc_rule_change_requests.status IS '申请状态：pending 待审 / approved 已通过（规则已发布）/ rejected 已驳回 / cancelled 已撤回。';
COMMENT ON COLUMN qc_rule_change_requests.review_comment IS '批准意见或驳回原因（必填，写入审计）；不记录规则配置等敏感内容。';
COMMENT ON COLUMN qc_rule_change_requests.published_at IS '审批通过并实际发布规则的时间（发布闸口失败时为空）。';

-- 列表/待审中心：按租户 + 状态 + 时间倒序。
CREATE INDEX IF NOT EXISTS idx_qc_rule_change_requests_tenant_status
    ON qc_rule_change_requests (tenant_id, status, created_at DESC, id DESC);
-- 规则详情/规则页：按规则编码或版本查申请状态。
CREATE INDEX IF NOT EXISTS idx_qc_rule_change_requests_rule
    ON qc_rule_change_requests (tenant_id, rule_code, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_qc_rule_change_requests_version
    ON qc_rule_change_requests (tenant_id, rule_version_id, created_at DESC, id DESC);
-- "我的申请"筛选。
CREATE INDEX IF NOT EXISTS idx_qc_rule_change_requests_submitter
    ON qc_rule_change_requests (tenant_id, submitted_by, created_at DESC);

-- 同一规则版本同时只允许一条待审申请（并发重复提交兜底）。
CREATE UNIQUE INDEX IF NOT EXISTS uq_qc_rule_change_requests_pending
    ON qc_rule_change_requests (tenant_id, rule_version_id) WHERE status = 'pending';

-- 行级安全（复用 000007 的统一策略：未设置租户上下文即拒绝）。
SELECT app_apply_tenant_rls('qc_rule_change_requests'::regclass);
