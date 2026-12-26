package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
)

// AgentRepository 访问 Agent 机器身份与心跳统计（01 §3.11、16 §3.1、14 §4.8）。
type AgentRepository struct{}

// NewAgentRepository 构造仓储。
func NewAgentRepository() *AgentRepository { return &AgentRepository{} }

// agentColumns 是 agents 的统一查询列（避免各处列漂移）。
const agentColumns = `
	id, tenant_id, agent_name, COALESCE(display_name, ''), status, COALESCE(image_version, ''),
	auth_type, COALESCE(api_key_hash, ''), COALESCE(api_key_prefix, ''), api_key_expires_at,
	COALESCE(cert_fingerprint, ''), COALESCE(cert_serial, ''), cert_not_after,
	current_run_id, COALESCE(current_workflow_code, ''),
	COALESCE(current_process_count, 0), last_heartbeat_at,
	COALESCE(total_runs_executed, 0), COALESCE(total_tasks_executed, 0),
	revoked_at, COALESCE(revoked_by, ''), COALESCE(revoke_reason, ''), registered_at, updated_at`

// FindAgentByName 按 (tenant, agent_name) 查找。
func (r *AgentRepository) FindAgentByName(ctx context.Context, tx pgx.Tx, tenantID int64, agentName string) (*entity.Agent, error) {
	return scanAgent(tx.QueryRow(ctx, `SELECT `+agentColumns+` FROM agents WHERE tenant_id = $1 AND agent_name = $2`, tenantID, agentName))
}

// FindAgentByID 按主键查找。
func (r *AgentRepository) FindAgentByID(ctx context.Context, tx pgx.Tx, agentID int64) (*entity.Agent, error) {
	return scanAgent(tx.QueryRow(ctx, `SELECT `+agentColumns+` FROM agents WHERE id = $1`, agentID))
}

// FindAgentByCertFingerprint 按客户端证书指纹查找 Agent（16 §4.1 mTLS 身份解析）。
//
// 指纹要求已归一化（小写、无冒号）：调用方（service）负责归一化，避免同一证书
// 因大小写/冒号写法差异而查不到（实测 openssl 输出默认带冒号且大写）。
func (r *AgentRepository) FindAgentByCertFingerprint(ctx context.Context, tx pgx.Tx, fingerprint string) (*entity.Agent, error) {
	row := tx.QueryRow(ctx, `SELECT `+agentColumns+` FROM agents WHERE LOWER(COALESCE(cert_fingerprint, '')) = $1`,
		fingerprint)
	return scanAgent(row)
}

// RegisterAgentCert 登记/更新 Agent 的客户端证书（注册或轮换时调用）。
func (r *AgentRepository) RegisterAgentCert(ctx context.Context, tx pgx.Tx, agentID int64, fingerprint, serial string,
	notAfter *time.Time) (*entity.Agent, error) {
	// 绑定证书即把 auth_type 记为 mtls：平台侧据此展示"该 Agent 用证书认证"，
	// 也便于运维排查"为什么 token 认证被拒"（mTLS 环境下 token 回退默认关闭）。
	const query = `
		UPDATE agents
		SET cert_fingerprint = NULLIF($2, ''), cert_serial = NULLIF($3, ''), cert_not_after = $4,
		    auth_type = CASE WHEN NULLIF($2, '') IS NULL THEN auth_type ELSE 'mtls' END,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING ` + agentColumns
	return scanAgent(tx.QueryRow(ctx, query, agentID, fingerprint, serial, notAfter))
}

// FindAgentsByAPIKeyPrefix 按 API Key 前缀查找候选 Agent（再做 bcrypt 比对）。
//
// 前缀设计避免对全表做哈希比对（16 §3.1：agentak_ + 8 位随机）。
func (r *AgentRepository) FindAgentsByAPIKeyPrefix(ctx context.Context, tx pgx.Tx, prefix string) ([]entity.Agent, error) {
	rows, err := tx.Query(ctx, `SELECT `+agentColumns+` FROM agents WHERE api_key_prefix = $1`, prefix)
	if err != nil {
		return nil, fmt.Errorf("查询 Agent 凭证失败: %w", err)
	}
	defer rows.Close()

	agents := make([]entity.Agent, 0, 2)
	for rows.Next() {
		agent, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		agents = append(agents, *agent)
	}
	return agents, rows.Err()
}

