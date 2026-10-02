// Package dto 的回填（补救）传输对象（03 §6）。
package dto

import (
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/fill"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// CreateFillBatchRequest 是 POST /api/v1/fill/batches 请求体。
type CreateFillBatchRequest struct {
	QcRunID  int64  `json:"qc_run_id" binding:"required"`
	Name     string `json:"name" binding:"max=200"`
	MaxItems int    `json:"max_items"`
}

// FillValueItem 是单条补救项的回填值。
type FillValueItem struct {
	ItemID     int64          `json:"item_id" binding:"required"`
	FillValues map[string]any `json:"fill_values" binding:"required"`
}

// SubmitFillValuesRequest 是 POST /api/v1/fill/batches/{id}/values 请求体。
type SubmitFillValuesRequest struct {
	Items []FillValueItem `json:"items" binding:"required,min=1,dive"`
}

// RemediationBatchResponse 是补救批次视图。
type RemediationBatchResponse struct {
	BatchID   int64     `json:"remediation_batch_id"`
	QcRunID   int64     `json:"qc_run_id"`
	BatchNo   string    `json:"batch_no"`
	Name      string    `json:"name,omitempty"`
	Status    string    `json:"status"`
	CreatedBy string    `json:"created_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// RemediationItemResponse 是补救项视图。
type RemediationItemResponse struct {
	ItemID           int64            `json:"remediation_item_id"`
	QcIssueID        int64            `json:"qc_issue_id"`
	AssetCode        string           `json:"asset_code"`
	SourceRecordID   string           `json:"source_record_id"`
	SourceVersion    string           `json:"source_version,omitempty"`
	NaturalKey       string           `json:"natural_key_value,omitempty"`
	OriginalValues   map[string]any   `json:"original_values,omitempty"`
	FillValues       map[string]any   `json:"fill_values,omitempty"`
	ValidationErrors []map[string]any `json:"validation_errors,omitempty"`
	Status           string           `json:"status"`
	FilledAt         *time.Time       `json:"filled_at,omitempty"`
}

// NewRemediationBatchResponse 转换批次。
func NewRemediationBatchResponse(batch repository.RemediationBatch) RemediationBatchResponse {
	return RemediationBatchResponse{
		BatchID: batch.ID, QcRunID: batch.QcRunID, BatchNo: batch.BatchNo, Name: batch.Name,
		Status: batch.Status, CreatedBy: batch.CreatedBy, CreatedAt: batch.CreatedAt, UpdatedAt: batch.UpdatedAt,
	}
}

// NewRemediationItemResponses 转换补救项列表。
func NewRemediationItemResponses(items []repository.RemediationItem) []RemediationItemResponse {
	result := make([]RemediationItemResponse, 0, len(items))
	for _, item := range items {
		result = append(result, RemediationItemResponse{
			ItemID: item.ID, QcIssueID: item.QcIssueID, AssetCode: item.AssetCode,
			SourceRecordID: item.SourceRecordID, SourceVersion: item.SourceVersion,
			NaturalKey: item.NaturalKey, OriginalValues: item.OriginalValues, FillValues: item.FillValues,
			ValidationErrors: item.ValidationErrors, Status: item.Status, FilledAt: item.FilledAt,
		})
	}
	return result
}

// ValidationIssuesResponse 是校验问题视图（复用领域结构，保持字段口径一致）。
type ValidationIssuesResponse = []fill.ValidationIssue

// FillUploadRequest 是回填上传请求（03 §6：整行数据按回填模板填写）。
//
// Rows 为**整行原文**（键为模板列名，回填列以 `_回填` 结尾）：
// 不拆成固定字段，因为列集合由回填模板决定（参考实现同样以 JSONB 整行入队）。
type FillUploadRequest struct {
	BatchName string           `json:"batch_name" binding:"max=100"`
	Rows      []map[string]any `json:"rows" binding:"required,min=1"`
}

// FillUploadResponse 回填上传结果（入队即返回，处理异步）。
type FillUploadResponse struct {
	CaptureBatchID int64 `json:"capture_batch_id"`
	Enqueued       int   `json:"enqueued"`
}

// FillQueueStatusResponse 回填队列进度。
type FillQueueStatusResponse struct {
	Pending    int64 `json:"pending"`
	Processing int64 `json:"processing"`
	Completed  int64 `json:"completed"`
	Failed     int64 `json:"failed"`
}
