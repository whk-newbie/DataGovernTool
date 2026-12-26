package testresidue

import (
	"fmt"
	"strings"
)

// ApplyOptions 是 apply 前置校验所需的上下文（全部来自实际连接与显式参数）。
type ApplyOptions struct {
	// Apply 为 false 表示 dry-run（永远允许）。
	Apply bool
	// ConfirmDatabase 是操作者显式输入的当前库名，必须与 Database 完全一致。
	ConfirmDatabase string
	// AllowProduction 放行“看起来像生产环境”的库/环境（需操作者显式承担风险）。
	AllowProduction bool
	// AllowNonLocal 放行非本机 DSN 主机（默认只允许本机/Unix socket 的 apply）。
	AllowNonLocal bool
	// Database 来自 SELECT current_database()。
	Database string
	// Host 来自实际 DSN 解析结果。
	Host string
	// Environment 是 DGP_ENV / APP_ENV / GO_ENV / ENVIRONMENT 等环境提示（取第一个非空值）。
	Environment string
	// RoleBypassesRLS 表示当前连接角色是超级用户或带 BYPASSRLS：
	// 多数表启用了 FORCE RLS，非绕过角色执行清理会静默删 0 行或看不到待删数据，因此 apply 要求此条件。
	RoleBypassesRLS bool
}

// ValidateApplyOptions 做 apply 前置校验；dry-run 始终放行。
//
// 保护层次（从外到内）：
//  1. 必须显式 --apply；
//  2. 必须显式 --confirm-database=<当前连接的库名>，且与实际库名完全一致；
//  3. 环境变量提示为生产、库名含 prod/production 时默认拒绝；
//  4. DSN 主机不是本机（localhost / 127.0.0.1 / ::1 / Unix socket）时默认拒绝；
//  5. 连接角色必须能绕过 RLS（超级用户或 BYPASSRLS），否则清理结果不可靠。
//
// 这些检查不能替代操作者对目标库的确认，只用于防止“顺手把开发清理命令跑到了生产连接上”。
func ValidateApplyOptions(o ApplyOptions) error {
	if !o.Apply {
		return nil
	}
	if strings.TrimSpace(o.ConfirmDatabase) == "" {
		return fmt.Errorf("apply 必须同时提供 --confirm-database=<当前库名>（防误删确认）；未提供时拒绝执行")
	}
	if strings.TrimSpace(o.Database) == "" {
		return fmt.Errorf("无法确定当前连接的数据库名，拒绝 apply")
	}
	if o.ConfirmDatabase != o.Database {
		return fmt.Errorf("--confirm-database=%q 与实际连接库名 %q 不一致，拒绝执行", o.ConfirmDatabase, o.Database)
	}
	if env := strings.TrimSpace(o.Environment); env != "" && isProductionEnvironment(env) && !o.AllowProduction {
		return fmt.Errorf("环境变量 %q 看起来是生产环境，默认拒绝 apply；确认是开发库请显式加 --allow-production", env)
	}
	if isProductionDatabaseName(o.Database) && !o.AllowProduction {
		return fmt.Errorf("库名 %q 看起来是生产库，默认拒绝 apply；确认是开发库请显式加 --allow-production", o.Database)
	}
	if !isLocalHost(o.Host) && !o.AllowNonLocal {
		return fmt.Errorf("DSN 主机 %q 不是本机地址，默认拒绝 apply（只允许 localhost / 127.0.0.1 / ::1 / Unix socket）；确认是开发库请显式加 --allow-non-local", o.Host)
	}
	if !o.RoleBypassesRLS {
		return fmt.Errorf("当前连接角色不具备超级用户或 BYPASSRLS：多数表启用了 FORCE RLS，清理可能删 0 行或找不到数据；请改用开发库属主/超级用户连接")
	}
	return nil
}

func isProductionEnvironment(env string) bool {
	lower := strings.ToLower(strings.TrimSpace(env))
	if lower == "" {
		return false
	}
	switch lower {
	case "prod", "production", "prd", "release", "live":
		return true
	}
	return strings.HasPrefix(lower, "prod-") || strings.HasPrefix(lower, "prod_") ||
		strings.HasPrefix(lower, "production-") || strings.HasPrefix(lower, "production_")
}

func isProductionDatabaseName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return strings.Contains(lower, "prod") || strings.Contains(lower, "production")
}

func isLocalHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return true
	}
	switch h {
	case "localhost", "127.0.0.1", "::1", "[::1]", "0.0.0.0":
		return true
	}
	// Unix domain socket 目录（pgx 在未指定 host 时默认 /var/run/postgresql 或 /tmp）。
	return strings.HasPrefix(h, "/")
}
