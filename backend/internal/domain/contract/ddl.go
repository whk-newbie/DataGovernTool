package contract

import (
	"fmt"
	"sort"
	"strings"
)

// PartitionCount 是 capture_* 表的 HASH 分区数（15 §3.4：16 个）。
const PartitionCount = 16

// governanceColumns 是 capture_* 的治理列（15 §3.4 权威模板，顺序即建表顺序）。
//
// 业务列一律追加在治理列之后，且保留字清单已禁止业务字段使用这些名字。
var governanceColumns = []string{
	"id BIGSERIAL",
	"tenant_id BIGINT NOT NULL",
	"org_unit_id BIGINT",
	"capture_batch_id BIGINT NOT NULL",
	"source_system VARCHAR(100) NOT NULL",
	"source_record_id VARCHAR(200) NOT NULL",
	"data_contract_version VARCHAR(50) NOT NULL",
	"capture_task_result_id BIGINT",
	"content_hash VARCHAR(64)",
	"captured_at TIMESTAMPTZ NOT NULL",
	"created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()",
	"updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()",
}

// BuildCreateTableSQL 生成 capture_{asset_code} 的完整建表脚本（15 §3.4 + 03 §9）。
//
// 返回的语句按顺序执行：建表 → 16 个 HASH 分区 → 索引 → RLS 策略 → qc_scope 视图。
// 所有标识符均已通过 ValidateIdentifier 校验，类型来自受控映射，故可直接执行。
func BuildCreateTableSQL(assetCode string, fields []Field) ([]string, error) {
	if err := ValidateAssetCode(assetCode); err != nil {
		return nil, err
	}
	if len(fields) > MaxCaptureColumns {
		return nil, fmt.Errorf("业务列数量 %d 超过上限 %d", len(fields), MaxCaptureColumns)
	}

	// 列定义：治理列 + 业务列；重复物理列名直接报错（避免建表失败）。
	seen := make(map[string]string, len(fields))
	columnDefinitions := append([]string{}, governanceColumns...)
	for _, field := range fields {
		if previous, exists := seen[field.PhysicalColumnName]; exists {
			return nil, fmt.Errorf("物理列名 %q 重复（字段 %s 与 %s）", field.PhysicalColumnName, previous, field.FieldCode)
		}
		seen[field.PhysicalColumnName] = field.FieldCode
		definition, err := field.ColumnDefinition()
		if err != nil {
			return nil, err
		}
		columnDefinitions = append(columnDefinitions, definition)
	}

	table := CaptureTableName(assetCode)
	statements := make([]string, 0, PartitionCount+8)
	statements = append(statements, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
    %s,

    -- PG15：分区表主键必须包含分区键（15 §3.1/§3.4）
    PRIMARY KEY (id, capture_batch_id),
    -- 唯一约束含分区键，兼作 ON CONFLICT 目标
    UNIQUE (tenant_id, capture_batch_id, source_system, source_record_id)
) PARTITION BY HASH (capture_batch_id)`,
		table, strings.Join(columnDefinitions, ",\n    ")))

	for i := 0; i < PartitionCount; i++ {
		statements = append(statements, fmt.Sprintf(
			"CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES WITH (MODULUS %d, REMAINDER %d)",
			CapturePartitionName(assetCode, i), table, PartitionCount, i))
	}

	statements = append(statements,
		fmt.Sprintf("CREATE INDEX IF NOT EXISTS idx_cap_%s_tenant_batch ON %s (tenant_id, capture_batch_id)", assetCode, table),
		fmt.Sprintf("CREATE INDEX IF NOT EXISTS idx_cap_%s_source ON %s (source_system, source_record_id)", assetCode, table),
		fmt.Sprintf("CREATE INDEX IF NOT EXISTS idx_cap_%s_task_result ON %s (capture_task_result_id)", assetCode, table),
		// RLS：复用 000007 的统一策略函数（平台行只读可见、租户行限本租户）。
		fmt.Sprintf("SELECT app_apply_tenant_rls('%s'::regclass)", table),
	)

	statements = append(statements, BuildQCScopeViewSQL(assetCode)...)
	return statements, nil
}

// BuildQCScopeViewSQL 生成 qc_scope 视图与授权（03 §9 / 20 §六：参数缺省拒绝）。
func BuildQCScopeViewSQL(assetCode string) []string {
	table := CaptureTableName(assetCode)
	view := fmt.Sprintf("qc_scope.%s", table)
	return []string{
		"CREATE SCHEMA IF NOT EXISTS qc_scope",
		fmt.Sprintf(`CREATE OR REPLACE VIEW %s AS
    SELECT *
    FROM public.%s
    WHERE tenant_id = app_current_tenant()
      AND capture_batch_id = NULLIF(current_setting('app.capture_batch_id', TRUE), '')::BIGINT
      -- org 范围“参数缺省拒绝”（20 §六）：未设置 app.org_unit_ids 时返回空集并告警
      AND org_unit_id = ANY (
          string_to_array(NULLIF(current_setting('app.org_unit_ids', TRUE), ''), ',')::BIGINT[]
      )`, view, table),
		// qc_executor 角色由 000010 迁移创建；此处仅授权。
		fmt.Sprintf("DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'qc_executor') THEN EXECUTE 'GRANT SELECT ON %s TO qc_executor'; END IF; END $$", view),
	}
}

// BuildAlterSQL 生成兼容变更的增量 DDL（06 §十四：加列/类型扩展）。
//
// 破坏性变更（删除/收窄/重命名）**不在此生成**，必须走 review 与新版契约（C-1/C-4）。
//
// PG 限制说明：qc_scope 视图依赖 capture 表的列，直接 ALTER COLUMN TYPE 会被拒绝
// （cannot alter type of a column used by a view or rule）。故只要涉及列类型变更，
// 就先 DROP VIEW、改列、再重建视图——三步在同一事务内完成，对外原子可见。
func BuildAlterSQL(assetCode string, incoming []Field, changes SchemaChanges) ([]string, error) {
	if err := ValidateAssetCode(assetCode); err != nil {
		return nil, err
	}
	table := CaptureTableName(assetCode)
	incomingByCode := make(map[string]Field, len(incoming))
	for _, field := range incoming {
		incomingByCode[field.FieldCode] = field
	}

	columnChanges := make([]string, 0, len(changes.Added)+len(changes.Modified))
	needsViewRebuild := false
	for _, modification := range changes.Modified {
		if modification.Kind == "type_widen" {
			needsViewRebuild = true
		}
	}

	for _, field := range changes.Added {
		definition, err := field.ColumnDefinition()
		if err != nil {
			return nil, err
		}
		// 追加可空列不扫存量行，可在线执行（06 §十四 C-4）。
		columnChanges = append(columnChanges, fmt.Sprintf("ALTER TABLE %s ADD COLUMN IF NOT EXISTS %s", table, definition))
	}

	for _, modification := range changes.Modified {
		field, exists := incomingByCode[modification.FieldCode]
		if !exists {
			return nil, fmt.Errorf("变更字段 %s 不在新契约字段集中", modification.FieldCode)
		}
		switch modification.Kind {
		case "type_widen":
			pgType, err := field.PGType()
			if err != nil {
				return nil, err
			}
			columnChanges = append(columnChanges, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE %s",
				table, field.PhysicalColumnName, pgType))
		case "nullable_relax":
			columnChanges = append(columnChanges, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP NOT NULL",
				table, field.PhysicalColumnName))
		default:
			// 默认值/校验规则变化不产生表结构 DDL。
		}
	}

	statements := make([]string, 0, len(columnChanges)+4)
	if needsViewRebuild {
		statements = append(statements, fmt.Sprintf("DROP VIEW IF EXISTS qc_scope.%s", table))
	}
	statements = append(statements, columnChanges...)
	if needsViewRebuild {
		statements = append(statements, BuildQCScopeViewSQL(assetCode)...)
	}
	return statements, nil
}

// DDLPlan 是发布时的完整 DDL 计划（供审计与人工复核展示）。
type DDLPlan struct {
	AssetCode  string   `json:"asset_code"`
	Table      string   `json:"table_name"`
	IsNewTable bool     `json:"is_new_table"`
	Statements []string `json:"statements"`
	// Note 说明空计划的原因（如 Major 按 C-4 不执行破坏性 DDL），便于界面与审计理解。
	Note string `json:"note,omitempty"`
}

// BuildPublishPlan 依据是否存在既有表与变更集生成发布 DDL 计划。
func BuildPublishPlan(assetCode string, existing []Field, incoming []Field) (*DDLPlan, SchemaChanges, Grade, error) {
	// 防御性再规范化：Field.Normalize 幂等，确保任何调用路径都不会把
	// 未规范化字段（空物理列名/未校验类型）带进 DDL。
	normalizedIncoming := make([]Field, 0, len(incoming))
	for _, field := range incoming {
		normalized, err := field.Normalize()
		if err != nil {
			return nil, SchemaChanges{}, GradeMajor, err
		}
		normalizedIncoming = append(normalizedIncoming, normalized)
	}
	incoming = normalizedIncoming

	changes := DetectChanges(existing, incoming)
	grade := GradeChanges(changes)
	if !grade.Compatible() {
		return nil, changes, grade, fmt.Errorf("不兼容变更（%s）不允许生成 DDL，需先完成 review", grade)
	}

	plan := &DDLPlan{AssetCode: assetCode, Table: CaptureTableName(assetCode)}
	if existing == nil {
		statements, err := BuildCreateTableSQL(assetCode, incoming)
		if err != nil {
			return nil, changes, grade, err
		}
		plan.IsNewTable = true
		plan.Statements = statements
		return plan, changes, grade, nil
	}

	statements, err := BuildAlterSQL(assetCode, incoming, changes)
	if err != nil {
		return nil, changes, grade, err
	}
	plan.Statements = statements
	return plan, changes, grade, nil
}

// SortedColumnNames 返回按名称排序的物理列名（用于插入语句与测试断言）。
func SortedColumnNames(fields []Field) []string {
	names := make([]string, 0, len(fields))
	for _, field := range fields {
		names = append(names, field.PhysicalColumnName)
	}
	sort.Strings(names)
	return names
}
