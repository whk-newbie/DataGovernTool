// Package task 实现任务与运行的领域规则（14 §4.4/§4.5、18 §三~§六）。
//
// 本包为纯函数：租约回收决策、is_final 判定、capture 去重键派生、outbox 退避，
// 全部可用表驱动测试穷举边界，避免把状态机语义散落到 SQL 与 handler 中。
package task

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// 结果判定（18 §4.2 is_final 规则）。
const (
	OutcomeSucceeded = "succeeded"
	OutcomeFailed    = "failed"
	OutcomeSkipped   = "skipped"
)

// LeaseDecision 是租约回收决策（18 §3.1）。
type LeaseDecision string

const (
	// LeaseRequeue：未达 attempt 上限，置回 pending 供重领。
	LeaseRequeue LeaseDecision = "requeue"
	// LeaseExhaust：达到 attempt 上限，置 failed 并记录终态原因。
	LeaseExhaust LeaseDecision = "attempt_exhausted"
)

// DecideExpiredLease 依据 attempt 规划决定回收动作（18 §3.1 规则 1/2）。
//
// attemptCount 为任务已消耗的尝试次数（claim 时已自增），maxAttempts 为上限。
func DecideExpiredLease(attemptCount, maxAttempts int) LeaseDecision {
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	if attemptCount >= maxAttempts {
		return LeaseExhaust
	}
	return LeaseRequeue
}

// IsFinalOutcome 判定本次结果是否终态（18 §4.2 唯一权威规则）。
//
//   - succeeded/skipped → 终态；
//   - failed → 仅当 attempt_no 达到 max_attempts 时为终态，否则回 pending 走下一 attempt。
func IsFinalOutcome(outcome string, attemptNo, maxAttempts int) bool {
	switch outcome {
	case OutcomeSucceeded, OutcomeSkipped:
		return true
	case OutcomeFailed:
		if maxAttempts <= 0 {
			maxAttempts = 1
		}
		return attemptNo >= maxAttempts
	default:
		return false
	}
}

// IsValidOutcome 校验结果枚举（14 §4.5：succeeded | failed；skipped 为服务端内部态）。
func IsValidOutcome(outcome string) bool {
	switch outcome {
	case OutcomeSucceeded, OutcomeFailed, OutcomeSkipped:
		return true
	default:
		return false
	}
}

// NextRunStatusAfterResult 依据是否还有未完成任务推导 run 状态（18 §3.2 收尾检查）。
//
// remaining = pending + leased 的任务数；failedCount 为已终态失败数。
func NextRunStatusAfterResult(remaining, failedCount int) string {
	if remaining > 0 {
		return "running"
	}
	if failedCount > 0 {
		return "failed"
	}
	return "completed"
}

// DeriveCaptureKeys 派生 capture_* 的去重键（18 §5.1/§5.2，防 NULL 逃逸）。
//
// 返回值 guaranteed 非空；两者仍为空时报错，调用方必须拒绝写入
// （绝不落 NULL 去重键，否则 ON CONFLICT 去重失效导致重复采集）。
func DeriveCaptureKeys(requestSourceSystem, requestRecordID, runSourceSystem string, payload map[string]any, sourceRowNumber *int) (sourceSystem, recordID string, err error) {
	sourceSystem = firstNonEmpty(requestSourceSystem, runSourceSystem)
	recordID = strings.TrimSpace(requestRecordID)
	if recordID == "" {
		recordID = deriveRecordIDFromPayload(payload, sourceRowNumber)
	}
	if sourceSystem == "" {
		return "", "", fmt.Errorf("无法派生 source_system：请求未提供且 run/批次未配置")
	}
	if recordID == "" {
		return "", "", fmt.Errorf("无法派生 source_record_id：请求未提供且 payload/行号无业务键")
	}
	return sourceSystem, recordID, nil
}

// recordKeyCandidates 是 payload 中可作为业务主键的字段名（按优先级）。
//
// 说明：业务键由数据契约定义（02 §4.3 的 is_natural_key），M3 先覆盖常见命名，
// 后续接入契约时按 is_natural_key 动态生成（P1-8）。
var recordKeyCandidates = []string{
	"source_record_id", "record_id", "id_card", "person_id", "patient_id",
	"exam_no", "business_key", "id",
}

