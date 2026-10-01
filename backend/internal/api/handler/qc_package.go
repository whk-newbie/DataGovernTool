// Package handler 的规则包导入导出接口（12 §四/§5）。
//
// 路由：
//
//	POST /api/v1/qc/packages/import                qc_package:import   上传并预览（静态校验+字段核验+冲突分析）
//	GET  /api/v1/qc/packages/imports               qc_package:preview  导入批次列表
//	GET  /api/v1/qc/packages/imports/{id}          qc_package:preview  批次详情
//	POST /api/v1/qc/packages/imports/{id}/apply    qc_package:import   确认执行（落 draft 对象）
//	POST /api/v1/qc/packages/export                qc_package:export   导出已发布对象为 YAML/XLSX 包
//	GET  /api/v1/qc/packages/exports               qc_package:export   导出作业列表
package handler

import (
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/rulespkg"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// QcPackageHandler 处理规则包导入导出请求。
type QcPackageHandler struct {
	packages *service.QcPackageService
	jobs     *service.JobService
}

// NewQcPackageHandler 构造处理器（jobs 用于异步导入执行）。
func NewQcPackageHandler(packages *service.QcPackageService, jobs *service.JobService) *QcPackageHandler {
	return &QcPackageHandler{packages: packages, jobs: jobs}
}

// PreviewImport 处理 POST /api/v1/qc/packages/import（读取原始 YAML/XLSX 包体或 multipart 文件）。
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
		Format:           resolvePackageFormat(c.Query("format"), fileName),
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

// resolvePackageFormat 决定导入格式：显式 format 参数优先，其次按上传文件名扩展名推断，最后默认 yaml。
//
// 说明：M5 只支持 yaml/xlsx 两种格式，扩展名推断让"直接拖 Excel 文件"这一最常见操作无需额外参数；
// 若扩展名与内容不符，解析阶段会明确报错（不静默按错误格式解析）。
func resolvePackageFormat(explicit, fileName string) string {
	if format := rulespkg.NormalizeFormat(explicit); format != "" {
		return format
	}
	if format := rulespkg.NormalizeFormat(path.Ext(fileName)); format != "" {
		return format
	}
	return rulespkg.FormatYAML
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
	// 异步执行（12 §5.5：导入执行走 background_jobs，进度经 SSE pkg_import_progress 推送）。
	// 注意：预览令牌 30 分钟内有效，包体随作业 payload 传递，作业需在有效期内被调度。
	if strings.EqualFold(c.Query("async"), "true") && h.jobs != nil {
		// 入队前同步校验（幂等/令牌/有效期/包体）：否则错误请求会拿到 200+job_id 的假成功，
		// 失败只能等作业执行时暴露（实测缺陷，见 30 号 M7 实现期修正）。
		if err := h.packages.ValidateApply(c.Request.Context(), service.ValidateApplyInput{
			TenantID:      scope.TenantID,
			ImportBatchID: batchID,
			PreviewToken:  c.Query("preview_token"),
			HasContent:    len(content) > 0,
		}); err != nil {
			dto.Fail(c, err)
			return
		}
		jobID, err := h.jobs.Enqueue(c.Request.Context(), scope.TenantID, service.JobTypePkgImport,
			fmt.Sprintf("规则包导入执行 batch=%d", batchID), "qc_config_import_batch", batchID,
			map[string]any{
				"import_batch_id": batchID,
				"preview_token":   c.Query("preview_token"),
				"content":         string(content),
			}, 0)
		if err != nil {
			dto.Fail(c, err)
			return
		}
		if bindErr := h.packages.BindImportJob(c.Request.Context(), scope.TenantID, batchID, jobID); bindErr != nil {
			// 绑定失败不影响作业执行；挂到 gin 上下文便于排障（作业仍可按 job_id 查询）。
			_ = c.Error(bindErr)
		}
		dto.OK(c, gin.H{"job_id": jobID, "status": entity.JobQueued, "async": true,
			"progress_channel": "pkg_import_progress"})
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
	// 目标租户解析（19 §4.4）：平台管理员按请求指定的租户操作；租户账号锁自身租户。
	// 此前平台管理员拿 TenantID=0 去写外键 → 500（实测缺陷），现改为"显式选择目标租户即可用"。
	tenantID, _, _, err := middleware.ResolveTenant(c)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	_ = scope
	result, err := h.packages.ExportPackage(c.Request.Context(), service.ExportInput{
		TenantID:      tenantID,
		TemplateCodes: req.TemplateCodes,
		IncludeDicts:  req.IncludeDicts,
		Format:        req.Format,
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

// RecheckImport 处理 POST /api/v1/qc/packages/imports/{import_batch_id}/recheck（12 §5.3.3）。
//
// 复核 = 按当前已发布契约重新核验字段依赖；通过则清除草稿的 needs_verify（发布闸口放行），
// 未通过则返回缺失清单且不清位。
func (h *QcPackageHandler) RecheckImport(c *gin.Context) {
	batchID, ok := parsePathID(c, "import_batch_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	result, err := h.packages.RecheckImport(c.Request.Context(), service.RecheckInput{
		TenantID: scope.TenantID, ImportBatchID: batchID, Actor: actorFrom(c),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, result)
}

// FieldReport 处理 GET /api/v1/qc/packages/imports/{import_batch_id}/field-report（12 §5.3.3）。
//
// 返回批次存储的字段核验明细（含缺失字段清单），供复核页在发起复核前展示"缺什么"。
func (h *QcPackageHandler) FieldReport(c *gin.Context) {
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
	dto.OK(c, gin.H{
		"import_batch_id":    batch.ID,
		"field_check_status": batch.FieldCheckStatus,
		"field_check_report": batch.FieldCheckReport,
		"missing_fields":     missingFieldsOf(batch.FieldCheckReport),
		"referenced_assets":  batch.ReferencedAssets,
		"field_dependencies": batch.FieldDependencies,
		"apply_status":       batch.ApplyStatus,
	})
}

// missingFieldsOf 从字段核验报告中提取缺失字段清单（兼容"直接以资产编码为键"与嵌套 missing_fields 两种形态）。
func missingFieldsOf(report map[string]any) map[string][]string {
	result := map[string][]string{}
	if report == nil {
		return result
	}
	source := report
	if nested, ok := report["missing_fields"].(map[string]any); ok {
		source = nested
	}
	for key, value := range source {
		list, ok := value.([]any)
		if !ok {
			continue
		}
		fields := make([]string, 0, len(list))
		for _, item := range list {
			fields = append(fields, fmt.Sprintf("%v", item))
		}
		result[key] = fields
	}
	return result
}
