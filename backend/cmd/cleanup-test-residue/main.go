// Command cleanup-test-residue 安全清理开发库中集成测试残留的 capture_* 表、RLS 策略与测试元数据。
//
// 背景：集成测试会为每个测试资产建 capture_<asset_code> 表（16 个 HASH 分区 + 2 条 RLS 策略 +
// qc_scope 视图）且默认不回收，长期累积后 dev 库曾出现约 2.4 万张 capture 关系 / 2760 条策略，
// 在默认 max_locks_per_transaction 下触发 53200。deploy/docker-compose.dev.yml 提高上限只是兜底，
// 本命令用于根治清理（30 号“开发库测试残留清理”条目）。
//
// 安全设计：
//   - 默认 dry-run（只读），显式 -apply 才执行；
//   - -apply 必须同时提供 -confirm-database=<当前连接库名>，且拒绝生产环境/远程主机/无 RLS 绕过角色；
//   - 仅按“测试资产码前缀 + 数字后缀 + 15 §3.4 治理列模板 + 无其它依赖视图”识别，不按 capture_ 泛删；
//   - 每个对象一个事务；DROP 不使用 CASCADE；先删 RLS 策略/qc_scope 视图再删 capture 父表（子分区自动删除），
//     最后删除该测试资产直接拥有的元数据；
//   - 非测试 capture 表、无法识别的孤立表一律保留并在 dry-run 中列出。
//
// 用法（在 backend 目录）：
//
//	go run ./cmd/cleanup-test-residue                       # dry-run
//	go run ./cmd/cleanup-test-residue -apply -confirm-database=rpa_governance
//
// DSN 优先级：-dsn > DGP_TEST_DSN > postgres://app:app@localhost:5432/rpa_governance?sslmode=disable。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/testresidue"
)

const defaultDevDSN = "postgres://app:app@localhost:5432/rpa_governance?sslmode=disable"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "✖", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		dsn             = flag.String("dsn", "", "PostgreSQL DSN（默认读取 DGP_TEST_DSN，否则使用本地开发库默认连接串）")
		apply           = flag.Bool("apply", false, "真正执行清理（默认 false：dry-run，只读）")
		confirmDatabase = flag.String("confirm-database", "", "apply 时必须显式提供当前连接库名，且与 SELECT current_database() 完全一致")
		allowProduction = flag.Bool("allow-production", false, "放行被判定为生产环境的库（默认拒绝；仅确认是开发库时使用）")
		allowNonLocal   = flag.Bool("allow-non-local", false, "放行非本机 DSN 主机（默认只允许本机/Unix socket 的 apply）")
		prefix          = flag.String("prefix", "", "逗号分隔的测试资产码前缀（默认使用内置清单，见 internal/testresidue/rules.go）")
		allowAnySuffix  = flag.Bool("allow-any-suffix", false, "不要求资产码以 _<数字> 结尾（用于人工复核后纳入旧残留）")
		sample          = flag.Int("sample", 10, "每类展示的样例数量")
		showSQL         = flag.Bool("show-sql", false, "dry-run 时展示样例对象将执行的 SQL")
	)
	flag.Parse()

	match := testresidue.DefaultMatchOptions()
	if strings.TrimSpace(*prefix) != "" {
		prefixes, err := testresidue.ParsePrefixList(*prefix)
		if err != nil {
			return err
		}
		match.Prefixes = prefixes
	}
	match.AllowAnySuffix = *allowAnySuffix

	resolvedDSN := strings.TrimSpace(*dsn)
	if resolvedDSN == "" {
		resolvedDSN = strings.TrimSpace(os.Getenv("DGP_TEST_DSN"))
	}
	if resolvedDSN == "" {
		resolvedDSN = defaultDevDSN
	}
	poolCfg, err := pgxpool.ParseConfig(resolvedDSN)
	if err != nil {
		return fmt.Errorf("解析 DSN 失败: %w", err)
	}

	ctx := context.Background()
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return fmt.Errorf("创建数据库连接池失败: %w", err)
	}
	defer pool.Close()

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		return fmt.Errorf("连接 PostgreSQL 失败（开发库是否已启动？先执行 make dev-up）: %w", err)
	}

	plan, err := testresidue.Discover(ctx, pool, testresidue.DiscoverOptions{Match: match})
	if err != nil {
		return err
	}
	plan.Host = poolCfg.ConnConfig.Host

	// apply 的显式确认与生产/远程/权限保护必须在任何写操作之前完成。
	guard := testresidue.ApplyOptions{
		Apply:           *apply,
		ConfirmDatabase: *confirmDatabase,
		AllowProduction: *allowProduction,
		AllowNonLocal:   *allowNonLocal,
		Database:        plan.Database,
		Host:            plan.Host,
		Environment:     productionEnvironmentHint(),
		RoleBypassesRLS: plan.RoleBypassesRLS,
	}
	if err := testresidue.ValidateApplyOptions(guard); err != nil {
		return err
	}

	printPlan(plan, *sample, *showSQL, *apply)
	if !*apply {
		fmt.Println("\nDRY-RUN 完成：未修改任何对象。确认无误后执行：")
		fmt.Printf("  go run ./cmd/cleanup-test-residue -apply -confirm-database=%s\n", plan.Database)
		fmt.Println("  （自定义 DSN 请同时加 -dsn 或设置 DGP_TEST_DSN；也可用 make cleanup-test-residue APPLY=1 CONFIRM_DB=<库名>）")
		return nil
	}

	fmt.Printf("\nAPPLY：目标库 %s @ %s，确认库名 %s 已匹配，开始逐个对象清理（每个对象一个事务）...\n",
		plan.Database, hostForDisplay(plan.Host), plan.Database)
	report, applyErr := testresidue.Apply(ctx, pool, plan)
	printApplyReport(report)
	return applyErr
}

