package database

import (
	"context"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
)

// Mongo 封装 MongoDB 客户端（冷日志归档 task_logs，11 §十一）。
type Mongo struct {
	Client   *mongo.Client
	Database string
}

// NewMongo 建立 MongoDB 客户端并做一次 Ping 探测。
func NewMongo(ctx context.Context, cfg config.MongoConfig) (*Mongo, error) {
	clientOpts := options.Client().
		ApplyURI(cfg.URI).
		SetConnectTimeout(orDuration(cfg.ConnectTimeout, 3*time.Second)).
		SetServerSelectionTimeout(orDuration(cfg.ConnectTimeout, 3*time.Second))

	client, err := mongo.Connect(ctx, clientOpts)
	if err != nil {
		return nil, fmt.Errorf("创建 MongoDB 客户端失败: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, orDuration(cfg.ConnectTimeout, 3*time.Second))
	defer cancel()
	if err := client.Ping(pingCtx, nil); err != nil {
		_ = client.Disconnect(context.Background())
		return nil, fmt.Errorf("MongoDB 连通性检查失败: %w", err)
	}

	return &Mongo{Client: client, Database: cfg.Database}, nil
}

// Ping 检查连接可用性（供 /readyz 使用）。
func (m *Mongo) Ping(ctx context.Context) error {
	if m == nil || m.Client == nil {
		return fmt.Errorf("MongoDB 未初始化")
	}
	return m.Client.Ping(ctx, nil)
}

// Close 关闭客户端。
func (m *Mongo) Close(ctx context.Context) error {
	if m == nil || m.Client == nil {
		return nil
	}
	return m.Client.Disconnect(ctx)
}
