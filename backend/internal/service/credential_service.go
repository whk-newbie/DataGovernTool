// Package service 的目标系统凭证服务（20 §七、25 §3.6；迁移 000027）。
//
// 定位：管理「平台/Agent↔目标业务系统」的凭证**登记与生命周期**——只登记 secret 引用，
// 明文放外部 secret 存储（Vault/KMS 或挂载的 secret 文件），本平台不接收、不显示、不存储明文。
//
// 与 16 号机器身份的边界：16 号的 agent 证书/Token 是「Agent↔Backend」身份，由 AgentAuthService
// 管理；本服务管理「Agent/平台↔目标系统」的凭证，两者独立存储、独立审计，不互相替代。
//
// 边界与邻接能力：
//   - 本服务只负责**登记与生命周期管理**（不把明文返回给任何调用方）；
//     Agent 运行时取用由 AgentCredentialService 提供（POST /agent/v1/credentials:acquire），
//     该服务校验 run 归属/租户/凭证状态后用同一 Resolver 取值，并同步写 credential.use 审计；
//   - 引用解析支持 env: / file:// / vault://（Vault KV v2，由 main 统一构造的 Resolver 提供）；
//     取用服务与凭证服务共享同一个 Resolver，且都强制 AllowLiteral=false；
//   - 登记/修改/轮换只保存引用，解析后的值不进入 DB、响应、审计或日志（取用响应的 value 除外，
//     仅通过机器面响应下发给已认证的当前 Agent，绝不落库/日志/审计）。
//
// 审计：登记/修改元数据/轮换/吊销都写 credential.* 审计（只含引用与元数据，绝不含解析后的值）。
package service

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/secret"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// credentialRepository 是凭证服务依赖的最小仓储接口。
//
// 生产实现为 *repository.CredentialRepository；单测可注入内存实现，覆盖
// 租户隔离、版本推进、吊销不可恢复与审计（无需启动 PostgreSQL）。
type credentialRepository interface {
	List(ctx context.Context, tx pgx.Tx, filter repository.CredentialFilter) ([]repository.Credential, int64, error)
	Find(ctx context.Context, tx pgx.Tx, tenantID, credentialID int64) (*repository.Credential, error)
	ListVersions(ctx context.Context, tx pgx.Tx, tenantID, credentialID int64) ([]repository.CredentialVersion, error)
	ExistsByName(ctx context.Context, tx pgx.Tx, tenantID int64, name string, excludeID int64) (bool, error)
	RefExists(ctx context.Context, tx pgx.Tx, tenantID int64, secretRef string) (bool, error)
	Insert(ctx context.Context, tx pgx.Tx, cred repository.Credential) (*repository.Credential, error)
	InsertVersion(ctx context.Context, tx pgx.Tx, version repository.CredentialVersion) (*repository.CredentialVersion, error)
	UpdateMetadata(ctx context.Context, tx pgx.Tx, in repository.CredentialMetadataUpdate) (*repository.Credential, error)
	Rotate(ctx context.Context, tx pgx.Tx, in repository.CredentialRotation) (*repository.Credential, error)
	Revoke(ctx context.Context, tx pgx.Tx, in repository.CredentialRevocation) (*repository.Credential, error)
}

// credentialAuditor 是审计写入的最小接口（生产由 *AuditService 实现；单测可注入假实现）。
type credentialAuditor interface {
	RecordAsync(ctx context.Context, entry repository.AuditEntry)
}

// credentialTxRunner 把「在租户事务内执行」抽成函数，便于单测替换（生产为 database.WithTx）。
type credentialTxRunner func(ctx context.Context, scope database.Scope, fn func(tx pgx.Tx) error) error

// CredentialService 提供目标系统凭证的登记、元数据修改、轮换、吊销与引用可用性检查。
type CredentialService struct {
	pool     *pgxpool.Pool
	repo     credentialRepository
	audit    credentialAuditor
	log      *slog.Logger
	resolver secret.Resolver
	runTx    credentialTxRunner
}

