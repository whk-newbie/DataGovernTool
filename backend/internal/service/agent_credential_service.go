// Package service 的 Agent 运行时目标凭证取用服务（20 §七、25 §3.6；task-12）。
//
// 定位：把凭证管理里登记的 secret 引用，按 Agent 当前 run 的上下文解析成明文下发，
// 并为每一次成功取用同步写入 credential.use 审计。与 16 号机器身份的边界不变：
// Agent 证书/token 是「Agent↔Backend」身份（AgentAuthService），本服务下发的是
// 「Agent/平台↔目标系统」凭证（target_credentials）；两者独立存储、独立审计。
//
// 安全红线（缺一不可）：
//   - 开关 auth.agent.allow_credential_acquisition 默认 false；关闭时直接 503，不校验/不解析；
//   - 身份/租户只取已认证 Agent（ctx），忽略请求体自报 agent_id/tenant_id；
//   - run 必须属于当前 Agent、同租户、非终态；凭证必须属于当前租户且 status=active；
//   - 使用 main 统一构造的 secret.Resolver（env:/file:///vault://），且强制 AllowLiteral=false；
//   - 任一凭证不可解析则整单失败、不返回部分值；
//   - 明文 value 只出现在本次 HTTP 响应里：绝不写入日志、错误消息、审计或数据库；
//   - 审计同步写入（AuditService.Record），每成功取用一个凭证一条；审计失败 fail-closed，
//     不返回任何 value。
package service

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/secret"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// agentCredentialRepository 是取用服务依赖的最小凭证仓储接口（按名称精确查找当前租户凭证）。
type agentCredentialRepository interface {
	FindByName(ctx context.Context, tx pgx.Tx, tenantID int64, name string) (*repository.Credential, error)
}

// agentRunRepository 是取用服务依赖的最小 run 查询接口（校验 run 归属/租户/非终态）。
type agentRunRepository interface {
	FindRun(ctx context.Context, tx pgx.Tx, runID int64) (*entity.TaskRun, error)
}

// credentialUseAuditor 是同步审计写入接口（生产由 *AuditService 实现；单测可注入假实现）。
//
// 与凭证管理使用的异步审计（RecordAsync）不同：取用审计必须同步落库后才下发凭证值，
// 审计失败即 fail-closed。
type credentialUseAuditor interface {
	Record(ctx context.Context, entry repository.AuditEntry) error
}

// AgentCredentialAcquireInput 是目标凭证取用入参。
//
// Agent 为已认证的机器身份（来自 ctx）；请求体自报的 agent_id/tenant_id 不进入本结构。
type AgentCredentialAcquireInput struct {
	Agent        *entity.Agent
	RunID        int64
	WorkflowCode string
	Purpose      string
	Names        []string
	RequestIP    string
	UserAgent    string
	TraceID      string
}

// AgentCredentialValue 是单个成功取用的凭证（Value 为解析后的明文，只允许返回给调用方写入响应）。
type AgentCredentialValue struct {
	Name         string
	CredentialID int64
	TargetSystem string
	Version      int
	Value        string
}

// AgentCredentialService 提供 Agent 运行时的目标凭证取用与 credential.use 审计。
type AgentCredentialService struct {
	pool     *pgxpool.Pool
	creds    agentCredentialRepository
	runs     agentRunRepository
	audit    credentialUseAuditor
	log      *slog.Logger
	resolver secret.Resolver
	enabled  bool
	runTx    credentialTxRunner
}

// NewAgentCredentialService 构造目标凭证取用服务。
//
// enabled 来自 auth.agent.allow_credential_acquisition（默认 false）；关闭时端点返回 503，
// 不会查询 run/凭证，也不会调用 Resolver。resolver 由 main 统一构造（与 JWT/凭证管理共享
// Vault 配置），这里强制 AllowLiteral=false。
//
// audit 可为 nil（例如 JWT 密钥不可用导致审计栈未装配）：此时取用一律 fail-closed（不返回 value）。
func NewAgentCredentialService(pool *pgxpool.Pool, credRepo *repository.CredentialRepository,
	taskRepo *repository.TaskRepository, audit *AuditService, log *slog.Logger,
	resolver secret.Resolver, enabled bool) *AgentCredentialService {
	svc := &AgentCredentialService{
		pool: pool, log: log, enabled: enabled,
	}
	if credRepo != nil {
		svc.creds = credRepo
	}
	if taskRepo != nil {
		svc.runs = taskRepo
	}
	if audit != nil {
		svc.audit = audit
	}
	// 拒绝字面量：凭证引用永远不允许是明文（即使 debug 模式）。
	resolver.AllowLiteral = false
	svc.resolver = resolver
	svc.runTx = func(ctx context.Context, scope database.Scope, fn func(tx pgx.Tx) error) error {
		return database.WithTx(ctx, pool, scope, fn)
	}
	return svc
}

