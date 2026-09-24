// Package handler 的 SSE 统一网关与运行日志导出（24 §6.1、11 §5.6）。
//
// 路由：
//
//	GET /api/v1/stream/ticket?channel=...        登录态：签发一次性握手票据
//	GET /api/v1/stream/{channel}?ticket=...&...  SSE 订阅（ticket 鉴权，EventSource 无法带 Header）
//	GET /api/v1/task-logs/export?...             task_log:export：导出运行日志（文本）
package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/logger"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// StreamHandler 处理 SSE 与日志导出请求。
type StreamHandler struct {
	sse  *service.SseService
	logs *service.TaskLogService
}

// NewStreamHandler 构造处理器。
func NewStreamHandler(sse *service.SseService, logs *service.TaskLogService) *StreamHandler {
	return &StreamHandler{sse: sse, logs: logs}
}

// IssueTicket 处理 GET /api/v1/stream/ticket?channel=...（登录态 + 频道权限）。
func (h *StreamHandler) IssueTicket(c *gin.Context) {
	claims := middleware.ClaimsFrom(c)
	if claims == nil {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
		return
	}
	channel := strings.TrimSpace(c.Query("channel"))
	ticket, expiresAt, err := h.sse.IssueTicket(c.Request.Context(), service.IssueTicketInput{
		TenantID:      claims.TenantID,
		UserID:        claims.UserID,
		Username:      claims.Username,
		Channel:       channel,
		Permissions:   claims.Permissions,
		PlatformAdmin: claims.IsPlatformAdmin,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}
	dto.OK(c, gin.H{
		"ticket":      ticket,
		"channel":     channel,
		"expires_at":  expiresAt,
		"ttl_seconds": int(time.Until(expiresAt).Seconds()),
	})
}

// Stream 处理 GET /api/v1/stream/{channel}（SSE；ticket 鉴权 + 游标续传）。
func (h *StreamHandler) Stream(c *gin.Context) {
	channel := strings.TrimSpace(c.Param("channel"))
	claims, err := h.sse.ConsumeTicket(c.Request.Context(), c.Query("ticket"), channel)
	if err != nil {
		dto.Fail(c, err)
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	// 首帧回执：告知客户端订阅成功与游标，便于断线续传对齐。
	c.SSEvent("ready", gin.H{
		"channel":  channel,
		"tenant":   claims.TenantID,
		"since":    c.Query("since"),
		"trace_id": logger.TraceID(c.Request.Context()),
	})
	c.Writer.Flush()

	taskType := c.Query("task_type")
	taskID := int64(parseIntDefault(c.Query("task_id"), 0))
	streamErr := h.sse.Stream(c.Request.Context(), service.StreamInput{
		TenantID: claims.TenantID,
		Channel:  channel,
		TaskType: taskType,
		TaskID:   taskID,
		Since:    c.Query("since"),
	}, func(event service.SseEvent) error {
		raw, marshalErr := json.Marshal(event.Data)
		if marshalErr != nil {
			return nil
		}
		fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event.Event, raw)
		c.Writer.Flush()
		return nil
	})
	if streamErr != nil {
		// 已开始推送：通过 error 事件告知客户端原因（HTTP 状态已不可改）。
		raw, _ := json.Marshal(gin.H{"code": string(apperr.CodeOf(streamErr)), "message": apperr.MessageOf(streamErr)})
		fmt.Fprintf(c.Writer, "event: error\ndata: %s\n\n", raw)
		c.Writer.Flush()
	}
}

// ExportTaskLogs 处理 GET /api/v1/task-logs/export（11 §5.6：导出为文本）。
func (h *StreamHandler) ExportTaskLogs(c *gin.Context) {
	scope, ok := scopeFromContext(c)
	if !ok {
		dto.FailWithCode(c, apperr.CodeAuthUnauthorized, "未登录")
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
		Page:     1,
		PageSize: 500,
	})
	if err != nil {
		dto.Fail(c, err)
		return
	}

	fileName := fmt.Sprintf("task-logs-%s.txt", time.Now().Format("20060102150405"))
	c.Header("Content-Disposition", "attachment; filename="+fileName)
	c.Header("Content-Type", "text/plain; charset=utf-8")
	for _, entry := range page.Items {
		fmt.Fprintf(c.Writer, "%s\t%s\t%s\t%s\n",
			entry.TS.Format(time.RFC3339), entry.Level, entry.TaskName, entry.Message)
	}
	c.Writer.Flush()
}

// 编译期断言：repository 在导出路径的类型引用。
var _ = repository.QcIssueQuery{}
var _ io.Writer