// NewCredentialService 构造凭证服务。
//
// audit 可为 nil（审计未装配时跳过审计，不阻断业务）；log 可为 nil。
//
// resolver 由 main 统一构造（与 JWT 共享同一份 Vault 配置），使 vault:// 引用可用；
// 这里会强制关闭 AllowLiteral——凭证引用永远不允许是明文（即使 debug 模式）。
func NewCredentialService(pool *pgxpool.Pool, repo *repository.CredentialRepository, audit *AuditService,
	log *slog.Logger, resolver secret.Resolver) *CredentialService {
	service := &CredentialService{pool: pool, repo: repo, log: log}
	if audit != nil {
		service.audit = audit
	}
	// 拒绝字面量：凭证引用永远不允许是明文（AllowLiteral 强制 false）。
	// Vault 客户端指针与 main 共享，但字面量开关必须关闭。
	resolver.AllowLiteral = false
	service.resolver = resolver
	service.runTx = func(ctx context.Context, scope database.Scope, fn func(tx pgx.Tx) error) error {
		return database.WithTx(ctx, pool, scope, fn)
	}
	return service
}

// ListCredentialsInput 是凭证列表查询入参。
type ListCredentialsInput struct {
	Scope        database.Scope
	Keyword      string
	TargetSystem string
	Status       string
	Page         int
	PageSize     int
}

// CreateCredentialInput 是登记凭证入参（只接收 secret 引用，不接收明文）。
type CreateCredentialInput struct {
	Scope          database.Scope
	Actor          Actor
	Name           string
	TargetSystem   string
	Description    string
	SecretRef      string
	NextRotationAt *time.Time
}

// UpdateCredentialInput 是修改元数据入参。
//
// SecretRef 仅用于**拒绝**：元数据修改不得变更引用（引用只能通过轮换变更并推进版本）。
type UpdateCredentialInput struct {
	Scope          database.Scope
	Actor          Actor
	CredentialID   int64
	Name           string
	TargetSystem   string
	Description    string
	SecretRef      string
	NextRotationAt *time.Time
}

// RotateCredentialInput 是轮换入参（登记新引用并推进版本；旧版本退役保留）。
type RotateTargetCredentialInput struct {
	Scope          database.Scope
	Actor          Actor
	CredentialID   int64
	SecretRef      string
	Reason         string
	NextRotationAt *time.Time
}

// RevokeCredentialInput 是吊销入参（终态动作，不可恢复；原因必填写入审计）。
type RevokeCredentialInput struct {
	Scope        database.Scope
	Actor        Actor
	CredentialID int64
	Reason       string
}

// ListCredentials 分页查询当前租户的凭证（不返回明文；引用可用性需另行检查）。
func (s *CredentialService) ListCredentials(ctx context.Context, input ListCredentialsInput) ([]repository.Credential, int64, error) {
	tenantID, err := credentialTenantID(input.Scope)
	if err != nil {
		return nil, 0, err
	}
	page, pageSize := input.Page, input.PageSize
	normalizePaging(&page, &pageSize)

	status := strings.TrimSpace(input.Status)
	if status != "" && status != repository.CredentialStatusActive && status != repository.CredentialStatusRevoked {
		return nil, 0, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"状态筛选非法：只能是 %s / %s", repository.CredentialStatusActive, repository.CredentialStatusRevoked)
	}
	filter := repository.CredentialFilter{
		TenantID: tenantID, Keyword: strings.TrimSpace(input.Keyword),
		TargetSystem: strings.TrimSpace(input.TargetSystem), Status: status,
		Page: page, PageSize: pageSize,
	}

	var (
		items []repository.Credential
		total int64
	)
	err = s.runTx(ctx, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		list, count, err := s.repo.List(ctx, tx, filter)
		if err != nil {
			return err
		}
		items, total = list, count
		return nil
	})
	if err != nil {
		return nil, 0, wrapCredentialError(err, "查询凭证列表失败")
	}
	return items, total, nil
}

