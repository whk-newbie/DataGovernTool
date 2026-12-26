package testresidue

import (
	"fmt"
	"strings"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
)

// 清理涉及的两个 schema（15 §3.4 / 03 §9）。
const (
	SchemaPublic  = "public"
	SchemaQCScope = "qc_scope"
)

// Statement 的 Kind 取值，用于 dry-run 统计与 apply 报告。
const (
	KindDropPolicy     = "drop_policy"
	KindDropView       = "drop_view"
	KindDropTable      = "drop_table"
	KindDeleteMetadata = "delete_metadata"
)

// Statement 是一条待执行的清理语句（按依赖顺序排列）。
type Statement struct {
	Kind        string
	SQL         string
	Args        []any
	Description string
	// MetadataTable 仅对 KindDeleteMetadata 有值，用于统计各表删除行数。
	MetadataTable string
}

// Candidate 描述一个待清理对象（关联测试资产、孤立 capture 表，或孤立 qc_scope 视图）。
type Candidate struct {
	// AssetCode 是 data_assets.code（或由孤立表名 capture_{code} 反推的资产码）。
	AssetCode string
	// CaptureTable 是 capture_{code} 表名。
	CaptureTable string
	// Linked 为 true 表示存在 data_assets 记录（测试元数据可按 id 回收入库）。
	Linked bool
	// AssetID 是 data_assets.id（Linked 时有效）。
	AssetID   int64
	AssetName string
	IsSystem  bool
	// TableExists 表示 public.capture_{code} 存在且不是分区本体。
	TableExists bool
	Partitioned bool
	// PartitionCount 是挂在该父表下的子分区数量。
	PartitionCount int
	// PolicyNames 是父表上的 RLS 策略名（000007 定义 tenant_isolation / tenant_isolation_readonly）。
	PolicyNames []string
	// Canonical 表示表具备 15 §3.4 的全部治理列。
	Canonical bool
	// ViewExists 表示 qc_scope.capture_{code} 存在。
	ViewExists bool
	// CodeMetadata 表示该资产码没有资产/表/视图，但仅以 asset_code 关联的元数据表仍有记录
	// （例如测试模板绑定到从未创建资产的 it_qc_no_contract_* 用例）。此时只清理 code-keyed 元数据。
	CodeMetadata bool
	// SkipReason 非空表示不自动清理（保留并报告，等待人工判断）。
	SkipReason string
	// Dependents 是除 qc_scope 视图外的其它依赖视图（非空时会跳过清理）。
	Dependents []string
}

// Cleanable 表示该候选对象可以安全清理。
func (c Candidate) Cleanable() bool { return c.SkipReason == "" }

// QuoteIdentifier 用双引号安全引用标识符（内部双引号按 SQL 规则转义）。
func QuoteIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// Qualify 返回 schema.name 的安全引用形式。
func Qualify(schema, name string) string {
	return QuoteIdentifier(schema) + "." + QuoteIdentifier(name)
}

type metadataDelete struct {
	Table string
	SQL   string
	Args  func(assetID int64, assetCode string) []any
	// CodeKeyed 表示该表仅以 asset_code 关联资产，可在“无 data_assets 记录”的孤立测试码上清理。
	CodeKeyed bool
}

