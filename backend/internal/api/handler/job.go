// Package handler 的后台作业查询接口（03 §7.1）。
//
// 路由：
//
//	GET /api/v1/jobs             task:view  作业列表（job_type/status 过滤）
//	GET /api/v1/jobs/{job_id}    task:view  作业详情
//
// 说明：作业进度不经本接口轮询，实时进度由 SSE `pkg_import_progress` 频道推送（03 §7.1）。
package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// JobHandler 处理后台作业查询请求。
type JobHandler struct {
	jobs *service.JobService
}

// NewJobHandler 构造处理器。
func NewJobHandler(jobs *service.JobService) *JobHandler {
	return &JobHandler{jobs: jobs}
}

// List 处理 GET /api/v1/jobs。
func (h *JobHandler) List(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	page := parseIntDefault(c.Query("page"), 1)
	pageSize := parseIntDefault(c.Query("page_size"), 20)
	jobs, total, err := h.jobs.List(c.Request.Context(), scope.TenantID,
		c.Query("job_type"), c.Query("status"), page, pageSize)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	items := make([]dto.JobResponse, 0, len(jobs))
	for _, job := range jobs {
		items = append(items, dto.NewJobResponse(job))
	}
	dto.OK(c, dto.PageResult{Items: items, Total: total, Page: page, PageSize: pageSize})
}

// Get 处理 GET /api/v1/jobs/{job_id}。
func (h *JobHandler) Get(c *gin.Context) {
	jobID, ok := parsePathID(c, "job_id")
	if !ok {
		return
	}
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	job, err := h.jobs.Get(c.Request.Context(), scope.TenantID, jobID)
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, dto.NewJobResponse(*job))
}
