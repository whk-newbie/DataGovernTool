// Package handler 的规则包导入导出接口（12 §四/§5）。
//
// 路由：
//
//	POST /api/v1/qc/packages/import                qc_package:import   上传并预览（静态校验+字段核验+冲突分析）
//	GET  /api/v1/qc/packages/imports               qc_package:preview  导入批次列表
//	GET  /api/v1/qc/packages/imports/{id}          qc_package:preview  批次详情
//	POST /api/v1/qc/packages/imports/{id}/apply    qc_package:import   确认执行（落 draft 对象）
//	POST /api/v1/qc/packages/export                qc_package:export   导出已发布对象为 YAML 包
//	GET  /api/v1/qc/packages/exports               qc_package:export   导出作业列表
package handler

import (
	"io"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// QcPackageHandler 处理规则包导入导出请求。
type QcPackageHandler struct {
	packages *service.QcPackageService
}

// NewQcPackageHandler 构造处理器。
func NewQcPackageHandler(packages *service.QcPackageService) *QcPackageHandler {
	return &QcPackageHandler{packages: packages}
}

// PreviewImport 处理 POST /api/v1/qc/packages/import（读取原始 YAML 包体或 multipart 文件）。
func (h *QcPackageHandler) PreviewImport(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}

	var (
		content  []byte
		fileName string
		err      error
	)
	if strings.HasPrefix(c.GetHeader("Content-Type"), "multipart/form-data") {
		fileHeader, formErr := c.FormFile("file")
		if formErr != nil {
			dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "缺少上传文件字段 file")
			return
		}
		file, openErr := fileHeader.Open()
		if openErr != nil {
			dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "打开上传文件失败: "+openErr.Error())
			return
		}
		defer func() { _ = file.Close() }()
		content, err = io.ReadAll(io.LimitReader(file, 100<<20))
		fileName = fileHeader.Filename
	} else {
		content, err = io.ReadAll(io.LimitReader(c.Request.Body, 100<<20))
	}
	if err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "读取规则包内容失败: "+err.Error())
		return
	}

	result, err := h.packages.PreviewImport(c.Request.Context(), service.ImportPreviewInput{
		TenantID:         scope.TenantID,
		Format:           c.DefaultQuery("format", "yaml"),
		FileName:         fileName,
		Content:          content,
		Actor:            actorFrom(c),
		StrictFieldCheck: strings.EqualFold(c.Query("strict_field_check"), "true"),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, result)
}

// ListImports 处理 GET /api/v1/qc/packages/imports。
func (h *QcPackageHandler) ListImports(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	batches, total, err := h.packages.ListImportBatches(c.Request.Context(), scope.TenantID, page, pageSize)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewImportBatchPage(batches, total, page, pageSize))
}

// GetImport 处理 GET /api/v1/qc/packages/imports/{import_batch_id}。
func (h *QcPackageHandler) GetImport(c *gin.Context) {
	batchID, ok := parsePathID(c, "import_batch_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	batch, err := h.packages.GetImportBatch(c.Request.Context(), scope.TenantID, batchID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewImportBatchResponse(*batch))
}

// ApplyImport 处理 POST /api/v1/qc/packages/imports/{id}/apply。
func (h *QcPackageHandler) ApplyImport(c *gin.Context) {
	batchID, ok := parsePathID(c, "import_batch_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	content, err := io.ReadAll(io.LimitReader(c.Request.Body, 100<<20))
	if err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "读取规则包内容失败: "+err.Error())
		return
	}
	result, err := h.packages.ApplyImport(c.Request.Context(), service.ApplyImportInput{
		TenantID:      scope.TenantID,
		ImportBatchID: batchID,
		PreviewToken:  c.Query("preview_token"),
		AllowPartial:  strings.EqualFold(c.Query("allow_partial"), "true"),
		Content:       content,
		Actor:         actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, result)
}

// ExportPackage 处理 POST /api/v1/qc/packages/export。
func (h *QcPackageHandler) ExportPackage(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	var req dto.ExportPackageRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
			return
		}
	}
	result, err := h.packages.ExportPackage(c.Request.Context(), service.ExportInput{
		TenantID:      scope.TenantID,
		TemplateCodes: req.TemplateCodes,
		IncludeDicts:  req.IncludeDicts,
		Actor:         actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, result)
}

// ListExports 处理 GET /api/v1/qc/packages/exports。
func (h *QcPackageHandler) ListExports(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	jobs, total, err := h.packages.ListExportJobs(c.Request.Context(), scope.TenantID, page, pageSize)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.PageResult{Items: jobs, Total: total, Page: page, PageSize: pageSize})
}
