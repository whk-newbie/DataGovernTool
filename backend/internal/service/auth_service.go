// Package service 实现业务服务层。
//
// 约定：
//   - 服务层负责业务规则、权限与数据范围推导，并开启带 RLS 上下文的事务；
//   - 领域错误统一用 apperr 表达（24 §四），HTTP 状态码由 handler 层转换；
//   - 认证类查询（登录、装载会话）以平台范围读取身份数据：这是服务端发起的引导查询，
//     不受“租户上下文”限制，但**不接受**任何来自请求体的 tenant 自报（16 §4.3 同源原则）。
package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/password"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/token"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// sessionKeyPrefix 是会话白名单键前缀：键为 sid，值为当前有效的 refresh 令牌序号（jti）。
//
// 设计：access/refresh 共享同一 sid。
//   - 登出/改密：删除会话键 → 该会话的 refresh 立即失效（access 仍按 15m 自然过期，见 16 §四）；
//   - 刷新：同 sid 轮换 jti，旧 refresh 令牌因 jti 不匹配而失效，防止重放。
const sessionKeyPrefix = "auth:session:"

// AuthService 负责登录、令牌刷新、登出与会话装载（04 §四）。
type AuthService struct {
	pool   *pgxpool.Pool
	tokens *token.Manager
	redis  *redis.Client
	repo   *repository.IdentityRepository
	audit  *AuditService
	log    *slog.Logger
}

// NewAuthService 构造认证服务。
func NewAuthService(
	pool *pgxpool.Pool,
	tokens *token.Manager,
	redisClient *redis.Client,
	repo *repository.IdentityRepository,
	audit *AuditService,
	log *slog.Logger,
) *AuthService {
	return &AuthService{pool: pool, tokens: tokens, redis: redisClient, repo: repo, audit: audit, log: log}
}

// LoginInput 是登录输入（含审计所需的请求元数据）。
type LoginInput struct {
	Username  string
	Password  string
	TenantID  int64 // 可选：多租户用户显式指定登录租户；0 表示取第一个有效关系
	RequestIP string
	UserAgent string
}

// LoginResult 是登录结果（04 §四 LoginResponse 的落地形态）。
type LoginResult struct {
	Session entity.Session
	Tokens  entity.TokenPair
}

// Login 校验口令并签发令牌对。
//
// 安全要点（20 §五、19 §八）：
//   - 用户不存在与口令错误返回同一错误码，避免用户名枚举；
//   - 账号停用单独提示（管理员需要知道，但仍在认证失败分支内）；
//   - 成功与失败均写审计（auth.login / auth.login_failed）。
func (s *AuthService) Login(ctx context.Context, input LoginInput) (*LoginResult, error) {
	username := strings.TrimSpace(input.Username)
	if username == "" || input.Password == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "用户名与口令不能为空")
	}

	var user *entity.User
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		found, err := s.repo.FindUserByUsername(ctx, tx, username)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return nil
			}
			return err
		}
		user = found
		return nil
	})
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询用户失败", err)
	}

	// 用户不存在：执行一次假比对以保持耗时稳定，并记录审计。
	if user == nil {
		_ = password.Verify("$2a$12$0000000000000000000000000000000000000000000000000000", input.Password)
		s.recordLogin(ctx, input, nil, "failure", "用户不存在或口令错误")
		return nil, apperr.New(apperr.CodeAuthUnauthorized, "用户名或口令错误")
	}

	if err := password.Verify(user.PasswordHash, input.Password); err != nil {
		if errors.Is(err, password.ErrInvalidHash) {
			s.log.Error("存量口令哈希不可用", slog.String("username", user.Username), slog.Int64("user_id", user.ID))
		}
		s.recordLogin(ctx, input, user, "failure", "用户名或口令错误")
		return nil, apperr.New(apperr.CodeAuthUnauthorized, "用户名或口令错误")
	}

	if !user.IsActive {
		s.recordLogin(ctx, input, user, "denied", "账号已停用")
		return nil, apperr.New(apperr.CodePermissionDenied, "账号已停用，请联系管理员")
	}

	session, err := s.loadSession(ctx, user, input.TenantID)
	if err != nil {
		return nil, err
	}

	tokens, err := s.issueTokens(ctx, session, "")
	if err != nil {
		return nil, err
	}

	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		return s.repo.TouchLastLogin(ctx, tx, user.ID)
	}); err != nil {
		// 登录已成功，时间戳失败不影响会话，仅告警。
		s.log.Warn("更新最近登录时间失败", slog.Any("error", err), slog.Int64("user_id", user.ID))
	}

	s.recordLogin(ctx, input, user, "success", "")
	return &LoginResult{Session: *session, Tokens: *tokens}, nil
}

// RefreshInput 是刷新令牌输入。
type RefreshInput struct {
	RefreshToken string
	RequestIP    string
	UserAgent    string
}

