package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/logentry"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/metrics"
)

// archiveGroup 是归档消费组名（11 §11.2）。
const archiveGroup = "archive"

// TaskLogService 实现任务运行日志链路（11 §5：热层写入 → 查询 → 归档 → 订阅）。
//
// 架构（11 §十 单一事实源）：
//
//	Agent/Executor → Write → Redis Stream（热，按任务 key）
//	                        ↓ ArchiveExecutor 消费组
//	                        → MongoDB task_logs（冷，长期）
//
// 查询：先热层（实时），不足页容量时回退冷层并按 (ts, doc_id) 去重合并。
type TaskLogService struct {
	redis        *redis.Client
	mongo        *mongo.Database
	metrics      *metrics.Metrics
	log          *slog.Logger
	cfg          config.LogConfig
	streamMaxLen int64
}

// NewTaskLogService 构造日志服务。
func NewTaskLogService(redisClient *redis.Client, mongoDB *mongo.Database, metricsInstance *metrics.Metrics, cfg config.LogConfig, log *slog.Logger) *TaskLogService {
	maxLen := cfg.StreamMaxLen
	if maxLen <= 0 {
		maxLen = logentry.DefaultStreamMaxLen
	}
	return &TaskLogService{redis: redisClient, mongo: mongoDB, metrics: metricsInstance, log: log, cfg: cfg, streamMaxLen: int64(maxLen)}
}

// SetMetrics 注入指标实例（便于按装配顺序解耦）。
func (s *TaskLogService) SetMetrics(metricsInstance *metrics.Metrics) {
	s.metrics = metricsInstance
}

// Write 批量写入日志：Redis Stream pipeline（XADD + XTRIM）+ 冷层仅在归档时落库。
//
// 设计取舍（11 §11.1）：热层不做整 key TTL，而用 MAXLEN 封顶单任务爆炸；
// Redis 不可用时返回错误，由 Agent 端本地 spool 兜底（11 §十二）。
func (s *TaskLogService) Write(ctx context.Context, entries []logentry.Entry) error {
	if len(entries) == 0 {
		return nil
	}
	if len(entries) > logentry.MaxBatchSize {
		return apperr.Newf(apperr.CodeCommonInvalidArgument, "单次上报不得超过 %d 条，实际 %d", logentry.MaxBatchSize, len(entries))
	}
	if s.redis == nil {
		return apperr.New(apperr.CodeRedisUnavailable, "热层不可用（Redis 未配置），日志请本地 spool 后重传")
	}

	pipe := s.redis.Pipeline()
	written := 0
	for index := range entries {
		entry := entries[index]
		if err := entry.Normalize(); err != nil {
			// 单条非法不影响整批：记录告警并跳过（避免 Agent 重传风暴）。
			s.log.Warn("跳过非法日志条目", slog.Any("error", err), slog.Int64("task_id", entry.TaskID))
			continue
		}
		key := entry.StreamKey()
		pipe.XAdd(ctx, &redis.XAddArgs{
			Stream: key,
			MaxLen: s.streamMaxLen,
			Approx: true, // XTRIM MAXLEN ~ N（11 §11.1）
			Values: entry.Fields(),
		})
		written++
	}
	if written == 0 {
		return nil
	}
	// 任务索引：按任务名检索时需要定位到热层 key（11 §5.6 支持任务名检索）。
	pipe.SAdd(ctx, logIndexKey(entries[0].TenantID), taskRefs(entries)...)
	for index := range entries {
		entry := &entries[index]
		metaKey := logMetaKey(entry.TenantID, entry.TaskType, entry.TaskID)
		pipe.HSet(ctx, metaKey, "last_ts", entry.TS.UTC().Format(time.RFC3339Nano))
		if entry.TaskName != "" {
			pipe.HSet(ctx, metaKey, "task_name", entry.TaskName)
		}
		if entry.RunID > 0 {
			pipe.HSet(ctx, metaKey, "run_id", fmt.Sprintf("%d", entry.RunID))
			// run 维度索引：按 run 检索时定位热层任务。
			pipe.SAdd(ctx, logRunIndexKey(entry.TenantID, entry.RunID),
				fmt.Sprintf("%s:%d", entry.TaskType, entry.TaskID))
		}
		pipe.Expire(ctx, metaKey, s.indexTTL())
	}

	if _, err := pipe.Exec(ctx); err != nil {
		return apperr.Wrap(apperr.CodeRedisUnavailable, "写入热层日志失败", err)
	}
	return nil
}

