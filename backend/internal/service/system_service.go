package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// SystemService 提供系统管理查询与两项授权动作（19 §五/§六；25 §3.6 系统管理页）。
//
// 范围：用户（含角色聚合/启停）、角色（含权限点/替换权限）、权限点目录、租户、组织单元、字典。
// 未实现：用户/租户创建、组织与字典编辑、机构范围分配（属后续实现）。
type SystemService struct {
	pool   *pgxpool.Pool
	system *repository.SystemRepository
	audit  *AuditService
	log    interface {
		Warn(msg string, args ...any)
		Info(msg string, args ...any)
	}
}

// NewSystemService 构造服务。
func NewSystemService(pool *pgxpool.Pool, system *repository.SystemRepository, audit *AuditService,
	log interface {
		Warn(msg string, args ...any)
		Info(msg string, args ...any)
	}) *SystemService {
	return &SystemService{pool: pool, system: system, audit: audit, log: log}
}

// ListUsersInput 是用户列表查询输入。
type ListUsersInput struct {
	Scope    database.Scope
	Keyword  string
	IsActive *bool
	Page     int
	PageSize int
}

// ListUsers 分页查询用户（平台管理员跨租户；租户管理员限本租户成员）。
func (s *SystemService) ListUsers(ctx context.Context, input ListUsersInput) ([]repository.UserView, int64, error) {
	normalizePaging(&input.Page, &input.PageSize)
	tenantID := input.Scope.TenantID
	if input.Scope.PlatformAdmin {
		// 平台级：跨租户列出（tenant_id=0 表示不按成员关系过滤）。
		tenantID = 0
	}
	var (
		users []repository.UserView
		total int64
	)
	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		list, count, err := s.system.ListUsers(ctx, tx, repository.UserListFilter{
			TenantID: tenantID, Keyword: input.Keyword, IsActive: input.IsActive,
			Page: input.Page, PageSize: input.PageSize,
		})
		if err != nil {
			return err
		}
		users, total = list, count
		return nil
	}); err != nil {
		s.log.Warn("查询用户列表失败", "error", err)
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询用户列表失败", err)
	}
	return users, total, nil
}

// UpdateUserStatus 启停用户（system:user.manage；平台管理员账号不可停用）。
func (s *SystemService) UpdateUserStatus(ctx context.Context, scope database.Scope, actor Actor,
	userID int64, active bool) error {
	if userID <= 0 {
		return apperr.New(apperr.CodeCommonInvalidArgument, "user_id 必填")
	}
	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		affected, err := s.system.UpdateUserActive(ctx, tx, userID, active)
		if err != nil {
			return err
		}
		if affected == 0 {
			return apperr.New(apperr.CodeCommonConflict, "用户不存在，或不允许停用平台管理员账号")
		}
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return apperr.New(apperr.CodeCommonNotFound, "用户不存在")
		}
		return err
	}

	action := "system.user.enable"
	if !active {
		action = "system.user.disable"
	}
	s.writeAudit(ctx, scope.TenantID, actor, action, "user", userID, fmt.Sprintf("uid=%d", userID))
	return nil
}

// ListRoles 列出角色（平台管理员可仅看平台级角色）。
func (s *SystemService) ListRoles(ctx context.Context, scope database.Scope, platformOnly bool) ([]repository.RoleView, error) {
	var roles []repository.RoleView
	tenantID := scope.TenantID
	if scope.PlatformAdmin {
		tenantID = 0
	}
	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		list, err := s.system.ListRoles(ctx, tx, tenantID, platformOnly)
		if err != nil {
			return err
		}
		roles = list
		return nil
	}); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询角色失败", err)
	}
	return roles, nil
}

// ListPermissions 返回权限点目录（授权界面数据源）。
func (s *SystemService) ListPermissions(ctx context.Context) ([]repository.PermissionView, error) {
	var permissions []repository.PermissionView
	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		list, err := s.system.ListPermissions(ctx, tx)
		if err != nil {
			return err
		}
		permissions = list
		return nil
	}); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询权限点目录失败", err)
	}
	return permissions, nil
}

