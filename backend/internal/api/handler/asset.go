// Package handler 的资产与契约接口（02 §4、06 §十~§十九、19 §二权限点）。
//
// 路由：
//
//	POST   /api/v1/assets                              asset:create
//	GET    /api/v1/assets                              asset:view
//	GET    /api/v1/assets/{asset_id}                   asset:view
//	PUT    /api/v1/assets/{asset_id}                   asset:create
//	POST   /api/v1/assets/{asset_id}/contracts          asset:create   ← 契约上报（M3 起 Agent 复用）
//	GET    /api/v1/assets/{asset_id}/contracts          asset:view
//	GET    /api/v1/contracts/{contract_version_id}      asset:view
//	POST   /api/v1/contracts/{id}/review               asset:contract.review
//	POST   /api/v1/contracts/{id}/approve              asset:contract.review
//	POST   /api/v1/contracts/{id}/reject               asset:contract.review
//	POST   /api/v1/contracts/{id}/publish              asset:contract.publish
//	POST   /api/v1/contracts/{id}/deprecate            asset:contract.deprecate
//	POST   /api/v1/tenant-assets/{asset_id}/bind       asset:contract.publish
//	POST   /api/v1/assets/{asset_id}/verify-fields     asset:view
package handler

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/logger"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// AssetHandler 处理资产与契约请求。
type AssetHandler struct {
	assets *service.AssetService
}

// SetSettings 把平台配置服务透传给资产服务（19 §二：契约变更是否需要审批由配置决定）。
//
// 说明：资产服务在 buildAuthStack 内构造，而配置服务依赖审计服务、在更外层装配，
// 故用 setter 注入而不是构造参数（与 AgentAuthService.SetMonitor 同一模式）。
func (h *AssetHandler) SetSettings(settings *service.SettingService) {
	if h != nil && h.assets != nil {
		h.assets.SetSettings(settings)
	}
}

// NewAssetHandler 构造处理器。
func NewAssetHandler(assets *service.AssetService) *AssetHandler {
	return &AssetHandler{assets: assets}
}

