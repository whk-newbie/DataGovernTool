// Package mq 封装 RabbitMQ 发布能力（24 §八：durable + 持久化消息 + 死信）。
//
// 设计要点：
//   - 发布失败**不阻塞业务**：调用方先落 outbox_events（同事务），由 relay 重试；
//   - 接口化以便测试与离线环境（Noop publisher 用于无 MQ 部署）。
package mq

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// Publisher 是消息发布能力。
type Publisher interface {
	// Publish 以持久化模式发布消息到指定 exchange/routing key。
	Publish(ctx context.Context, exchange, routingKey string, payload any) error
	// Close 释放连接。
	Close() error
}

// Noop 是不做任何事的发布器（MQ 未配置时使用，业务走 outbox 待 relay）。
type Noop struct{}

// Publish 直接返回错误，使 relay 保持 pending 并重试。
func (Noop) Publish(context.Context, string, string, any) error {
	return fmt.Errorf("RabbitMQ 未配置")
}

// Close 实现 Publisher。
func (Noop) Close() error { return nil }

// Config 是 RabbitMQ 连接参数（config.RabbitMQConfig 的镜像）。
type Config struct {
	URL         string
	Exchange    string
	QueuePrefix string
}

// AMQPPublisher 是基于 amqp091 的发布器（懒连接 + 断线重连）。
type AMQPPublisher struct {
	cfg     Config
	log     *slog.Logger
	mu      sync.Mutex
	conn    *amqp.Connection
	channel *amqp.Channel
}

// NewAMQPPublisher 构造发布器（不立即连接，避免启动期强依赖）。
func NewAMQPPublisher(cfg Config, log *slog.Logger) *AMQPPublisher {
	return &AMQPPublisher{cfg: cfg, log: log}
}

// Publish 发布持久化消息；exchange 为空时使用配置默认值。
func (p *AMQPPublisher) Publish(ctx context.Context, exchange, routingKey string, payload any) error {
	if exchange == "" {
		exchange = p.cfg.Exchange
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("序列化消息失败: %w", err)
	}

	channel, err := p.ensureChannel()
	if err != nil {
		return err
	}

	publishCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	err = channel.PublishWithContext(publishCtx, exchange, routingKey, false, false, amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent, // 持久化：broker 重启不丢（24 §八）
		Timestamp:    time.Now(),
		Body:         body,
	})
	if err != nil {
		// 连接可能已失效：关闭以便下次重连。
		p.reset()
		return fmt.Errorf("发布消息失败: %w", err)
	}
	return nil
}

// Close 关闭连接与通道。
func (p *AMQPPublisher) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.channel != nil {
		_ = p.channel.Close()
		p.channel = nil
	}
	if p.conn != nil {
		err := p.conn.Close()
		p.conn = nil
		return err
	}
	return nil
}

// ensureChannel 保证连接与通道可用（懒连接 + 断线重建 + 声明 exchange）。
func (p *AMQPPublisher) ensureChannel() (*amqp.Channel, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.channel != nil && !p.channel.IsClosed() {
		return p.channel, nil
	}

	if p.conn == nil || p.conn.IsClosed() {
		conn, err := amqp.Dial(p.cfg.URL)
		if err != nil {
			return nil, fmt.Errorf("连接 RabbitMQ 失败: %w", err)
		}
		p.conn = conn
	}

	channel, err := p.conn.Channel()
	if err != nil {
		return nil, fmt.Errorf("创建 RabbitMQ 通道失败: %w", err)
	}
	// 业务 exchange：direct + durable（队列在 Agent 侧声明，前缀 agent.）
	if err := channel.ExchangeDeclare(p.cfg.Exchange, "direct", true, false, false, false, nil); err != nil {
		return nil, fmt.Errorf("声明 exchange 失败: %w", err)
	}
	p.channel = channel
	return p.channel, nil
}

// reset 丢弃失效连接。
func (p *AMQPPublisher) reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.channel != nil {
		_ = p.channel.Close()
		p.channel = nil
	}
	if p.conn != nil {
		_ = p.conn.Close()
		p.conn = nil
	}
}

// New 依据配置构造发布器：未配置 URL 时返回 Noop（业务仍可用，消息留在 outbox）。
func New(rabbitURL, exchange, queuePrefix string, log *slog.Logger) Publisher {
	if rabbitURL == "" {
		return Noop{}
	}
	return NewAMQPPublisher(Config{URL: rabbitURL, Exchange: exchange, QueuePrefix: queuePrefix}, log)
}
