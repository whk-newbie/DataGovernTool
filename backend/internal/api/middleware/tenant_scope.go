// Package middleware 的"目标租户"解析（19 §4.4 权限层级口径）。
//
// 层级（业务方 2026-10-01 确认）：
//
//	平台管理员（padm）  → 全部权限 + 可管理任意租户；租户级操作需**显式选择目标租户**
//	租户管理员/普通用户 → 只能操作自身租户；显式指定其它租户 → 403（越权尝试必须留痕）
//
// 为什么需要它：平台管理员的会话是**平台范围**（scope.TenantID=0），而大量接口是租户级写操作
// （写 `tenant_id` 外键）。此前直接拿 0 去写 → 外键约束 500（实测 `/qc/packages/export`）。
// 正确做法不是拒绝平台管理员，而是让它在请求里带上目标租户。
//
// 约定：请求头 `X-Dgp-Tenant: <tenant_id>`；为便于直接 curl/分享链接，也接受查询参数 `tenant_id`。
package middleware

import (
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
)

// HeaderTargetTenant 是平台管理员指定目标租户的请求头（19 §4.4）。
const HeaderTargetTenant = "X-Dgp-Tenant"

// ResolveTenant 解析本次请求应使用的租户 id（19 §4.4）。
//
// 返回错误时调用方应直接 `dto.Fail(c, err)`——错误码与文案都已按"可操作"写好：
//   - 平台管理员未指定目标租户 → 400（提示怎么指定）；
//   - 非平台管理员指定了他人租户 → 403（越权尝试，调用方应记审计）。
//
// 返回值契约（有表驱动用例固化，见 tenant_scope_test.go）：
//   - `target` 仅在**平台管理员**解析成功时非 nil（即使目标等于自身租户）；
//     租户账号锁自身租户，不涉及跨租户语义，故为 nil；
//   - `crossTenant=true` 表示"平台管理员正在操作**别的**租户"，调用方据此在审计里补
//     `target_tenant_id`（19 §4.3：平台账号动了租户数据必须查得出动了谁）。
func ResolveTenant(c *gin.Context) (tenantID int64, target *int64, crossTenant bool, err error) {
	claims := ClaimsFrom(c)
	if claims == nil {
		return 0, nil, false, apperr.New(apperr.CodeAuthUnauthorized, "未登录")
	}
	// 请求指定的目标租户（header 优先，其次查询参数）。
	raw := strings.TrimSpace(c.GetHeader(HeaderTargetTenant))
	if raw == "" {
		raw = strings.TrimSpace(c.Query("tenant_id"))
	}
	requested := int64(0)
	if raw != "" {
		parsed, parseErr := strconv.ParseInt(raw, 10, 64)
		if parseErr != nil || parsed <= 0 {
			return 0, nil, false, apperr.Newf(apperr.CodeCommonInvalidArgument,
				"目标租户非法：%s（应为正整数，通过请求头 %s 或查询参数 tenant_id 指定）", raw, HeaderTargetTenant)
		}
		requested = parsed
	}

	if claims.IsPlatformAdmin {
		if requested == 0 {
			return 0, nil, false, apperr.Newf(apperr.CodeCommonInvalidArgument,
				"平台管理员需先选择目标租户：请通过请求头 %s（或查询参数 tenant_id）指定要操作的租户", HeaderTargetTenant)
		}
		value := requested
		// 平台管理员的自身租户若与目标一致，不算跨租户。
		return value, &value, claims.TenantID != value, nil
	}

	// 非平台管理员：只能操作自身租户。
	if claims.TenantID <= 0 {
		return 0, nil, false, apperr.New(apperr.CodeAuthUnauthorized, "会话缺少租户上下文，请重新登录")
	}
	if requested != 0 && requested != claims.TenantID {
		return 0, nil, false, apperr.Newf(apperr.CodePermissionDenied,
			"无权操作租户 %d：当前账号属于租户 %d（跨租户操作仅平台管理员可用）", requested, claims.TenantID)
	}
	return claims.TenantID, nil, false, nil
}
