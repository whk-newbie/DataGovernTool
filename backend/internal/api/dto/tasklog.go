// Package dto 的任务运行日志传输对象（11 §5.6）。
package dto

import (
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/logentry"
)

// TaskLogEntryRequest 是单条日志上报（Agent 与内部 Executor 共用）。
type TaskLogEntryRequest struct {
	TaskType         string         `json:"task_type" binding:"required,max=30"`
	TaskID           int64          `json:"task_id" binding:"required"`
	TaskName         string         `json:"task_name" binding:"max=200"`
	RunID            int64          `json:"run_id"`
	ExecutionBatchID int64          `json:"execution_batch_id"`
	CaptureBatchID   int64          `json:"capture_batch_id"`
	WorkerID         int            `json:"worker_id"`
	WorkflowCode     string         `json:"workflow_code" binding:"max=100"`
	WorkflowVersion  string         `json:"workflow_version" binding:"max=50"`
	Level            string         `json:"level" binding:"max=20"`
	Message          string         `json:"message" binding:"required"`
	ProcessName      string         `json:"process_name" binding:"max=100"`
	TS               *time.Time     `json:"ts"`
	Metadata         map[string]any `json:"metadata"`
	Seq              int64          `json:"seq"`
}

// TaskLogsRequest 是批量日志上报请求体。
type TaskLogsRequest struct {
	Entries []TaskLogEntryRequest `json:"entries" binding:"required,min=1,dive"`
}

// ToLogEntries 转换领域日志条目（tenant_id/agent_id 由服务端凭证填充）。
func ToLogEntries(requests []TaskLogEntryRequest, tenantID, agentID int64) []logentry.Entry {
	entries := make([]logentry.Entry, 0, len(requests))
	for _, item := range requests {
		entry := logentry.Entry{
			TaskType: item.TaskType, TaskID: item.TaskID, TaskName: item.TaskName,
			RunID: item.RunID, ExecutionBatchID: item.ExecutionBatchID, CaptureBatchID: item.CaptureBatchID,
			AgentID: agentID, WorkerID: item.WorkerID, WorkflowCode: item.WorkflowCode,
			WorkflowVersion: item.WorkflowVersion, Level: item.Level, Message: item.Message,
			ProcessName: item.ProcessName, Metadata: item.Metadata, TenantID: tenantID, Seq: item.Seq,
		}
		if item.TS != nil {
			entry.TS = *item.TS
		}
		entries = append(entries, entry)
	}
	return entries
}

// TaskLogResponse 是日志查询响应条目。
type TaskLogResponse struct {
	TaskType         string         `json:"task_type"`
	TaskID           int64          `json:"task_id"`
	TaskName         string         `json:"task_name,omitempty"`
	RunID            int64          `json:"run_id,omitempty"`
	ExecutionBatchID int64          `json:"execution_batch_id,omitempty"`
	CaptureBatchID   int64          `json:"capture_batch_id,omitempty"`
	AgentID          int64          `json:"agent_id,omitempty"`
	WorkerID         int            `json:"worker_id,omitempty"`
	WorkflowCode     string         `json:"workflow_code,omitempty"`
	Level            string         `json:"level"`
	Message          string         `json:"message"`
	ProcessName      string         `json:"process_name,omitempty"`
	TS               time.Time      `json:"ts"`
	Metadata         map[string]any `json:"metadata,omitempty"`
	DocID            string         `json:"doc_id"`
}

// NewTaskLogResponses 转换日志列表。
func NewTaskLogResponses(entries []logentry.Entry) []TaskLogResponse {
	result := make([]TaskLogResponse, 0, len(entries))
	for _, entry := range entries {
		result = append(result, TaskLogResponse{
			TaskType: entry.TaskType, TaskID: entry.TaskID, TaskName: entry.TaskName, RunID: entry.RunID,
			ExecutionBatchID: entry.ExecutionBatchID, CaptureBatchID: entry.CaptureBatchID,
			AgentID: entry.AgentID, WorkerID: entry.WorkerID, WorkflowCode: entry.WorkflowCode,
			Level: entry.Level, Message: entry.Message, ProcessName: entry.ProcessName,
			TS: entry.TS, Metadata: entry.Metadata, DocID: entry.DocID(),
		})
	}
	return result
}