// deriveRecordIDFromPayload 从 payload 提取业务键，缺失时回退到来源行号。
func deriveRecordIDFromPayload(payload map[string]any, sourceRowNumber *int) string {
	for _, key := range recordKeyCandidates {
		if value, ok := payload[key]; ok {
			text := strings.TrimSpace(fmt.Sprintf("%v", value))
			if text != "" && text != "<nil>" {
				return text
			}
		}
	}
	if sourceRowNumber != nil {
		return fmt.Sprintf("row-%d", *sourceRowNumber)
	}
	return ""
}

// BackoffForRetry 计算 outbox 重试退避时长（18 §6.2：指数退避，上限 5 分钟）。
func BackoffForRetry(retryCount int) time.Duration {
	if retryCount < 0 {
		retryCount = 0
	}
	const maxBackoff = 5 * time.Minute
	seconds := math.Pow(2, float64(retryCount))
	if seconds > maxBackoff.Seconds() {
		return maxBackoff
	}
	return time.Duration(seconds) * time.Second
}

// ShouldDeadLetter 判断是否应转入死信（超过最大重试次数）。
func ShouldDeadLetter(retryCount, maxRetries int) bool {
	if maxRetries <= 0 {
		maxRetries = 10
	}
	return retryCount >= maxRetries
}

// outbox 事件类型（18 §6.2，与 01 §3.12 event_type 枚举一致）。
const (
	EventRunStart   = "run.start"
	EventRunCancel  = "run.cancel"
	EventTaskDone   = "task.completed"
	EventAgentDrain = "agent.drain"
)

// RunStartMessage 是 run.start 命令的载荷（14 §4.2 唯一 JSON Schema）。
//
// 字段命名与文档逐字一致；`command`/`message_id` 由发送方填充，
// 幂等消费依赖 message_id 与 run_id。
type RunStartMessage struct {
	Command               string               `json:"command"`
	MessageID             string               `json:"message_id"`
	RunID                 int64                `json:"run_id"`
	ExecutionBatchID      int64                `json:"execution_batch_id"`
	CaptureBatchID        int64                `json:"capture_batch_id"`
	TenantID              int64                `json:"tenant_id"`
	AgentID               int64                `json:"agent_id"`
	WorkflowCode          string               `json:"workflow_code"`
	WorkflowVersion       string               `json:"workflow_version"`
	AgentExecutionConfig  AgentExecutionConfig `json:"agent_execution_config"`
	WorkflowRuntimeConfig map[string]any       `json:"workflow_runtime_config,omitempty"`
	IssuedAt              time.Time            `json:"issued_at"`
}

// AgentExecutionConfig 是统一执行配置（14 §4.1 R-4：不再按 engine 拆分）。
type AgentExecutionConfig struct {
	ProcessCount       int `json:"process_count"`
	TaskTimeoutSeconds int `json:"task_timeout_seconds"`
	MaxRetries         int `json:"max_retries"`
}

// ValidateRunStart 校验 run.start 载荷完整性（发送前自检，避免投递半成品命令）。
func (m RunStartMessage) ValidateRunStart() error {
	var problems []string
	if m.Command != "run.start" {
		problems = append(problems, "command 必须为 run.start")
	}
	if m.MessageID == "" {
		problems = append(problems, "message_id 不能为空")
	}
	if m.RunID <= 0 {
		problems = append(problems, "run_id 必须为正整数")
	}
	if m.AgentID <= 0 {
		problems = append(problems, "agent_id 必须为正整数")
	}
	if m.TenantID <= 0 {
		problems = append(problems, "tenant_id 必须为正整数")
	}
	if m.WorkflowCode == "" || m.WorkflowVersion == "" {
		problems = append(problems, "workflow_code/workflow_version 不能为空")
	}
	if m.AgentExecutionConfig.ProcessCount < 1 {
		problems = append(problems, "agent_execution_config.process_count 至少为 1")
	}
	if m.AgentExecutionConfig.TaskTimeoutSeconds < 30 {
		problems = append(problems, "agent_execution_config.task_timeout_seconds 至少为 30")
	}
	if len(problems) > 0 {
		return fmt.Errorf("run.start 载荷非法: %s", strings.Join(problems, "; "))
	}
	return nil
}

// RoutingKey 返回该命令的路由键（14 §4.2：agent.{agent_name}）。
func RoutingKey(agentName string) string { return "agent." + agentName }

// firstNonEmpty 返回首个非空字符串。
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
