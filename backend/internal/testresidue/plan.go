package testresidue

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
)

// skipNoResidue 是 InspectCode 对“该资产码没有任何残留”的显式标记（调用方按 no-op 处理）。
const skipNoResidue = "no-residue"

// querier 抽象 *pgxpool.Pool 与 pgx.Tx 的只读查询能力（便于在事务内复核状态）。
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// governanceColumnNames 是 15 §3.4 capture_* 表的治理列（必须全部存在才视为规范采集表）。
// 仅用于结构校验，不用于生成建表 DDL（建表模板见 internal/domain/contract/ddl.go）。
var governanceColumnNames = []string{
	"id", "tenant_id", "org_unit_id", "capture_batch_id", "source_system", "source_record_id",
	"data_contract_version", "capture_task_result_id", "content_hash", "captured_at", "created_at", "updated_at",
}

// handledForeignKeyChildTables 是清理逻辑会显式处理的、引用 data_assets / data_contract_versions 的子表。
// 若迁移新增了其它外键子表而工具未同步更新，apply 会拒绝执行，避免删除资产时被 FK 阻塞或漏删。
var handledForeignKeyChildTables = map[string]struct{}{
	"data_contract_versions":           {},
	"data_contract_version_fields":     {},
	"data_asset_storage_bindings":      {},
	"workflow_asset_bindings":          {},
	"capture_mapping_profile_versions": {},
	"tenant_asset_bindings":            {},
}

// DiscoverOptions 控制残留发现。
type DiscoverOptions struct {
	Match MatchOptions
}

// PlanStats 是 dry-run / apply 报告用的统计。
type PlanStats struct {
	// MatchedAssets 是 data_assets.code 命中识别规则的资产数（可清理 + 跳过）。
	MatchedAssets int
	// CleanableLinked 是可清理的关联测试资产数。
	CleanableLinked int
	// SkippedLinked 是命中识别规则但被结构/依赖/系统资产等保护规则跳过的资产数。
	SkippedLinked int
	// OrphanTables 是无 data_assets 记录、表名命中规则的 capture 表数（可清理 + 跳过）。
	OrphanTables int
	// CleanableOrphanTables 是可清理的孤立 capture 表数。
	CleanableOrphanTables int
	// CleanableViews 是可清理的孤立 qc_scope 视图数（无资产记录、无 capture 表）。
	CleanableViews int
	// MetadataOnlyCodes 是无资产/表/视图、仅以 asset_code 关联元数据的孤立测试码数（均可清理）。
	MetadataOnlyCodes int
	// SkippedOrphans 是命中表名规则但不满足结构/依赖条件的 capture 表数（需人工复核）。
	SkippedOrphans int
	// CaptureTables 是待 DROP 的 capture 父表数（可清理对象内）。
	CaptureTables int
	// Partitions 是这些父表下的 HASH 子分区总数。
	Partitions int
	// Policies 是待删除的 RLS 策略总数。
	Policies int
	// QCScopeViews 是待删除的 qc_scope 视图数。
	QCScopeViews int
	// NonTestTables 是保留的非测试 capture 表数。
	NonTestTables int
	// MetadataRows 是关联测试资产上待删除的元数据行数（按表）。
	MetadataRows map[string]int64
	// MetadataTotal 是上述元数据行数合计。
	MetadataTotal int64
}

// Plan 是一次 dry-run 的完整识别结果。
type Plan struct {
	Database           string
	CurrentUser        string
	ServerVersion      string
	Host               string
	RoleBypassesRLS    bool
	Match              MatchOptions
	Candidates         []Candidate
	Skipped            []Candidate
	NonTestTables      []string
	UnknownForeignKeys []string
	Stats              PlanStats
}

type assetRow struct {
	ID       int64
	Code     string
	Name     string
	IsSystem bool
}

type tableInfo struct {
	Name           string
	Relkind        string
	PartitionCount int
	PolicyNames    []string
}