// indexTTL 返回任务索引的保留期（索引仅是检索入口，冷层才是事实源）。
func (s *TaskLogService) indexTTL() time.Duration {
	ttl := s.cfg.IndexTTL
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	return ttl
}

// logIndexKey 是租户级任务索引集合（成员形如 capture_task:102345）。
//
// 注意：索引 key 不使用 log:task: 前缀——该前缀被 StreamKeyPattern 用于扫描
// 活动任务 Stream，混入 Set/Hash 会导致归档消费组创建报 WRONGTYPE。
func logIndexKey(tenantID int64) string {
	return fmt.Sprintf("log:index:%d", tenantID)
}

// logRunIndexKey 是 run 维度索引（成员同为 task_type:task_id），支持按 run 检索热层。
func logRunIndexKey(tenantID, runID int64) string {
	return fmt.Sprintf("log:run:%d:%d", tenantID, runID)
}

// logMetaKey 是任务元数据（任务名/run 等），用于按任务名匹配与 run 归属校验。
func logMetaKey(tenantID int64, taskType string, taskID int64) string {
	return fmt.Sprintf("log:meta:%d:%s:%d", tenantID, taskType, taskID)
}

// taskRefs 生成索引成员列表（去重，类型为 []any 以适配 go-redis SAdd 签名）。
func taskRefs(entries []logentry.Entry) []any {
	seen := map[string]struct{}{}
	refs := make([]any, 0, len(entries))
	for _, entry := range entries {
		ref := fmt.Sprintf("%s:%d", entry.TaskType, entry.TaskID)
		if _, exists := seen[ref]; exists {
			continue
		}
		seen[ref] = struct{}{}
		refs = append(refs, ref)
	}
	return refs
}

// TaskLogQuery 是日志检索条件（11 §5.6）。
type TaskLogQuery struct {
	TenantID int64
	TaskType string
	TaskID   int64
	TaskName string
	RunID    int64
	Level    string
	Keyword  string
	From     *time.Time
	To       *time.Time
	Page     int
	PageSize int
}

// TaskLogPage 是日志分页结果。
type TaskLogPage struct {
	Items    []logentry.Entry `json:"items"`
	Total    int              `json:"total"`
	Page     int              `json:"page"`
	PageSize int              `json:"page_size"`
	// Source 标明数据来源：hot（仅热层）| hot+cold（含归档回退）。
	Source string `json:"source"`
}

// List 按任务检索日志：热层优先，容量不足时回退冷层并去重合并（11 §5.6）。
func (s *TaskLogService) List(ctx context.Context, query TaskLogQuery) (*TaskLogPage, error) {
	if query.TenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	if query.TaskID <= 0 && strings.TrimSpace(query.TaskName) == "" && query.RunID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "必须指定 task_id、task_name 或 run_id 之一（日志按任务/运行区分）")
	}
	if query.Page <= 0 {
		query.Page = 1
	}
	if query.PageSize <= 0 {
		query.PageSize = 50
	}
	if query.PageSize > 500 {
		query.PageSize = 500
	}

	page := &TaskLogPage{Page: query.Page, PageSize: query.PageSize, Source: "hot"}

	// 1) 热层：
	//    a) 指定 task_type+task_id → 按 key 直读；
	//    b) 仅指定 task_name → 经租户任务索引定位候选任务后读取（否则“刚跑完尚未归档”的日志搜不到）。
	switch {
	case query.TaskType != "" && query.TaskID > 0:
		hot, err := s.readHot(ctx, query)
		if err != nil {
			s.log.Warn("读取热层日志失败，将回退冷层", slog.Any("error", err))
		}
		page.Items = append(page.Items, hot...)
	case strings.TrimSpace(query.TaskName) != "":
		hot, err := s.readHotByTaskName(ctx, query)
		if err != nil {
			s.log.Warn("按任务名读取热层日志失败", slog.Any("error", err))
		}
		page.Items = append(page.Items, hot...)
	case query.RunID > 0:
		hot, err := s.readHotByRun(ctx, query)
		if err != nil {
			s.log.Warn("按 run 读取热层日志失败", slog.Any("error", err))
		}
		page.Items = append(page.Items, hot...)
	}

	// 2) 冷层：热层不足以填满当前页时补齐（含按任务名/run 维度检索）。
	need := query.Page*query.PageSize - len(page.Items)
	if need > 0 {
		cold, err := s.readCold(ctx, query, need)
		if err != nil {
			if len(page.Items) == 0 {
				return nil, err
			}
			s.log.Warn("读取冷层日志失败", slog.Any("error", err))
		} else if len(cold) > 0 {
			page.Items = append(page.Items, cold...)
			page.Source = "hot+cold"
		}
	}

	// 3) 去重（doc_id）+ 按时间倒序。
	page.Items = dedupeAndSort(page.Items)

	// 4) 分页切片。
	start := (query.Page - 1) * query.PageSize
	if start > len(page.Items) {
		start = len(page.Items)
	}
	end := start + query.PageSize
	if end > len(page.Items) {
		end = len(page.Items)
	}
	page.Items = page.Items[start:end]
	page.Total = len(page.Items)
	return page, nil
}

