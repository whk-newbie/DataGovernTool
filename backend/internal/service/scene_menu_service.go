// 场景菜单服务（25 §三；迁移 000023）。
//
// 场景（如"儿童采集/儿童质控结果"）由 workflow（docker 侧）执行，菜单也由那边上报；
// 平台负责**校验**（这三条校验是这个功能的全部安全价值所在）并按租户 + 权限展示。
package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// internalRoutePrefixes 是允许被上报为场景菜单的**平台内路由前缀白名单**。
//
// 为什么必须白名单：菜单是用户信任的入口，若允许 workflow 上报任意路径，
// 等于把"平台导航"交给外部系统控制（可被用来引导用户到仿冒页面）。
// 新增页面需要挂到场景菜单时，在此处补前缀——这个动作本身就是一次评审。
var internalRoutePrefixes = []string{
	"/dashboard",
	"/qc/",
	"/asset/",
	"/batch/",
	"/task/",
	"/approval/",
	"/system/",
}

// SceneMenuService 提供场景菜单的上报与查询。
type SceneMenuService struct {
	pool   *pgxpool.Pool
	config *repository.QcConfigRepository
	// audit 记录上报动作（可为 nil）。
	audit *AuditService
}

// SetAudit 注入审计服务（可选依赖）。
func (s *SceneMenuService) SetAudit(audit *AuditService) {
	s.audit = audit
}

// NewSceneMenuService 构造场景菜单服务。
func NewSceneMenuService(pool *pgxpool.Pool, config *repository.QcConfigRepository) *SceneMenuService {
	return &SceneMenuService{pool: pool, config: config}
}

// SceneMenuInput 是单条场景菜单上报。
type SceneMenuInput struct {
	SceneCode      string `json:"scene_code"`
	Title          string `json:"title"`
	GroupTitle     string `json:"group_title"`
	Icon           string `json:"icon"`
	TargetKind     string `json:"target_kind"`
	Target         string `json:"target"`
	PermissionCode string `json:"permission_code"`
	SortOrder      int    `json:"sort_order"`
	IsEnabled      *bool  `json:"is_enabled"`
	// OrgUnitScopeIDs 可见机构范围（可空=全租户可见，迁移 000024）。
	OrgUnitScopeIDs []int64 `json:"org_unit_scope_ids"`
}

// SceneMenuReportInput 是批量上报入参。
type SceneMenuReportInput struct {
	TenantID int64
	Source   string
	Menus    []SceneMenuInput
}

// SceneMenuReportResult 是上报结果。
type SceneMenuReportResult struct {
	Upserted   int      `json:"upserted"`
	SceneCodes []string `json:"scene_codes"`
}

// ReportSceneMenus 校验并幂等写入场景菜单。
func (s *SceneMenuService) ReportSceneMenus(ctx context.Context, input SceneMenuReportInput) (*SceneMenuReportResult, error) {
	if input.TenantID <= 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "缺少租户上下文")
	}
	if len(input.Menus) == 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "menus 不能为空（至少一条场景菜单）")
	}
	result := &SceneMenuReportResult{SceneCodes: make([]string, 0, len(input.Menus))}
	err := database.WithTx(ctx, s.pool, database.TenantScope(input.TenantID), func(tx pgx.Tx) error {
		for index, menu := range input.Menus {
			normalized, err := s.validate(ctx, tx, input.TenantID, menu, index)
			if err != nil {
				return err
			}
			normalized.Source = strings.TrimSpace(input.Source)
			saved, err := s.config.UpsertSceneMenu(ctx, tx, normalized)
			if err != nil {
				return err
			}
			// 场景菜单改变的是"用户看到什么入口"，属必须留痕的配置变更（19 §4.3）。
			if s.audit != nil {
				tenant := input.TenantID
				payload, _ := json.Marshal(map[string]any{
					"scene_code": saved.SceneCode, "target": saved.Target,
					"source": saved.Source, "is_enabled": saved.IsEnabled,
				})
				_ = s.audit.Record(ctx, repository.AuditEntry{
					TenantID: &tenant, Username: "agent:" + input.Source,
					Action: "scene_menu.report", ResourceType: "scene_menu",
					ResourceName: saved.SceneCode, ActionResult: "success",
					RequestPayload: payload,
				})
			}
			result.SceneCodes = append(result.SceneCodes, saved.SceneCode)
			result.Upserted++
		}
		return nil
	})
	if err != nil {
		return nil, wrapSceneMenuError(err, "上报场景菜单失败")
	}
	return result, nil
}