// Discover 以只读方式发现可清理的测试残留，不修改任何对象。
func Discover(ctx context.Context, pool *pgxpool.Pool, opts DiscoverOptions) (*Plan, error) {
	opts.Match = opts.Match.withDefaults()
	plan := &Plan{
		Match: opts.Match,
		Stats: PlanStats{MetadataRows: map[string]int64{}},
	}

	if err := pool.QueryRow(ctx, `
		SELECT current_database(),
		       current_user,
		       current_setting('server_version'),
		       COALESCE((SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user), false)`).
		Scan(&plan.Database, &plan.CurrentUser, &plan.ServerVersion, &plan.RoleBypassesRLS); err != nil {
		return nil, fmt.Errorf("读取数据库连接信息失败: %w", err)
	}

	var hasAssets bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.data_assets') IS NOT NULL`).Scan(&hasAssets); err != nil {
		return nil, fmt.Errorf("检查 data_assets 表失败: %w", err)
	}
	if !hasAssets {
		return nil, errors.New("目标库缺少 public.data_assets：请确认连接的是已执行迁移的开发库")
	}

	assets, err := loadAssets(ctx, pool)
	if err != nil {
		return nil, err
	}
	tables, err := loadCaptureTables(ctx, pool)
	if err != nil {
		return nil, err
	}
	columns, err := loadCaptureColumns(ctx, pool)
	if err != nil {
		return nil, err
	}
	dependents, err := loadDependentViews(ctx, pool)
	if err != nil {
		return nil, err
	}
	qcScopeViews, err := loadQCScopeViews(ctx, pool)
	if err != nil {
		return nil, err
	}
	foreignKeys, err := loadForeignKeys(ctx, pool)
	if err != nil {
		return nil, err
	}
	plan.UnknownForeignKeys = unknownForeignKeyTables(foreignKeys)

	assetByCode := make(map[string]assetRow, len(assets))
	for _, asset := range assets {
		assetByCode[asset.Code] = asset
	}
	tableByName := make(map[string]tableInfo, len(tables))
	for _, table := range tables {
		tableByName[table.Name] = table
	}
	claimed := make(map[string]struct{}, len(assets))

	// 1) data_assets.code 命中测试识别规则的资产（权威依据）。
	for _, asset := range assets {
		if !opts.Match.MatchAssetCode(asset.Code) {
			continue
		}
		plan.Stats.MatchedAssets++
		tableName := contract.CaptureTableName(asset.Code)
		var table *tableInfo
		if info, ok := tableByName[tableName]; ok {
			copied := info
			table = &copied
			claimed[tableName] = struct{}{}
		}
		candidate := evaluateLinkedAsset(asset, table, columns[tableName], dependents[tableName], qcScopeViews[tableName])
		if candidate.Cleanable() {
			plan.Candidates = append(plan.Candidates, candidate)
			plan.Stats.CleanableLinked++
		} else {
			plan.Skipped = append(plan.Skipped, candidate)
			plan.Stats.SkippedLinked++
		}
	}

	// 2) 没有 data_assets 记录的孤立 capture 表（名称 + 结构 + 依赖同时满足才纳入）。
	for _, name := range sortedTableNames(tableByName) {
		if _, ok := claimed[name]; ok {
			continue
		}
		code, matched := opts.Match.MatchCaptureTable(name)
		if !matched {
			plan.NonTestTables = append(plan.NonTestTables, name)
			continue
		}
		if _, exists := assetByCode[code]; exists {
			// 资产存在但其 code 不匹配？不会发生：表名 code 命中规则则资产 code 也命中并已被 claimed。
			// 若表与资产同名但资产未命中（例如大小写差异），这里保守保留。
			plan.NonTestTables = append(plan.NonTestTables, name)
			continue
		}
		plan.Stats.OrphanTables++
		candidate := evaluateOrphanTable(tableByName[name], code, columns[name], dependents[name], qcScopeViews[name])
		if candidate.Cleanable() {
			plan.Candidates = append(plan.Candidates, candidate)
			plan.Stats.CleanableOrphanTables++
		} else {
			plan.Skipped = append(plan.Skipped, candidate)
			plan.Stats.SkippedOrphans++
		}
	}

	// 3) 没有资产记录、也没有 capture 表的孤立 qc_scope 视图（仅按名称+结构规则保守处理）。
	viewNames := make([]string, 0, len(qcScopeViews))
	for name := range qcScopeViews {
		viewNames = append(viewNames, name)
	}
	sort.Strings(viewNames)
	for _, viewName := range viewNames {
		code, matched := opts.Match.MatchCaptureTable(viewName)
		if !matched {
			continue
		}
		if _, exists := assetByCode[code]; exists {
			continue // 关联资产已在上方处理（ViewExists 已带入）
		}
		if _, hasTable := tableByName[viewName]; hasTable {
			continue // 表存在但被判为不可清理，保留视图一并人工复核
		}
		candidate := Candidate{
			AssetCode:    code,
			CaptureTable: viewName,
			Linked:       false,
			ViewExists:   true,
		}
		if err := contract.ValidateAssetCode(code); err != nil {
			candidate.SkipReason = "资产码不是合法标识符：" + err.Error()
			plan.Skipped = append(plan.Skipped, candidate)
			plan.Stats.SkippedOrphans++
			continue
		}
		plan.Candidates = append(plan.Candidates, candidate)
		plan.Stats.CleanableViews++
	}

	// 4) 仅以 asset_code 关联元数据的孤立测试码（无资产、无 capture 表/视图）。
	knownCodes := make(map[string]struct{}, len(plan.Candidates)+len(plan.Skipped))
	for _, candidate := range plan.Candidates {
		knownCodes[candidate.AssetCode] = struct{}{}
	}
	for _, candidate := range plan.Skipped {
		knownCodes[candidate.AssetCode] = struct{}{}
	}
	metadataCodes, err := loadDistinctCodeMetadataCodes(ctx, pool)
	if err != nil {
		return nil, err
	}
	for _, code := range metadataCodes {
		if !opts.Match.MatchAssetCode(code) {
			continue
		}
		if _, exists := assetByCode[code]; exists {
			continue
		}
		if _, exists := knownCodes[code]; exists {
			continue
		}
		candidate := Candidate{
			AssetCode:    code,
			CaptureTable: contract.CaptureTableName(code),
			Linked:       false,
			CodeMetadata: true,
		}
		if err := contract.ValidateAssetCode(code); err != nil {
			candidate.SkipReason = "资产码不是合法标识符：" + err.Error()
			plan.Skipped = append(plan.Skipped, candidate)
			plan.Stats.SkippedOrphans++
			continue
		}
		plan.Candidates = append(plan.Candidates, candidate)
		plan.Stats.MetadataOnlyCodes++
	}

	for _, candidate := range plan.Candidates {
		if candidate.TableExists {
			plan.Stats.CaptureTables++
			plan.Stats.Partitions += candidate.PartitionCount
			plan.Stats.Policies += len(candidate.PolicyNames)
		}
		if candidate.ViewExists {
			plan.Stats.QCScopeViews++
		}
	}
	plan.Stats.NonTestTables = len(plan.NonTestTables)

	// 5) 关联测试资产的元数据行数（仅统计可清理对象，用于 dry-run 展示）。
	var assetIDs []int64
	var assetCodes []string
	var orphanCodes []string
	for _, candidate := range plan.Candidates {
		if candidate.Linked {
			assetIDs = append(assetIDs, candidate.AssetID)
			assetCodes = append(assetCodes, candidate.AssetCode)
		} else {
			orphanCodes = append(orphanCodes, candidate.AssetCode)
		}
	}
	if len(assetIDs) > 0 {
		counts, err := countMetadata(ctx, pool, assetIDs, assetCodes)
		if err != nil {
			return nil, fmt.Errorf("统计测试元数据行数失败: %w", err)
		}
		plan.Stats.MetadataRows = counts
		for _, n := range counts {
			plan.Stats.MetadataTotal += n
		}
	}
	if len(orphanCodes) > 0 {
		counts, err := countCodeMetadata(ctx, pool, orphanCodes)
		if err != nil {
			return nil, fmt.Errorf("统计孤立测试码元数据行数失败: %w", err)
		}
		for table, n := range counts {
			plan.Stats.MetadataRows[table] += n
			plan.Stats.MetadataTotal += n
		}
	}
	return plan, nil
}

