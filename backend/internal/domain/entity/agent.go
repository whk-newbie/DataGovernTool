// Package entity 的 Agent 机器身份与任务运行实体（01 §3.9~§3.12、14 §4.8、16 §三）。
package entity

import "time"

// Agent 状态枚举（14 §4.8 单一权威源）。
const (
	AgentIdle     = "idle"
	AgentRunning  = "running"
	AgentDraining = "draining"
	AgentOffline  = "offline"
	AgentError    = "error"
)

// 任务队列状态（01 §3.9 task_queue.status）。
const (
	TaskPending   = "pending"
	TaskLeased    = "leased"
	TaskRunning   = "running"
	TaskSucceeded = "succeeded"
	TaskFailed    = "failed"
	TaskCancelled = "cancelled"
)

// 任务结果枚举（01 §3.10 task_results.outcome）。
const (
	OutcomeSucceeded = "succeeded"
	OutcomeFailed    = "failed"
	OutcomeSkipped   = "skipped"
)

// run 生命周期状态（18 §6.1）。
const (
	RunPending   = "pending"
	RunAccepted  = "accepted"
	RunRunning   = "running"
	RunCompleted = "completed"
	RunFailed    = "failed"
	RunRejected  = "rejected"
	// RunCancelled 为运维取消后的终态（18 §6.1；由取消命令收敛得到）。
	RunCancelled = "cancelled"
)

// 批次状态（01 §3.6/§3.7、18 §3.2）。
const (
	BatchPending          = "pending"
	BatchInProgress       = "in_progress"
	BatchCaptureCompleted = "capture_completed"
	BatchFailed           = "failed"
)

// 机器面凭证类型（16 §3.1）。
const (
	AgentAuthToken = "token"
	AgentAuthMTLS  = "mtls"
)

// Agent 是 Agent 注册信息与运行期状态（01 §3.11 + 000011 凭证扩展）。
type Agent struct {
	ID           int64
	TenantID     int64
	AgentName    string
	DisplayName  string
	Status       string
	ImageVersion string

	AuthType        string
	APIKeyHash      string
	APIKeyPrefix    string
	APIKeyExpiresAt *time.Time

	// 客户端证书绑定（16 §三/§4.1：mTLS 主方案）。
	// Fingerprint 为 SHA-256 十六进制小写（去冒号），Serial 记录证书序列号便于吊销追溯。
	CertFingerprint string
	CertSerial      string
	CertNotAfter    *time.Time

	CurrentRunID        *int64
	CurrentWorkflowCode string
	CurrentProcessCount int

	LastHeartbeatAt    *time.Time
	TotalRunsExecuted  int
	TotalTasksExecuted int

	RevokedAt    *time.Time
	RevokedBy    string
	RevokeReason string
	CreatedBy    string

	RegisteredAt time.Time
	UpdatedAt    time.Time
}

// IsRevoked 判断凭证是否已吊销（吊销后仅允许 heartbeat，16 §3.3）。
func (a Agent) IsRevoked() bool { return a.RevokedAt != nil }

// CanDispatch 判断是否可接收新 run（idle 且未吊销）。
func (a Agent) CanDispatch() bool { return !a.IsRevoked() && a.Status == AgentIdle }

// IsAPIKeyExpired 判断 per-agent token 是否过期。
func (a Agent) IsAPIKeyExpired(now time.Time) bool {
	return a.APIKeyExpiresAt != nil && now.After(*a.APIKeyExpiresAt)
}

// EnrollmentToken 是一次性 Agent 注册码（16 §3.1）。
type EnrollmentToken struct {
	ID          int64
	TenantID    int64
	AgentName   string
	AuthType    string
	TokenHash   string
	TokenPrefix string
	Status      string
	ExpiresAt   time.Time
	UsedAt      *time.Time
	CreatedBy   string
}

// WorkerStat 是 worker 级心跳统计（14 §4.8 agent_worker_stats）。
type WorkerStat struct {
	AgentID             int64
	RunID               int64
	WorkerID            int
	Status              string
	CPUPercent          *float64
	MemoryMB            *int64
	BrowserProcessCount int
	TasksExecuted       int
	TasksSucceeded      int
	TasksFailed         int
	StartedAt           *time.Time
	CompletedAt         *time.Time
}

// TaskRun 是任务运行（01 §3.7 task_runs + 000011 扩展列）。
type TaskRun struct {
	ID               int64
	TenantID         int64
	ExecutionBatchID int64
	AgentID          int64
	RunNo            string
	Status           string
	SourceSystem     string
	ErrorMessage     string
	CompletedCount   int
	FailedCount      int
	AcceptedAt       *time.Time
	StartedAt        *time.Time
	CompletedAt      *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// IsTerminal 判断 run 是否终态。
// IsTerminal 判断 run 是否已终态（终态后不得再领取任务，18 §6.1）。
//
// 说明：cancelled 也视为终态——取消命令一经收敛，该 run 不应再被 Agent 领取。
func (r TaskRun) IsTerminal() bool {
	return r.Status == RunCompleted || r.Status == RunFailed || r.Status == RunCancelled
}

// TaskQueueItem 是任务队列条目（01 §3.9）。
type TaskQueueItem struct {
	ID              int64
	TenantID        int64
	CaptureBatchID  int64
	WorkflowCode    string
	WorkflowVersion string
	TaskRunID       *int64
	Payload         map[string]any
	TaskName        string
	Status          string
	Priority        int
	AttemptCount    int
	MaxAttempts     int
	SourceRowNumber *int
	LeaseToken      *string
	LeaseAgentID    *int64
	LeaseExpiresAt  *time.Time
	ErrorMessage    string
}

// TaskResult 是任务结果（01 §3.10 task_results）。
type TaskResult struct {
	ID                 int64
	TenantID           int64
	OrgUnitID          *int64
	CaptureBatchID     int64
	QueueItemID        int64
	RunID              *int64
	AgentID            *int64
	AttemptNo          int
	IsFinal            bool
	Outcome            string
	ExecutionDetail    any
	ErrorCode          string
	ErrorMessage       string
	ArtifactIDs        []int64
	CapturedRecordRefs any
	StartedAt          *time.Time
	FinishedAt         *time.Time
}

// OutboxEvent 是事务发件箱事件（01 §3.12、18 §6.2）。
type OutboxEvent struct {
	ID            int64
	AggregateType string
	AggregateID   int64
	EventType     string
	Payload       map[string]any
	Status        string
	RetryCount    int
	LastError     string
	PublishedAt   *time.Time
	NextRetryAt   *time.Time
	CreatedAt     time.Time
}

// outbox 事件类型（18 §6.2）。
const (
	EventRunStart   = "run.start"
	EventRunCancel  = "run.cancel"
	EventAgentDrain = "agent.drain"
)
