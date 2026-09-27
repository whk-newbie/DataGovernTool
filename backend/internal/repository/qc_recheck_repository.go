package repository

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// QcRecheckRepository 支撑导入批次复核（12 §5.3.3：资产同步后重新核验草稿并清 needs_verify）。
//
// 关键点：批次与"它创建了哪些草稿对象"的关联不是外键，而是**变更日志的 import_batch_id**
// （我们在导入落草稿时写入 object_change_logs.import_batch_id，见 service.QcConfigService）。
// 因此复核的取数入口就是变更日志，这也保证了"批次 → 对象"可反查、可审计（12 §11.1）。
type QcRecheckRepository struct{}

// NewQcRecheckRepository 构造仓储。
func NewQcRecheckRepository() *QcRecheckRepository { return &QcRecheckRepository{} }

// ImportedObjectRef 是导入批次创建的对象引用。
type ImportedObjectRef struct {
	ObjType      string
	ObjCode      string
	ObjVersionID int64
	Action       string
}

// ListImportedObjects 读取某批次创建的对象（按变更日志反查，去重）。
func (r *QcRecheckRepository) ListImportedObjects(ctx context.Context, tx pgx.Tx, importBatchID int64) ([]ImportedObjectRef, error) {
	const query = `
		SELECT DISTINCT ON (obj_type, obj_version_id) obj_type, COALESCE(obj_code, ''), obj_version_id, action
		FROM object_change_logs
		WHERE import_batch_id = $1 AND obj_version_id IS NOT NULL
		  AND action IN ('qc_rule.import_draft', 'qc_rule_group.import_draft', 'qc_template.import_draft')
		ORDER BY obj_type, obj_version_id, id`
	rows, err := tx.Query(ctx, query, importBatchID)
	if err != nil {
		return nil, fmt.Errorf("查询批次导入对象失败: %w", err)
	}
	defer rows.Close()

	objects := make([]ImportedObjectRef, 0, 8)
	for rows.Next() {
		var object ImportedObjectRef
		if err := rows.Scan(&object.ObjType, &object.ObjCode, &object.ObjVersionID, &object.Action); err != nil {
			return nil, fmt.Errorf("扫描批次导入对象失败: %w", err)
		}
		objects = append(objects, object)
	}
	return objects, rows.Err()
}

// ClearRuleNeedsVerify 清除规则草稿的 needs_verify（复核通过，12 §5.3.3）。
//
// 返回清理条数；仅清理仍为 TRUE 的行，便于统计"本次实际清位"的对象数。
func (r *QcRecheckRepository) ClearRuleNeedsVerify(ctx context.Context, tx pgx.Tx, ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `
		UPDATE qc_rule_versions SET needs_verify = FALSE, updated_at = NOW()
		WHERE id = ANY($1::bigint[]) AND COALESCE(needs_verify, FALSE) = TRUE`, ids)
	if err != nil {
		return 0, fmt.Errorf("清除规则待复核标记失败: %w", err)
	}
	return tag.RowsAffected(), nil
}

// ClearRuleGroupNeedsVerify 清除规则组草稿的 needs_verify。
func (r *QcRecheckRepository) ClearRuleGroupNeedsVerify(ctx context.Context, tx pgx.Tx, ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `
		UPDATE qc_rule_group_versions SET needs_verify = FALSE, updated_at = NOW()
		WHERE id = ANY($1::bigint[]) AND COALESCE(needs_verify, FALSE) = TRUE`, ids)
	if err != nil {
		return 0, fmt.Errorf("清除规则组待复核标记失败: %w", err)
	}
	return tag.RowsAffected(), nil
}

// ClearTemplateNeedsVerify 清除模板草稿的 needs_verify。
func (r *QcRecheckRepository) ClearTemplateNeedsVerify(ctx context.Context, tx pgx.Tx, ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `
		UPDATE qc_template_versions SET needs_verify = FALSE, updated_at = NOW()
		WHERE id = ANY($1::bigint[]) AND COALESCE(needs_verify, FALSE) = TRUE`, ids)
	if err != nil {
		return 0, fmt.Errorf("清除模板待复核标记失败: %w", err)
	}
	return tag.RowsAffected(), nil
}

// MarkImportedObjectsForVerify 把批次导入的对象统一标记为待复核（用于字段核验未通过时）。
//
// 与 Clear* 对称：导入时若字段核验未通过（missing_fields/asset_missing），草稿应带 needs_verify，
// 由复核清位后才允许发布（21 §3.1 闸口）。
func (r *QcRecheckRepository) MarkImportedObjectsForVerify(ctx context.Context, tx pgx.Tx,
	rules, groups, templates []int64) error {
	if len(rules) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE qc_rule_versions SET needs_verify = TRUE, updated_at = NOW()
			WHERE id = ANY($1::bigint[])`, rules); err != nil {
			return fmt.Errorf("标记规则待复核失败: %w", err)
		}
	}
	if len(groups) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE qc_rule_group_versions SET needs_verify = TRUE, updated_at = NOW()
			WHERE id = ANY($1::bigint[])`, groups); err != nil {
			return fmt.Errorf("标记规则组待复核失败: %w", err)
		}
	}
	if len(templates) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE qc_template_versions SET needs_verify = TRUE, updated_at = NOW()
			WHERE id = ANY($1::bigint[])`, templates); err != nil {
			return fmt.Errorf("标记模板待复核失败: %w", err)
		}
	}
	return nil
}
