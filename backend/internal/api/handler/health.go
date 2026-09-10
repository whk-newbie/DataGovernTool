// Package handler 提供 HTTP 处理器。
package handler

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
)

// Pinger 是依赖组件的连通性探测接口（PG/Redis/Mongo 均实现）。
type Pinger interface {
	Ping(ctx context.Context) error
}

// Health 提供存活与就绪探针。
//
//   - /healthz：进程存活（不检查依赖），用于容器 liveness；
//   - /readyz ：就绪检查（PG/Redis/Mongo），用于 readiness 与排障（24 §五）。
type Health struct {
	postgres Pinger
	redis    Pinger
	mongo    Pinger
}

// NewHealth 构建健康检查处理器；任一依赖可为 nil（未配置时跳过该项检查）。
func NewHealth(postgres, redis, mongo Pinger) *Health {
	return &Health{postgres: postgres, redis: redis, mongo: mongo}
}

// Live 处理 GET /healthz。
func (h *Health) Live(c *gin.Context) {
	dto.OK(c, gin.H{
		"status": "ok",
		"time":   time.Now().Format(time.RFC3339),
	})
}

// Ready 处理 GET /readyz：全部依赖可用才返回 200，否则 503 并列出失败项。
func (h *Health) Ready(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()

	checks := []struct {
		name  string
		pings Pinger
	}{
		{"postgres", h.postgres},
		{"redis", h.redis},
		{"mongo", h.mongo},
	}

	results := make(map[string]string, len(checks))
	ready := true
	configured := 0
	for _, check := range checks {
		if check.pings == nil {
			results[check.name] = "not_configured"
			continue
		}
		configured++
		if err := check.pings.Ping(ctx); err != nil {
			results[check.name] = "down: " + err.Error()
			ready = false
			continue
		}
		results[check.name] = "up"
	}

	// 未配置任何依赖时视为未就绪，避免编排系统误判（24 §七 降级矩阵）。
	if configured == 0 {
		ready = false
		results["hint"] = "未配置任何依赖，请检查 config.yaml"
	}

	if !ready {
		c.JSON(503, dto.Response{
			Code:    "COMMON_UNAVAILABLE",
			Message: "依赖未就绪",
			Details: results,
		})
		return
	}
	dto.OK(c, gin.H{"status": "ready", "dependencies": results})
}