// UpsertAgent 注册/更新 Agent（注册流程写入凭证材料）。
func (r *AgentRepository) UpsertAgent(ctx context.Context, tx pgx.Tx, agent entity.Agent) (*entity.Agent, error) {
	const query = `
		INSERT INTO agents (
			tenant_id, agent_name, display_name, status, image_version,
			auth_type, api_key_hash, api_key_prefix, api_key_expires_at, api_key_issued_at, created_by
		) VALUES ($1, $2, NULLIF($3, ''), $4, NULLIF($5, ''), $6, NULLIF($7, ''), NULLIF($8, ''), $9, NOW(), NULLIF($10, ''))
		ON CONFLICT (tenant_id, agent_name) DO UPDATE
		SET display_name = COALESCE(NULLIF(EXCLUDED.display_name, ''), agents.display_name),
		    image_version = COALESCE(NULLIF(EXCLUDED.image_version, ''), agents.image_version),
		    auth_type = EXCLUDED.auth_type,
		    api_key_hash = COALESCE(NULLIF(EXCLUDED.api_key_hash, ''), agents.api_key_hash),
		    api_key_prefix = COALESCE(NULLIF(EXCLUDED.api_key_prefix, ''), agents.api_key_prefix),
		    api_key_expires_at = COALESCE(EXCLUDED.api_key_expires_at, agents.api_key_expires_at),
		    api_key_issued_at = NOW(),
		    status = 'idle',
		    revoked_at = NULL,
		    revoked_by = NULL,
		    revoke_reason = NULL,
		    updated_at = NOW()
		RETURNING ` + agentColumns
	return scanAgent(tx.QueryRow(ctx, query,
		agent.TenantID, agent.AgentName, agent.DisplayName, entity.AgentIdle, agent.ImageVersion,
		agent.AuthType, agent.APIKeyHash, agent.APIKeyPrefix, agent.APIKeyExpiresAt, agent.CreatedBy))
}

// UpsertAgentMTLS 注册/更新 mTLS Agent：写入客户端证书绑定（指纹/序列号/过期时间）。
//
// 与 token 注册的区别（16 §3.1/§4.1）：
//   - auth_type 记为 mtls，并持久化 cert_fingerprint/cert_serial/cert_not_after；
//   - **清空 API Key 材料**：一个 Agent 不同时持有 token 与证书身份，避免 mTLS 模式下
//     token 回退把旧 Key 当后门（token 与证书私钥不混用）；
//   - 与 token 注册一致：重新注册会清除吊销标记并置为 idle。
func (r *AgentRepository) UpsertAgentMTLS(ctx context.Context, tx pgx.Tx, agent entity.Agent,
	fingerprint, serial string, notAfter time.Time) (*entity.Agent, error) {
	const query = `
		INSERT INTO agents (
			tenant_id, agent_name, display_name, status, image_version,
			auth_type, cert_fingerprint, cert_serial, cert_not_after, created_by
		) VALUES ($1, $2, NULLIF($3, ''), $4, NULLIF($5, ''), $6, $7, $8, $9, NULLIF($10, ''))
		ON CONFLICT (tenant_id, agent_name) DO UPDATE
		SET display_name = COALESCE(NULLIF(EXCLUDED.display_name, ''), agents.display_name),
		    image_version = COALESCE(NULLIF(EXCLUDED.image_version, ''), agents.image_version),
		    auth_type = EXCLUDED.auth_type,
		    cert_fingerprint = EXCLUDED.cert_fingerprint,
		    cert_serial = EXCLUDED.cert_serial,
		    cert_not_after = EXCLUDED.cert_not_after,
		    api_key_hash = NULL,
		    api_key_prefix = NULL,
		    api_key_expires_at = NULL,
		    api_key_issued_at = NULL,
		    status = 'idle',
		    revoked_at = NULL,
		    revoked_by = NULL,
		    revoke_reason = NULL,
		    updated_at = NOW()
		RETURNING ` + agentColumns
	return scanAgent(tx.QueryRow(ctx, query,
		agent.TenantID, agent.AgentName, agent.DisplayName, entity.AgentIdle, agent.ImageVersion,
		entity.AgentAuthMTLS, fingerprint, serial, notAfter, agent.CreatedBy))
}