// readHot 从 Redis Stream 读取任务日志（倒序，取前 N 条）。
func (s *TaskLogService) readHot(ctx context.Context, query TaskLogQuery) ([]logentry.Entry, error) {
	if s.redis == nil {
		return nil, nil
	}
	key := logentry.StreamKeyFor(query.TenantID, query.TaskType, query.TaskID)
	limit := int64(query.Page * query.PageSize)
	messages, err := s.redis.XRevRangeN(ctx, key, "+", "-", limit).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	entries := make([]logentry.Entry, 0, len(messages))
	for _, message := range messages {
		entry, err := logentry.ParseStreamFields(message.Values)
		if err != nil {
			continue
		}
		if !matchFilters(*entry, query) {
			continue
		}
		entries = append(entries, *entry)
	}
	return entries, nil
}

// readHotByTaskName 通过任务索引定位候选任务，再读取其热层 Stream（11 §5.6）。
func (s *TaskLogService) readHotByTaskName(ctx context.Context, query TaskLogQuery) ([]logentry.Entry, error) {
	if s.redis == nil {
		return nil, nil
	}
	refs, err := s.redis.SMembers(ctx, logIndexKey(query.TenantID)).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return nil, err
	}

	name := strings.ToLower(strings.TrimSpace(query.TaskName))
	candidates := make([]string, 0, len(refs))
	for _, ref := range refs {
		parts := strings.SplitN(ref, ":", 2)
		if len(parts) != 2 {
			continue
		}
		taskID, convErr := strconv.ParseInt(parts[1], 10, 64)
		if convErr != nil {
			continue
		}
		// 先用元数据快速过滤，避免全量读取无关任务的热层。
		storedName, metaErr := s.redis.HGet(ctx, logMetaKey(query.TenantID, parts[0], taskID), "task_name").Result()
		if metaErr == nil && !strings.Contains(strings.ToLower(storedName), name) {
			continue
		}
		candidates = append(candidates, ref)
	}
	return s.readHotByRefs(ctx, query, candidates), nil
}

// readHotByRun 通过 run 索引定位任务后读取热层（兼容 run 视角，11 §5.6）。
func (s *TaskLogService) readHotByRun(ctx context.Context, query TaskLogQuery) ([]logentry.Entry, error) {
	if s.redis == nil {
		return nil, nil
	}
	refs, err := s.redis.SMembers(ctx, logRunIndexKey(query.TenantID, query.RunID)).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return nil, err
	}
	return s.readHotByRefs(ctx, query, refs), nil
}

// readHotByRefs 按候选任务引用读取热层并按查询条件过滤（任务名/run 检索共用）。
func (s *TaskLogService) readHotByRefs(ctx context.Context, query TaskLogQuery, refs []string) []logentry.Entry {
	limit := int64(query.Page * query.PageSize)
	matched := make([]logentry.Entry, 0, limit)
	for _, ref := range refs {
		parts := strings.SplitN(ref, ":", 2)
		if len(parts) != 2 {
			continue
		}
		taskType := parts[0]
		taskID, convErr := strconv.ParseInt(parts[1], 10, 64)
		if convErr != nil {
			continue
		}
		if query.TaskType != "" && taskType != query.TaskType {
			continue
		}
		messages, readErr := s.redis.XRevRangeN(ctx, logentry.StreamKeyFor(query.TenantID, taskType, taskID), "+", "-", limit).Result()
		if readErr != nil {
			continue
		}
		for _, message := range messages {
			entry, parseErr := logentry.ParseStreamFields(message.Values)
			if parseErr != nil {
				continue
			}
			if !matchFilters(*entry, query) {
				continue
			}
			matched = append(matched, *entry)
			if int64(len(matched)) >= limit {
				return matched
			}
		}
	}
	return matched
}

