// 目标租户解析的表驱动用例（19 §4.4 权限层级口径）。
//
// 覆盖业务方确认的三层级行为：
//
//	平台管理员（padm）  → 可管理任意租户，但**必须显式选择目标租户**（否则给出可操作提示）
//	租户管理员/普通用户 → 只能操作自身租户；显式指定他人租户 → 403（越权留痕）
//
// 为什么用表驱动：这三种情形是**接口准入的公共契约**，后续任何新增租户级入口都依赖它；
// 写死几个 if 的用例在参数组合增多后容易漏（此前逐 handler 改造漏过一次，见 30 号 M9 条目）。
package middleware

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/token"
)

// newTenantScopeContext 构造带会话声明与可选目标租户头的测试上下文。
func newTenantScopeContext(claims *token.Claims, header string, queryTenant string) *gin.Context {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	url := "/api/v1/qc/rules"
	if queryTenant != "" {
		url += "?tenant_id=" + queryTenant
	}
	c.Request = httptest.NewRequest("POST", url, nil)
	if header != "" {
		c.Request.Header.Set(HeaderTargetTenant, header)
	}
	if claims != nil {
		c.Set(ContextClaims, claims)
	}
	return c
}

func TestResolveTenantTableDriven(t *testing.T) {
	cases := []struct {
		name         string
		claims       *token.Claims
		header       string
		queryTenant  string
		wantTenant   int64
		wantCross    bool
		wantErrCode  apperr.Code
		wantContains string
	}{
		{
			name:        "未登录：拒绝",
			claims:      nil,
			wantErrCode: apperr.CodeAuthUnauthorized,
		},
		{
			name:       "平台管理员 + 目标租户：放行且标记跨租户",
			claims:     &token.Claims{TenantID: 1, IsPlatformAdmin: true},
			header:     "7",
			wantTenant: 7,
			wantCross:  true,
		},
		{
			name:       "平台管理员 + 自身租户：放行且不算跨租户",
			claims:     &token.Claims{TenantID: 3, IsPlatformAdmin: true},
			header:     "3",
			wantTenant: 3,
			wantCross:  false,
		},
		{
			name:         "平台管理员未指定目标租户：给出可操作提示",
			claims:       &token.Claims{TenantID: 1, IsPlatformAdmin: true},
			wantErrCode:  apperr.CodeCommonInvalidArgument,
			wantContains: "需先选择目标租户",
		},
		{
			name:         "平台管理员目标租户非法：明确拒绝",
			claims:       &token.Claims{TenantID: 1, IsPlatformAdmin: true},
			header:       "abc",
			wantErrCode:  apperr.CodeCommonInvalidArgument,
			wantContains: "目标租户非法",
		},
		{
			name:        "平台管理员可用查询参数指定目标租户",
			claims:      &token.Claims{TenantID: 1, IsPlatformAdmin: true},
			queryTenant: "9",
			wantTenant:  9,
			wantCross:   true,
		},
		{
			name:       "租户管理员不带头：锁自身租户",
			claims:     &token.Claims{TenantID: 5},
			wantTenant: 5,
			wantCross:  false,
		},
		{
			name:       "租户管理员指定自身租户：放行",
			claims:     &token.Claims{TenantID: 5},
			header:     "5",
			wantTenant: 5,
			wantCross:  false,
		},
		{
			name:         "租户管理员指定他人租户：越权拒绝",
			claims:       &token.Claims{TenantID: 5},
			header:       "6",
			wantErrCode:  apperr.CodePermissionDenied,
			wantContains: "跨租户操作仅平台管理员可用",
		},
		{
			name:         "会话缺租户上下文：要求重新登录",
			claims:       &token.Claims{TenantID: 0},
			wantErrCode:  apperr.CodeAuthUnauthorized,
			wantContains: "缺少租户上下文",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newTenantScopeContext(tc.claims, tc.header, tc.queryTenant)
			tenantID, target, crossTenant, err := ResolveTenant(c)

			if tc.wantErrCode != "" {
				if err == nil {
					t.Fatalf("应返回错误 %s，实际成功（tenant=%d）", tc.wantErrCode, tenantID)
				}
				if code := apperr.CodeOf(err); code != tc.wantErrCode {
					t.Fatalf("错误码应为 %s，实际 %s（%v）", tc.wantErrCode, code, err)
				}
				if tc.wantContains != "" && !strings.Contains(err.Error(), tc.wantContains) {
					t.Fatalf("错误信息应包含 %q，实际 %q", tc.wantContains, err.Error())
				}
				return
			}

			if err != nil {
				t.Fatalf("不应报错，实际: %v", err)
			}
			if tenantID != tc.wantTenant {
				t.Fatalf("租户应为 %d，实际 %d", tc.wantTenant, tenantID)
			}
			if crossTenant != tc.wantCross {
				t.Fatalf("跨租户标记应为 %v，实际 %v", tc.wantCross, crossTenant)
			}
			// 契约：target 仅在平台管理员解析成功时回传（即使目标等于自身租户），
			// 供调用方在跨租户时补审计 target_tenant_id（19 §4.3）；
			// 租户账号锁自身租户，不涉及跨租户语义，故 target 为 nil。
			if tc.claims.IsPlatformAdmin {
				if target == nil || *target != tc.wantTenant {
					t.Fatalf("平台管理员应回传目标租户 %d，实际 %v", tc.wantTenant, target)
				}
			} else if target != nil {
				t.Fatalf("租户账号不应回传 target，实际 %d", *target)
			}
			wantCrossFlag := tc.claims.IsPlatformAdmin && tc.wantTenant != tc.claims.TenantID
			if crossTenant != wantCrossFlag {
				t.Fatalf("跨租户标记应为 %v，实际 %v", wantCrossFlag, crossTenant)
			}
		})
	}
}