// UpdateAgentHeartbeat 更新心跳与运行期状态（14 §4.6）。
func (r *AgentRepository) UpdateAgentHeartbeat(ctx context.Context, tx pgx.Tx, agentID, tenantID int64, status string, currentRunID *int64, workflowCode string, processCount int, heartbeatData []byte) error {
	const query = `
		UPDATE agents
		SET status = $3,
		    current_run_id = $4,
		    current_workflow_code = NULLIF($5, ''),
		    current_process_count = $6,
		    last_heartbeat_at = NOW(),
		    last_heartbeat_data = COALESCE($7, last_heartbeat_data),
		    updated_at = NOW()
		WHERE id = $1 AND tenant_id = $2`
	if _, err := tx.Exec(ctx, query, agentID, tenantID, status, currentRunID, workflowCode, processCount, heartbeatData); err != nil {
		return fmt.Errorf("更新 Agent 心跳失败: %w", err)
	}
	return nil
}

// UpdateAgentResources 更新 Agent 资源列（09 §2.1；nil 表示本次未上报，保持不变）。
func (r *AgentRepository) UpdateAgentResources(
	ctx context.Context, tx pgx.Tx, agentID int64,
	cpuPercent *float64, memoryMB, memoryTotalMB *int64, diskPercent *float64, browserCount int,
) error {
	const query = `
		UPDATE agents
		SET cpu_usage_percent = COALESCE($2, cpu_usage_percent),
		    memory_usage_mb = COALESCE($3, memory_usage_mb),
		    memory_total_mb = COALESCE($4, memory_total_mb),
		    disk_usage_percent = COALESCE($5, disk_usage_percent),
		    browser_process_count = CASE WHEN $6 > 0 THEN $6 ELSE browser_process_count END,
		    updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, agentID, cpuPercent, memoryMB, memoryTotalMB, diskPercent, browserCount); err != nil {
		return fmt.Errorf("更新 Agent 资源列失败: %w", err)
	}
	return nil
}

// UpsertWorkerStats 写入 worker 级心跳统计（14 §4.8：按 (agent, run, worker) 唯一）。
func (r *AgentRepository) UpsertWorkerStats(ctx context.Context, tx pgx.Tx, stats entity.WorkerStat) error {
	const query = `
		INSERT INTO agent_worker_stats (
			agent_id, run_id, worker_id, status, cpu_percent, memory_mb, browser_process_count,
			tasks_executed, tasks_succeeded, tasks_failed, started_at, completed_at, reported_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, NOW())
		ON CONFLICT (agent_id, run_id, worker_id) DO UPDATE
		SET status = EXCLUDED.status,
		    cpu_percent = EXCLUDED.cpu_percent,
		    memory_mb = EXCLUDED.memory_mb,
		    browser_process_count = EXCLUDED.browser_process_count,
		    tasks_executed = EXCLUDED.tasks_executed,
		    tasks_succeeded = EXCLUDED.tasks_succeeded,
		    tasks_failed = EXCLUDED.tasks_failed,
		    completed_at = EXCLUDED.completed_at,
		    reported_at = NOW(),
		    updated_at = NOW()`
	if _, err := tx.Exec(ctx, query, stats.AgentID, stats.RunID, stats.WorkerID, stats.Status,
		stats.CPUPercent, stats.MemoryMB, stats.BrowserProcessCount,
		stats.TasksExecuted, stats.TasksSucceeded, stats.TasksFailed,
		stats.StartedAt, stats.CompletedAt); err != nil {
		return fmt.Errorf("写入 worker 统计失败: %w", err)
	}
	return nil
}

// MarkAgentRunning 把 Agent 置为 running 并绑定当前 run（14 §4.8 状态机）。
func (r *AgentRepository) MarkAgentRunning(ctx context.Context, tx pgx.Tx, agentID, runID int64, workflowCode string) error {
	const query = `
		UPDATE agents
		SET status = 'running', current_run_id = $2, current_workflow_code = NULLIF($3, ''),
		    run_started_at = COALESCE(run_started_at, NOW()), last_heartbeat_at = NOW(), updated_at = NOW()
		WHERE id = $1`
	if _, err := tx.Exec(ctx, query, agentID, runID, workflowCode); err != nil {
		return fmt.Errorf("置 Agent running 失败: %w", err)
	}
	return nil
}

// ReleaseAgentRun 结束 Agent 当前 run：回到 idle 并累计运行次数（14 §4.8）。
func (r *AgentRepository) ReleaseAgentRun(ctx context.Context, tx pgx.Tx, agentID int64) error {
	const query = `
		UPDATE agents
		SET status = 'idle', current_run_id = NULL, current_workflow_code = NULL,
		    current_process_count = 0, run_started_at = NULL,
		    total_runs_executed = COALESCE(total_runs_executed, 0) + 1,
		    updated_at = NOW()
		WHERE id = $1 AND status IN ('running', 'draining')`
	if _, err := tx.Exec(ctx, query, agentID); err != nil {
		return fmt.Errorf("释放 Agent run 失败: %w", err)
	}
	return nil
}

// RevokeAgent 吊销 Agent 凭证（16 §3.3：吊销后仅 heartbeat 可用）。
//
// 保留 api_key_hash：凭证解析需要先定位到 Agent 才能返回明确的 AGENT_AUTH_REVOKED，
// 否则会退化为“凭证无效”（无法区分吊销与伪造，16 §八 用例 5 要求可区分）。
func (r *AgentRepository) RevokeAgent(ctx context.Context, tx pgx.Tx, agentID, tenantID int64, reason, actor string) error {
	const query = `
		UPDATE agents
		SET revoked_at = NOW(), revoked_by = NULLIF($3, ''), revoke_reason = NULLIF($4, ''),
		    status = 'offline', updated_at = NOW()
		WHERE id = $1 AND tenant_id = $2 AND revoked_at IS NULL`
	tag, err := tx.Exec(ctx, query, agentID, tenantID, actor, reason)
	if err != nil {
		return fmt.Errorf("吊销 Agent 失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// RotateAgentCredential 轮换 Agent 凭证：写入新的 API Key 哈希/前缀/过期时间（16 §四 轮换）。
//
// 约束：已吊销（revoked_at 非空）的 Agent 不允许轮换——吊销是终态，需重新签发注册码注册。
// 说明：轮换**不**返回旧凭证明文（库里只有哈希），因此旧 Key 在本次更新后立即失效。
func (r *AgentRepository) RotateAgentCredential(ctx context.Context, tx pgx.Tx, agentID, tenantID int64,
	apiKeyHash, apiKeyPrefix string, expiresAt time.Time) error {
	const query = `
		UPDATE agents
		SET api_key_hash = $3, api_key_prefix = $4, api_key_expires_at = $5,
		    auth_type = 'token', revoked_at = NULL, revoked_by = NULL, revoke_reason = NULL,
		    updated_at = NOW()
		WHERE id = $1 AND tenant_id = $2 AND revoked_at IS NULL`
	tag, err := tx.Exec(ctx, query, agentID, tenantID, apiKeyHash, apiKeyPrefix, expiresAt)
	if err != nil {
		return fmt.Errorf("轮换 Agent 凭证失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListStaleAgents 返回心跳超时的在线 Agent（收敛巡检用，14 §4.8 / 09 §6）。
func (r *AgentRepository) ListStaleAgents(ctx context.Context, tx pgx.Tx, timeout time.Duration, limit int) ([]entity.Agent, error) {
	const query = `SELECT ` + agentColumns + `
		FROM agents
		WHERE status IN ('idle', 'running')
		  AND (last_heartbeat_at IS NULL OR last_heartbeat_at < NOW() - $1::interval)
		ORDER BY last_heartbeat_at NULLS FIRST
		LIMIT $2`
	rows, err := tx.Query(ctx, query, fmt.Sprintf("%d seconds", int(timeout.Seconds())), limit)
	if err != nil {
		return nil, fmt.Errorf("查询心跳超时 Agent 失败: %w", err)
	}
	defer rows.Close()

	agents := make([]entity.Agent, 0, limit)
	for rows.Next() {
		agent, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		agents = append(agents, *agent)
	}
	return agents, rows.Err()
}

// MarkAgentOffline 把心跳超时的 Agent 置为 offline（巡检动作，写收敛说明）。
func (r *AgentRepository) MarkAgentOffline(ctx context.Context, tx pgx.Tx, agentID int64) error {
	const query = `
		UPDATE agents
		SET status = 'offline', updated_at = NOW()
		WHERE id = $1 AND status IN ('idle', 'running')`
	if _, err := tx.Exec(ctx, query, agentID); err != nil {
		return fmt.Errorf("置 Agent offline 失败: %w", err)
	}
	return nil
}

// InsertEnrollmentToken 写入一次性注册码（仅存哈希）。
func (r *AgentRepository) InsertEnrollmentToken(ctx context.Context, tx pgx.Tx, token entity.EnrollmentToken) (*entity.EnrollmentToken, error) {
	const query = `
		INSERT INTO agent_enrollment_tokens (tenant_id, agent_name, auth_type, token_hash, token_prefix, expires_at, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''))
		RETURNING id, tenant_id, agent_name, auth_type, token_hash, token_prefix, status, expires_at, used_at, COALESCE(created_by, '')`
	var created entity.EnrollmentToken
	err := tx.QueryRow(ctx, query, token.TenantID, token.AgentName, token.AuthType,
		token.TokenHash, token.TokenPrefix, token.ExpiresAt, token.CreatedBy).
		Scan(&created.ID, &created.TenantID, &created.AgentName, &created.AuthType,
			&created.TokenHash, &created.TokenPrefix, &created.Status, &created.ExpiresAt, &created.UsedAt, &created.CreatedBy)
	if err != nil {
		return nil, fmt.Errorf("写入注册码失败: %w", err)
	}
	return &created, nil
}

// FindPendingEnrollmentByPrefix 按前缀查找待使用的注册码。
func (r *AgentRepository) FindPendingEnrollmentByPrefix(ctx context.Context, tx pgx.Tx, prefix string) (*entity.EnrollmentToken, error) {
	const query = `
		SELECT id, tenant_id, agent_name, auth_type, token_hash, token_prefix, status, expires_at, used_at, COALESCE(created_by, '')
		FROM agent_enrollment_tokens
		WHERE token_prefix = $1 AND status = 'pending'
		ORDER BY id DESC
		LIMIT 1`
	var token entity.EnrollmentToken
	err := tx.QueryRow(ctx, query, prefix).Scan(&token.ID, &token.TenantID, &token.AgentName, &token.AuthType,
		&token.TokenHash, &token.TokenPrefix, &token.Status, &token.ExpiresAt, &token.UsedAt, &token.CreatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("查询注册码失败: %w", err)
	}
	return &token, nil
}

// ConsumeEnrollmentToken 标记注册码已使用（单次）。
func (r *AgentRepository) ConsumeEnrollmentToken(ctx context.Context, tx pgx.Tx, tokenID, agentID int64) error {
	const query = `
		UPDATE agent_enrollment_tokens
		SET status = 'used', used_at = NOW(), used_by_agent_id = $2
		WHERE id = $1 AND status = 'pending'`
	tag, err := tx.Exec(ctx, query, tokenID, agentID)
	if err != nil {
		return fmt.Errorf("消费注册码失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return nil
}

// scanAgent 扫描 Agent 行（pgx.Row 与 pgx.Rows 共用）。
func scanAgent(row pgx.Row) (*entity.Agent, error) {
	var agent entity.Agent
	err := row.Scan(&agent.ID, &agent.TenantID, &agent.AgentName, &agent.DisplayName, &agent.Status,
		&agent.ImageVersion, &agent.AuthType, &agent.APIKeyHash, &agent.APIKeyPrefix, &agent.APIKeyExpiresAt,
		&agent.CertFingerprint, &agent.CertSerial, &agent.CertNotAfter,
		&agent.CurrentRunID, &agent.CurrentWorkflowCode, &agent.CurrentProcessCount,
		&agent.LastHeartbeatAt, &agent.TotalRunsExecuted, &agent.TotalTasksExecuted,
		&agent.RevokedAt, &agent.RevokedBy, &agent.RevokeReason, &agent.RegisteredAt, &agent.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("扫描 Agent 失败: %w", err)
	}
	return &agent, nil
}

// AgentSnapshotRow 是监控评估所需的 Agent 行（09 §二 agents 扩展列）。
type AgentSnapshotRow struct {
	AgentID             int64
	AgentName           string
	TenantID            int64
	Status              string
	LastHeartbeatAt     *time.Time
	CPUUsagePercent     float64
	MemoryUsageMB       int64
	MemoryTotalMB       int64
	DiskUsagePercent    float64
	BrowserProcessCount int
	CurrentRunID        *int64
	CurrentWorkflowCode string
	ImageVersion        string
}

// ListAgentSnapshotsForOverview 返回监控视图用的 Agent 快照，**优先展示最近有心跳的 Agent**。
//
// 排序语义：`last_heartbeat_at DESC NULLS LAST, id DESC`。
// 与巡检相反：监控页关心"当前谁在跑"，心跳最新的排前面；超过 limit 时被截断的是
// 最久无心跳的（通常已 offline）历史 Agent，而不是正在运行的 Agent
// （实测缺陷：按 id 升序 + limit 会导致活跃 Agent 被历史 Agent 挤出视图）。
func (r *AgentRepository) ListAgentSnapshotsForOverview(ctx context.Context, tx pgx.Tx, tenantID int64, limit int) ([]AgentSnapshotRow, error) {
	const query = `
		SELECT id, agent_name, tenant_id, status, last_heartbeat_at,
		       COALESCE(cpu_usage_percent, 0), COALESCE(memory_usage_mb, 0), COALESCE(memory_total_mb, 0),
		       COALESCE(disk_usage_percent, 0), COALESCE(browser_process_count, 0),
		       current_run_id, COALESCE(current_workflow_code, ''), COALESCE(image_version, '')
		FROM agents
		WHERE ($1 = 0 OR tenant_id = $1)
		ORDER BY last_heartbeat_at DESC NULLS LAST, id DESC
		LIMIT $2`
	return r.scanAgentSnapshots(ctx, tx, query, tenantID, limit)
}

// ListAgentSnapshotsForSweep 返回巡检用的 Agent 快照，**优先覆盖需要状态迁移的对象**。
//
// 排序语义（修复实测缺陷）：`(status = 'offline')` 升序 → 未离线的排在前面；
// 其次按 `last_heartbeat_at NULLS FIRST`（越久没心跳越先评估）；最后按 id 稳定排序。
//
// 为什么不能只 `ORDER BY id LIMIT n`：Agent 数量超过 limit 时（实测环境 538 个 Agent、
// 其中 504 个已 offline），按 id 排序的窗口会被历史离线 Agent 占满，**新注册/活跃 Agent
// 永远进不了巡检窗口**——心跳超时不会被置位，监控形同失效。
func (r *AgentRepository) ListAgentSnapshotsForSweep(ctx context.Context, tx pgx.Tx, tenantID int64, limit int) ([]AgentSnapshotRow, error) {
	const query = `
		SELECT id, agent_name, tenant_id, status, last_heartbeat_at,
		       COALESCE(cpu_usage_percent, 0), COALESCE(memory_usage_mb, 0), COALESCE(memory_total_mb, 0),
		       COALESCE(disk_usage_percent, 0), COALESCE(browser_process_count, 0),
		       current_run_id, COALESCE(current_workflow_code, ''), COALESCE(image_version, '')
		FROM agents
		WHERE ($1 = 0 OR tenant_id = $1)
		ORDER BY (status = 'offline'), last_heartbeat_at ASC NULLS FIRST, id
		LIMIT $2`
	return r.scanAgentSnapshots(ctx, tx, query, tenantID, limit)
}

// ListAgentSnapshots 返回租户下全部 Agent 的监控快照（tenantID <= 0 表示全部，供巡检）。
func (r *AgentRepository) ListAgentSnapshots(ctx context.Context, tx pgx.Tx, tenantID int64, limit int) ([]AgentSnapshotRow, error) {
	const query = `
		SELECT id, agent_name, tenant_id, status, last_heartbeat_at,
		       COALESCE(cpu_usage_percent, 0), COALESCE(memory_usage_mb, 0), COALESCE(memory_total_mb, 0),
		       COALESCE(disk_usage_percent, 0), COALESCE(browser_process_count, 0),
		       current_run_id, COALESCE(current_workflow_code, ''), COALESCE(image_version, '')
		FROM agents
		WHERE ($1 = 0 OR tenant_id = $1)
		ORDER BY id
		LIMIT $2`
	return r.scanAgentSnapshots(ctx, tx, query, tenantID, limit)
}

// scanAgentSnapshots 执行快照查询并扫描（两处查询共用，避免列与扫描顺序漂移）。
func (r *AgentRepository) scanAgentSnapshots(ctx context.Context, tx pgx.Tx, query string,
	tenantID int64, limit int) ([]AgentSnapshotRow, error) {
	rows, err := tx.Query(ctx, query, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("查询 Agent 监控快照失败: %w", err)
	}
	defer rows.Close()

	snapshots := make([]AgentSnapshotRow, 0, 16)
	for rows.Next() {
		var row AgentSnapshotRow
		if err := rows.Scan(&row.AgentID, &row.AgentName, &row.TenantID, &row.Status, &row.LastHeartbeatAt,
			&row.CPUUsagePercent, &row.MemoryUsageMB, &row.MemoryTotalMB, &row.DiskUsagePercent,
			&row.BrowserProcessCount, &row.CurrentRunID, &row.CurrentWorkflowCode, &row.ImageVersion); err != nil {
			return nil, fmt.Errorf("扫描 Agent 监控快照失败: %w", err)
		}
		snapshots = append(snapshots, row)
	}
	return snapshots, rows.Err()
}

// UpsertAgentMetrics 按分钟幂等写入资源指标（09 §2.3 分钟级唯一 + 15 §3.3）。
func (r *AgentRepository) UpsertAgentMetrics(ctx context.Context, tx pgx.Tx, agentID int64, metricTime time.Time, cpuPercent float64, memoryMB int64, workerCount int) error {
	const query = `
		INSERT INTO agent_metrics_history (agent_id, cpu_usage_percent, memory_usage_mb, worker_count, metric_time)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (agent_id, metric_time) DO UPDATE
		SET cpu_usage_percent = EXCLUDED.cpu_usage_percent,
		    memory_usage_mb = EXCLUDED.memory_usage_mb,
		    worker_count = EXCLUDED.worker_count`
	if _, err := tx.Exec(ctx, query, agentID, cpuPercent, memoryMB, workerCount, metricTime); err != nil {
		return fmt.Errorf("写入 Agent 指标历史失败: %w", err)
	}
	return nil
}

// AgentMetricPoint 是指标历史读取点。
type AgentMetricPoint struct {
	MetricTime      time.Time
	CPUUsagePercent float64
	MemoryUsageMB   int64
	WorkerCount     int
}

// ListAgentMetrics 读取指定时间窗内的指标历史（升序，供绘图）。
func (r *AgentRepository) ListAgentMetrics(ctx context.Context, tx pgx.Tx, agentID int64, from, to time.Time) ([]AgentMetricPoint, error) {
	const query = `
		SELECT metric_time, COALESCE(cpu_usage_percent, 0), COALESCE(memory_usage_mb, 0), COALESCE(worker_count, 0)
		FROM agent_metrics_history
		WHERE agent_id = $1 AND metric_time >= $2 AND metric_time <= $3
		ORDER BY metric_time`
	rows, err := tx.Query(ctx, query, agentID, from, to)
	if err != nil {
		return nil, fmt.Errorf("查询 Agent 指标历史失败: %w", err)
	}
	defer rows.Close()

	points := make([]AgentMetricPoint, 0, 64)
	for rows.Next() {
		var point AgentMetricPoint
		if err := rows.Scan(&point.MetricTime, &point.CPUUsagePercent, &point.MemoryUsageMB, &point.WorkerCount); err != nil {
			return nil, fmt.Errorf("扫描 Agent 指标历史失败: %w", err)
		}
		points = append(points, point)
	}
	return points, rows.Err()
}

// MarkAgentOfflineWithReason 心跳超时置 offline（09 §6.1；幂等）。
func (r *AgentRepository) MarkAgentOfflineWithReason(ctx context.Context, tx pgx.Tx, agentID int64) error {
	const query = `
		UPDATE agents
		SET status = 'offline', updated_at = NOW()
		WHERE id = $1 AND status IN ('idle', 'running', 'draining')`
	if _, err := tx.Exec(ctx, query, agentID); err != nil {
		return fmt.Errorf("置 Agent offline 失败: %w", err)
	}
	return nil
}
