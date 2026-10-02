// Package handler 的回填（补救）接口（03 §6、19 §二权限点）。
//
// 路由：
//
//	POST /api/v1/fill/batches                       qc_issue:resolve  由 QC 运行生成补救批次
//	GET  /api/v1/fill/batches                       qc_issue:view
//	GET  /api/v1/fill/batches/{batch_id}            qc_issue:view
//	POST /api/v1/fill/batches/{batch_id}/values     qc_issue:resolve  提交并校验回填值
//	POST /api/v1/fill/batches/{batch_id}/execute    qc_issue:resolve  执行回填
//	POST /api/v1/fill/batches/{batch_id}/recheck    qc_run:execute    复检并结算
//
// 权限映射说明：19 §二 未单列 fill 权限点，回填属“问题处理/补救”语义，
// 故复用 qc_issue:resolve（补救与豁免）与 qc_run:execute（复检重跑）。
package handler

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// FillHandler 处理回填请求。
type FillHandler struct {
	fill *service.FillService
	qc   *service.QcRunService
}

// NewFillHandler 构造处理器（qc 用于复检重跑）。
func NewFillHandler(fill *service.FillService, qc *service.QcRunService) *FillHandler {
	return &FillHandler{fill: fill, qc: qc}
}

// CreateBatch 处理 POST /api/v1/fill/batches。
func (h *FillHandler) CreateBatch(c *gin.Context) {
	var req dto.CreateFillBatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	result, err := h.fill.CreateBatch(c.Request.Context(), service.CreateBatchInput{
		QcRunID: req.QcRunID, Name: req.Name, MaxItems: req.MaxItems, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.Created(c, result)
}

// ListBatches 处理 GET /api/v1/fill/batches。
func (h *FillHandler) ListBatches(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	batches, total, err := h.fill.ListBatches(c.Request.Context(), scope.TenantID, c.Query("keyword"), page, pageSize)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	items := make([]dto.RemediationBatchResponse, 0, len(batches))
	for _, batch := range batches {
		items = append(items, dto.NewRemediationBatchResponse(batch))
	}
	dto.OK(c, dto.PageResult{Items: items, Total: total, Page: page, PageSize: pageSize})
}

// GetBatch 处理 GET /api/v1/fill/batches/{batch_id}（含补救项）。
func (h *FillHandler) GetBatch(c *gin.Context) {
	batchID, ok := parsePathID(c, "batch_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	batch, items, err := h.fill.GetBatch(c.Request.Context(), scope.TenantID, batchID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{
		"batch": dto.NewRemediationBatchResponse(*batch),
		"items": dto.NewRemediationItemResponses(items),
	})
}

// SubmitValues 处理 POST /api/v1/fill/batches/{batch_id}/values（提交 + 契约校验）。
func (h *FillHandler) SubmitValues(c *gin.Context) {
	batchID, ok := parsePathID(c, "batch_id")
	if !ok {
		return
	}
	var req dto.SubmitFillValuesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	submissions := make([]service.SubmitItemInput, 0, len(req.Items))
	for _, item := range req.Items {
		submissions = append(submissions, service.SubmitItemInput{ItemID: item.ItemID, FillValues: item.FillValues})
	}
	results, err := h.fill.SubmitValues(c.Request.Context(), batchID, submissions, actorFrom(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"results": results})
}

// ExecuteFill 处理 POST /api/v1/fill/batches/{batch_id}/execute。
func (h *FillHandler) ExecuteFill(c *gin.Context) {
	batchID, ok := parsePathID(c, "batch_id")
	if !ok {
		return
	}
	result, err := h.fill.ExecuteFill(c.Request.Context(), batchID, actorFrom(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, result)
}

// Recheck 处理 POST /api/v1/fill/batches/{batch_id}/recheck（复检并结算）。
func (h *FillHandler) Recheck(c *gin.Context) {
	batchID, ok := parsePathID(c, "batch_id")
	if !ok {
		return
	}
	actor := actorFrom(c)
	result, err := h.fill.Recheck(c.Request.Context(), batchID, actor,
		func(ctx context.Context, templateVersionID, captureBatchID int64, orgUnitIDs []int64, actor service.Actor) (int64, error) {
			run, err := h.qc.RunQc(ctx, service.RunQcInput{
				TemplateVersionID: templateVersionID,
				CaptureBatchID:    captureBatchID,
				AllowedOrgUnitIDs: orgUnitIDs,
				Mode:              "async",
				Actor:             actor,
			})
			if err != nil {
				return 0, err
			}
			return run.QcRunID, nil
		})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, result)
}

// UploadFill 处理 POST /api/v1/fill/uploads（回填数据上传 → 入队）。
//
// 上传只入队、立即返回（几千行同步逐行写会把请求挂住且失败难重试）；
// 处理进度由 GET /api/v1/fill/queue/status 查询。
func (h *FillHandler) UploadFill(c *gin.Context) {
	tenantID, _, _, tenantErr := middleware.ResolveTenant(c)
	if tenantErr != nil {
		dto.Fail(c, tenantErr)
		return
	}
	var req dto.FillUploadRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	result, err := h.fill.EnqueueFillUpload(c.Request.Context(), service.EnqueueFillUploadInput{
		TenantID:  tenantID,
		BatchName: req.BatchName,
		Rows:      req.Rows,
		Actor:     actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.FillUploadResponse{CaptureBatchID: result.BatchID, Enqueued: result.Enqueued})
}

// FillQueueStatus 处理 GET /api/v1/fill/queue/status（队列进度）。
func (h *FillHandler) FillQueueStatus(c *gin.Context) {
	tenantID, _, _, tenantErr := middleware.ResolveTenant(c)
	if tenantErr != nil {
		dto.Fail(c, tenantErr)
		return
	}
	batchID := int64(parseIntDefault(c.Query("capture_batch_id"), 0))
	stats, err := h.fill.FillQueueStatus(c.Request.Context(), tenantID, batchID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.FillQueueStatusResponse{
		Pending: stats.Pending, Processing: stats.Processing,
		Completed: stats.Completed, Failed: stats.Failed,
	})
}