func sortedTableNames(m map[string]tableInfo) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func loadAssets(ctx context.Context, q querier) ([]assetRow, error) {
	rows, err := q.Query(ctx, `
		SELECT id, code, name, COALESCE(is_system, false)
		FROM public.data_assets
		ORDER BY code`)
	if err != nil {
		return nil, fmt.Errorf("读取 data_assets 失败: %w", err)
	}
	defer rows.Close()
	var assets []assetRow
	for rows.Next() {
		var asset assetRow
		if err := rows.Scan(&asset.ID, &asset.Code, &asset.Name, &asset.IsSystem); err != nil {
			return nil, fmt.Errorf("读取 data_assets 行失败: %w", err)
		}
		assets = append(assets, asset)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取 data_assets 失败: %w", err)
	}
	return assets, nil
}

const captureTableCatalogSQL = `
SELECT c.relname,
       c.relkind::text,
       (SELECT count(*) FROM pg_inherits i WHERE i.inhparent = c.oid)::int,
       COALESCE(
           (SELECT array_agg(p.polname::text ORDER BY p.polname::text)
            FROM pg_policy p WHERE p.polrelid = c.oid),
           ARRAY[]::text[]
       )
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public'
  AND c.relkind IN ('p', 'r')
  AND NOT c.relispartition
  AND c.relname LIKE 'capture\_%'
ORDER BY c.relname`

