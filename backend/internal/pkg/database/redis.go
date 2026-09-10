package database

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
)

// Redis 封装 Redis 客户端（会话、热日志、SSE、限流）。
type Redis struct {
	Client *redis.Client
}

// NewRedis 建立 Redis 客户端并做一次 PING 探测。
func NewRedis(ctx context.Context, cfg config.RedisConfig) (*Redis, error) {
	client := redis.NewClient(&redis.Options{
		Addr:         cfg.Addr,
		Password:     cfg.Password,
		DB:           cfg.DB,
		DialTimeout:  orDuration(cfg.ConnectTimeout, 2*time.Second),
		ReadTimeout:  3 * time.Second,
		WriteTimeout: 3 * time.Second,
	})

	pingCtx, cancel := context.WithTimeout(ctx, orDuration(cfg.ConnectTimeout, 2*time.Second))
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("Redis 连通性检查失败: %w", err)
	}

	return &Redis{Client: client}, nil
}

// Ping 检查连接可用性（供 /readyz 使用）。
func (r *Redis) Ping(ctx context.Context) error {
	if r == nil || r.Client == nil {
		return fmt.Errorf("Redis 未初始化")
	}
	return r.Client.Ping(ctx).Err()
}

// Close 关闭客户端。
func (r *Redis) Close() error {
	if r == nil || r.Client == nil {
		return nil
	}
	return r.Client.Close()
}
