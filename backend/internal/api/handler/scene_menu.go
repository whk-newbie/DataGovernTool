// 场景菜单的用户侧查询（25 §三）：前端据此在侧边栏渲染"业务场景"分组。
package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/api/dto"
	"github.com/whk-newbie/data-governance-platform/backend/internal/api/middleware"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
)

// ListSceneMenus 处理 GET /api/v1/scene-menus。
//
// 登录即可访问：菜单本身不含敏感数据，**内容已按当前用户权限过滤**；
// 若整体要求某权限，普通用户会看不到自己该看到的业务场景。
func (h *QcHandler) ListSceneMenus(c *gin.Context) {
	tenantID, _, _, err := middleware.ResolveTenant(c)
	if err != nil {
		// 平台管理员未选租户时返回空菜单，而不是报错：导航渲染失败不该让整页不可用。
		dto.OK(c, gin.H{"items": []dto.SceneMenuResponse{}})
		return
	}
	claims := middleware.ClaimsFrom(c)
	items, listErr := h.scenes.ListSceneMenus(c.Request.Context(), tenantID, claims.OrgUnitScopes,
		func(code string) bool { return middleware.HasPermission(claims, code) })
	if listErr != nil {
		dto.Fail(c, listErr)
		return
	}
	out := make([]dto.SceneMenuResponse, 0, len(items))
	for _, item := range items {
		out = append(out, dto.SceneMenuResponse{
			SceneCode: item.SceneCode, Title: item.Title, GroupTitle: item.GroupTitle,
			Icon: item.Icon, TargetKind: item.TargetKind, Target: item.Target,
			SortOrder: item.SortOrder, Source: item.Source,
		})
	}
	_ = apperr.CodeCommonInternal
	dto.OK(c, gin.H{"items": out})
}