func loadCaptureTables(ctx context.Context, q querier) ([]tableInfo, error) {
	rows, err := q.Query(ctx, captureTableCatalogSQL)
	if err != nil {
		return nil, fmt.Errorf("读取 capture 表目录失败: %w", err)
	}
	defer rows.Close()
	var tables []tableInfo
	for rows.Next() {
		var table tableInfo
		if err := rows.Scan(&table.Name, &table.Relkind, &table.PartitionCount, &table.PolicyNames); err != nil {
			return nil, fmt.Errorf("读取 capture 表目录行失败: %w", err)
		}
		if _, system := KnownCaptureSystemTables[table.Name]; system {
			continue
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取 capture 表目录失败: %w", err)
	}
	return tables, nil
}

func loadTableInfo(ctx context.Context, q querier, table string) (*tableInfo, error) {
	var info tableInfo
	err := q.QueryRow(ctx, `
		SELECT c.relname,
		       c.relkind::text,
		       (SELECT count(*) FROM pg_inherits i WHERE i.inhparent = c.oid)::int,
		       COALESCE(
		           (SELECT array_agg(p.polname::text ORDER BY p.polname::text)
		            FROM pg_policy p WHERE p.polrelid = c.oid),
		           ARRAY[]::text[]
		       )
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public'
		  AND c.relname = $1
		  AND c.relkind IN ('p', 'r')
		  AND NOT c.relispartition`, table).
		Scan(&info.Name, &info.Relkind, &info.PartitionCount, &info.PolicyNames)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取 capture 表 %s 目录信息失败: %w", table, err)
	}
	return &info, nil
}

func loadCaptureColumns(ctx context.Context, q querier) (map[string]map[string]bool, error) {
	rows, err := q.Query(ctx, `
		SELECT c.relname, a.attname
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		WHERE n.nspname = 'public'
		  AND c.relkind IN ('p', 'r')
		  AND NOT c.relispartition
		  AND c.relname LIKE 'capture\_%'`)
	if err != nil {
		return nil, fmt.Errorf("读取 capture 表列信息失败: %w", err)
	}
	defer rows.Close()
	result := make(map[string]map[string]bool)
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			return nil, fmt.Errorf("读取 capture 表列信息行失败: %w", err)
		}
		if result[table] == nil {
			result[table] = make(map[string]bool)
		}
		result[table][column] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取 capture 表列信息失败: %w", err)
	}
	return result, nil
}

func loadTableColumns(ctx context.Context, q querier, table string) (map[string]bool, error) {
	rows, err := q.Query(ctx, `
		SELECT a.attname
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		WHERE n.nspname = 'public' AND c.relname = $1`, table)
	if err != nil {
		return nil, fmt.Errorf("读取 capture 表 %s 列信息失败: %w", table, err)
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			return nil, fmt.Errorf("读取 capture 表 %s 列信息行失败: %w", table, err)
		}
		columns[column] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取 capture 表 %s 列信息失败: %w", table, err)
	}
	return columns, nil
}