func productionEnvironmentHint() string {
	for _, key := range []string{"DGP_ENV", "APP_ENV", "GO_ENV", "ENVIRONMENT"} {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			return value
		}
	}
	return ""
}

func hostForDisplay(host string) string {
	if strings.TrimSpace(host) == "" {
		return "本地 socket"
	}
	return host
}

func suffixRule(allowAnySuffix bool) string {
	if allowAnySuffix {
		return "（-allow-any-suffix：不要求数字后缀，仅限人工复核后的旧残留）"
	}
	return " 且以 _<数字> 结尾"
}

func printPlan(plan *testresidue.Plan, sample int, showSQL, apply bool) {
	mode := "DRY-RUN（只读，不修改任何对象）"
	if apply {
		mode = "APPLY（将修改数据库）"
	}
	fmt.Println("开发库测试残留清理")
	fmt.Printf("  目标库: %s @ %s（用户 %s，PostgreSQL %s）\n",
		plan.Database, hostForDisplay(plan.Host), plan.CurrentUser, plan.ServerVersion)
	fmt.Printf("  模式: %s\n", mode)
	fmt.Printf("  识别规则: 资产码前缀 [%s]%s；capture 表须具备 15 §3.4 治理列，且除 qc_scope 视图外无其它依赖视图\n",
		strings.Join(plan.Match.Prefixes, ", "), suffixRule(plan.Match.AllowAnySuffix))
	if !plan.RoleBypassesRLS {
		fmt.Println("  ⚠ 当前角色不具备超级用户/BYPASSRLS：dry-run 统计可能受 FORCE RLS 影响，apply 会被拒绝")
	}

	fmt.Println("  识别结果:")
	fmt.Printf("    测试资产（data_assets.code 命中规则）: %d 个（可清理 %d，跳过 %d）\n",
		plan.Stats.MatchedAssets, plan.Stats.CleanableLinked, plan.Stats.SkippedLinked)
	fmt.Printf("    孤立 capture 表（无资产记录，名称+结构命中）: %d 个（可清理 %d，跳过 %d）\n",
		plan.Stats.OrphanTables, plan.Stats.CleanableOrphanTables, plan.Stats.SkippedOrphans)
	fmt.Printf("    孤立 qc_scope 视图（无资产记录、无 capture 表）: %d 个（可清理 %d）\n",
		plan.Stats.CleanableViews, plan.Stats.CleanableViews)
	fmt.Printf("    孤立测试元数据（无资产/表/视图，仅 asset_code 关联）: %d 个（将清理）\n",
		plan.Stats.MetadataOnlyCodes)
	fmt.Printf("    保留的非测试/未识别 capture 表: %d 个\n", plan.Stats.NonTestTables)

	fmt.Println("  将清理:")
	fmt.Printf("    capture 父表: %d 个（含 HASH 子分区 %d 个；DROP TABLE 自动级联子分区）\n",
		plan.Stats.CaptureTables, plan.Stats.Partitions)
	fmt.Printf("    RLS 策略: %d 条（先显式 DROP POLICY，再 DROP TABLE）\n", plan.Stats.Policies)
	fmt.Printf("    qc_scope 视图: %d 个（先 DROP VIEW 再 DROP TABLE）\n", plan.Stats.QCScopeViews)
	fmt.Printf("    测试元数据: 合计 %d 行\n", plan.Stats.MetadataTotal)
	printMetadataRows("      ", plan.Stats.MetadataRows, 0)

	if len(plan.UnknownForeignKeys) > 0 {
		fmt.Printf("  ⚠ 未纳入清理清单的外键子表: %s（apply 将拒绝执行，请先同步更新清理工具）\n",
			strings.Join(plan.UnknownForeignKeys, ", "))
	}

	var linked, orphans []testresidue.Candidate
	for _, candidate := range plan.Candidates {
		if candidate.Linked {
			linked = append(linked, candidate)
		} else {
			orphans = append(orphans, candidate)
		}
	}
	printCandidateSamples("关联测试资产可清理样例", linked, sample, showSQL)
	printCandidateSamples("孤立残留（表/视图/元数据）可清理样例", orphans, sample, showSQL)
	printSkippedSamples(plan.Skipped, sample)
	if len(plan.NonTestTables) > 0 {
		fmt.Printf("  非测试 capture 表样例（保留，前 %d 个）: %s\n",
			atMost(sample, len(plan.NonTestTables)), strings.Join(firstN(plan.NonTestTables, sample), ", "))
	}
}