// readCold 从 MongoDB 读取归档日志（11 §5.4 索引口径）。
func (s *TaskLogService) readCold(ctx context.Context, query TaskLogQuery, limit int) ([]logentry.Entry, error) {
	if s.mongo == nil {
		return nil, nil
	}
	filter := bson.M{"tenant_id": query.TenantID}
	if query.TaskType != "" {
		filter["task_type"] = query.TaskType
	}
	if query.TaskID > 0 {
		filter["task_id"] = query.TaskID
	}
	if query.RunID > 0 {
		filter["run_id"] = query.RunID
	}
	if query.Level != "" {
		filter["level"] = query.Level
	}
	if name := strings.TrimSpace(query.TaskName); name != "" {
		// 任务名检索：前缀/包含匹配（11 §5.6「模糊/前缀」）。
		filter["task_name"] = bson.M{"$regex": regexpQuote(name), "$options": "i"}
	}
	if keyword := strings.TrimSpace(query.Keyword); keyword != "" {
		filter["message"] = bson.M{"$regex": regexpQuote(keyword), "$options": "i"}
	}
	if query.From != nil || query.To != nil {
		ts := bson.M{}
		if query.From != nil {
			ts["$gte"] = query.From.UTC()
		}
		if query.To != nil {
			ts["$lte"] = query.To.UTC()
		}
		filter["ts"] = ts
	}

	cursor, err := s.mongo.Collection("task_logs").Find(ctx, filter,
		options.Find().SetSort(bson.D{{Key: "ts", Value: -1}}).SetLimit(int64(limit)))
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeMongoUnavailable, "查询冷层日志失败", err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	entries := make([]logentry.Entry, 0, limit)
	for cursor.Next(ctx) {
		doc := map[string]any{}
		if err := cursor.Decode(&doc); err != nil {
			continue
		}
		entries = append(entries, *logentry.FromDoc(doc))
	}
	return entries, cursor.Err()
}