// linkedMetadataDeletes 是关联测试资产的元数据删除顺序（子表/关联表 → 资产本体）。
//
// 覆盖范围仅限“直接归属该测试资产”的元数据：
//   - 资产/契约：data_assets、data_contract_versions、data_contract_version_fields；
//   - 资产绑定：data_asset_storage_bindings、tenant_asset_bindings、workflow_asset_bindings、
//     capture_batch_assets、capture_mapping_profile_versions/entries；
//   - 以 asset_code 关联的测试数据：capture_record_refs、qc_template_asset_bindings、
//     qc_issues（先删引用它的 remediation_items，避免 FK 阻塞）。
//
// 有意不清理（见 README / 命令帮助）：capture_batches/business_batches、capture_batch_assets 之外
// 的批次数据、qc_runs/qc_summaries、QC 规则/模板本体、fill_template_definitions /
// remediation_batches / recheck_runs 历史归档表本体、审计日志。它们无法仅凭资产码安全归属，
// 或属于审计/配置共享对象，留给人工处理。测试资产自己的 remediation_items 及其关联
// fill_execution_logs 行仍会先于 qc_issues 清理（避免 FK 阻塞）。
var linkedMetadataDeletes = []metadataDelete{
	{
		Table: "workflow_asset_bindings",
		SQL:   "DELETE FROM public.workflow_asset_bindings WHERE data_asset_id = $1",
		Args:  func(assetID int64, _ string) []any { return []any{assetID} },
	},
	{
		Table: "tenant_asset_bindings",
		SQL:   "DELETE FROM public.tenant_asset_bindings WHERE data_asset_id = $1",
		Args:  func(assetID int64, _ string) []any { return []any{assetID} },
	},
	{
		Table: "capture_batch_assets",
		SQL:   "DELETE FROM public.capture_batch_assets WHERE asset_id = $1",
		Args:  func(assetID int64, _ string) []any { return []any{assetID} },
	},
	{
		Table: "data_asset_storage_bindings",
		SQL:   "DELETE FROM public.data_asset_storage_bindings WHERE data_asset_id = $1",
		Args:  func(assetID int64, _ string) []any { return []any{assetID} },
	},
	{
		Table: "capture_mapping_entries",
		SQL: `DELETE FROM public.capture_mapping_entries
WHERE profile_version_id IN (
    SELECT id FROM public.capture_mapping_profile_versions WHERE data_asset_id = $1
)`,
		Args: func(assetID int64, _ string) []any { return []any{assetID} },
	},
	{
		Table: "capture_mapping_profile_versions",
		SQL:   "DELETE FROM public.capture_mapping_profile_versions WHERE data_asset_id = $1",
		Args:  func(assetID int64, _ string) []any { return []any{assetID} },
	},
	{
		Table: "data_contract_version_fields",
		SQL: `DELETE FROM public.data_contract_version_fields
WHERE contract_version_id IN (
    SELECT id FROM public.data_contract_versions WHERE data_asset_id = $1
)`,
		Args: func(assetID int64, _ string) []any { return []any{assetID} },
	},
	{
		Table: "data_contract_versions",
		SQL:   "DELETE FROM public.data_contract_versions WHERE data_asset_id = $1",
		Args:  func(assetID int64, _ string) []any { return []any{assetID} },
	},
	{
		Table:     "capture_record_refs",
		SQL:       "DELETE FROM public.capture_record_refs WHERE asset_code = $1",
		Args:      func(_ int64, assetCode string) []any { return []any{assetCode} },
		CodeKeyed: true,
	},
	{
		Table:     "qc_template_asset_bindings",
		SQL:       "DELETE FROM public.qc_template_asset_bindings WHERE asset_code = $1",
		Args:      func(_ int64, assetCode string) []any { return []any{assetCode} },
		CodeKeyed: true,
	},
	{
		Table: "fill_execution_logs",
		SQL: `DELETE FROM public.fill_execution_logs
WHERE remediation_item_id IN (
    SELECT id FROM public.remediation_items WHERE asset_code = $1
)`,
		Args:      func(_ int64, assetCode string) []any { return []any{assetCode} },
		CodeKeyed: true,
	},
	{
		Table:     "remediation_items",
		SQL:       "DELETE FROM public.remediation_items WHERE asset_code = $1",
		Args:      func(_ int64, assetCode string) []any { return []any{assetCode} },
		CodeKeyed: true,
	},
	{
		Table:     "qc_issues",
		SQL:       "DELETE FROM public.qc_issues WHERE asset_code = $1",
		Args:      func(_ int64, assetCode string) []any { return []any{assetCode} },
		CodeKeyed: true,
	},
	{
		Table: "data_assets",
		SQL:   "DELETE FROM public.data_assets WHERE id = $1 AND code = $2",
		Args: func(assetID int64, assetCode string) []any {
			return []any{assetID, assetCode}
		},
	},
}

// MetadataTableNames 返回关联测试资产清理涉及的元数据表（按删除顺序）。
func MetadataTableNames() []string {
	out := make([]string, 0, len(linkedMetadataDeletes))
	for _, item := range linkedMetadataDeletes {
		out = append(out, item.Table)
	}
	return out
}

// CodeMetadataTableNames 返回仅以 asset_code 关联资产的元数据表（按删除顺序）。
func CodeMetadataTableNames() []string {
	out := make([]string, 0, 5)
	for _, item := range linkedMetadataDeletes {
		if item.CodeKeyed {
			out = append(out, item.Table)
		}
	}
	return out
}

