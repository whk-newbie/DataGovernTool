// Package handler 的任务运行日志接口（11 §5.6）。
//
// 路由：
//
//	POST /agent/v1/logs                  Agent 日志上报（机器面凭证）
//	GET  /api/v1/task-logs               按 task_id / task_name / run_id 检索（task_log:view）
//	GET  /api/v1/task-logs/stream        SSE 实时订阅（task_log:view）
package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/logentry"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// TaskLogHandler 处理任务运行日志请求。
type TaskLogHandler struct {
	logs *service.TaskLogService
}

// NewTaskLogHandler 构造处理器。
func NewTaskLogHandler(logs *service.TaskLogService) *TaskLogHandler {
	return &TaskLogHandler{logs: logs}
}

// Report 处理 POST /agent/v1/logs（Agent 批量上报；租户与 agent 取自凭证）。
func (h *TaskLogHandler) Report(c *gin.Context) {
	var req dto.TaskLogsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "请求体非法: "+err.Error())
		return
	}
	agent := middleware.AgentFrom(c)
	tenantID, agentID := middleware.AgentTenantID(c), int64(0)
	if agent != nil {
		agentID = agent.ID
	}
	if tenantID <= 0 {
		dto.FailWithCode(c, apperr.CodeAgentUnauthorized, "缺少 Agent 身份")
		return
	}

	entries := dto.ToLogEntries(req.Entries, tenantID, agentID)
	if err := h.logs.Write(c.Request.Context(), entries); err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{"accepted": len(entries)})
}

// List 处理 GET /api/v1/task-logs。
func (h *TaskLogHandler) List(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	from, err := dto.ParseTime(c.Query("from"))
	if err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "from 需为 RFC3339 格式")
		return
	}
	to, err := dto.ParseTime(c.Query("to"))
	if err != nil {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "to 需为 RFC3339 格式")
		return
	}

	page, err := h.logs.List(c.Request.Context(), service.TaskLogQuery{
		TenantID: scope.TenantID,
		TaskType: c.Query("task_type"),
		TaskID:   int64(parseIntDefault(c.Query("task_id"), 0)),
		TaskName: c.Query("task_name"),
		RunID:    int64(parseIntDefault(c.Query("run_id"), 0)),
		Level:    c.Query("level"),
		Keyword:  c.Query("keyword"),
		From:     from,
		To:       to,
		Page:     parseIntDefault(c.Query("page"), 1),
		PageSize: parseIntDefault(c.Query("page_size"), 50),
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{
		"items":  dto.NewTaskLogResponses(page.Items),
		"total":  page.Total,
		"page":   page.Page,
		"size":   page.PageSize,
		"source": page.Source,
	})
}

// Stream 处理 GET /api/v1/task-logs/stream（SSE 实时订阅，24 §六）。
//
// EventSource 无法带 Header → 支持 query 传 token（M1 的一次性 ticket 机制在
// M6 SSE 网关统一接入，此处沿用 Bearer Header 或 ?token=）。
func (h *TaskLogHandler) Stream(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	taskID := int64(parseIntDefault(c.Query("task_id"), 0))
	taskType := c.Query("task_type")
	if taskID <= 0 || taskType == "" {
		dto.FailWithCode(c, apperr.CodeCommonInvalidArgument, "task_type 与 task_id 必填")
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	entries := make(chan logentry.Entry, 128)
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()

	go func() {
		if err := h.logs.Subscribe(ctx, scope.TenantID, taskType, taskID, c.Query("since"), entries); err != nil {
			// 订阅失败：向客户端发送一条错误事件后关闭。
			select {
			case entries <- logentry.Entry{Level: logentry.LevelError, Message: err.Error(), TaskType: taskType, TaskID: taskID}:
			default:
			}
		}
		close(entries)
	}()

	c.Stream(func(w io.Writer) bool {
		select {
		case entry, open := <-entries:
			if !open {
				return false
			}
			payload := dto.NewTaskLogResponses([]logentry.Entry{entry})
			raw, err := json.Marshal(payload[0])
			if err != nil {
				return true
			}
			fmt.Fprintf(w, "event: log\ndata: %s\n\n", raw)
			return true
		case <-ctx.Done():
			return false
		}
	})
}

// parseTaskID 解析 task_id（导出/流式接口共用）。
func parseTaskID(raw string) int64 {
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 {
		return 0
	}
	return value
}