func loadDependentViews(ctx context.Context, q querier) (map[string][]string, error) {
	rows, err := q.Query(ctx, `
		SELECT DISTINCT c.relname, vn.nspname, vc.relname
		FROM pg_depend d
		JOIN pg_rewrite r ON r.oid = d.objid
		JOIN pg_class vc ON vc.oid = r.ev_class
		JOIN pg_namespace vn ON vn.oid = vc.relnamespace
		JOIN pg_class c ON c.oid = d.refobjid
		JOIN pg_namespace cn ON cn.oid = c.relnamespace
		WHERE d.classid = 'pg_rewrite'::regclass
		  AND d.refclassid = 'pg_class'::regclass
		  AND d.deptype = 'n'
		  AND cn.nspname = 'public'
		  AND c.relkind IN ('p', 'r')
		  AND NOT c.relispartition
		  AND c.relname LIKE 'capture\_%'
		  AND vc.oid <> c.oid
		ORDER BY c.relname, vn.nspname, vc.relname`)
	if err != nil {
		return nil, fmt.Errorf("读取 capture 表依赖视图失败: %w", err)
	}
	defer rows.Close()
	result := make(map[string][]string)
	for rows.Next() {
		var table, viewSchema, viewName string
		if err := rows.Scan(&table, &viewSchema, &viewName); err != nil {
			return nil, fmt.Errorf("读取 capture 表依赖视图行失败: %w", err)
		}
		result[table] = appendUnique(result[table], viewSchema+"."+viewName)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取 capture 表依赖视图失败: %w", err)
	}
	return result, nil
}

func loadTableDependentViews(ctx context.Context, q querier, table string) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT DISTINCT vn.nspname, vc.relname
		FROM pg_depend d
		JOIN pg_rewrite r ON r.oid = d.objid
		JOIN pg_class vc ON vc.oid = r.ev_class
		JOIN pg_namespace vn ON vn.oid = vc.relnamespace
		JOIN pg_class c ON c.oid = d.refobjid
		JOIN pg_namespace cn ON cn.oid = c.relnamespace
		WHERE d.classid = 'pg_rewrite'::regclass
		  AND d.refclassid = 'pg_class'::regclass
		  AND d.deptype = 'n'
		  AND cn.nspname = 'public'
		  AND c.relname = $1
		  AND c.oid <> vc.oid
		ORDER BY vn.nspname, vc.relname`, table)
	if err != nil {
		return nil, fmt.Errorf("读取 capture 表 %s 依赖视图失败: %w", table, err)
	}
	defer rows.Close()
	var views []string
	for rows.Next() {
		var viewSchema, viewName string
		if err := rows.Scan(&viewSchema, &viewName); err != nil {
			return nil, fmt.Errorf("读取 capture 表 %s 依赖视图行失败: %w", table, err)
		}
		views = appendUnique(views, viewSchema+"."+viewName)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取 capture 表 %s 依赖视图失败: %w", table, err)
	}
	return views, nil
}

func loadQCScopeViews(ctx context.Context, q querier) (map[string]bool, error) {
	rows, err := q.Query(ctx, `
		SELECT c.relname
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'qc_scope' AND c.relkind = 'v'`)
	if err != nil {
		return nil, fmt.Errorf("读取 qc_scope 视图失败: %w", err)
	}
	defer rows.Close()
	result := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("读取 qc_scope 视图行失败: %w", err)
		}
		result[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取 qc_scope 视图失败: %w", err)
	}
	return result, nil
}

func loadForeignKeys(ctx context.Context, q querier) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT cn.nspname, cc.relname
		FROM pg_constraint c
		JOIN pg_class cc ON cc.oid = c.conrelid
		JOIN pg_namespace cn ON cn.oid = cc.relnamespace
		JOIN pg_class pc ON pc.oid = c.confrelid
		JOIN pg_namespace pn ON pn.oid = pc.relnamespace
		WHERE c.contype = 'f'
		  AND pn.nspname = 'public'
		  AND pc.relname IN ('data_assets', 'data_contract_versions')`)
	if err != nil {
		return nil, fmt.Errorf("读取 data_assets/data_contract_versions 外键依赖失败: %w", err)
	}
	defer rows.Close()
	var children []string
	for rows.Next() {
		var schema, table string
		if err := rows.Scan(&schema, &table); err != nil {
			return nil, fmt.Errorf("读取外键依赖行失败: %w", err)
		}
		name := table
		if schema != "public" {
			name = schema + "." + table
		}
		children = appendUnique(children, name)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取外键依赖失败: %w", err)
	}
	sort.Strings(children)
	return children, nil
}

func unknownForeignKeyTables(children []string) []string {
	var unknown []string
	for _, child := range children {
		if _, handled := handledForeignKeyChildTables[child]; handled {
			continue
		}
		unknown = append(unknown, child)
	}
	return unknown
}

func appendUnique(list []string, value string) []string {
	for _, existing := range list {
		if existing == value {
			return list
		}
	}
	return append(list, value)
}

func missingGovernanceColumns(columns map[string]bool) []string {
	var missing []string
	for _, name := range governanceColumnNames {
		if !columns[name] {
			missing = append(missing, name)
		}
	}
	return missing
}

