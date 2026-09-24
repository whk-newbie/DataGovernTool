package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/logentry"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/token"
)

// SSE 频道（24 §6.1）。
const (
	ChannelTaskLogs      = "task_logs"
	ChannelQcRunProgress = "qc_run_progress"
	ChannelAgentStatus   = "agent_status"
	ChannelPkgImport     = "pkg_import_progress"
	ChannelBatchProgress = "batch_progress"
)

// 频道所需的权限点（19 §二；空表示登录即可）。
var channelPermissions = map[string]string{
	ChannelTaskLogs:      "task_log:view",
	ChannelQcRunProgress: "qc_run:view",
	ChannelAgentStatus:   "agent:view",
	ChannelPkgImport:     "qc_package:preview",
	ChannelBatchProgress: "task:view",
}

// channelRequiredPermission 返回频道所需权限点（未知频道返回 false）。
func channelRequiredPermission(channel string) (string, bool) {
	permission, ok := channelPermissions[channel]
	return permission, ok
}

// ticketKeyPrefix 是一次性 ticket 的 Redis 键前缀（消费即删除，24 §6.1）。
const ticketKeyPrefix = "sse:ticket:"

// SseService 实现 SSE 统一网关（24 §6.1）：
//   - 短时效一次性 ticket 握手鉴权（EventSource 无法带 Header）；
//   - task_logs 走 Redis Stream XREAD 直读（复用日志链路，支持游标续传）；
//   - 其余频道走 Redis Pub/Sub 广播（agent_status / qc_run_progress / ...）。
type SseService struct {
	redis   *redis.Client
	tokens  *token.Manager
	logs    *TaskLogService
	metrics *metrics.Metrics
	cfg     config.SSEConfig
	log     *slog.Logger
}

// NewSseService 构造 SSE 服务。
func NewSseService(
	redisClient *redis.Client,
	tokens *token.Manager,
	logs *TaskLogService,
	metricsInstance *metrics.Metrics,
	cfg config.SSEConfig,
	log *slog.Logger,
) *SseService {
	return &SseService{redis: redisClient, tokens: tokens, logs: logs, metrics: metricsInstance, cfg: cfg, log: log}
}

// TicketTTL 返回 ticket 有效期（默认 60s）。
func (s *SseService) TicketTTL() time.Duration {
	if s.cfg.TicketTTL > 0 {
		return s.cfg.TicketTTL
	}
	return 60 * time.Second
}

// IssueTicketInput 是 ticket 签发输入。
type IssueTicketInput struct {
	TenantID      int64
	UserID        int64
	Username      string
	Channel       string
	Permissions   []string
	PlatformAdmin bool
}

// IssueTicket 签发一次性握手票据（JWT + Redis 一次性记录，24 §6.1）。
//
// 权限校验在此处完成（19 §二）：无对应权限点直接拒绝，避免票据被用于越权订阅。
func (s *SseService) IssueTicket(ctx context.Context, input IssueTicketInput) (string, time.Time, error) {
	permission, known := channelRequiredPermission(input.Channel)
	if !known {
		return "", time.Time{}, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"未知频道 %q（可选 %s）", input.Channel, strings.Join(knownChannels(), "/"))
	}
	if permission != "" && !hasPermission(input.Permissions, input.PlatformAdmin, permission) {
		return "", time.Time{}, apperr.New(apperr.CodePermissionDenied, "缺少权限: "+permission)
	}
	if s.tokens == nil {
		return "", time.Time{}, apperr.New(apperr.CodeCommonUnavailable, "令牌服务未启用")
	}

	ticketID := uuid.NewString()
	expiresAt := time.Now().Add(s.TicketTTL())
	signed, err := s.tokens.IssueTicket(token.TicketInput{
		TicketID: ticketID,
		TenantID: input.TenantID,
		UserID:   input.UserID,
		Username: input.Username,
		Channel:  input.Channel,
		TTL:      s.TicketTTL(),
	})
	if err != nil {
		return "", time.Time{}, apperr.Wrap(apperr.CodeCommonInternal, "签发 SSE 票据失败", err)
	}

	// 一次性：Redis 记录 jti，消费时删除；Redis 不可用时降级为“仅 JWT 有效期”（记录告警）。
	if s.redis != nil {
		if err := s.redis.Set(ctx, ticketKeyPrefix+ticketID, input.Channel, s.TicketTTL()).Err(); err != nil {
			s.log.Warn("SSE 票据一次性记录写入失败，降级为仅校验签名与时效", slog.Any("error", err))
		}
	}
	return signed, expiresAt, nil
}