// validate 校验单条菜单并归一化（安全校验集中在此，便于评审与测试）。
func (s *SceneMenuService) validate(ctx context.Context, tx pgx.Tx, tenantID int64,
	menu SceneMenuInput, index int) (repository.SceneMenu, error) {
	position := index + 1
	sceneCode := strings.TrimSpace(menu.SceneCode)
	title := strings.TrimSpace(menu.Title)
	if sceneCode == "" || title == "" {
		return repository.SceneMenu{}, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"第 %d 条菜单缺少 scene_code 或 title（两者都是必填，scene_code 用于幂等覆盖）", position)
	}
	kind := strings.TrimSpace(menu.TargetKind)
	if kind == "" {
		kind = "internal_route"
	}
	target := strings.TrimSpace(menu.Target)
	if target == "" {
		return repository.SceneMenu{}, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"第 %d 条菜单缺少 target", position)
	}
	switch kind {
	case "internal_route":
		if !isAllowedInternalRoute(target) {
			return repository.SceneMenu{}, apperr.Newf(apperr.CodeCommonInvalidArgument,
				"第 %d 条菜单的 target %q 不在平台路由白名单内：场景菜单只能指向平台已有页面"+
					"（如 /qc/runs、/batch/list），新增页面需先在平台侧登记白名单", position, target)
		}
	case "external_url":
		if !strings.HasPrefix(target, "https://") {
			return repository.SceneMenu{}, apperr.Newf(apperr.CodeCommonInvalidArgument,
				"第 %d 条菜单是外部链接，必须使用 https（http 明文不允许，避免中间人篡改跳转目标）", position)
		}
	default:
		return repository.SceneMenu{}, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"第 %d 条菜单的 target_kind 非法：%s（只能是 internal_route / external_url）", position, kind)
	}

	permission := strings.TrimSpace(menu.PermissionCode)
	if permission != "" {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM permissions WHERE code = $1)`,
			permission).Scan(&exists); err != nil {
			return repository.SceneMenu{}, fmt.Errorf("校验权限点失败: %w", err)
		}
		if !exists {
			return repository.SceneMenu{}, apperr.Newf(apperr.CodeCommonInvalidArgument,
				"第 %d 条菜单声明的权限点 %q 在平台中不存在：请先由平台侧建立该权限点，"+
					"否则菜单会出现「谁都能点、点开无权限」的空入口", position, permission)
		}
	}

	enabled := true
	if menu.IsEnabled != nil {
		enabled = *menu.IsEnabled
	}
	return repository.SceneMenu{
		TenantID: tenantID, SceneCode: sceneCode, Title: title,
		GroupTitle: strings.TrimSpace(menu.GroupTitle), Icon: strings.TrimSpace(menu.Icon),
		TargetKind: kind, Target: target, PermissionCode: permission,
		SortOrder: menu.SortOrder, IsEnabled: enabled,
		OrgUnitScopeIDs: menu.OrgUnitScopeIDs,
	}, nil
}

// ListSceneMenus 供前端渲染菜单：只返回启用项，并按**权限 + 机构**过滤。
//
// 机构维度口径（迁移 000024）：
//   - 菜单未声明机构范围（NULL/空）→ 全租户可见；
//   - 菜单声明了范围 → 与用户机构范围有交集才可见；
//   - 用户是"全租户"范围（orgUnitIDs 为空）→ 视为可见（不因未分配机构而看不到菜单）。
func (s *SceneMenuService) ListSceneMenus(ctx context.Context, tenantID int64,
	orgUnitIDs []int64, can func(string) bool) ([]repository.SceneMenu, error) {
	if tenantID <= 0 {
		// 平台管理员未指定租户时返回空菜单（而非报错）：菜单渲染失败不该让整页崩掉。
		return []repository.SceneMenu{}, nil
	}
	var items []repository.SceneMenu
	err := database.WithTx(ctx, s.pool, database.TenantScope(tenantID), func(tx pgx.Tx) error {
		list, err := s.config.ListSceneMenus(ctx, tx, tenantID, true)
		if err != nil {
			return err
		}
		items = list
		return nil
	})
	if err != nil {
		return nil, wrapSceneMenuError(err, "查询场景菜单失败")
	}
	filtered := make([]repository.SceneMenu, 0, len(items))
	for _, item := range items {
		// 权限过滤：无权限的菜单不返回（避免"点开 403"的空入口）
		if item.PermissionCode != "" && !can(item.PermissionCode) {
			continue
		}
		// 机构过滤：未声明范围=全租户可见；声明了则需与用户机构范围有交集。
		if !visibleToOrgUnits(item.OrgUnitScopeIDs, orgUnitIDs) {
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered, nil
}

// visibleToOrgUnits 判断菜单的机构范围是否覆盖用户（口径见 ListSceneMenus 注释）。
func visibleToOrgUnits(scope, userOrgUnits []int64) bool {
	if len(scope) == 0 {
		return true
	}
	if len(userOrgUnits) == 0 {
		// 用户为"全租户"范围：可见（否则未分配机构的账号会看不到任何有范围的菜单）。
		return true
	}
	allowed := make(map[int64]struct{}, len(scope))
	for _, id := range scope {
		allowed[id] = struct{}{}
	}
	for _, id := range userOrgUnits {
		if _, ok := allowed[id]; ok {
			return true
		}
	}
	return false
}

// isAllowedInternalRoute 判断平台内路由是否在白名单内。
func isAllowedInternalRoute(target string) bool {
	if !strings.HasPrefix(target, "/") {
		return false
	}
	bare := strings.SplitN(target, "?", 2)[0]
	for _, prefix := range internalRoutePrefixes {
		if bare == prefix || strings.HasPrefix(bare, prefix) {
			return true
		}
	}
	return false
}

// wrapSceneMenuError 保留业务错误语义（校验类错误直接透传，内部错误加包装）。
func wrapSceneMenuError(err error, message string) error {
	if err == nil {
		return nil
	}
	if code := apperr.CodeOf(err); code != apperr.CodeCommonInternal {
		return err
	}
	return apperr.Wrap(apperr.CodeCommonInternal, message, err)
}