func unexpectedDependents(table string, dependents []string) []string {
	expected := SchemaQCScope + "." + table
	var unexpected []string
	for _, dependent := range dependents {
		if dependent != expected {
			unexpected = append(unexpected, dependent)
		}
	}
	return unexpected
}

func evaluateLinkedAsset(asset assetRow, table *tableInfo, columns map[string]bool, dependents []string, hasView bool) Candidate {
	candidate := Candidate{
		AssetCode:    asset.Code,
		CaptureTable: contract.CaptureTableName(asset.Code),
		Linked:       true,
		AssetID:      asset.ID,
		AssetName:    asset.Name,
		IsSystem:     asset.IsSystem,
		ViewExists:   hasView,
	}
	if table != nil {
		candidate.TableExists = true
		candidate.Partitioned = table.Relkind == "p"
		candidate.PartitionCount = table.PartitionCount
		candidate.PolicyNames = append([]string(nil), table.PolicyNames...)
		candidate.Canonical = len(missingGovernanceColumns(columns)) == 0
	}
	if err := contract.ValidateAssetCode(asset.Code); err != nil {
		candidate.SkipReason = "资产码不是合法标识符：" + err.Error()
		return candidate
	}
	if asset.IsSystem {
		candidate.SkipReason = "is_system=true（系统资产受保护）"
		return candidate
	}
	if candidate.TableExists {
		if !candidate.Canonical {
			candidate.SkipReason = "capture 表结构不符合 15 §3.4 治理列模板（缺少：" +
				strings.Join(missingGovernanceColumns(columns), ", ") + "）"
			return candidate
		}
		if unexpected := unexpectedDependents(candidate.CaptureTable, dependents); len(unexpected) > 0 {
			candidate.Dependents = unexpected
			candidate.SkipReason = "存在未纳入清理的依赖视图：" + strings.Join(unexpected, ", ")
			return candidate
		}
	}
	return candidate
}

func evaluateOrphanTable(table tableInfo, code string, columns map[string]bool, dependents []string, hasView bool) Candidate {
	candidate := Candidate{
		AssetCode:      code,
		CaptureTable:   table.Name,
		Linked:         false,
		TableExists:    true,
		Partitioned:    table.Relkind == "p",
		PartitionCount: table.PartitionCount,
		PolicyNames:    append([]string(nil), table.PolicyNames...),
		ViewExists:     hasView,
	}
	if err := contract.ValidateAssetCode(code); err != nil {
		candidate.SkipReason = "资产码不是合法标识符：" + err.Error()
		return candidate
	}
	if table.Name != contract.CaptureTableName(code) {
		candidate.SkipReason = "capture 表名与资产码派生名不一致"
		return candidate
	}
	missing := missingGovernanceColumns(columns)
	candidate.Canonical = len(missing) == 0
	if !candidate.Canonical {
		candidate.SkipReason = "孤立 capture 表结构不符合 15 §3.4 治理列模板（缺少：" +
			strings.Join(missing, ", ") + "）"
		return candidate
	}
	if !candidate.Partitioned {
		candidate.SkipReason = "孤立 capture 表不是 HASH 分区父表，无法仅凭名称确认归属"
		return candidate
	}
	if candidate.PartitionCount == 0 {
		candidate.SkipReason = "孤立 capture 表没有子分区，无法确认是 15 §3.4 采集表"
		return candidate
	}
	if unexpected := unexpectedDependents(candidate.CaptureTable, dependents); len(unexpected) > 0 {
		candidate.Dependents = unexpected
		candidate.SkipReason = "存在未纳入清理的依赖视图：" + strings.Join(unexpected, ", ")
		return candidate
	}
	return candidate
}

