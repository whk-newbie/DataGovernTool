// Package handler 的采集批次接口（18 §3.2；25 §3.2）。
//
// 路由：
//
//	GET  /api/v1/batches                batch:view   批次列表（机构数据范围裁剪）
//	GET  /api/v1/batches/{batch_id}     batch:view   批次详情（含资产执行情况）
//	POST /api/v1/batches/{batch_id}/seal    batch:seal    封存（排空闸口，18 §3.2）
//	POST /api/v1/batches/{batch_id}/unseal  batch:unseal  解封（原因必填）
package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// BatchHandler 处理采集批次请求。
type BatchHandler struct {
	batches *service.BatchService
}

// NewBatchHandler 构造处理器。
func NewBatchHandler(batches *service.BatchService) *BatchHandler {
	return &BatchHandler{batches: batches}
}

// List 处理 GET /api/v1/batches。
func (h *BatchHandler) List(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	batches, total, err := h.batches.ListBatches(c.Request.Context(), service.ListBatchesInput{
		Scope: scope, Status: c.Query("status"), Keyword: c.Query("keyword"),
		Page: page, PageSize: pageSize,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.PageResult{
		Items: dto.NewCaptureBatchResponses(batches), Total: total, Page: page, PageSize: pageSize,
	})
}

// Get 处理 GET /api/v1/batches/{batch_id}。
func (h *BatchHandler) Get(c *gin.Context) {
	batchID, ok := parsePathID(c, "batch_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	detail, err := h.batches.GetBatch(c.Request.Context(), scope, batchID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{
		"batch":  dto.NewCaptureBatchResponse(detail.Batch),
		"assets": dto.NewBatchAssetResponses(detail.Assets),
	})
}

// Seal 处理 POST /api/v1/batches/{batch_id}/seal（排空闸口）。
func (h *BatchHandler) Seal(c *gin.Context) {
	batchID, ok := parsePathID(c, "batch_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	batch, err := h.batches.SealBatch(c.Request.Context(), scope, batchID, actorFrom(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewCaptureBatchResponse(*batch))
}

// Unseal 处理 POST /api/v1/batches/{batch_id}/unseal（原因必填）。
func (h *BatchHandler) Unseal(c *gin.Context) {
	batchID, ok := parsePathID(c, "batch_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	var req dto.UnsealBatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法（reason 必填）: "+err.Error())
		return
	}
	batch, err := h.batches.UnsealBatch(c.Request.Context(), scope, batchID, req.Reason, actorFrom(c))
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewCaptureBatchResponse(*batch))
}
