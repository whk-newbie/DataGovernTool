// Package dto 的质控规则变更审批传输对象（000026；19 §二、21 §二/§三）。
package dto

import (
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// RuleChangeSubmitRequest 是提交规则变更申请请求体（POST /api/v1/qc/rule-change-requests）。
type RuleChangeSubmitRequest struct {
	RuleVersionID int64  `json:"rule_version_id" binding:"required"`
	Reason        string `json:"reason" binding:"required,max=500"`
}

// RuleChangeDecisionRequest 是批准/驳回请求体（comment 必填，合规留痕）。
type RuleChangeDecisionRequest struct {
	Comment string `json:"comment" binding:"required,max=500"`
}

// RuleChangeRequestResponse 是规则变更申请视图。
type RuleChangeRequestResponse struct {
	RequestID     int64      `json:"request_id"`
	RuleVersionID int64      `json:"rule_version_id"`
	RuleCode      string     `json:"rule_code"`
	RuleName      string     `json:"rule_name,omitempty"`
	RuleVersion   string     `json:"rule_version,omitempty"`
	Status        string     `json:"status"`
	Reason        string     `json:"reason"`
	SubmittedBy   string     `json:"submitted_by"`
	SubmittedAt   time.Time  `json:"submitted_at"`
	ReviewedBy    string     `json:"reviewed_by,omitempty"`
	ReviewedAt    *time.Time `json:"reviewed_at,omitempty"`
	ReviewComment string     `json:"review_comment,omitempty"`
	PublishedAt   *time.Time `json:"published_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// NewRuleChangeRequestResponse 转换规则变更申请视图。
func NewRuleChangeRequestResponse(item repository.RuleChangeRequest) RuleChangeRequestResponse {
	return RuleChangeRequestResponse{
		RequestID: item.ID, RuleVersionID: item.RuleVersionID, RuleCode: item.RuleCode,
		RuleName: item.RuleName, RuleVersion: item.RuleVersion, Status: item.Status,
		Reason: item.Reason, SubmittedBy: item.SubmittedBy, SubmittedAt: item.SubmittedAt,
		ReviewedBy: item.ReviewedBy, ReviewedAt: item.ReviewedAt,
		ReviewComment: item.ReviewComment, PublishedAt: item.PublishedAt,
		CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt,
	}
}

// NewRuleChangeRequestResponses 批量转换规则变更申请视图。
func NewRuleChangeRequestResponses(items []repository.RuleChangeRequest) []RuleChangeRequestResponse {
	list := make([]RuleChangeRequestResponse, 0, len(items))
	for _, item := range items {
		list = append(list, NewRuleChangeRequestResponse(item))
	}
	return list
}