// Enabled 返回取用开关是否开启（handler 在解析请求体前调用，关闭时直接 503）。
func (s *AgentCredentialService) Enabled() bool {
	return s != nil && s.enabled
}

// Acquire 按请求 names 的顺序解析当前租户的 active 凭证，并同步写 credential.use 审计。
//
// 错误语义（task-12）：
//   - 开关关闭：COMMON_UNAVAILABLE（503），不查询/不解析任何凭证；
//   - run_id 入参非法：COMMON_INVALID_ARGUMENT（400）；
//   - run 不存在：RUN_NOT_FOUND（404）；不属于当前 Agent：RUN_NOT_OWNED（403）；
//     已终态：RUN_ALREADY_TERMINATED（409）；
//   - 凭证不存在/跨租户不可见：COMMON_NOT_FOUND（404）；已吊销/非 active：COMMON_CONFLICT（409）；
//   - secret 引用不可解析：COMMON_UNAVAILABLE（503），整单失败、不返回部分值；
//   - 审计未装配/写入失败：COMMON_UNAVAILABLE / COMMON_INTERNAL（fail-closed，不返回任何 value）。
//
// 成功时返回顺序与请求 names 一致的结果；Value 只交给调用方写入本次 HTTP 响应。
func (s *AgentCredentialService) Acquire(ctx context.Context, input AgentCredentialAcquireInput) ([]AgentCredentialValue, error) {
	if !s.Enabled() {
		return nil, apperr.New(apperr.CodeCommonUnavailable,
			"目标凭证获取未启用：需由平台管理员开启 auth.agent.allow_credential_acquisition（生产环境应使用 mTLS）")
	}
	if input.Agent == nil {
		return nil, apperr.New(apperr.CodeAgentUnauthorized, "缺少 Agent 身份")
	}
	if input.Agent.IsRevoked() {
		return nil, apperr.New(apperr.CodeAgentRevoked, "Agent 凭证已吊销")
	}
	if input.Agent.TenantID <= 0 || input.Agent.ID <= 0 {
		return nil, apperr.New(apperr.CodeAgentUnauthorized, "Agent 未绑定租户，无法获取目标凭证")
	}

	req, err := normalizeCredentialAcquireRequest(input.RunID, input.WorkflowCode, input.Purpose, input.Names)
	if err != nil {
		return nil, err
	}
	if s.creds == nil || s.runs == nil {
		return nil, apperr.New(apperr.CodeCommonUnavailable, "目标凭证获取服务未正确装配")
	}
	// 审计必须同步写入：未装配审计时直接 fail-closed，不查询、不解析任何凭证。
	if s.audit == nil {
		return nil, apperr.New(apperr.CodeCommonUnavailable,
			"目标凭证取用审计未启用，已拒绝下发凭证值")
	}

	tenantID := input.Agent.TenantID
	credentials := make([]repository.Credential, 0, len(req.Names))
	err = s.runTx(ctx, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		// run 归属/租户/终态校验（16 §3.3：run 必须属于该 Agent）。
		run, err := s.runs.FindRun(ctx, tx, req.RunID)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return apperr.New(apperr.CodeRunNotFound, "run 不存在")
			}
			return apperr.Wrap(apperr.CodeCommonInternal, "查询 run 失败", err)
		}
		// 双重保险：即使 RLS 未生效（属主连接），也不允许读取其它租户的 run。
		if run.TenantID != tenantID {
			return apperr.New(apperr.CodeRunNotFound, "run 不存在")
		}
		if run.AgentID != input.Agent.ID {
			return apperr.New(apperr.CodeRunNotOwned, "run 不属于该 Agent")
		}
		if credentialRunTerminal(run) {
			return apperr.New(apperr.CodeRunAlreadyTerminated, "run 已终态，不能获取目标凭证")
		}

		// 按请求顺序逐个查找当前租户凭证；任一不存在/非 active 即整单失败（此时尚未解析任何值）。
		for _, name := range req.Names {
			cred, err := s.creds.FindByName(ctx, tx, tenantID, name)
			if err != nil {
				if errors.Is(err, repository.ErrNotFound) {
					return apperr.Newf(apperr.CodeCommonNotFound,
						"凭证「%s」不存在或不在当前租户可见范围", name)
				}
				return apperr.Wrap(apperr.CodeCommonInternal, "查询目标凭证失败", err)
			}
			switch cred.Status {
			case repository.CredentialStatusActive:
			case repository.CredentialStatusRevoked:
				return apperr.Newf(apperr.CodeCommonConflict, "凭证「%s」已吊销，不能取用", name)
			default:
				return apperr.Newf(apperr.CodeCommonConflict, "凭证「%s」当前状态不可用（status=%s）", name, cred.Status)
			}
			credentials = append(credentials, *cred)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// 解析全部凭证：任一不可解析则整单失败、不返回部分值，也不写 credential.use（未成功取用）。
	values := make([]AgentCredentialValue, 0, len(credentials))
	for _, cred := range credentials {
		ref, refErr := ValidateSecretRef(cred.SecretRef)
		if refErr != nil {
			// 不回显引用内容（数据库层已约束格式；这里兜底防御异常数据）。
			return nil, apperr.Newf(apperr.CodeCommonUnavailable,
				"凭证「%s」登记的 secret 引用格式非法，无法取用；请平台管理员检查登记信息", cred.Name)
		}
		value, resolveErr := s.resolver.ResolveContext(ctx, ref.Value)
		if resolveErr != nil {
			// 解析错误只含引用路径/变量名/状态码，绝不含解析后的值。
			return nil, apperr.Newf(apperr.CodeCommonUnavailable,
				"凭证「%s」当前无法解析（secret 引用不可用或未配置）：%s", cred.Name, resolveErr.Error())
		}
		values = append(values, AgentCredentialValue{
			Name: cred.Name, CredentialID: cred.ID, TargetSystem: cred.TargetSystem,
			Version: cred.CurrentVersion, Value: value,
		})
	}

	// 同步写 credential.use 审计：每个成功取用的凭证一条；审计失败 fail-closed，不返回任何 value。
	for _, cred := range credentials {
		entry := buildCredentialUseAuditEntry(credentialUseAuditInput{
			TenantID:     tenantID,
			AgentID:      input.Agent.ID,
			AgentName:    input.Agent.AgentName,
			RunID:        req.RunID,
			WorkflowCode: req.WorkflowCode,
			Purpose:      req.Purpose,
			CredentialID: cred.ID,
			Name:         cred.Name,
			TargetSystem: cred.TargetSystem,
			Version:      cred.CurrentVersion,
			SecretRef:    cred.SecretRef,
			RequestIP:    input.RequestIP,
			UserAgent:    input.UserAgent,
			TraceID:      input.TraceID,
		})
		if auditErr := s.audit.Record(ctx, entry); auditErr != nil {
			// 不回显明文；错误链只含数据库/审计错误（不含 value）。
			return nil, apperr.Wrap(apperr.CodeCommonInternal,
				"写入凭证取用审计失败，已拒绝返回凭证值", auditErr)
		}
	}

	// 仅记录不含值的审计标签；明文 value 绝不进入日志。
	if s.log != nil {
		s.log.Info("目标系统凭证已取用",
			slog.Int64("tenant_id", tenantID),
			slog.Int64("agent_id", input.Agent.ID),
			slog.Int64("run_id", req.RunID),
			slog.String("workflow_code", req.WorkflowCode),
			slog.Int("credential_count", len(values)),
		)
	}
	return values, nil
}

// credentialRunTerminal 判断 run 是否已终态（含 rejected——概念上的终态，避免异常数据被取用）。
func credentialRunTerminal(run *entity.TaskRun) bool {
	if run == nil {
		return true
	}
	return run.IsTerminal() || run.Status == entity.RunRejected
}