func printMetadataRows(indent string, rows map[string]int64, limit int) {
	if len(rows) == 0 {
		return
	}
	names := testresidue.MetadataTableNames()
	parts := make([]string, 0, len(names))
	for _, name := range names {
		count := rows[name]
		if count == 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s=%d", name, count))
		if limit > 0 && len(parts) >= limit {
			break
		}
	}
	if len(parts) > 0 {
		fmt.Printf("%s元数据明细: %s\n", indent, strings.Join(parts, "、"))
	}
}

func printCandidateSamples(title string, candidates []testresidue.Candidate, sample int, showSQL bool) {
	if len(candidates) == 0 {
		return
	}
	shown := atMost(sample, len(candidates))
	if shown == 0 {
		return
	}
	fmt.Printf("  %s（前 %d 个，共 %d 个）:\n", title, shown, len(candidates))
	for index, candidate := range candidates {
		if index >= shown {
			break
		}
		fmt.Println("    " + candidateLine(candidate))
		if showSQL {
			statements, err := testresidue.BuildStatements(candidate)
			if err != nil {
				fmt.Printf("        SQL 生成失败: %v\n", err)
				continue
			}
			for _, statement := range statements {
				fmt.Printf("        SQL: %s\n", strings.Join(strings.Fields(statement.SQL), " "))
			}
		}
	}
}

func candidateLine(candidate testresidue.Candidate) string {
	kind := "孤立 qc_scope 视图"
	switch {
	case candidate.Linked:
		kind = "关联测试资产"
	case candidate.TableExists:
		kind = "孤立 capture 表"
	case !candidate.ViewExists && candidate.CodeMetadata:
		kind = "孤立测试元数据"
	}
	if !candidate.Linked && !candidate.TableExists && !candidate.ViewExists && candidate.CodeMetadata {
		return fmt.Sprintf("[%s] %s", kind, candidate.AssetCode)
	}
	details := make([]string, 0, 3)
	if candidate.TableExists {
		details = append(details, fmt.Sprintf("%d 个子分区", candidate.PartitionCount))
		details = append(details, fmt.Sprintf("%d 条 RLS 策略", len(candidate.PolicyNames)))
	}
	if candidate.ViewExists {
		details = append(details, "qc_scope 视图")
	}
	if len(details) == 0 {
		return fmt.Sprintf("[%s] %s → %s", kind, candidate.AssetCode, candidate.CaptureTable)
	}
	return fmt.Sprintf("[%s] %s → %s（%s）", kind, candidate.AssetCode, candidate.CaptureTable, strings.Join(details, "、"))
}

func printSkippedSamples(skipped []testresidue.Candidate, sample int) {
	if len(skipped) == 0 {
		return
	}
	shown := atMost(sample, len(skipped))
	if shown == 0 {
		return
	}
	fmt.Printf("  保留/跳过（前 %d 个，共 %d 个，需人工复核）:\n", shown, len(skipped))
	for index, candidate := range skipped {
		if index >= shown {
			break
		}
		kind := "命中表名的孤立表"
		if candidate.Linked {
			kind = "命中规则的测试资产"
		}
		fmt.Printf("    [%s] %s（%s）：%s\n", kind, candidate.AssetCode, candidate.CaptureTable, candidate.SkipReason)
	}
}

func printApplyReport(report *testresidue.ApplyReport) {
	if report == nil {
		return
	}
	fmt.Println("\n清理结果:")
	fmt.Printf("  对象: 尝试 %d，成功 %d，失败 %d\n", report.Attempted, report.Cleaned, report.Failed)
	fmt.Printf("  DROP capture 父表 %d 个（子分区 %d 个）、RLS 策略 %d 条、qc_scope 视图 %d 个\n",
		report.TablesDropped, report.PartitionsDropped, report.PoliciesDropped, report.ViewsDropped)
	fmt.Printf("  删除测试元数据 %d 行\n", report.MetadataRows)
	printMetadataRows("    ", report.MetadataByTable, 0)
	for _, failure := range report.Failures {
		fmt.Printf("  ✖ %s（%s）: %s\n", failure.AssetCode, failure.CaptureTable, failure.Error)
	}
}

func atMost(limit, total int) int {
	if limit < 0 {
		return 0
	}
	if limit > total {
		return total
	}
	return limit
}

func firstN(values []string, n int) []string {
	if n <= 0 {
		return nil
	}
	if n > len(values) {
		n = len(values)
	}
	return values[:n]
}