// UpdateRolePermissions 以给定集合替换角色权限点（system:role.manage，19 §五）。
//
// 保护：
//  1. 平台级角色（tenant_id IS NULL）仅平台管理员可改；
//  2. 未知权限编码直接拒绝（避免"静默少授权"）；
//  3. 空集合表示清空（显式动作，写审计）。
func (s *SystemService) UpdateRolePermissions(ctx context.Context, scope database.Scope, actor Actor,
	roleID int64, codes []string) (int, error) {
	if roleID <= 0 {
		return 0, apperr.New(apperr.CodeCommonInvalidArgument, "role_id 必填")
	}

	known := map[string]struct{}{}
	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		permissions, err := s.system.ListPermissions(ctx, tx)
		if err != nil {
			return err
		}
		for _, permission := range permissions {
			known[permission.Code] = struct{}{}
		}
		return nil
	}); err != nil {
		return 0, apperr.Wrap(apperr.CodeCommonInternal, "读取权限点目录失败", err)
	}
	for _, code := range codes {
		if _, ok := known[code]; !ok {
			return 0, apperr.Newf(apperr.CodeCommonInvalidArgument, "未知权限点：%s", code)
		}
	}

	var role *repository.RoleView
	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		roles, err := s.system.ListRoles(ctx, tx, 0, false)
		if err != nil {
			return err
		}
		for index := range roles {
			if roles[index].ID == roleID {
				role = &roles[index]
				break
			}
		}
		if role == nil {
			return repository.ErrNotFound
		}
		if role.TenantID == nil && !scope.PlatformAdmin {
			return apperr.New(apperr.CodePermissionDenied, "平台级角色仅平台管理员可修改")
		}
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return 0, apperr.New(apperr.CodeCommonNotFound, "角色不存在")
		}
		return 0, err
	}

	var written int
	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		count, err := s.system.ReplaceRolePermissions(ctx, tx, roleID, codes)
		if err != nil {
			return err
		}
		written = count
		return nil
	}); err != nil {
		return 0, apperr.Wrap(apperr.CodeCommonInternal, "更新角色权限失败", err)
	}

	s.writeAudit(ctx, scope.TenantID, actor, "system.role.grant", "role", roleID,
		fmt.Sprintf("role=%s permissions=%d", role.Code, written))
	s.log.Info("角色权限已更新", "role", role.Code, "permissions", written, "actor", actor.Username)
	return written, nil
}

// ListTenants 列出全部租户（平台级）。
func (s *SystemService) ListTenants(ctx context.Context, scope database.Scope) ([]repository.TenantView, error) {
	if !scope.PlatformAdmin {
		return nil, apperr.New(apperr.CodePermissionDenied, "租户列表仅平台管理员可查看")
	}
	var tenants []repository.TenantView
	if err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		list, err := s.system.ListTenants(ctx, tx)
		if err != nil {
			return err
		}
		tenants = list
		return nil
	}); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询租户失败", err)
	}
	return tenants, nil
}

// ListOrgUnits 列出租户组织单元（org:view）。
func (s *SystemService) ListOrgUnits(ctx context.Context, scope database.Scope) ([]repository.OrgUnitView, error) {
	var units []repository.OrgUnitView
	if err := database.WithTx(ctx, s.pool, database.TenantScope(scope.TenantID), func(tx pgx.Tx) error {
		list, err := s.system.ListOrgUnits(ctx, tx, scope.TenantID)
		if err != nil {
			return err
		}
		units = list
		return nil
	}); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询组织单元失败", err)
	}
	return units, nil
}

// ListDictionaries 列出字典（dictionary:view）。
func (s *SystemService) ListDictionaries(ctx context.Context, scope database.Scope, keyword string) ([]repository.DictionaryView, error) {
	var dicts []repository.DictionaryView
	if err := database.WithTx(ctx, s.pool, database.TenantScope(scope.TenantID), func(tx pgx.Tx) error {
		list, err := s.system.ListDictionaries(ctx, tx, scope.TenantID, keyword)
		if err != nil {
			return err
		}
		dicts = list
		return nil
	}); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询字典失败", err)
	}
	return dicts, nil
}

// ListDictionaryEntries 列出字典条目（dictionary:view；含租户归属校验）。
func (s *SystemService) ListDictionaryEntries(ctx context.Context, scope database.Scope, dictionaryID int64) ([]repository.DictionaryEntryView, error) {
	var entries []repository.DictionaryEntryView
	if err := database.WithTx(ctx, s.pool, database.TenantScope(scope.TenantID), func(tx pgx.Tx) error {
		dicts, err := s.system.ListDictionaries(ctx, tx, scope.TenantID, "")
		if err != nil {
			return err
		}
		found := false
		for _, dict := range dicts {
			if dict.ID == dictionaryID {
				found = true
				break
			}
		}
		if !found {
			return repository.ErrNotFound
		}
		list, err := s.system.ListDictionaryEntries(ctx, tx, dictionaryID)
		if err != nil {
			return err
		}
		entries = list
		return nil
	}); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, apperr.New(apperr.CodeCommonNotFound, "字典不存在或不在当前租户可见范围")
		}
		return nil, err
	}
	return entries, nil
}

// writeAudit 写系统管理审计（11 §4.2；授权与启停属敏感操作）。
func (s *SystemService) writeAudit(ctx context.Context, tenantID int64, actor Actor, action, resourceType string,
	resourceID int64, detail string) {
	if s.audit == nil {
		return
	}
	tenant := tenantID
	resource := resourceID
	entry := repository.AuditEntry{
		TenantID: &tenant, Action: action, ResourceType: resourceType, ResourceID: &resource,
		ActionResult: "success", Username: actor.Username, RequestIP: actor.RequestIP,
		RequestUserAgent: actor.UserAgent, TraceID: actor.TraceID, RequestPayload: []byte(detail),
	}
	if actor.UserID > 0 {
		userID := actor.UserID
		entry.UserID = &userID
	}
	s.audit.RecordAsync(ctx, entry)
}

// CreateRoleInput 新建角色入参。
type CreateRoleInput struct {
	Code        string
	Name        string
	Description string
	// PermissionCodes 为初始权限点（可空：先建角色再配权限）。
	PermissionCodes []string
}

