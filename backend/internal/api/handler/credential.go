// Package handler 的目标系统凭证接口（20 §七、25 §3.6；迁移 000027/000028）。
//
// 路由（全部要求 setting:manage）：
//
//	GET    /api/v1/system/credentials                          列表（筛选/分页；只返回引用，不返回明文）
//	POST   /api/v1/system/credentials                          登记（只接收 secret 引用）
//	GET    /api/v1/system/credentials/{credential_id}          详情（元数据 + 版本历史）
//	PUT    /api/v1/system/credentials/{credential_id}          修改元数据（不可改引用；引用只能轮换）
//	POST   /api/v1/system/credentials/{credential_id}/rotate   轮换（登记新引用、推进版本、旧版本退役保留）
//	POST   /api/v1/system/credentials/{credential_id}/revoke   吊销（终态、不可恢复；原因必填）
//	POST   /api/v1/system/credential-refs/check                引用可用性检查（只返回是否可解析，不返回值）
//
// 引用支持 env: / file:// / vault://（Vault KV v2）；安全约定：请求只接收 secret 引用（`secret_ref`），
// 响应/审计/日志都不包含解析后的密钥值；
// 参数校验失败的错误信息不回显用户输入（避免误贴明文时经响应/日志泄漏）。
package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// invalidCredentialBody 是请求体绑定失败的统一提示（不拼接底层错误，避免回显任何输入片段）。
const invalidCredentialBody = "请求体非法：请检查必填项与字段格式（时间字段需为 RFC3339 格式）"

// CredentialHandler 处理目标系统凭证请求。
type CredentialHandler struct {
	credentials *service.CredentialService
}

// NewCredentialHandler 构造处理器。
func NewCredentialHandler(credentials *service.CredentialService) *CredentialHandler {
	return &CredentialHandler{credentials: credentials}
}

// List 处理 GET /api/v1/system/credentials。
func (h *CredentialHandler) List(c *gin.Context) {
	scope, ok := mustScope(c)
	if !ok {
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	items, total, err := h.credentials.ListCredentials(c.Request.Context(), service.ListCredentialsInput{
		Scope: scope, Keyword: c.Query("keyword"), TargetSystem: c.Query("target_system"),
		Status: c.Query("status"), Page: page, PageSize: pageSize,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.PageResult{
		Items: dto.NewCredentialResponses(items), Total: total,
		Page: normalizePage(page), PageSize: normalizePageSize(pageSize),
	})
}

// Get 处理 GET /api/v1/system/credentials/{credential_id}。
func (h *CredentialHandler) Get(c *gin.Context) {
	credentialID, ok := parsePathID(c, "credential_id")
	if !ok {
		return
	}
	scope, ok := mustScope(c)
	if !ok {
		return
	}
	credential, versions, err := h.credentials.GetCredential(c.Request.Context(), scope, credentialID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewCredentialDetailResponse(*credential, versions))
}

// Create 处理 POST /api/v1/system/credentials。
func (h *CredentialHandler) Create(c *gin.Context) {
	var req dto.CreateCredentialRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, invalidCredentialBody)
		return
	}
	scope, ok := mustScope(c)
	if !ok {
		return
	}
	created, err := h.credentials.CreateCredential(c.Request.Context(), service.CreateCredentialInput{
		Scope: scope, Actor: actorFrom(c), Name: req.Name, TargetSystem: req.TargetSystem,
		Description: req.Description, SecretRef: req.SecretRef, NextRotationAt: req.NextRotationAt,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewCredentialResponse(*created))
}

// Update 处理 PUT /api/v1/system/credentials/{credential_id}（修改元数据；引用只能走轮换）。
func (h *CredentialHandler) Update(c *gin.Context) {
	credentialID, ok := parsePathID(c, "credential_id")
	if !ok {
		return
	}
	var req dto.UpdateCredentialRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, invalidCredentialBody)
		return
	}
	scope, ok := mustScope(c)
	if !ok {
		return
	}
	updated, err := h.credentials.UpdateCredential(c.Request.Context(), service.UpdateCredentialInput{
		Scope: scope, Actor: actorFrom(c), CredentialID: credentialID,
		Name: req.Name, TargetSystem: req.TargetSystem, Description: req.Description,
		SecretRef: req.SecretRef, NextRotationAt: req.NextRotationAt,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewCredentialResponse(*updated))
}

// Rotate 处理 POST /api/v1/system/credentials/{credential_id}/rotate。
func (h *CredentialHandler) Rotate(c *gin.Context) {
	credentialID, ok := parsePathID(c, "credential_id")
	if !ok {
		return
	}
	var req dto.RotateTargetCredentialRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, invalidCredentialBody)
		return
	}
	scope, ok := mustScope(c)
	if !ok {
		return
	}
	rotated, err := h.credentials.RotateCredential(c.Request.Context(), service.RotateTargetCredentialInput{
		Scope: scope, Actor: actorFrom(c), CredentialID: credentialID,
		SecretRef: req.SecretRef, Reason: req.Reason, NextRotationAt: req.NextRotationAt,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewCredentialResponse(*rotated))
}

// Revoke 处理 POST /api/v1/system/credentials/{credential_id}/revoke。
func (h *CredentialHandler) Revoke(c *gin.Context) {
	credentialID, ok := parsePathID(c, "credential_id")
	if !ok {
		return
	}
	var req dto.RevokeCredentialRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, invalidCredentialBody)
		return
	}
	scope, ok := mustScope(c)
	if !ok {
		return
	}
	revoked, err := h.credentials.RevokeCredential(c.Request.Context(), service.RevokeCredentialInput{
		Scope: scope, Actor: actorFrom(c), CredentialID: credentialID, Reason: req.Reason,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewCredentialResponse(*revoked))
}

// CheckRef 处理 POST /api/v1/system/credential-refs/check（无状态可用性检查）。
func (h *CredentialHandler) CheckRef(c *gin.Context) {
	var req dto.CheckCredentialRefRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, invalidCredentialBody)
		return
	}
	if _, ok := mustScope(c); !ok {
		return
	}
	check := h.credentials.CheckReference(c.Request.Context(), req.SecretRef)
	dto.OK(c, dto.NewCredentialRefCheckResponse(check))
}