// Refresh 用 refresh token 换取新的令牌对（旧 refresh token 立即失效，实现轮换）。
func (s *AuthService) Refresh(ctx context.Context, input RefreshInput) (*LoginResult, error) {
	claims, err := s.tokens.ParseRefresh(input.RefreshToken)
	if err != nil {
		return nil, apperr.New(apperr.CodeAuthUnauthorized, "刷新令牌无效或已过期")
	}
	if err := s.ensureRefreshActive(ctx, claims.SessionID, claims.ID, claims.UserID); err != nil {
		return nil, err
	}

	var user *entity.User
	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		found, err := s.repo.FindUserByID(ctx, tx, claims.UserID)
		if err != nil {
			return err
		}
		user = found
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeAuthUnauthorized, "用户不存在或已删除")
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询用户失败", err)
	}
	if !user.IsActive {
		return nil, apperr.New(apperr.CodePermissionDenied, "账号已停用，请联系管理员")
	}

	session, err := s.loadSession(ctx, user, claims.TenantID)
	if err != nil {
		return nil, err
	}
	// 同会话轮换：sid 不变，jti 更新，旧 refresh 令牌随白名单更新而失效。
	tokens, err := s.issueTokens(ctx, session, claims.SessionID)
	if err != nil {
		return nil, err
	}
	return &LoginResult{Session: *session, Tokens: *tokens}, nil
}

// Logout 废止当前会话：删除 sid 对应的白名单，使该会话的 refresh 令牌立即失效。
//
// access token 为无状态短时效令牌（15m），不逐请求查 Redis，符合 16 §四的隔离设计；
// 若需“立即踢下线”，由 M6 的会话黑名单/令牌版本号机制承接。
func (s *AuthService) Logout(ctx context.Context, claims *token.Claims) error {
	if claims == nil {
		return apperr.New(apperr.CodeAuthUnauthorized, "未登录")
	}
	if claims.SessionID == "" {
		return apperr.New(apperr.CodeAuthUnauthorized, "令牌缺少会话标识，请重新登录")
	}
	if err := s.revokeSession(ctx, claims.SessionID); err != nil {
		return err
	}
	return nil
}

// Session 按 access token 声明重新装载会话（/api/v1/me 用，保证权限变更后即刻生效）。
func (s *AuthService) Session(ctx context.Context, claims *token.Claims) (*entity.Session, error) {
	if claims == nil {
		return nil, apperr.New(apperr.CodeAuthUnauthorized, "未登录")
	}
	var user *entity.User
	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		found, err := s.repo.FindUserByID(ctx, tx, claims.UserID)
		if err != nil {
			return err
		}
		user = found
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeAuthUnauthorized, "用户不存在或已删除")
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询用户失败", err)
	}
	if !user.IsActive {
		return nil, apperr.New(apperr.CodePermissionDenied, "账号已停用，请联系管理员")
	}
	return s.loadSession(ctx, user, claims.TenantID)
}

// loadSession 装载指定租户下的会话（角色、权限点、数据范围）。
func (s *AuthService) loadSession(ctx context.Context, user *entity.User, tenantID int64) (*entity.Session, error) {
	var (
		session     *entity.Session
		memberships []entity.Membership
	)
	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		list, err := s.repo.ListMemberships(ctx, tx, user.ID)
		if err != nil {
			return err
		}
		memberships = list
		return nil
	}); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询租户关系失败", err)
	}
	if len(memberships) == 0 {
		return nil, apperr.New(apperr.CodePermissionDenied, "用户未加入任何租户")
	}

	target := memberships[0]
	if tenantID > 0 {
		found := false
		for _, m := range memberships {
			if m.TenantID == tenantID {
				target = m
				found = true
				break
			}
		}
		if !found {
			return nil, apperr.New(apperr.CodePermissionDenied, "用户不属于指定租户")
		}
	}

	if err := database.WithTx(ctx, s.pool, database.TenantScope(target.TenantID), func(tx pgx.Tx) error {
		tenant, err := s.repo.FindTenant(ctx, tx, target.TenantID)
		if err != nil {
			return err
		}
		roles, scopes, err := s.repo.ListRolesByMembership(ctx, tx, target.ID)
		if err != nil {
			return err
		}
		codes, err := s.repo.ListPermissionCodesByMembership(ctx, tx, target.ID)
		if err != nil {
			return err
		}

		session = &entity.Session{
			User:          *user,
			Tenant:        *tenant,
			MembershipID:  target.ID,
			Roles:         roles,
			Permissions:   codes,
			OrgUnitScopes: mergeOrgScopes(scopes),
		}
		return nil
	}); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "装载会话失败", err)
	}
	return session, nil
}

