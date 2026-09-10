// Package logentry 定义任务运行日志的统一模型（11 §5.2）。
//
// 一条日志必须携带「任务维度 + 运行上下文 + 日志本体」三组字段，
// 这是「按任务 id / 任务名区分运行日志」的基础：热层（Redis Stream）与
// 冷层（MongoDB task_logs）共用同一模型与同一稳定唯一键（11 §11.3）。
package logentry

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// 任务类型（11 §5.1/§5.2）。
const (
	TaskTypeCapture = "capture_task"
	TaskTypeQcRun   = "qc_run"
	TaskTypeImport  = "import_run"
	TaskTypeExport  = "export_job"
	TaskTypeFill    = "fill_item"
)

// 日志级别（11 §5.2）。
const (
	LevelDebug   = "debug"
	LevelInfo    = "info"
	LevelWarning = "warning"
	LevelError   = "error"
	LevelSuccess = "success"
)

const (
	// MaxMessageLength 单条日志正文上限（防刷爆热层与冷层）。
	MaxMessageLength = 4000
	// MaxBatchSize 单次上报条数上限（11 §5.3 频控：后端走批量 pipeline）。
	MaxBatchSize = 500
	// DefaultStreamMaxLen 单任务 Stream 的 MAXLEN（11 §11.1：防单任务爆炸）。
	DefaultStreamMaxLen = 50000
)

// Entry 是一条任务运行日志（11 §5.2）。
type Entry struct {
	TaskType         string         `json:"task_type"`
	TaskID           int64          `json:"task_id"`
	TaskName         string         `json:"task_name,omitempty"`
	RunID            int64          `json:"run_id,omitempty"`
	ExecutionBatchID int64          `json:"execution_batch_id,omitempty"`
	CaptureBatchID   int64          `json:"capture_batch_id,omitempty"`
	AgentID          int64          `json:"agent_id,omitempty"`
	WorkerID         int            `json:"worker_id"`
	WorkflowCode     string         `json:"workflow_code,omitempty"`
	WorkflowVersion  string         `json:"workflow_version,omitempty"`
	Level            string         `json:"level"`
	Message          string         `json:"message"`
	ProcessName      string         `json:"process_name,omitempty"`
	TS               time.Time      `json:"ts"`
	Metadata         map[string]any `json:"metadata,omitempty"`
	TenantID         int64          `json:"tenant_id"`
	// Seq 是 worker 内单调递增序号（与 Agent spool 游标一致，11 §11.3）。
	Seq int64 `json:"seq,omitempty"`
}

// IsValidTaskType 校验任务类型枚举。
func IsValidTaskType(taskType string) bool {
	switch taskType {
	case TaskTypeCapture, TaskTypeQcRun, TaskTypeImport, TaskTypeExport, TaskTypeFill:
		return true
	default:
		return false
	}
}

// IsValidLevel 校验日志级别枚举。
func IsValidLevel(level string) bool {
	switch level {
	case LevelDebug, LevelInfo, LevelWarning, LevelError, LevelSuccess:
		return true
	default:
		return false
	}
}

// Normalize 规范化并校验：类型/级别合法、时间兜底、消息裁剪、任务名规范化。
func (e *Entry) Normalize() error {
	e.TaskType = strings.TrimSpace(strings.ToLower(e.TaskType))
	e.Level = strings.TrimSpace(strings.ToLower(e.Level))
	e.Message = strings.TrimSpace(e.Message)
	e.TaskName = strings.TrimSpace(e.TaskName)
	e.WorkflowCode = strings.TrimSpace(e.WorkflowCode)
	e.WorkflowVersion = strings.TrimSpace(e.WorkflowVersion)
	e.ProcessName = strings.TrimSpace(e.ProcessName)

	if !IsValidTaskType(e.TaskType) {
		return fmt.Errorf("task_type 非法：%q（可选 capture_task/qc_run/import_run/export_job/fill_item）", e.TaskType)
	}
	if e.TaskID <= 0 {
		return fmt.Errorf("task_id 必须为正整数（按任务区分日志的前提）")
	}
	if e.TenantID <= 0 {
		return fmt.Errorf("tenant_id 必须为正整数")
	}
	if e.Level == "" {
		e.Level = LevelInfo
	}
	if !IsValidLevel(e.Level) {
		return fmt.Errorf("level 非法：%q（可选 debug/info/warning/error/success）", e.Level)
	}
	if e.Message == "" {
		return fmt.Errorf("message 不能为空")
	}
	if len(e.Message) > MaxMessageLength {
		e.Message = e.Message[:MaxMessageLength]
	}
	if e.TS.IsZero() {
		e.TS = time.Now()
	}
	return nil
}

// StreamKey 返回热层 Stream key：log:task:{tenant}:{task_type}:{task_id}（11 §5.3）。
func (e Entry) StreamKey() string {
	return fmt.Sprintf("log:task:%d:%s:%d", e.TenantID, e.TaskType, e.TaskID)
}

// StreamKeyFor 按任务引用构造 Stream key（查询/订阅用）。
func StreamKeyFor(tenantID int64, taskType string, taskID int64) string {
	return fmt.Sprintf("log:task:%d:%s:%d", tenantID, taskType, taskID)
}

// StreamKeyPattern 返回扫描活动任务 key 的模式。
func StreamKeyPattern() string { return "log:task:*" }

// DocID 返回冷层稳定唯一键（11 §11.3）：
//
//	{tenant}:{task_type}:{task_id}:{worker}:{seq}
//
// seq 缺失时回退为「时间戳纳秒 + 消息哈希」，保证 replaceOne upsert 幂等且不丢同刻日志。
func (e Entry) DocID() string {
	seq := e.Seq
	if seq <= 0 {
		sum := sha1.Sum([]byte(e.TS.UTC().Format(time.RFC3339Nano) + "|" + e.Level + "|" + e.Message))
		return fmt.Sprintf("%d:%s:%d:%d:%s", e.TenantID, e.TaskType, e.TaskID, e.WorkerID, hex.EncodeToString(sum[:8]))
	}
	return fmt.Sprintf("%d:%s:%d:%d:%d", e.TenantID, e.TaskType, e.TaskID, e.WorkerID, seq)
}

// Fields 把日志平铺为 Redis Stream 的 field map（11 §5.3）。
//
// 说明：字段值统一以字符串写入，读取侧按模型还原；
// metadata 以 JSON 字符串承载，避免嵌套结构破坏 Stream 的平铺约定。
func (e Entry) Fields() map[string]any {
	fields := map[string]any{
		"tenant_id":  fmt.Sprintf("%d", e.TenantID),
		"task_type":  e.TaskType,
		"task_id":    fmt.Sprintf("%d", e.TaskID),
		"level":      e.Level,
		"message":    e.Message,
		"ts":         e.TS.UTC().Format(time.RFC3339Nano),
		"worker_id":  fmt.Sprintf("%d", e.WorkerID),
		"doc_id":     e.DocID(),
		"task_name":  e.TaskName,
		"run_id":     fmt.Sprintf("%d", e.RunID),
		"agent_id":   fmt.Sprintf("%d", e.AgentID),
		"process":    e.ProcessName,
		"workflow":   e.WorkflowCode,
		"wf_version": e.WorkflowVersion,
		"batch_id":   fmt.Sprintf("%d", e.CaptureBatchID),
		"exec_batch": fmt.Sprintf("%d", e.ExecutionBatchID),
		"seq":        fmt.Sprintf("%d", e.Seq),
	}
	if len(e.Metadata) > 0 {
		fields["metadata"] = FormatMetadata(e.Metadata)
	}
	return fields
}