// GetCredential 查询凭证详情与全部版本（含已退役版本；跨租户不可见）。
func (s *CredentialService) GetCredential(ctx context.Context, scope database.Scope,
	credentialID int64) (*repository.Credential, []repository.CredentialVersion, error) {
	if credentialID <= 0 {
		return nil, nil, apperr.New(apperr.CodeCommonInvalidArgument, "credential_id 必填")
	}
	tenantID, err := credentialTenantID(scope)
	if err != nil {
		return nil, nil, err
	}
	var (
		credential *repository.Credential
		versions   []repository.CredentialVersion
	)
	err = s.runTx(ctx, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		found, err := s.repo.Find(ctx, tx, tenantID, credentialID)
		if err != nil {
			return err
		}
		list, err := s.repo.ListVersions(ctx, tx, tenantID, credentialID)
		if err != nil {
			return err
		}
		credential, versions = found, list
		return nil
	})
	if err != nil {
		return nil, nil, wrapCredentialError(err, "查询凭证详情失败")
	}
	return credential, versions, nil
}

// CreateCredential 登记一条目标系统凭证（版本 1；只存引用，不存明文）。
//
// 同一租户内名称唯一、引用唯一（含历史版本）；登记动作写 credential.create 审计。
func (s *CredentialService) CreateCredential(ctx context.Context, input CreateCredentialInput) (*repository.Credential, error) {
	tenantID, err := credentialTenantID(input.Scope)
	if err != nil {
		return nil, err
	}
	name, err := ValidateCredentialName(input.Name)
	if err != nil {
		return nil, err
	}
	targetSystem, err := ValidateTargetSystem(input.TargetSystem)
	if err != nil {
		return nil, err
	}
	description, err := ValidateCredentialDescription(input.Description)
	if err != nil {
		return nil, err
	}
	ref, err := ValidateSecretRef(input.SecretRef)
	if err != nil {
		return nil, err
	}
	nextRotationAt := normalizeOptionalTime(input.NextRotationAt)
	actor := input.Actor.Username

	var created *repository.Credential
	err = s.runTx(ctx, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		if exists, err := s.repo.ExistsByName(ctx, tx, tenantID, name, 0); err != nil {
			return err
		} else if exists {
			return apperr.Newf(apperr.CodeCommonConflict, "凭证名称「%s」在当前租户已存在", name)
		}
		if exists, err := s.repo.RefExists(ctx, tx, tenantID, ref.Value); err != nil {
			return err
		} else if exists {
			return apperr.Newf(apperr.CodeCommonConflict,
				"该密钥引用已在当前租户登记（同一租户内引用唯一，含历史版本与已吊销记录）：%s", ref.Value)
		}
		cred, err := s.repo.Insert(ctx, tx, repository.Credential{
			TenantID: tenantID, Name: name, TargetSystem: targetSystem, Description: description,
			SecretRef: ref.Value, NextRotationAt: nextRotationAt, CreatedBy: actor,
		})
		if err != nil {
			return err
		}
		if _, err := s.repo.InsertVersion(ctx, tx, repository.CredentialVersion{
			TenantID: tenantID, CredentialID: cred.ID, Version: 1, SecretRef: ref.Value,
			Note: "初始登记", CreatedBy: actor,
		}); err != nil {
			return err
		}
		created = cred
		return nil
	})
	if err != nil {
		return nil, wrapCredentialError(err, "登记凭证失败")
	}
	s.recordAudit(ctx, tenantID, input.Actor, AuditActionCredentialCreate, *created,
		credentialCreateAuditPayload(*created))
	s.logInfo("目标系统凭证已登记", *created, input.Actor)
	return created, nil
}