// BuildStatements 生成单个候选对象的清理语句，严格按依赖顺序：
//
//	RLS 策略 → qc_scope 视图 → capture 父表（子分区随父表删除）→ 测试元数据。
//
// 所有 DROP 语句都不带 CASCADE：若出现未预期的依赖对象，数据库会报错并回滚当前候选事务，
// 而不是静默级联删除。资产码会再次通过 contract.ValidateAssetCode 校验。
func BuildStatements(c Candidate) ([]Statement, error) {
	if !c.Cleanable() {
		return nil, fmt.Errorf("候选对象 %s 不可清理：%s", c.AssetCode, c.SkipReason)
	}
	if err := contract.ValidateAssetCode(c.AssetCode); err != nil {
		return nil, fmt.Errorf("资产码非法：%w", err)
	}
	table := contract.CaptureTableName(c.AssetCode)
	if c.CaptureTable != "" && c.CaptureTable != table {
		return nil, fmt.Errorf("capture 表名 %q 与资产码 %q 不匹配（期望 %q）", c.CaptureTable, c.AssetCode, table)
	}
	if !c.Linked && !c.TableExists && !c.ViewExists && !c.CodeMetadata {
		return nil, fmt.Errorf("资产 %s 没有可清理的 capture 表/视图或关联元数据", c.AssetCode)
	}

	statements := make([]Statement, 0, len(c.PolicyNames)+2+len(linkedMetadataDeletes))

	// 1) 先显式删除父表上的 RLS 策略（即使随后 DROP TABLE 也会自动删除策略，这里保留显式步骤便于审计数量）。
	if c.TableExists {
		for _, policy := range c.PolicyNames {
			statements = append(statements, Statement{
				Kind:        KindDropPolicy,
				SQL:         fmt.Sprintf("DROP POLICY IF EXISTS %s ON %s", QuoteIdentifier(policy), Qualify(SchemaPublic, table)),
				Description: fmt.Sprintf("删除 %s 上的 RLS 策略 %s", table, policy),
			})
		}
	}

	// 2) qc_scope 视图依赖 capture 表，必须先删视图再删表。
	if c.ViewExists {
		statements = append(statements, Statement{
			Kind:        KindDropView,
			SQL:         fmt.Sprintf("DROP VIEW IF EXISTS %s", Qualify(SchemaQCScope, table)),
			Description: fmt.Sprintf("删除 qc_scope.%s 视图", table),
		})
	}

	// 3) 删除 capture 父表；HASH 子分区由 PostgreSQL 随父表自动删除。
	if c.TableExists {
		statements = append(statements, Statement{
			Kind:        KindDropTable,
			SQL:         fmt.Sprintf("DROP TABLE IF EXISTS %s", Qualify(SchemaPublic, table)),
			Description: fmt.Sprintf("删除 capture 表 %s（%d 个子分区随父表删除）", table, c.PartitionCount),
		})
	}

	// 4) 最后清理测试元数据（仅关联 data_assets 的测试资产才有）。
	if c.Linked {
		if c.AssetID <= 0 {
			return nil, fmt.Errorf("关联测试资产 %s 缺少 data_assets.id", c.AssetCode)
		}
		for _, item := range linkedMetadataDeletes {
			statements = append(statements, Statement{
				Kind:          KindDeleteMetadata,
				SQL:           item.SQL,
				Args:          item.Args(c.AssetID, c.AssetCode),
				Description:   fmt.Sprintf("删除测试元数据 %s（资产 %s）", item.Table, c.AssetCode),
				MetadataTable: item.Table,
			})
		}
	} else if c.TableExists || c.ViewExists || c.CodeMetadata {
		// 孤立测试码（无 data_assets 记录）只清理按 asset_code 直接关联的元数据；
		// 不触碰任何按资产 id 关联的表。
		for _, item := range linkedMetadataDeletes {
			if !item.CodeKeyed {
				continue
			}
			statements = append(statements, Statement{
				Kind:          KindDeleteMetadata,
				SQL:           item.SQL,
				Args:          item.Args(0, c.AssetCode),
				Description:   fmt.Sprintf("删除孤立测试元数据 %s（资产码 %s）", item.Table, c.AssetCode),
				MetadataTable: item.Table,
			})
		}
	}
	return statements, nil
}

// SplitMetadataStatements 从语句列表中取出元数据删除语句，供 dry-run 统计/测试使用。
func SplitMetadataStatements(statements []Statement) []Statement {
	out := make([]Statement, 0, len(statements))
	for _, statement := range statements {
		if statement.Kind == KindDeleteMetadata {
			out = append(out, statement)
		}
	}
	return out
}
