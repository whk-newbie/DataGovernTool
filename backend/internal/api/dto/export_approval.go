// Package dto 的导出审批传输对象（20 §4.2）。
package dto

import (
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// ExportApprovalRequest 是提交导出申请请求体。
type ExportApprovalRequest struct {
	ResourceType string `json:"resource_type" binding:"required,max=50"`
	ResourceID   *int64 `json:"resource_id"`
	ResourceName string `json:"resource_name" binding:"max=200"`
	// Scope 是导出范围（如 capture_batch_ids/template_codes/time_from/time_to/fields）。
	Scope map[string]any `json:"scope"`
	// SensitiveLevels 声明涉及敏感级别（20 §4.1）；无敏感列时填 ["public"]。
	SensitiveLevels []string `json:"sensitive_levels" binding:"required,min=1,dive,max=20"`
	MaskPolicy      string   `json:"mask_policy" binding:"max=30"`
	Reason          string   `json:"reason" binding:"max=500"`
}

// ExportApprovalDecisionRequest 是批准/驳回请求体（comment 必填，合规留痕）。
type ExportApprovalDecisionRequest struct {
	Comment string `json:"comment" binding:"required,max=500"`
}

// ExportApprovalResponse 是导出审批视图。
type ExportApprovalResponse struct {
	ApprovalID      int64          `json:"approval_id"`
	Requester       string         `json:"requester"`
	ResourceType    string         `json:"resource_type"`
	ResourceID      *int64         `json:"resource_id,omitempty"`
	ResourceName    string         `json:"resource_name,omitempty"`
	Scope           map[string]any `json:"scope"`
	SensitiveLevels []string       `json:"sensitive_levels"`
	MaskPolicy      string         `json:"mask_policy"`
	Reason          string         `json:"reason,omitempty"`
	Status          string         `json:"status"`
	Approver        string         `json:"approver,omitempty"`
	DecisionComment string         `json:"decision_comment,omitempty"`
	ArtifactID      *int64         `json:"artifact_id,omitempty"`
	ExpiresAt       time.Time      `json:"expires_at"`
	DecidedAt       *time.Time     `json:"decided_at,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	// DownloadReady 表示批准且产物已生成，可下载（20 §4.3 短时签名 URL）。
	DownloadReady bool `json:"download_ready"`
}

// NewExportApprovalResponse 转换审批视图。
func NewExportApprovalResponse(item repository.ExportApproval, downloadReady bool) ExportApprovalResponse {
	return ExportApprovalResponse{
		ApprovalID: item.ID, Requester: item.Requester, ResourceType: item.ResourceType,
		ResourceID: item.ResourceID, ResourceName: item.ResourceName, Scope: item.Scope,
		SensitiveLevels: item.SensitiveLevels, MaskPolicy: item.MaskPolicy, Reason: item.Reason,
		Status: item.Status, Approver: item.Approver, DecisionComment: item.DecisionComment,
		ArtifactID: item.ArtifactID, ExpiresAt: item.ExpiresAt, DecidedAt: item.DecidedAt,
		CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt, DownloadReady: downloadReady,
	}
}

// UpdateSettingsRequest 是 PUT /api/v1/settings 请求体（键 → 值，批量更新）。
type UpdateSettingsRequest struct {
	Values map[string]any `json:"values" binding:"required,min=1"`
}