// ConsumeTicket 校验并消费票据（一次性），返回其声明。
func (s *SseService) ConsumeTicket(ctx context.Context, ticket, channel string) (*token.TicketClaims, error) {
	if strings.TrimSpace(ticket) == "" {
		return nil, apperr.New(apperr.CodeAuthUnauthorized, "缺少 SSE 票据")
	}
	if s.tokens == nil {
		return nil, apperr.New(apperr.CodeCommonUnavailable, "令牌服务未启用")
	}
	claims, err := s.tokens.ParseTicket(ticket)
	if err != nil {
		return nil, apperr.New(apperr.CodeAuthUnauthorized, "SSE 票据无效或已过期")
	}
	if claims.Channel != channel {
		return nil, apperr.New(apperr.CodePermissionDenied, "票据频道与请求频道不一致")
	}
	if s.redis != nil {
		key := ticketKeyPrefix + claims.TicketID
		// GetDel：原子取值并删除，保证一次性（重复使用第二次取不到）。
		if _, err := s.redis.GetDel(ctx, key).Result(); err != nil {
			if errors.Is(err, redis.Nil) {
				return nil, apperr.New(apperr.CodeAuthUnauthorized, "SSE 票据已被使用或已过期，请重新获取")
			}
			s.log.Warn("SSE 票据消费失败，降级为仅校验签名与时效", slog.Any("error", err))
		}
	}
	return claims, nil
}

// SseEvent 是推送事件。
type SseEvent struct {
	Event string `json:"event"`
	Data  any    `json:"data"`
}

// StreamInput 是订阅输入。
type StreamInput struct {
	TenantID int64
	Channel  string
	// TaskType/TaskID：task_logs 频道的任务定位（其他频道忽略）。
	TaskType string
	TaskID   int64
	// Since 是 task_logs 的游标（返回该 id 之后的事件，24 §6.1 断线续传）。
	Since string
}

// Stream 按频道推送事件到 send 回调；ctx 取消或空闲超时即结束（24 §6.1）。
//
// 说明：回调返回 error 时终止（通常是客户端断开）。
func (s *SseService) Stream(ctx context.Context, input StreamInput, send func(SseEvent) error) error {
	if s.metrics != nil {
		s.metrics.IncSSEConnection()
		defer s.metrics.DecSSEConnection()
	}

	idleTimeout := s.cfg.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = 60 * time.Second
	}
	heartbeat := s.cfg.HeartbeatInterval
	if heartbeat <= 0 {
		heartbeat = 15 * time.Second
	}

	switch input.Channel {
	case ChannelTaskLogs:
		return s.streamTaskLogs(ctx, input, heartbeat, send)
	case ChannelAgentStatus, ChannelQcRunProgress, ChannelPkgImport, ChannelBatchProgress:
		return s.streamPubSub(ctx, input, heartbeat, idleTimeout, send)
	default:
		return apperr.Newf(apperr.CodeCommonInvalidArgument, "未知频道 %q", input.Channel)
	}
}