// UpdateCredential 修改凭证元数据（名称/目标系统/说明/下次轮换时间）。
//
// 不可通过本方法修改 secret_ref（引用只能通过 Rotate 轮换并推进版本）；
// 已吊销凭证不可修改（吊销是终态）。
func (s *CredentialService) UpdateCredential(ctx context.Context, input UpdateCredentialInput) (*repository.Credential, error) {
	if input.CredentialID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "credential_id 必填")
	}
	tenantID, err := credentialTenantID(input.Scope)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.SecretRef) != "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument,
			"密钥引用不能在此修改：请使用「轮换」登记新引用并推进版本（旧版本会保留）")
	}
	name, err := ValidateCredentialName(input.Name)
	if err != nil {
		return nil, err
	}
	targetSystem, err := ValidateTargetSystem(input.TargetSystem)
	if err != nil {
		return nil, err
	}
	description, err := ValidateCredentialDescription(input.Description)
	if err != nil {
		return nil, err
	}
	nextRotationAt := normalizeOptionalTime(input.NextRotationAt)
	actor := input.Actor.Username

	var before, updated *repository.Credential
	err = s.runTx(ctx, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		found, err := s.repo.Find(ctx, tx, tenantID, input.CredentialID)
		if err != nil {
			return err
		}
		if err := ensureCredentialMutable(found.Status); err != nil {
			return err
		}
		if exists, err := s.repo.ExistsByName(ctx, tx, tenantID, name, input.CredentialID); err != nil {
			return err
		} else if exists {
			return apperr.Newf(apperr.CodeCommonConflict, "凭证名称「%s」在当前租户已存在", name)
		}
		next, err := s.repo.UpdateMetadata(ctx, tx, repository.CredentialMetadataUpdate{
			TenantID: tenantID, CredentialID: input.CredentialID, Name: name,
			TargetSystem: targetSystem, Description: description,
			NextRotationAt: nextRotationAt, UpdatedBy: actor,
		})
		if err != nil {
			return err
		}
		before, updated = found, next
		return nil
	})
	if err != nil {
		return nil, wrapCredentialError(err, "修改凭证失败")
	}
	s.recordAudit(ctx, tenantID, input.Actor, AuditActionCredentialUpdate, *updated,
		credentialUpdateAuditPayload(*before, *updated))
	s.logInfo("目标系统凭证元数据已修改", *updated, input.Actor)
	return updated, nil
}

// RotateCredential 轮换凭证：登记新的 secret 引用并推进版本；旧版本退役保留（不删除）。
//
// 引用必须与当前引用不同，且在当前租户内唯一（含历史版本与已吊销记录）；
// 已吊销凭证不可轮换（吊销是终态）。轮换动作写 credential.rotate 审计（新旧引用/版本/原因）。
func (s *CredentialService) RotateCredential(ctx context.Context, input RotateTargetCredentialInput) (*repository.Credential, error) {
	if input.CredentialID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "credential_id 必填")
	}
	tenantID, err := credentialTenantID(input.Scope)
	if err != nil {
		return nil, err
	}
	ref, err := ValidateSecretRef(input.SecretRef)
	if err != nil {
		return nil, err
	}
	reason, err := ValidateCredentialReason(input.Reason, false)
	if err != nil {
		return nil, err
	}
	nextRotationAt := normalizeOptionalTime(input.NextRotationAt)
	actor := input.Actor.Username

	var before, rotated *repository.Credential
	err = s.runTx(ctx, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		found, err := s.repo.Find(ctx, tx, tenantID, input.CredentialID)
		if err != nil {
			return err
		}
		if err := ensureCredentialMutable(found.Status); err != nil {
			return err
		}
		if ref.Value == found.SecretRef {
			return apperr.New(apperr.CodeCommonInvalidArgument,
				"新引用与当前引用相同：轮换必须登记新的 secret 引用（并确保外部 secret 存储已更新）")
		}
		if exists, err := s.repo.RefExists(ctx, tx, tenantID, ref.Value); err != nil {
			return err
		} else if exists {
			return apperr.Newf(apperr.CodeCommonConflict,
				"该密钥引用已在当前租户登记（同一租户内引用唯一，含历史版本与已吊销记录）：%s", ref.Value)
		}
		next, err := s.repo.Rotate(ctx, tx, repository.CredentialRotation{
			TenantID: tenantID, CredentialID: input.CredentialID,
			FromVersion: found.CurrentVersion, ToVersion: nextCredentialVersion(found.CurrentVersion),
			NewSecretRef: ref.Value, NextRotationAt: nextRotationAt, Reason: reason, Actor: actor,
		})
		if err != nil {
			return err
		}
		before, rotated = found, next
		return nil
	})
	if err != nil {
		return nil, wrapCredentialError(err, "轮换凭证失败")
	}
	s.recordAudit(ctx, tenantID, input.Actor, AuditActionCredentialRotate, *rotated,
		credentialRotateAuditPayload(*before, *rotated, reason))
	s.logInfo("目标系统凭证已轮换", *rotated, input.Actor)
	return rotated, nil
}

