// Package dto 定义 HTTP 传输对象与统一响应包络。
//
// 响应包络遵循《24-backend-engineering-ops.md》§四 与
// 《14-command-api-contracts.md》§4.9：{code, message, trace_id, details}。
package dto

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/logger"
)

// Response 是所有接口的统一响应体。
type Response struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	TraceID string `json:"trace_id,omitempty"`
	Details any    `json:"details,omitempty"`
	Data    any    `json:"data,omitempty"`
}

// PageResult 是列表接口的统一分页结构。
type PageResult struct {
	Items    any   `json:"items"`
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}

// OK 返回成功响应（data 可为 nil）。
func OK(c *gin.Context, data any) {
	c.JSON(http.StatusOK, Response{
		Code:    "OK",
		Message: "success",
		TraceID: logger.TraceID(c.Request.Context()),
		Data:    data,
	})
}

// Created 返回资源创建成功响应。
func Created(c *gin.Context, data any) {
	c.JSON(http.StatusCreated, Response{
		Code:    "OK",
		Message: "created",
		TraceID: logger.TraceID(c.Request.Context()),
		Data:    data,
	})
}

// Fail 按业务错误码返回失败响应。
func Fail(c *gin.Context, err error) {
	code := apperr.CodeOf(err)
	status := apperr.HTTPStatus(code)
	// 5xx 一律把**完整原因链**写进服务端日志（响应仍只给"内部错误"）：
	// 这是排查线上问题的唯一线索——实测踩过"接口 500 但日志里只有一行 http_request、
	// 拿着 trace_id 查不出任何原因"的坑（导出接口即为此例）。
	// 4xx 属业务拒绝、原因已通过 message 返回给调用方，不记日志以免刷屏。
	if status >= 500 {
		slog.Default().Error("请求处理失败（内部错误）",
			slog.String("code", string(code)),
			slog.String("path", c.Request.URL.Path),
			slog.String("method", c.Request.Method),
			slog.String("trace_id", logger.TraceID(c.Request.Context())),
			slog.String("cause", apperr.CauseChain(err)),
			slog.Any("error", err),
		)
	}
	c.JSON(status, Response{
		Code:    string(code),
		Message: apperr.MessageOf(err),
		TraceID: logger.TraceID(c.Request.Context()),
		Details: apperr.DetailsOf(err),
	})
}

// FailWithDetails 以指定错误码返回失败响应，并附带结构化明细。
//
// 用途：发布闸口等"业务拒绝但需要逐项原因"的场景（21 §3.1 逐对象错误清单），
// 前端据 details 渲染失败项清单。
func FailWithDetails(c *gin.Context, code apperr.Code, message string, details any) {
	c.JSON(apperr.HTTPStatus(code), Response{
		Code:    string(code),
		Message: message,
		TraceID: logger.TraceID(c.Request.Context()),
		Details: details,
	})
}

// FailWithCode 直接以指定错误码返回失败响应（用于参数绑定等场景）。
func FailWithCode(c *gin.Context, code apperr.Code, message string) {
	c.JSON(apperr.HTTPStatus(code), Response{
		Code:    string(code),
		Message: message,
		TraceID: logger.TraceID(c.Request.Context()),
	})
}