// CreateRole 新建自定义角色并按需授权。
//
// 规则：编码必填且租户内唯一（**编码不可改**——权限与审计都按 code 关联）；
// 系统内置角色不通过本接口创建（避免出现"看似内置、其实可删"的角色）。
func (s *SystemService) CreateRole(ctx context.Context, scope database.Scope, actor Actor,
	input CreateRoleInput) (*repository.RoleView, error) {
	code := strings.ToLower(strings.TrimSpace(input.Code))
	name := strings.TrimSpace(input.Name)
	if code == "" || name == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "角色编码与名称必填")
	}
	if !roleCodePattern.MatchString(code) {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument,
			"角色编码只能包含小写字母、数字与下划线（如 qc_reviewer_2）")
	}
	tenantID := scope.TenantID
	if scope.PlatformAdmin {
		tenantID = 0
	}
	var created *repository.RoleView
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		role, err := s.system.CreateRole(ctx, tx, tenantID, code, name, input.Description)
		if err != nil {
			return err
		}
		if len(input.PermissionCodes) > 0 {
			if _, err := s.system.ReplaceRolePermissions(ctx, tx, role.ID, input.PermissionCodes); err != nil {
				return err
			}
		}
		created = role
		return nil
	})
	if err != nil {
		return nil, wrapSystemError(err, "新建角色失败")
	}
	s.auditRoleChange(ctx, scope, actor, "system.role.create", created.Code, nil, input.PermissionCodes)
	return created, nil
}

// UpdateRole 修改角色名称/说明（编码不可改）。
func (s *SystemService) UpdateRole(ctx context.Context, scope database.Scope, actor Actor,
	roleID int64, name, description string) (*repository.RoleView, error) {
	if strings.TrimSpace(name) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "角色名称必填")
	}
	var updated *repository.RoleView
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		role, err := s.system.UpdateRole(ctx, tx, roleID, strings.TrimSpace(name), description)
		if err != nil {
			return err
		}
		updated = role
		return nil
	})
	if err != nil {
		return nil, wrapSystemError(err, "修改角色失败")
	}
	s.auditRoleChange(ctx, scope, actor, "system.role.update", updated.Code, nil, nil)
	return updated, nil
}

// DeleteRole 删除自定义角色（系统角色或被引用的角色会被拒绝）。
func (s *SystemService) DeleteRole(ctx context.Context, scope database.Scope, actor Actor,
	roleID int64) error {
	var code string
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		if err := s.system.DeleteRole(ctx, tx, roleID); err != nil {
			return err
		}
		code = strconv.FormatInt(roleID, 10)
		return nil
	})
	if err != nil {
		return wrapSystemError(err, "删除角色失败")
	}
	s.auditRoleChange(ctx, scope, actor, "system.role.delete", code, nil, nil)
	return nil
}

// ListRolePermissions 返回角色当前权限点（界面回显勾选状态）。
func (s *SystemService) ListRolePermissions(ctx context.Context, roleID int64) ([]string, error) {
	var codes []string
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		list, err := s.system.ListRolePermissionCodes(ctx, tx, roleID)
		if err != nil {
			return err
		}
		codes = list
		return nil
	})
	if err != nil {
		return nil, wrapSystemError(err, "查询角色权限失败")
	}
	return codes, nil
}

// roleCodePattern 限定角色编码形态（小写字母开头 + 小写字母/数字/下划线），
// 便于权限点引用与审计追溯时的稳定性（编码不可改）。
var roleCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,49}$`)

// wrapSystemError 把仓储哨兵错误翻译为业务语义（冲突/不存在给明确提示）。
func wrapSystemError(err error, message string) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, repository.ErrConflict):
		return apperr.New(apperr.CodeCommonConflict,
			"角色编码已存在，或该角色不可删除（系统内置角色 / 仍被用户引用）")
	case errors.Is(err, repository.ErrNotFound):
		return apperr.New(apperr.CodeCommonNotFound, "角色不存在")
	}
	if code := apperr.CodeOf(err); code != apperr.CodeCommonInternal {
		return err
	}
	return apperr.Wrap(apperr.CodeCommonInternal, message, err)
}

// auditRoleChange 记录角色变更。
//
// 为什么必须留痕：角色是权限模型的入口，改角色等于改"谁能做什么"；
// 这类变更若查不出是谁做的，等于权限体系没有追责能力（19 §4.3）。
func (s *SystemService) auditRoleChange(ctx context.Context, scope database.Scope, actor Actor,
	action, roleCode string, before, after any) {
	if s.audit == nil {
		return
	}
	tenantID := scope.TenantID
	payload := map[string]any{"role_code": roleCode, "before": before, "after": after}
	encoded, _ := json.Marshal(payload)
	_ = s.audit.Record(ctx, repository.AuditEntry{
		TenantID: &tenantID, Username: actor.Username, Action: action,
		ResourceType: "role", ResourceName: roleCode, ActionResult: "success",
		RequestIP: actor.RequestIP, RequestUserAgent: actor.UserAgent,
		RequestPayload: encoded,
	})
}
