// Package dto 的目标系统凭证传输对象（20 §七、25 §3.6；迁移 000027/000028）。
//
// 安全约定：请求只接收 **secret 引用**（`secret_ref`），**没有任何明文/密钥值字段**；
// 响应只回显引用与元数据，不包含解析后的密钥值。
package dto

import (
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// CredentialResponse 是目标系统凭证视图（只含引用，不含明文）。
type CredentialResponse struct {
	CredentialID   int64      `json:"credential_id"`
	Name           string     `json:"name"`
	TargetSystem   string     `json:"target_system,omitempty"`
	Description    string     `json:"description,omitempty"`
	SecretRef      string     `json:"secret_ref"`
	Status         string     `json:"status"`
	CurrentVersion int        `json:"current_version"`
	LastRotatedAt  *time.Time `json:"last_rotated_at,omitempty"`
	NextRotationAt *time.Time `json:"next_rotation_at,omitempty"`
	RevokedAt      *time.Time `json:"revoked_at,omitempty"`
	RevokedBy      string     `json:"revoked_by,omitempty"`
	RevokeReason   string     `json:"revoke_reason,omitempty"`
	CreatedBy      string     `json:"created_by,omitempty"`
	UpdatedBy      string     `json:"updated_by,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// NewCredentialResponse 转换凭证视图。
func NewCredentialResponse(cred repository.Credential) CredentialResponse {
	return CredentialResponse{
		CredentialID: cred.ID, Name: cred.Name, TargetSystem: cred.TargetSystem,
		Description: cred.Description, SecretRef: cred.SecretRef, Status: cred.Status,
		CurrentVersion: cred.CurrentVersion, LastRotatedAt: cred.LastRotatedAt,
		NextRotationAt: cred.NextRotationAt, RevokedAt: cred.RevokedAt,
		RevokedBy: cred.RevokedBy, RevokeReason: cred.RevokeReason,
		CreatedBy: cred.CreatedBy, UpdatedBy: cred.UpdatedBy,
		CreatedAt: cred.CreatedAt, UpdatedAt: cred.UpdatedAt,
	}
}

// NewCredentialResponses 批量转换凭证视图。
func NewCredentialResponses(items []repository.Credential) []CredentialResponse {
	result := make([]CredentialResponse, 0, len(items))
	for _, item := range items {
		result = append(result, NewCredentialResponse(item))
	}
	return result
}

// CredentialVersionResponse 是凭证版本视图（含已退役版本，供审计追溯；只含引用）。
type CredentialVersionResponse struct {
	Version      int        `json:"version"`
	SecretRef    string     `json:"secret_ref"`
	Status       string     `json:"status"`
	Note         string     `json:"note,omitempty"`
	CreatedBy    string     `json:"created_by,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	RetiredAt    *time.Time `json:"retired_at,omitempty"`
	RetiredBy    string     `json:"retired_by,omitempty"`
	RetireReason string     `json:"retire_reason,omitempty"`
}

// NewCredentialVersionResponses 批量转换凭证版本视图。
func NewCredentialVersionResponses(items []repository.CredentialVersion) []CredentialVersionResponse {
	result := make([]CredentialVersionResponse, 0, len(items))
	for _, item := range items {
		result = append(result, CredentialVersionResponse{
			Version: item.Version, SecretRef: item.SecretRef, Status: item.Status,
			Note: item.Note, CreatedBy: item.CreatedBy, CreatedAt: item.CreatedAt,
			RetiredAt: item.RetiredAt, RetiredBy: item.RetiredBy, RetireReason: item.RetireReason,
		})
	}
	return result
}

// CredentialDetailResponse 是凭证详情（元数据 + 版本历史）。
type CredentialDetailResponse struct {
	CredentialResponse
	Versions []CredentialVersionResponse `json:"versions"`
}

// NewCredentialDetailResponse 转换凭证详情。
func NewCredentialDetailResponse(cred repository.Credential,
	versions []repository.CredentialVersion) CredentialDetailResponse {
	return CredentialDetailResponse{
		CredentialResponse: NewCredentialResponse(cred),
		Versions:           NewCredentialVersionResponses(versions),
	}
}

// CreateCredentialRequest 是 POST /api/v1/system/credentials 请求体。
//
// 只接收 secret 引用（secret_ref），**不接受明文密钥**。
type CreateCredentialRequest struct {
	Name           string     `json:"name"`
	TargetSystem   string     `json:"target_system"`
	Description    string     `json:"description"`
	SecretRef      string     `json:"secret_ref"`
	NextRotationAt *time.Time `json:"next_rotation_at"`
}

// UpdateCredentialRequest 是 PUT /api/v1/system/credentials/{credential_id} 请求体。
//
// SecretRef 仅用于拒绝（元数据修改不得变更引用；引用只能通过轮换变更）。
// NextRotationAt 省略或 null 表示清空下次轮换时间。
type UpdateCredentialRequest struct {
	Name           string     `json:"name"`
	TargetSystem   string     `json:"target_system"`
	Description    string     `json:"description"`
	SecretRef      string     `json:"secret_ref"`
	NextRotationAt *time.Time `json:"next_rotation_at"`
}

// RotateCredentialRequest 是 POST /api/v1/system/credentials/{credential_id}/rotate 请求体。
//
// 只登记新的 secret 引用并推进版本；NextRotationAt 省略或 null 表示清空下次轮换时间。
type RotateTargetCredentialRequest struct {
	SecretRef      string     `json:"secret_ref"`
	Reason         string     `json:"reason"`
	NextRotationAt *time.Time `json:"next_rotation_at"`
}

// RevokeCredentialRequest 是 POST /api/v1/system/credentials/{credential_id}/revoke 请求体。
type RevokeCredentialRequest struct {
	Reason string `json:"reason"`
}

// CheckCredentialRefRequest 是 POST /api/v1/system/credential-refs/check 请求体。
//
// 只检查引用是否可解析（返回布尔与原因），不返回密钥值、不落库。
type CheckCredentialRefRequest struct {
	SecretRef string `json:"secret_ref"`
}

// CredentialRefCheckResponse 是引用可用性检查结果（**绝不含密钥值**）。
type CredentialRefCheckResponse struct {
	SecretRef   string `json:"secret_ref,omitempty"`
	Prefix      string `json:"prefix,omitempty"`
	FormatValid bool   `json:"format_valid"`
	Resolvable  bool   `json:"resolvable"`
	Reason      string `json:"reason,omitempty"`
}

// NewCredentialRefCheckResponse 转换引用可用性检查结果。
func NewCredentialRefCheckResponse(check service.CredentialRefCheck) CredentialRefCheckResponse {
	return CredentialRefCheckResponse{
		SecretRef: check.SecretRef, Prefix: check.Prefix,
		FormatValid: check.FormatValid, Resolvable: check.Resolvable, Reason: check.Reason,
	}
}