// streamTaskLogs 直读 Redis Stream（XREAD）推送任务日志，支持 since 游标续传。
func (s *SseService) streamTaskLogs(ctx context.Context, input StreamInput, heartbeat time.Duration, send func(SseEvent) error) error {
	if s.logs == nil {
		return apperr.New(apperr.CodeCommonUnavailable, "日志服务未启用")
	}
	if input.TaskType == "" || input.TaskID <= 0 {
		return apperr.New(apperr.CodeCommonInvalidArgument, "task_logs 频道必须提供 task_type 与 task_id")
	}

	entries := make(chan logentry.Entry, 128)
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() {
		if err := s.logs.Subscribe(streamCtx, input.TenantID, input.TaskType, input.TaskID, input.Since, entries); err != nil {
			s.log.Warn("SSE 日志订阅结束", slog.Any("error", err))
		}
		close(entries)
	}()

	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case entry, open := <-entries:
			if !open {
				return nil
			}
			if s.metrics != nil {
				s.metrics.RecordSSEEvent(input.Channel)
			}
			if err := send(SseEvent{Event: "log", Data: entry}); err != nil {
				return err
			}
		case <-ticker.C:
			if err := send(SseEvent{Event: "heartbeat", Data: map[string]any{"ts": time.Now().UTC()}}); err != nil {
				return err
			}
		}
	}
}

// streamPubSub 通过 Redis Pub/Sub 推送广播类频道（agent_status / qc_run_progress / ...）。
func (s *SseService) streamPubSub(ctx context.Context, input StreamInput, heartbeat, idleTimeout time.Duration, send func(SseEvent) error) error {
	if s.redis == nil {
		return apperr.New(apperr.CodeRedisUnavailable, "实时推送依赖 Redis，当前不可用")
	}
	channelKey := PubSubChannel(input.TenantID, input.Channel)
	pubsub := s.redis.Subscribe(ctx, channelKey)
	defer func() { _ = pubsub.Close() }()
	if _, err := pubsub.Receive(ctx); err != nil {
		return apperr.Wrap(apperr.CodeRedisUnavailable, "订阅实时频道失败", err)
	}

	messages := pubsub.Channel()
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	idle := time.NewTimer(idleTimeout)
	defer idle.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-idle.C:
			// 空闲回收（24 §6.1：空闲 60s 回收）。
			return nil
		case message, open := <-messages:
			if !open {
				return nil
			}
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(idleTimeout)
			if s.metrics != nil {
				s.metrics.RecordSSEEvent(input.Channel)
			}
			var payload any
			if err := json.Unmarshal([]byte(message.Payload), &payload); err != nil {
				payload = message.Payload
			}
			if err := send(SseEvent{Event: input.Channel, Data: payload}); err != nil {
				return err
			}
		case <-ticker.C:
			if err := send(SseEvent{Event: "heartbeat", Data: map[string]any{"ts": time.Now().UTC()}}); err != nil {
				return err
			}
		}
	}
}

// PublishEvent 向频道发布事件（服务端内部调用：QC 进度、Agent 状态等）。
//
// Redis 不可用时只告警不报错——实时推送属“尽力而为”，业务事实仍以数据库为准。
func (s *SseService) PublishEvent(ctx context.Context, tenantID int64, channel string, payload any) {
	if s.redis == nil {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	if err := s.redis.Publish(ctx, PubSubChannel(tenantID, channel), raw).Err(); err != nil {
		s.log.Warn("实时事件发布失败", slog.String("channel", channel), slog.Any("error", err))
	}
}

// PubSubChannel 返回租户隔离的 Pub/Sub 频道名。
func PubSubChannel(tenantID int64, channel string) string {
	return fmt.Sprintf("sse:%d:%s", tenantID, channel)
}

// knownChannels 返回全部支持的频道（供错误提示）。
func knownChannels() []string {
	return []string{ChannelTaskLogs, ChannelQcRunProgress, ChannelAgentStatus, ChannelPkgImport, ChannelBatchProgress}
}

// hasPermission 判断权限集合是否包含目标权限（平台管理员全权）。
func hasPermission(permissions []string, platformAdmin bool, target string) bool {
	if platformAdmin || target == "" {
		return true
	}
	for _, permission := range permissions {
		if permission == target {
			return true
		}
	}
	return false
}