// RevokeCredential 吊销凭证（终态、不可恢复）：退役当前版本、主表置 revoked、写 credential.revoke 审计。
//
// 吊销后记录与版本历史保留（供审计追溯），任何修改/轮换/重复吊销都会被拒绝。
func (s *CredentialService) RevokeCredential(ctx context.Context, input RevokeCredentialInput) (*repository.Credential, error) {
	if input.CredentialID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "credential_id 必填")
	}
	tenantID, err := credentialTenantID(input.Scope)
	if err != nil {
		return nil, err
	}
	reason, err := ValidateCredentialReason(input.Reason, true)
	if err != nil {
		return nil, err
	}
	actor := input.Actor.Username

	var revoked *repository.Credential
	err = s.runTx(ctx, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		found, err := s.repo.Find(ctx, tx, tenantID, input.CredentialID)
		if err != nil {
			return err
		}
		if err := ensureCredentialMutable(found.Status); err != nil {
			return err
		}
		next, err := s.repo.Revoke(ctx, tx, repository.CredentialRevocation{
			TenantID: tenantID, CredentialID: input.CredentialID,
			ExpectedVersion: found.CurrentVersion, Reason: reason, Actor: actor,
		})
		if err != nil {
			return err
		}
		revoked = next
		return nil
	})
	if err != nil {
		return nil, wrapCredentialError(err, "吊销凭证失败")
	}
	s.recordAudit(ctx, tenantID, input.Actor, AuditActionCredentialRevoke, *revoked,
		credentialRevokeAuditPayload(*revoked, reason))
	s.logInfo("目标系统凭证已吊销", *revoked, input.Actor)
	return revoked, nil
}

// CheckReference 检查一个 secret 引用当前是否可解析（只返回布尔与原因，**绝不返回密钥值**）。
//
// 这是无状态检查（不读写数据库、不落审计）：用于登记/轮换前提示"外部 secret 是否已就绪"；
// 登记本身**不要求**引用立即可解析（可先登记、后由运维在外部 secret 存储补齐）。
func (s *CredentialService) CheckReference(ctx context.Context, rawRef string) CredentialRefCheck {
	ref, err := ValidateSecretRef(rawRef)
	if err != nil {
		// 格式非法：不回显输入（用户可能误贴了明文）。
		return CredentialRefCheck{
			Prefix: credentialRefPrefixLabel(rawRef), FormatValid: false,
			Reason: apperr.MessageOf(err),
		}
	}
	resolvable, reason := s.resolver.CheckContext(ctx, ref.Value)
	return CredentialRefCheck{
		SecretRef: ref.Value, Prefix: ref.Prefix, FormatValid: true,
		Resolvable: resolvable, Reason: reason,
	}
}

// recordAudit 写凭证动作审计（异步；只含引用与元数据，不含密钥值）。
func (s *CredentialService) recordAudit(ctx context.Context, tenantID int64, actor Actor, action string,
	cred repository.Credential, payload map[string]any) {
	if s.audit == nil {
		return
	}
	s.audit.RecordAsync(ctx, buildCredentialAuditEntry(tenantID, actor, action, cred, payload))
}

// logInfo 记录凭证动作日志（只含 id/名称/版本，不含引用解析后的值）。
func (s *CredentialService) logInfo(message string, cred repository.Credential, actor Actor) {
	if s.log == nil {
		return
	}
	s.log.Info(message,
		slog.Int64("credential_id", cred.ID),
		slog.String("name", cred.Name),
		slog.Int("version", cred.CurrentVersion),
		slog.String("status", cred.Status),
		slog.String("by", actor.Username),
	)
}

// wrapCredentialError 把仓储错误映射为业务错误（保留已是业务错误的消息）。
func wrapCredentialError(err error, fallback string) error {
	if err == nil {
		return nil
	}
	var appErr *apperr.Error
	if errors.As(err, &appErr) {
		return err
	}
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return apperr.New(apperr.CodeCommonNotFound, "凭证不存在或不在当前租户可见范围")
	case errors.Is(err, repository.ErrConflict):
		return apperr.New(apperr.CodeCommonConflict,
			"凭证状态已变化（可能已被并发轮换或吊销）或名称/引用已存在，请刷新后重试")
	default:
		return apperr.Wrap(apperr.CodeCommonInternal, fallback, err)
	}
}