// ArchiveOnce 执行一轮归档：消费活动任务 Stream → 冷层 upsert → XACK → 清理空 key。
//
// 返回 (archived, cleaned) 数量。
func (s *TaskLogService) ArchiveOnce(ctx context.Context, limit int64) (int, int, error) {
	if s.redis == nil || s.mongo == nil {
		return 0, 0, nil
	}
	keys, err := s.redis.Keys(ctx, logentry.StreamKeyPattern()).Result()
	if err != nil {
		return 0, 0, apperr.Wrap(apperr.CodeRedisUnavailable, "扫描活动任务日志 key 失败", err)
	}
	if len(keys) == 0 {
		return 0, 0, nil
	}

	archived, cleaned := 0, 0
	for _, key := range keys {
		// 防御：仅处理真正的 Stream key。历史版本/外部写入可能留下同名非 Stream key
		// （如早期用 log:task:index:* 做任务索引），直接跳过而非报错中断整轮归档。
		if kind, typeErr := s.redis.Type(ctx, key).Result(); typeErr == nil && kind != "stream" {
			s.log.Warn("跳过非 Stream 的日志 key", slog.String("key", key), slog.String("type", kind))
			continue
		}

		// 消费组：不存在则创建（从 0 开始，保证首次归档拿到全部历史）。
		if err := s.redis.XGroupCreateMkStream(ctx, key, archiveGroup, "0").Err(); err != nil {
			if !strings.Contains(err.Error(), "BUSYGROUP") {
				return archived, cleaned, apperr.Wrap(apperr.CodeRedisUnavailable, "创建归档消费组失败", err)
			}
		}

		streams, err := s.redis.XReadGroup(ctx, &redis.XReadGroupArgs{
			Group: archiveGroup, Consumer: "backend-1",
			Streams: []string{key, ">"}, Count: limit, Block: 0,
		}).Result()
		if errors.Is(err, redis.Nil) {
			// 没有新消息：确认是否已消费完（pending 为 0）→ 清理空 key。
			pending, pendErr := s.redis.XPending(ctx, key, archiveGroup).Result()
			if pendErr == nil && pending.Count == 0 {
				if removed, delErr := s.deleteIfConsumed(ctx, key); delErr == nil && removed {
					cleaned++
				}
			}
			continue
		}
		if err != nil {
			return archived, cleaned, apperr.Wrap(apperr.CodeRedisUnavailable, "读取归档消息失败", err)
		}

		for _, stream := range streams {
			entries := make([]logentry.Entry, 0, len(stream.Messages))
			ids := make([]string, 0, len(stream.Messages))
			for _, message := range stream.Messages {
				entry, parseErr := logentry.ParseStreamFields(message.Values)
				if parseErr != nil {
					// 无法解析的消息仍需 ACK，避免永久 pending 阻塞归档。
					ids = append(ids, message.ID)
					continue
				}
				entry.TS = entry.TS.UTC()
				entries = append(entries, *entry)
				ids = append(ids, message.ID)
			}

			if len(entries) > 0 {
				count, upsertErr := s.upsertCold(ctx, entries)
				if upsertErr != nil {
					return archived, cleaned, upsertErr
				}
				archived += count
			}
			if len(ids) > 0 {
				if ackErr := s.redis.XAck(ctx, key, archiveGroup, ids...).Err(); ackErr != nil {
					return archived, cleaned, apperr.Wrap(apperr.CodeRedisUnavailable, "确认归档消息失败", ackErr)
				}
			}
		}

		// 消费完后清理该任务 key（11 §11.1：归档确认消费完 → DEL，不留垃圾）。
		pending, pendErr := s.redis.XPending(ctx, key, archiveGroup).Result()
		if pendErr == nil && pending.Count == 0 {
			if removed, delErr := s.deleteIfConsumed(ctx, key); delErr == nil && removed {
				cleaned++
			}
		}
	}
	if s.metrics != nil && archived > 0 {
		s.metrics.AddArchivedLogs(archived)
	}
	return archived, cleaned, nil
}

// upsertCold 批量幂等写入冷层（replaceOne + 稳定 _id，11 §11.3）。
func (s *TaskLogService) upsertCold(ctx context.Context, entries []logentry.Entry) (int, error) {
	models := make([]mongo.WriteModel, 0, len(entries))
	now := time.Now()
	for _, entry := range entries {
		doc := entry.ToDoc(now, "")
		models = append(models, mongo.NewReplaceOneModel().
			SetFilter(bson.M{"_id": entry.DocID()}).
			SetReplacement(doc).
			SetUpsert(true))
	}
	collection := s.mongo.Collection("task_logs")
	if _, err := collection.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false)); err != nil {
		return 0, apperr.Wrap(apperr.CodeMongoUnavailable, "归档写入冷层失败", err)
	}
	return len(models), nil
}

// deleteIfConsumed 当 Stream 已被完全消费（无 pending 且无未投递）时删除 key。
func (s *TaskLogService) deleteIfConsumed(ctx context.Context, key string) (bool, error) {
	info, err := s.redis.XInfoStream(ctx, key).Result()
	if err != nil {
		return false, err
	}
	groups, err := s.redis.XInfoGroups(ctx, key).Result()
	if err != nil {
		return false, err
	}
	for _, group := range groups {
		if group.Pending > 0 {
			return false, nil
		}
		if group.LastDeliveredID != info.LastGeneratedID {
			return false, nil
		}
	}
	removed, err := s.redis.Del(ctx, key).Result()
	if err != nil {
		return false, err
	}
	return removed > 0, nil
}

