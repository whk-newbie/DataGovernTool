//go:build integration

package integration

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/testresidue"
)

// testAssetSequence 让同一进程内生成的测试资产码在时间戳之外再带一个递增序号，
// 避免同一纳秒内多次调用产生重复资产码。
var testAssetSequence atomic.Int64

// uniqueTestAssetCode 生成带显式测试标记（it_ 前缀 + 数字后缀）的唯一资产码，并注册 t.Cleanup 自动回收。
//
// 回收动作与 cmd/cleanup-test-residue 共用 internal/testresidue 的识别/清理逻辑：
// 只清理本次用例显式生成的资产码（不按前缀扫描），因此不会影响其它用例或业务资产。
// 清理失败只记录日志，不改变用例本身的通过/失败语义。
func uniqueTestAssetCode(t *testing.T, prefix string) string {
	t.Helper()
	prefix = strings.TrimPrefix(strings.TrimSpace(prefix), "it_")
	if prefix == "" {
		prefix = "asset"
	}
	code := fmt.Sprintf("it_%s_%d_%d", prefix, time.Now().UnixNano()%1_000_000_000, testAssetSequence.Add(1))
	registerTestAssetCleanup(t, code)
	return code
}

// registerTestAssetCleanup 在用例结束时清理指定资产码的 capture 表/qc_scope 视图/测试元数据。
//
// 调试用：设置 DGP_TEST_KEEP_RESIDUE=1 可保留本次用例的测试资产（用于验证 cleanup-test-residue 工具）。
func registerTestAssetCleanup(t *testing.T, code string) {
	t.Helper()
	t.Cleanup(func() {
		if os.Getenv("DGP_TEST_KEEP_RESIDUE") == "1" {
			t.Logf("DGP_TEST_KEEP_RESIDUE=1：保留测试资产 %s（调试用）", code)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		pool, err := pgxpool.New(ctx, envOr("DGP_TEST_DSN", "postgres://app:app@localhost:5432/rpa_governance?sslmode=disable"))
		if err != nil {
			t.Logf("清理测试资产 %s：连接 PostgreSQL 失败（残留可能仍在）: %v", code, err)
			return
		}
		defer pool.Close()
		if err := testresidue.CleanupCodes(ctx, pool, []string{code}, testresidue.DefaultMatchOptions()); err != nil {
			t.Logf("清理测试资产 %s 未完全成功（可用 make cleanup-test-residue 复查）: %v", code, err)
		}
	})
}