// CreateAsset 处理 POST /api/v1/assets。
func (h *AssetHandler) CreateAsset(c *gin.Context) {
	var req dto.AssetCreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	asset, err := h.assets.CreateAsset(c.Request.Context(), service.CreateAssetInput{
		Code:           req.Code,
		Name:           req.Name,
		Category:       req.Category,
		Description:    req.Description,
		BusinessDomain: req.BusinessDomain,
		Actor:          actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.Created(c, dto.NewAssetResponse(*asset))
}

// ListAssets 处理 GET /api/v1/assets。
func (h *AssetHandler) ListAssets(c *gin.Context) {
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	assets, total, err := h.assets.ListAssets(c.Request.Context(), repository.AssetListFilter{
		Keyword:        c.Query("keyword"),
		Category:       c.Query("category"),
		BusinessDomain: c.Query("business_domain"),
	}, page, pageSize)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	items := make([]dto.AssetResponse, 0, len(assets))
	for _, asset := range assets {
		items = append(items, dto.NewAssetResponse(asset))
	}
	dto.OK(c, dto.PageResult{Items: items, Total: total, Page: page, PageSize: pageSize})
}

// GetAsset 处理 GET /api/v1/assets/{asset_id}。
func (h *AssetHandler) GetAsset(c *gin.Context) {
	assetID, ok := h.pathID(c, "asset_id")
	if !ok {
		return
	}
	asset, versions, err := h.assets.GetAsset(c.Request.Context(), assetID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	items := make([]dto.ContractResponse, 0, len(versions))
	for _, version := range versions {
		items = append(items, dto.NewContractResponse(version, nil))
	}
	dto.OK(c, gin.H{"asset": dto.NewAssetResponse(*asset), "contracts": items})
}

// UpdateAsset 处理 PUT /api/v1/assets/{asset_id}。
func (h *AssetHandler) UpdateAsset(c *gin.Context) {
	assetID, ok := h.pathID(c, "asset_id")
	if !ok {
		return
	}
	var req dto.AssetUpdateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	asset, err := h.assets.UpdateAsset(c.Request.Context(), assetID, service.CreateAssetInput{
		Name:           req.Name,
		Category:       req.Category,
		Description:    req.Description,
		BusinessDomain: req.BusinessDomain,
		Actor:          actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewAssetResponse(*asset))
}

// SubmitContract 处理 POST /api/v1/assets/{asset_id}/contracts（契约上报）。
//
// 说明：请求体允许只带字段（asset_code 从路径资产推导），便于 M3 的 Agent 注册路径复用。
func (h *AssetHandler) SubmitContract(c *gin.Context) {
	assetID, ok := h.pathID(c, "asset_id")
	if !ok {
		return
	}
	var req dto.ContractSubmitRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}

	asset, _, err := h.assets.GetAsset(c.Request.Context(), assetID)
	if err != nil {
		dto.Fail(c, err)
		return
	}

	result, err := h.assets.SubmitContract(c.Request.Context(), service.SubmitContractInput{
		AssetCode:      asset.Code,
		AssetName:      asset.Name,
		AssetCategory:  asset.Category,
		BusinessDomain: asset.BusinessDomain,
		ChangeSummary:  req.ChangeSummary,
		Fields:         dto.ToContractFields(req.Fields),
		Actor:          actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}

	dto.OK(c, gin.H{
		"asset":           dto.NewAssetResponse(result.Asset),
		"contract":        dto.NewContractResponse(result.ContractVersion, result.Fields),
		"change_grade":    string(result.Grade),
		"auto_published":  result.AutoPublished,
		"requires_review": result.RequiresReview,
		"ddl_plan":        dto.NewDDLPlanResponse(result.PublishPlan),
		"changes": dto.SchemaChangesResponse{
			IsInitial: result.Changes.IsInitial,
			Added:     toContractFieldsResponse(result.Changes.Added),
			Removed:   toContractFieldsResponse(result.Changes.Removed),
			Modified:  result.Changes.Modified,
			Renamed:   result.Changes.Renamed,
		},
	})
}

// ListContracts 处理 GET /api/v1/assets/{asset_id}/contracts。
func (h *AssetHandler) ListContracts(c *gin.Context) {
	assetID, ok := h.pathID(c, "asset_id")
	if !ok {
		return
	}
	_, versions, err := h.assets.GetAsset(c.Request.Context(), assetID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	items := make([]dto.ContractResponse, 0, len(versions))
	for _, version := range versions {
		items = append(items, dto.NewContractResponse(version, nil))
	}
	dto.OK(c, dto.PageResult{Items: items, Total: int64(len(items)), Page: 1, PageSize: len(items)})
}

// ListAllContracts 处理 GET /api/v1/contracts（跨资产契约列表，19 §二）。
//
// 查询参数：status（可选：draft/in_review/published/deprecated；空=全部）、page、page_size。
// 契约变更审批页用 `status=review` 取待审清单；查看权限为 asset:view，
// 审批动作（approve/reject）另行校验 asset:contract.review。
func (h *AssetHandler) ListAllContracts(c *gin.Context) {
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	rows, total, err := h.assets.ListContracts(c.Request.Context(), c.Query("status"), c.Query("keyword"), page, pageSize)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	items := make([]dto.ContractResponse, 0, len(rows))
	for _, row := range rows {
		items = append(items, dto.NewContractListResponse(row.Version, row.AssetCode, row.AssetName))
	}
	dto.OK(c, dto.PageResult{Items: items, Total: total, Page: page, PageSize: pageSize})
}

// GetContract 处理 GET /api/v1/contracts/{contract_version_id}。
func (h *AssetHandler) GetContract(c *gin.Context) {
	contractID, ok := h.pathID(c, "contract_version_id")
	if !ok {
		return
	}
	version, fields, err := h.assets.GetContract(c.Request.Context(), contractID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewContractResponse(*version, fields))
}

// ReviewContract 处理 POST /api/v1/contracts/{id}/review。
func (h *AssetHandler) ReviewContract(c *gin.Context) {
	h.transition(c, func(contractID int64, comment string) (*entity.ContractVersion, error) {
		return h.assets.ReviewContract(c.Request.Context(), contractID, comment, actorFrom(c))
	})
}

// ApproveContract 处理 POST /api/v1/contracts/{id}/approve。
func (h *AssetHandler) ApproveContract(c *gin.Context) {
	contractID, ok := h.pathID(c, "contract_version_id")
	if !ok {
		return
	}
	var req dto.ContractCommentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	version, plan, err := h.assets.ApproveContract(c.Request.Context(), contractID, req.Comment, actorFrom(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"contract": dto.NewContractResponse(*version, nil), "ddl_plan": dto.NewDDLPlanResponse(plan)})
}

// RejectContract 处理 POST /api/v1/contracts/{id}/reject。
func (h *AssetHandler) RejectContract(c *gin.Context) {
	h.transition(c, func(contractID int64, comment string) (*entity.ContractVersion, error) {
		return h.assets.RejectContract(c.Request.Context(), contractID, comment, actorFrom(c))
	})
}

// PublishContract 处理 POST /api/v1/contracts/{id}/publish。
func (h *AssetHandler) PublishContract(c *gin.Context) {
	contractID, ok := h.pathID(c, "contract_version_id")
	if !ok {
		return
	}
	var req dto.ContractCommentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	version, plan, err := h.assets.PublishContract(c.Request.Context(), contractID, req.Reason, actorFrom(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"contract": dto.NewContractResponse(*version, nil), "ddl_plan": dto.NewDDLPlanResponse(plan)})
}

// DeprecateContract 处理 POST /api/v1/contracts/{id}/deprecate。
func (h *AssetHandler) DeprecateContract(c *gin.Context) {
	h.transition(c, func(contractID int64, comment string) (*entity.ContractVersion, error) {
		return h.assets.DeprecateContract(c.Request.Context(), contractID, comment, actorFrom(c))
	})
}

// BindTenantContract 处理 POST /api/v1/tenant-assets/{asset_id}/bind。
func (h *AssetHandler) BindTenantContract(c *gin.Context) {
	assetID, ok := h.pathID(c, "asset_id")
	if !ok {
		return
	}
	var req dto.TenantBindingRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	if err := h.assets.BindTenantContract(c.Request.Context(), req.TenantID, assetID, req.ContractVersionID, req.Enabled, actorFrom(c)); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"status": "bound", "tenant_id": req.TenantID, "contract_version_id": req.ContractVersionID})
}

// VerifyFields 处理 POST /api/v1/assets/{asset_id}/verify-fields（12 §5.3 字段核验）。
func (h *AssetHandler) VerifyFields(c *gin.Context) {
	assetID, ok := h.pathID(c, "asset_id")
	if !ok {
		return
	}
	var req dto.VerifyFieldsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	asset, _, err := h.assets.GetAsset(c.Request.Context(), assetID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	result, err := h.assets.VerifyFields(c.Request.Context(), service.VerifyFieldsInput{
		TenantID:       req.TenantID,
		AssetCode:      asset.Code,
		RequiredFields: req.RequiredFields,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, result)
}

// transition 复用 review/reject/deprecate 的公共流程。
func (h *AssetHandler) transition(c *gin.Context, action func(contractID int64, comment string) (*entity.ContractVersion, error)) {
	contractID, ok := h.pathID(c, "contract_version_id")
	if !ok {
		return
	}
	var req dto.ContractCommentRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	comment := req.Comment
	if comment == "" {
		comment = req.Reason
	}
	version, err := action(contractID, comment)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewContractResponse(*version, nil))
}

// pathID 解析路径参数中的正整数 id。
func (h *AssetHandler) pathID(c *gin.Context, name string) (int64, bool) {
	raw := c.Param(name)
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "路径参数 "+name+" 非正整数")
		return 0, false
	}
	return value, true
}

// actorFrom 从上下文提取动作执行者（审计与职责分离用）。
func actorFrom(c *gin.Context) service.Actor {
	claims := middleware.ClaimsFrom(c)
	actor := service.Actor{
		RequestIP: c.ClientIP(),
		UserAgent: c.GetHeader("User-Agent"),
		TraceID:   logger.TraceID(c.Request.Context()),
	}
	if claims != nil {
		actor.UserID = claims.UserID
		actor.Username = claims.Username
		actor.TenantID = claims.TenantID
		actor.OrgUnitIDs = claims.OrgUnitScopes
	}
	return actor
}

// parseIntDefault 解析查询参数整数（失败返回默认值）。
func parseIntDefault(raw string, fallback int) int {
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

// toContractFieldsResponse 转换字段列表为响应形态。
func toContractFieldsResponse(fields []contract.Field) []dto.ContractField {
	result := make([]dto.ContractField, 0, len(fields))
	for _, field := range fields {
		result = append(result, dto.ContractField{
			FieldCode:          field.FieldCode,
			FieldName:          field.FieldName,
			FieldType:          field.FieldType,
			PhysicalColumnName: field.PhysicalColumnName,
			MaxLength:          field.MaxLength,
			PrecisionScale:     field.PrecisionScale,
			IsNullable:         field.IsNullable,
			IsNaturalKey:       field.IsNaturalKey,
			DefaultValue:       field.DefaultValue,
			ValidationRules:    field.ValidationRules,
			DictionaryCode:     field.DictionaryCode,
			SensitivityLevel:   field.SensitivityLevel,
			IsIndexed:          field.IsIndexed,
			IsQCEnabled:        field.IsQCEnabled,
			IsExportable:       field.IsExportable,
			IsFillable:         field.IsFillable,
			FillStrategy:       field.FillStrategy,
			FieldOrder:         field.FieldOrder,
			Description:        field.Description,
		})
	}
	return result
}
