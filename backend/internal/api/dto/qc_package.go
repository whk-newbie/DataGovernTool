// Package dto 的规则包导入导出传输对象（12 §四/§5）。
package dto

import (
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/rulespkg"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// ExportPackageRequest 是 POST /api/v1/qc/packages/export 请求体。
type ExportPackageRequest struct {
	TemplateCodes []string `json:"template_codes"`
	IncludeDicts  bool     `json:"include_dicts"`
	// Format 为空时默认 yaml（12 §3.1；xlsx 见 §3.3）。
	Format string `json:"format"`
}

// ImportBatchResponse 是导入批次视图（12 §5.5）。
type ImportBatchResponse struct {
	ImportBatchID     int64               `json:"import_batch_id"`
	SourceFormat      string              `json:"source_format"`
	FormatVersion     string              `json:"format_version,omitempty"`
	PackageName       string              `json:"package_name,omitempty"`
	FileSizeBytes     int64               `json:"file_size_bytes"`
	ParseStatus       string              `json:"parse_status"`
	ParseError        string              `json:"parse_error,omitempty"`
	TotalRules        int                 `json:"total_rules"`
	TotalTemplates    int                 `json:"total_templates"`
	ReferencedAssets  []string            `json:"referenced_asset_codes,omitempty"`
	FieldDependencies map[string][]string `json:"field_dependencies,omitempty"`
	StaticCheckStatus string              `json:"static_check_status,omitempty"`
	FieldCheckStatus  string              `json:"field_check_status,omitempty"`
	FieldCheckReport  map[string]any      `json:"field_check_report,omitempty"`
	ConflictAnalysis  []map[string]any    `json:"conflict_analysis,omitempty"`
	ApplyStatus       string              `json:"apply_status"`
	BackgroundJobID   *int64              `json:"background_job_id,omitempty"`
	ApplyStats        map[string]any      `json:"apply_stats,omitempty"`
	CreatedBy         string              `json:"created_by,omitempty"`
	CreatedAt         time.Time           `json:"created_at"`
}

// ConflictView 便于前端直接使用冲突分析结构。
type ConflictView = rulespkg.ObjectConflict

// NewImportBatchResponse 转换导入批次。
func NewImportBatchResponse(batch repository.ImportBatch) ImportBatchResponse {
	return ImportBatchResponse{
		ImportBatchID: batch.ID, SourceFormat: batch.SourceFormat, FormatVersion: batch.FormatVersion,
		PackageName: batch.PackageName, FileSizeBytes: batch.FileSizeBytes, ParseStatus: batch.ParseStatus,
		ParseError: batch.ParseError, TotalRules: batch.TotalRules, TotalTemplates: batch.TotalTemplates,
		ReferencedAssets: batch.ReferencedAssets, FieldDependencies: batch.FieldDependencies,
		StaticCheckStatus: batch.StaticCheckStatus, FieldCheckStatus: batch.FieldCheckStatus,
		FieldCheckReport: batch.FieldCheckReport, ConflictAnalysis: batch.ConflictAnalysis,
		ApplyStatus: batch.ApplyStatus, ApplyStats: batch.ApplyStats, BackgroundJobID: batch.BackgroundJobID,
		CreatedBy: batch.CreatedBy, CreatedAt: batch.CreatedAt,
	}
}

// NewImportBatchPage 转换导入批次分页。
func NewImportBatchPage(batches []repository.ImportBatch, total int64, page, pageSize int) PageResult {
	items := make([]ImportBatchResponse, 0, len(batches))
	for _, batch := range batches {
		items = append(items, NewImportBatchResponse(batch))
	}
	return PageResult{Items: items, Total: total, Page: page, PageSize: pageSize}
}

// JobResponse 是后台作业视图（03 §7.1）。
type JobResponse struct {
	JobID        int64      `json:"job_id"`
	JobType      string     `json:"job_type"`
	JobName      string     `json:"job_name,omitempty"`
	Status       string     `json:"status"`
	RetryCount   int        `json:"retry_count"`
	MaxRetries   int        `json:"max_retries"`
	ErrorMessage string     `json:"error_message,omitempty"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	CompletedAt  *time.Time `json:"completed_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// NewJobResponse 转换后台作业为视图对象。
func NewJobResponse(job entity.BackgroundJob) JobResponse {
	return JobResponse{
		JobID: job.ID, JobType: job.JobType, JobName: job.JobName, Status: job.Status,
		RetryCount: job.RetryCount, MaxRetries: job.MaxRetries, ErrorMessage: job.ErrorMessage,
		StartedAt: job.StartedAt, CompletedAt: job.CompletedAt, CreatedAt: job.CreatedAt,
		UpdatedAt: job.UpdatedAt,
	}
}