// Subscribe 订阅任务实时日志（11 §5.3：SSE 通过 XREAD 直读）。
//
// 从 sinceID 开始读取（空串表示只读新消息），逐条投递到 ch；ctx 取消即结束。
func (s *TaskLogService) Subscribe(ctx context.Context, tenantID int64, taskType string, taskID int64, sinceID string, ch chan<- logentry.Entry) error {
	if s.redis == nil {
		return apperr.New(apperr.CodeRedisUnavailable, "热层不可用（Redis 未配置）")
	}
	key := logentry.StreamKeyFor(tenantID, taskType, taskID)
	cursor := sinceID
	if cursor == "" {
		cursor = "$"
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}

		streams, err := s.redis.XRead(ctx, &redis.XReadArgs{
			Streams: []string{key, cursor}, Count: 100, Block: 5 * time.Second,
		}).Result()
		if errors.Is(err, redis.Nil) {
			continue // 阻塞超时无新消息
		}
		if err != nil {
			return apperr.Wrap(apperr.CodeRedisUnavailable, "订阅热层日志失败", err)
		}
		for _, stream := range streams {
			for _, message := range stream.Messages {
				cursor = message.ID
				entry, parseErr := logentry.ParseStreamFields(message.Values)
				if parseErr != nil {
					continue
				}
				select {
				case ch <- *entry:
				case <-ctx.Done():
					return nil
				default:
					// 消费端慢：丢弃当前条目而非阻塞归档/其它订阅者。
					s.log.Warn("日志订阅消费过慢，丢弃一条",
						slog.String("stream", key), slog.String("message_id", message.ID))
				}
			}
		}
	}
}

// EnsureIndexes 创建冷层索引（11 §5.4）。
func (s *TaskLogService) EnsureIndexes(ctx context.Context) error {
	if s.mongo == nil {
		return nil
	}
	collection := s.mongo.Collection("task_logs")
	indexes := []mongo.IndexModel{
		{Keys: bson.D{{Key: "tenant_id", Value: 1}, {Key: "task_type", Value: 1}, {Key: "task_id", Value: 1}, {Key: "ts", Value: 1}}},
		{Keys: bson.D{{Key: "tenant_id", Value: 1}, {Key: "task_name", Value: 1}, {Key: "ts", Value: 1}}},
		{Keys: bson.D{{Key: "tenant_id", Value: 1}, {Key: "run_id", Value: 1}, {Key: "ts", Value: 1}}},
		{Keys: bson.D{{Key: "tenant_id", Value: 1}, {Key: "level", Value: 1}, {Key: "ts", Value: 1}}},
	}
	if _, err := collection.Indexes().CreateMany(ctx, indexes); err != nil {
		return apperr.Wrap(apperr.CodeMongoUnavailable, "创建日志索引失败", err)
	}
	return nil
}

// matchFilters 判断热层条目是否满足查询条件（热层仅按 key 读取，故只做补充过滤）。
func matchFilters(entry logentry.Entry, query TaskLogQuery) bool {
	if query.Level != "" && entry.Level != query.Level {
		return false
	}
	if query.RunID > 0 && entry.RunID != query.RunID {
		return false
	}
	if name := strings.TrimSpace(query.TaskName); name != "" && !strings.Contains(strings.ToLower(entry.TaskName), strings.ToLower(name)) {
		return false
	}
	if keyword := strings.TrimSpace(query.Keyword); keyword != "" && !strings.Contains(strings.ToLower(entry.Message), strings.ToLower(keyword)) {
		return false
	}
	if query.From != nil && entry.TS.Before(*query.From) {
		return false
	}
	if query.To != nil && entry.TS.After(*query.To) {
		return false
	}
	return true
}

// dedupeAndSort 以 doc_id 去重并按时间倒序（热层与冷层合并口径）。
func dedupeAndSort(entries []logentry.Entry) []logentry.Entry {
	seen := make(map[string]struct{}, len(entries))
	merged := make([]logentry.Entry, 0, len(entries))
	for _, entry := range entries {
		key := entry.DocID()
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		merged = append(merged, entry)
	}
	sort.Slice(merged, func(i, j int) bool {
		if merged[i].TS.Equal(merged[j].TS) {
			return merged[i].DocID() > merged[j].DocID()
		}
		return merged[i].TS.After(merged[j].TS)
	})
	return merged
}

// regexpQuote 转义正则元字符（防用户输入构造恶意正则）。
func regexpQuote(value string) string {
	replacer := strings.NewReplacer(
		`\\`, `\\\\`, `.`, `\\.`, `+`, `\\+`, `*`, `\\*`, `?`, `\\?`,
		`(`, `\\(`, `)`, `\\)`, `[`, `\\[`, `]`, `\\]`, `{`, `\\{`, `}`, `\\}`,
		`^`, `\\^`, `$`, `\\$`, `|`, `\\|`,
	)
	return replacer.Replace(value)
}