// issueTokens 签发令牌对，并把“会话 → 当前 refresh jti”写入 Redis 白名单。
//
// sessionID 为空表示新建会话（登录）；非空表示同会话轮换（刷新）。
func (s *AuthService) issueTokens(ctx context.Context, session *entity.Session, sessionID string) (*entity.TokenPair, error) {
	if sessionID == "" {
		sessionID = token.NewSessionID()
	}

	accessToken, err := s.tokens.IssueAccess(token.AccessInput{
		SessionID:       sessionID,
		UserID:          session.User.ID,
		Username:        session.User.Username,
		TenantID:        session.Tenant.ID,
		MembershipID:    session.MembershipID,
		IsPlatformAdmin: session.IsPlatformAdmin(),
		Permissions:     session.Permissions,
		OrgUnitScopes:   session.OrgUnitScopes,
	})
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "签发访问令牌失败", err)
	}

	tokenID, refreshToken, expiresAt, err := s.tokens.IssueRefresh(sessionID, session.User.ID, session.Tenant.ID, session.MembershipID)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "签发刷新令牌失败", err)
	}

	if s.redis != nil {
		payload, err := json.Marshal(sessionRecord{UserID: session.User.ID, TokenID: tokenID})
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeCommonInternal, "序列化会话记录失败", err)
		}
		if err := s.redis.Set(ctx, sessionKeyPrefix+sessionID, payload, time.Until(expiresAt)).Err(); err != nil {
			return nil, apperr.Wrap(apperr.CodeCommonUnavailable, "会话存储不可用，无法签发刷新令牌", err)
		}
	}

	return &entity.TokenPair{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		ExpiresIn:    int(s.tokens.AccessTTL().Seconds()),
		TokenType:    "Bearer",
	}, nil
}

// sessionRecord 是 Redis 中的会话白名单记录。
type sessionRecord struct {
	UserID  int64  `json:"user_id"`
	TokenID string `json:"token_id"` // 当前有效的 refresh token jti（轮换即更新）
}

// ensureRefreshActive 校验会话存在、归属正确且 refresh 令牌为当前有效序号。
//
// 三项校验缺一不可：会话被登出（键不存在）、跨用户使用（user_id 不符）、
// 重放已轮换的旧令牌（token_id 不符）都会被拒绝。
func (s *AuthService) ensureRefreshActive(ctx context.Context, sessionID, tokenID string, userID int64) error {
	if s.redis == nil {
		return apperr.New(apperr.CodeCommonUnavailable, "会话存储不可用，请重新登录")
	}
	if sessionID == "" || tokenID == "" {
		return apperr.New(apperr.CodeAuthUnauthorized, "刷新令牌缺少会话信息，请重新登录")
	}
	raw, err := s.redis.Get(ctx, sessionKeyPrefix+sessionID).Bytes()
	if errors.Is(err, redis.Nil) {
		return apperr.New(apperr.CodeAuthUnauthorized, "会话已失效，请重新登录")
	}
	if err != nil {
		return apperr.Wrap(apperr.CodeCommonUnavailable, "会话存储不可用，请重新登录", err)
	}

	var record sessionRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return apperr.Wrap(apperr.CodeCommonInternal, "会话记录损坏，请重新登录", err)
	}
	if record.UserID != userID {
		return apperr.New(apperr.CodeAuthUnauthorized, "刷新令牌与用户不匹配")
	}
	if record.TokenID != tokenID {
		return apperr.New(apperr.CodeAuthUnauthorized, "刷新令牌已被轮换，请重新登录")
	}
	return nil
}

// revokeSession 删除会话白名单（登出/改密）。
func (s *AuthService) revokeSession(ctx context.Context, sessionID string) error {
	if s.redis == nil || sessionID == "" {
		return nil
	}
	if err := s.redis.Del(ctx, sessionKeyPrefix+sessionID).Err(); err != nil {
		return apperr.Wrap(apperr.CodeCommonUnavailable, "撤销会话失败", err)
	}
	return nil
}

// recordLogin 写登录审计（失败不影响登录流程）。
func (s *AuthService) recordLogin(ctx context.Context, input LoginInput, user *entity.User, result, message string) {
	if s.audit == nil {
		return
	}
	entry := repository.AuditEntry{
		Action:           "auth.login",
		ActionResult:     result,
		Username:         input.Username,
		ErrorMessage:     message,
		RequestIP:        input.RequestIP,
		RequestUserAgent: input.UserAgent,
	}
	if user != nil {
		entry.Username = user.Username
		userID := user.ID
		entry.UserID = &userID
	}
	s.audit.RecordAsync(ctx, entry)
}

// mergeOrgScopes 合并多个角色绑定的机构范围：
//   - 任一绑定为 NULL（全租户）→ 返回 nil，表示不限制；
//   - 否则取并集并去重（19 §4.2：服务端强制裁剪，禁止依赖前端参数）。
func mergeOrgScopes(scopes [][]int64) []int64 {
	seen := map[int64]struct{}{}
	merged := make([]int64, 0, 8)
	for _, scope := range scopes {
		if scope == nil {
			return nil
		}
		for _, id := range scope {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			merged = append(merged, id)
		}
	}
	if len(merged) == 0 {
		return nil
	}
	return merged
}
