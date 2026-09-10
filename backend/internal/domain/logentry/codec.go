package logentry

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// codec 负责 Entry ↔ Stream field / Mongo 文档 的双向转换。
//
// 独立成文件的原因：热层（Redis 平铺字符串）与冷层（BSON 文档）字段形态不同，
// 但**唯一键与语义必须一致**（11 §11.3），故转换集中在此，避免两处漂移。

// FormatMetadata 把元数据序列化为 JSON 字符串（Stream field 用）。
func FormatMetadata(metadata map[string]any) string {
	raw, err := json.Marshal(metadata)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// ParseStreamFields 从 Redis Stream 的平铺 field 还原 Entry。
func ParseStreamFields(fields map[string]any) (*Entry, error) {
	entry := &Entry{}
	entry.TenantID = int64Field(fields, "tenant_id")
	entry.TaskType = stringField(fields, "task_type")
	entry.TaskID = int64Field(fields, "task_id")
	entry.TaskName = stringField(fields, "task_name")
	entry.RunID = int64Field(fields, "run_id")
	entry.ExecutionBatchID = int64Field(fields, "exec_batch")
	entry.CaptureBatchID = int64Field(fields, "batch_id")
	entry.AgentID = int64Field(fields, "agent_id")
	entry.WorkerID = int(int64Field(fields, "worker_id"))
	entry.WorkflowCode = stringField(fields, "workflow")
	entry.WorkflowVersion = stringField(fields, "wf_version")
	entry.Level = stringField(fields, "level")
	entry.Message = stringField(fields, "message")
	entry.ProcessName = stringField(fields, "process")
	entry.Seq = int64Field(fields, "seq")
	entry.TS = timeField(fields, "ts")

	if raw := stringField(fields, "metadata"); raw != "" {
		metadata := map[string]any{}
		if err := json.Unmarshal([]byte(raw), &metadata); err == nil {
			entry.Metadata = metadata
		}
	}
	return entry, nil
}

// ToDoc 转换 Mongo 文档（11 §5.4 文档模型 + §11.3 稳定 _id）。
func (e Entry) ToDoc(archivedAt time.Time, streamID string) map[string]any {
	doc := map[string]any{
		"_id":                e.DocID(),
		"tenant_id":          e.TenantID,
		"task_type":          e.TaskType,
		"task_id":            e.TaskID,
		"task_name":          e.TaskName,
		"run_id":             e.RunID,
		"execution_batch_id": e.ExecutionBatchID,
		"capture_batch_id":   e.CaptureBatchID,
		"agent_id":           e.AgentID,
		"worker_id":          e.WorkerID,
		"level":              e.Level,
		"message":            e.Message,
		"ts":                 e.TS.UTC(),
		"archived_at":        archivedAt.UTC(),
		"stream_id":          streamID,
	}
	if e.WorkflowCode != "" {
		doc["workflow_code"] = e.WorkflowCode
	}
	if e.WorkflowVersion != "" {
		doc["workflow_version"] = e.WorkflowVersion
	}
	if e.ProcessName != "" {
		doc["process_name"] = e.ProcessName
	}
	if len(e.Metadata) > 0 {
		doc["metadata"] = e.Metadata
	}
	return doc
}

// FromDoc 从 Mongo 文档还原 Entry。
func FromDoc(doc map[string]any) *Entry {
	entry := &Entry{
		TenantID:         int64Value(doc["tenant_id"]),
		TaskType:         stringValue(doc["task_type"]),
		TaskID:           int64Value(doc["task_id"]),
		TaskName:         stringValue(doc["task_name"]),
		RunID:            int64Value(doc["run_id"]),
		ExecutionBatchID: int64Value(doc["execution_batch_id"]),
		CaptureBatchID:   int64Value(doc["capture_batch_id"]),
		AgentID:          int64Value(doc["agent_id"]),
		WorkerID:         int(int64Value(doc["worker_id"])),
		WorkflowCode:     stringValue(doc["workflow_code"]),
		WorkflowVersion:  stringValue(doc["workflow_version"]),
		Level:            stringValue(doc["level"]),
		Message:          stringValue(doc["message"]),
		ProcessName:      stringValue(doc["process_name"]),
	}
	// Mongo 驱动把 BSON DateTime 解码为 primitive.DateTime（int64 毫秒），
	// 直接断言 time.Time 会失败并导致时间归零 → 冷层排序错乱，故逐一兼容。
	switch raw := doc["ts"].(type) {
	case time.Time:
		entry.TS = raw
	case primitive.DateTime:
		entry.TS = raw.Time().UTC()
	case primitive.Timestamp:
		entry.TS = time.Unix(int64(raw.T), 0).UTC()
	case int64:
		entry.TS = time.UnixMilli(raw).UTC()
	case float64:
		entry.TS = time.UnixMilli(int64(raw)).UTC()
	}
	if metadata, ok := doc["metadata"].(map[string]any); ok {
		entry.Metadata = metadata
	} else if raw, ok := doc["metadata"].(string); ok && raw != "" {
		metadata := map[string]any{}
		if err := json.Unmarshal([]byte(raw), &metadata); err == nil {
			entry.Metadata = metadata
		}
	}
	return entry
}

// stringField 读取字符串 field（兼容 []byte）。
func stringField(fields map[string]any, key string) string {
	value, ok := fields[key]
	if !ok {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case []byte:
		return string(typed)
	default:
		return fmt.Sprintf("%v", typed)
	}
}

// int64Field 读取整型 field（缺省 0，非法值同样回退 0）。
func int64Field(fields map[string]any, key string) int64 {
	raw := stringField(fields, key)
	if raw == "" {
		return 0
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0
	}
	return value
}

// timeField 解析 RFC3339Nano 时间字段。
func timeField(fields map[string]any, key string) time.Time {
	raw := stringField(fields, key)
	if raw == "" {
		return time.Time{}
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed
	}
	return time.Time{}
}

// int64Value 归一 BSON 数值类型为 int64。
func int64Value(value any) int64 {
	switch typed := value.(type) {
	case int64:
		return typed
	case int32:
		return int64(typed)
	case int:
		return int64(typed)
	case float64:
		return int64(typed)
	case string:
		parsed, _ := strconv.ParseInt(typed, 10, 64)
		return parsed
	default:
		return 0
	}
}

// stringValue 归一字符串类型。
func stringValue(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", typed)
	}
}
