// Package dto 的采集批次传输对象（18 §3.2；25 §3.2 批次页）。
package dto

import (
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// CaptureBatchResponse 是采集批次视图（含资产数与任务统计）。
type CaptureBatchResponse struct {
	BatchID            int64          `json:"batch_id"`
	CaptureBatchNo     string         `json:"capture_batch_no"`
	Name               string         `json:"name"`
	Status             string         `json:"status"`
	OrgUnitID          *int64         `json:"org_unit_id,omitempty"`
	BusinessBatchID    *int64         `json:"business_batch_id,omitempty"`
	SourceSystems      []string       `json:"source_systems,omitempty"`
	ScopeDefinition    map[string]any `json:"scope_definition,omitempty"`
	AssetCount         int            `json:"asset_count"`
	TaskStats          map[string]int `json:"task_stats"`
	OutstandingTasks   int            `json:"outstanding_tasks"`
	QcRunCount         int            `json:"qc_run_count"`
	StartedAt          *time.Time     `json:"started_at,omitempty"`
	CaptureCompletedAt *time.Time     `json:"capture_completed_at,omitempty"`
	SealedAt           *time.Time     `json:"sealed_at,omitempty"`
	CreatedBy          string         `json:"created_by,omitempty"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
}

// NewCaptureBatchResponse 转换批次视图。
func NewCaptureBatchResponse(batch repository.CaptureBatchView) CaptureBatchResponse {
	return CaptureBatchResponse{
		BatchID: batch.ID, CaptureBatchNo: batch.CaptureBatchNo, Name: batch.Name,
		Status: batch.Status, OrgUnitID: batch.OrgUnitID, BusinessBatchID: batch.BusinessBatchID,
		SourceSystems: batch.SourceSystems, ScopeDefinition: batch.ScopeDefinition,
		AssetCount: batch.AssetCount, TaskStats: batch.TaskStats,
		OutstandingTasks: batch.OutstandingTasks(), QcRunCount: batch.QcRunCount,
		StartedAt: batch.StartedAt, CaptureCompletedAt: batch.CaptureCompletedAt,
		SealedAt: batch.SealedAt, CreatedBy: batch.CreatedBy, CreatedAt: batch.CreatedAt,
		UpdatedAt: batch.UpdatedAt,
	}
}

// NewCaptureBatchResponses 批量转换。
func NewCaptureBatchResponses(batches []repository.CaptureBatchView) []CaptureBatchResponse {
	items := make([]CaptureBatchResponse, 0, len(batches))
	for _, batch := range batches {
		items = append(items, NewCaptureBatchResponse(batch))
	}
	return items
}

// BatchAssetResponse 是批次内资产的执行情况。
type BatchAssetResponse struct {
	AssetID             int64  `json:"asset_id"`
	AssetCode           string `json:"asset_code"`
	RequiredForQC       bool   `json:"required_for_qc"`
	ExpectedTaskCount   int    `json:"expected_task_count"`
	SucceededTaskCount  int    `json:"succeeded_task_count"`
	FailedTaskCount     int    `json:"failed_task_count"`
	CapturedRecordCount int    `json:"captured_record_count"`
	Status              string `json:"status"`
}

// NewBatchAssetResponses 批量转换批次资产。
func NewBatchAssetResponses(assets []repository.BatchAssetView) []BatchAssetResponse {
	items := make([]BatchAssetResponse, 0, len(assets))
	for _, asset := range assets {
		items = append(items, BatchAssetResponse{
			AssetID: asset.AssetID, AssetCode: asset.AssetCode, RequiredForQC: asset.RequiredForQC,
			ExpectedTaskCount: asset.ExpectedTaskCount, SucceededTaskCount: asset.SucceededTaskCount,
			FailedTaskCount: asset.FailedTaskCount, CapturedRecordCount: asset.CapturedRecordCount,
			Status: asset.Status,
		})
	}
	return items
}

// UnsealBatchRequest 是 POST /api/v1/batches/{id}/unseal 请求体（原因必填，18 反向操作留痕）。
type UnsealBatchRequest struct {
	Reason string `json:"reason" binding:"required,max=500"`
}