// InspectCode 针对单个资产码做与 Discover 同口径的检查（供集成测试 t.Cleanup 精确清理使用）。
// 返回的 Candidate 可能没有任何可清理对象（无资产、无表、无视图），此时 Cleanable() 为 true
// 但 BuildStatements 会报“没有可清理对象”；调用方可用 HasWork() 判断。
func InspectCode(ctx context.Context, q querier, code string, opts MatchOptions) (Candidate, error) {
	opts = opts.withDefaults()
	if !opts.MatchAssetCode(code) {
		return Candidate{}, fmt.Errorf("资产码 %q 不匹配测试残留识别规则", code)
	}
	table := contract.CaptureTableName(code)

	var asset assetRow
	err := q.QueryRow(ctx, `
		SELECT id, code, name, COALESCE(is_system, false)
		FROM public.data_assets WHERE code = $1`, code).
		Scan(&asset.ID, &asset.Code, &asset.Name, &asset.IsSystem)
	hasAsset := true
	if errors.Is(err, pgx.ErrNoRows) {
		hasAsset = false
	} else if err != nil {
		return Candidate{}, fmt.Errorf("查询资产 %s 失败: %w", code, err)
	}

	tableInfo, err := loadTableInfo(ctx, q, table)
	if err != nil {
		return Candidate{}, err
	}
	var columns map[string]bool
	var dependents []string
	if tableInfo != nil {
		columns, err = loadTableColumns(ctx, q, table)
		if err != nil {
			return Candidate{}, err
		}
		dependents, err = loadTableDependentViews(ctx, q, table)
		if err != nil {
			return Candidate{}, err
		}
	}
	var hasView bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = 'qc_scope' AND c.relkind = 'v' AND c.relname = $1
		)`, table).Scan(&hasView); err != nil {
		return Candidate{}, fmt.Errorf("查询 qc_scope.%s 视图失败: %w", table, err)
	}

	if hasAsset {
		return evaluateLinkedAsset(asset, tableInfo, columns, dependents, hasView), nil
	}
	if tableInfo != nil {
		return evaluateOrphanTable(*tableInfo, code, columns, dependents, hasView), nil
	}
	if hasView {
		candidate := Candidate{AssetCode: code, CaptureTable: table, Linked: false, ViewExists: true}
		if err := contract.ValidateAssetCode(code); err != nil {
			candidate.SkipReason = "资产码不是合法标识符：" + err.Error()
		}
		return candidate, nil
	}
	hasCodeMetadata, err := codeMetadataExists(ctx, q, code)
	if err != nil {
		return Candidate{}, fmt.Errorf("查询孤立测试元数据失败: %w", err)
	}
	if hasCodeMetadata {
		candidate := Candidate{AssetCode: code, CaptureTable: table, Linked: false, CodeMetadata: true}
		if err := contract.ValidateAssetCode(code); err != nil {
			candidate.SkipReason = "资产码不是合法标识符：" + err.Error()
		}
		return candidate, nil
	}
	// 没有任何残留：显式标记（调用方把它当作 no-op）。
	candidate := Candidate{AssetCode: code, CaptureTable: table}
	candidate.SkipReason = skipNoResidue
	return candidate, nil
}

// HasWork 判断候选对象是否真的包含可清理的资产/表/视图。
func (c Candidate) HasWork() bool {
	return c.Linked || c.TableExists || c.ViewExists || c.CodeMetadata
}

const metadataCountSQL = `
SELECT
    (SELECT count(*) FROM public.workflow_asset_bindings WHERE data_asset_id = ANY($1::bigint[])),
    (SELECT count(*) FROM public.tenant_asset_bindings WHERE data_asset_id = ANY($1::bigint[])),
    (SELECT count(*) FROM public.capture_batch_assets WHERE asset_id = ANY($1::bigint[])),
    (SELECT count(*) FROM public.data_asset_storage_bindings WHERE data_asset_id = ANY($1::bigint[])),
    (SELECT count(*) FROM public.capture_mapping_entries
      WHERE profile_version_id IN (SELECT id FROM public.capture_mapping_profile_versions WHERE data_asset_id = ANY($1::bigint[]))),
    (SELECT count(*) FROM public.capture_mapping_profile_versions WHERE data_asset_id = ANY($1::bigint[])),
    (SELECT count(*) FROM public.data_contract_version_fields
      WHERE contract_version_id IN (SELECT id FROM public.data_contract_versions WHERE data_asset_id = ANY($1::bigint[]))),
    (SELECT count(*) FROM public.data_contract_versions WHERE data_asset_id = ANY($1::bigint[])),
    (SELECT count(*) FROM public.capture_record_refs WHERE asset_code = ANY($2::text[])),
    (SELECT count(*) FROM public.qc_template_asset_bindings WHERE asset_code = ANY($2::text[])),
    (SELECT count(*) FROM public.fill_execution_logs
      WHERE remediation_item_id IN (SELECT id FROM public.remediation_items WHERE asset_code = ANY($2::text[]))),
    (SELECT count(*) FROM public.remediation_items WHERE asset_code = ANY($2::text[])),
    (SELECT count(*) FROM public.qc_issues WHERE asset_code = ANY($2::text[])),
    (SELECT count(*) FROM public.data_assets WHERE id = ANY($1::bigint[]))`

// metadataCountTables 的顺序必须与 metadataCountSQL 的 SELECT 列一致。
var metadataCountTables = []string{
	"workflow_asset_bindings",
	"tenant_asset_bindings",
	"capture_batch_assets",
	"data_asset_storage_bindings",
	"capture_mapping_entries",
	"capture_mapping_profile_versions",
	"data_contract_version_fields",
	"data_contract_versions",
	"capture_record_refs",
	"qc_template_asset_bindings",
	"fill_execution_logs",
	"remediation_items",
	"qc_issues",
	"data_assets",
}

func countMetadata(ctx context.Context, q querier, assetIDs []int64, assetCodes []string) (map[string]int64, error) {
	if len(assetIDs) == 0 {
		return map[string]int64{}, nil
	}
	values := make([]int64, len(metadataCountTables))
	dest := make([]any, len(values))
	for i := range values {
		dest[i] = &values[i]
	}
	if err := q.QueryRow(ctx, metadataCountSQL, assetIDs, assetCodes).Scan(dest...); err != nil {
		return nil, err
	}
	result := make(map[string]int64, len(metadataCountTables))
	for i, table := range metadataCountTables {
		result[table] = values[i]
	}
	return result, nil
}

// codeMetadataTables 的顺序必须与 codeMetadataCountSQL 的 SELECT 列一致。
var codeMetadataTables = []string{
	"capture_record_refs",
	"qc_template_asset_bindings",
	"fill_execution_logs",
	"remediation_items",
	"qc_issues",
}

const codeMetadataCountSQL = `
SELECT
    (SELECT count(*) FROM public.capture_record_refs WHERE asset_code = ANY($1::text[])),
    (SELECT count(*) FROM public.qc_template_asset_bindings WHERE asset_code = ANY($1::text[])),
    (SELECT count(*) FROM public.fill_execution_logs
      WHERE remediation_item_id IN (SELECT id FROM public.remediation_items WHERE asset_code = ANY($1::text[]))),
    (SELECT count(*) FROM public.remediation_items WHERE asset_code = ANY($1::text[])),
    (SELECT count(*) FROM public.qc_issues WHERE asset_code = ANY($1::text[]))`

func countCodeMetadata(ctx context.Context, q querier, assetCodes []string) (map[string]int64, error) {
	if len(assetCodes) == 0 {
		return map[string]int64{}, nil
	}
	values := make([]int64, len(codeMetadataTables))
	dest := make([]any, len(values))
	for i := range values {
		dest[i] = &values[i]
	}
	if err := q.QueryRow(ctx, codeMetadataCountSQL, assetCodes).Scan(dest...); err != nil {
		return nil, err
	}
	result := make(map[string]int64, len(codeMetadataTables))
	for i, table := range codeMetadataTables {
		result[table] = values[i]
	}
	return result, nil
}

func loadDistinctCodeMetadataCodes(ctx context.Context, q querier) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT DISTINCT asset_code
		FROM (
			SELECT asset_code FROM public.capture_record_refs
			UNION ALL SELECT asset_code FROM public.qc_template_asset_bindings
			UNION ALL SELECT asset_code FROM public.remediation_items
			UNION ALL SELECT asset_code FROM public.qc_issues
		) codes
		ORDER BY asset_code`)
	if err != nil {
		return nil, fmt.Errorf("读取孤立测试元数据资产码失败: %w", err)
	}
	defer rows.Close()
	var codes []string
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, fmt.Errorf("读取孤立测试元数据资产码行失败: %w", err)
		}
		codes = append(codes, code)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取孤立测试元数据资产码失败: %w", err)
	}
	return codes, nil
}

func codeMetadataExists(ctx context.Context, q querier, code string) (bool, error) {
	var exists bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM public.capture_record_refs WHERE asset_code = $1)
		    OR EXISTS (SELECT 1 FROM public.qc_template_asset_bindings WHERE asset_code = $1)
		    OR EXISTS (SELECT 1 FROM public.remediation_items WHERE asset_code = $1)
		    OR EXISTS (SELECT 1 FROM public.qc_issues WHERE asset_code = $1)`, code).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists, nil
}
