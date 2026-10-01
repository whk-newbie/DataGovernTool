package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
)

// AssetRepository 访问资产、契约与绑定相关表（02 §4、06 §十~§十九）。
type AssetRepository struct{}

// NewAssetRepository 构造仓储。
func NewAssetRepository() *AssetRepository { return &AssetRepository{} }

// FindAssetByCode 按资产码查找资产。
func (r *AssetRepository) FindAssetByCode(ctx context.Context, tx pgx.Tx, code string) (*entity.DataAsset, error) {
	const query = `
		SELECT id, code, name, COALESCE(category, ''), COALESCE(description, ''),
		       COALESCE(business_domain, ''), is_system, COALESCE(created_by, ''), created_at, updated_at
		FROM data_assets
		WHERE code = $1`
	return scanAsset(tx.QueryRow(ctx, query, code))
}

// FindAssetByID 按主键查找资产。
func (r *AssetRepository) FindAssetByID(ctx context.Context, tx pgx.Tx, id int64) (*entity.DataAsset, error) {
	const query = `
		SELECT id, code, name, COALESCE(category, ''), COALESCE(description, ''),
		       COALESCE(business_domain, ''), is_system, COALESCE(created_by, ''), created_at, updated_at
		FROM data_assets
		WHERE id = $1`
	return scanAsset(tx.QueryRow(ctx, query, id))
}

// ListAssets 分页列出资产（按 code 排序）。
// AssetListFilter 是资产列表的筛选条件（新增筛选项请同时补 service/handler/dto 与用例）。
type AssetListFilter struct {
	Keyword        string
	Category       string
	BusinessDomain string
}

func (r *AssetRepository) ListAssets(ctx context.Context, tx pgx.Tx, filter AssetListFilter, page, pageSize int) ([]entity.DataAsset, int64, error) {
	const countQuery = `
		SELECT COUNT(*) FROM data_assets
		WHERE ($1 = '' OR code ILIKE '%' || $1 || '%' OR name ILIKE '%' || $1 || '%')
		  AND ($2 = '' OR category = $2)
		  AND ($3 = '' OR business_domain = $3)`
	var total int64
	if err := tx.QueryRow(ctx, countQuery, filter.Keyword, filter.Category, filter.BusinessDomain).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计资产失败: %w", err)
	}

	const listQuery = `
		SELECT id, code, name, COALESCE(category, ''), COALESCE(description, ''),
		       COALESCE(business_domain, ''), is_system, COALESCE(created_by, ''), created_at, updated_at
		FROM data_assets
		WHERE ($1 = '' OR code ILIKE '%' || $1 || '%' OR name ILIKE '%' || $1 || '%')
		  AND ($2 = '' OR category = $2)
		  AND ($3 = '' OR business_domain = $3)
		ORDER BY code
		LIMIT $4 OFFSET $5`
	rows, err := tx.Query(ctx, listQuery, filter.Keyword, filter.Category, filter.BusinessDomain,
		pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询资产失败: %w", err)
	}
	defer rows.Close()

	assets := make([]entity.DataAsset, 0, pageSize)
	for rows.Next() {
		var asset entity.DataAsset
		if err := rows.Scan(&asset.ID, &asset.Code, &asset.Name, &asset.Category, &asset.Description,
			&asset.BusinessDomain, &asset.IsSystem, &asset.CreatedBy, &asset.CreatedAt, &asset.UpdatedAt); err != nil {
			return nil, 0, fmt.Errorf("扫描资产失败: %w", err)
		}
		assets = append(assets, asset)
	}
	return assets, total, rows.Err()
}

// InsertAsset 创建资产（code 冲突返回 ErrConflict）。
func (r *AssetRepository) InsertAsset(ctx context.Context, tx pgx.Tx, asset entity.DataAsset) (*entity.DataAsset, error) {
	const query = `
		INSERT INTO data_assets (code, name, category, description, business_domain, is_system, created_by)
		VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), NULLIF($5, ''), $6, NULLIF($7, ''))
		RETURNING id, code, name, COALESCE(category, ''), COALESCE(description, ''),
		          COALESCE(business_domain, ''), is_system, COALESCE(created_by, ''), created_at, updated_at`
	created, err := scanAsset(tx.QueryRow(ctx, query,
		asset.Code, asset.Name, asset.Category, asset.Description, asset.BusinessDomain, asset.IsSystem, asset.CreatedBy))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, err
	}
	return created, nil
}

// UpdateAsset 更新资产可变字段。
func (r *AssetRepository) UpdateAsset(ctx context.Context, tx pgx.Tx, asset entity.DataAsset) (*entity.DataAsset, error) {
	const query = `
		UPDATE data_assets
		SET name = $2, category = NULLIF($3, ''), description = NULLIF($4, ''),
		    business_domain = NULLIF($5, ''), updated_at = NOW()
		WHERE id = $1
		RETURNING id, code, name, COALESCE(category, ''), COALESCE(description, ''),
		          COALESCE(business_domain, ''), is_system, COALESCE(created_by, ''), created_at, updated_at`
	return scanAsset(tx.QueryRow(ctx, query, asset.ID, asset.Name, asset.Category, asset.Description, asset.BusinessDomain))
}

// InsertContractVersion 写入契约版本（status 由调用方给定）。
func (r *AssetRepository) InsertContractVersion(ctx context.Context, tx pgx.Tx, version entity.ContractVersion) (*entity.ContractVersion, error) {
	const query = `
		INSERT INTO data_contract_versions (
			data_asset_id, version, status, change_summary, change_grade,
			submitted_by, submitted_at, previous_version_id
		) VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), NULLIF($6, ''), $7, $8)
		RETURNING id, data_asset_id, version, status, COALESCE(change_summary, ''),
		          COALESCE(change_grade, ''), published_at, COALESCE(published_by, ''),
		          deprecated_at, COALESCE(submitted_by, ''), submitted_at,
		          COALESCE(reviewed_by, ''), reviewed_at, COALESCE(review_comment, ''),
		          COALESCE(deprecated_by, ''), previous_version_id, created_at, updated_at`
	created, err := scanContractVersion(tx.QueryRow(ctx, query,
		version.DataAssetID, version.Version, version.Status, version.ChangeSummary, version.ChangeGrade,
		version.SubmittedBy, version.SubmittedAt, version.PreviousVersionID))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, err
	}
	return created, nil
}

// FindContractVersionByID 按主键查契约版本。
func (r *AssetRepository) FindContractVersionByID(ctx context.Context, tx pgx.Tx, id int64) (*entity.ContractVersion, error) {
	const query = `
		SELECT id, data_asset_id, version, status, COALESCE(change_summary, ''),
		       COALESCE(change_grade, ''), published_at, COALESCE(published_by, ''),
		       deprecated_at, COALESCE(submitted_by, ''), submitted_at,
		       COALESCE(reviewed_by, ''), reviewed_at, COALESCE(review_comment, ''),
		       COALESCE(deprecated_by, ''), previous_version_id, created_at, updated_at
		FROM data_contract_versions
		WHERE id = $1`
	return scanContractVersion(tx.QueryRow(ctx, query, id))
}

// FindLatestContractVersion 返回资产的最新契约版本（含任意状态），无记录返回 ErrNotFound。
func (r *AssetRepository) FindLatestContractVersion(ctx context.Context, tx pgx.Tx, assetID int64) (*entity.ContractVersion, error) {
	const query = `
		SELECT id, data_asset_id, version, status, COALESCE(change_summary, ''),
		       COALESCE(change_grade, ''), published_at, COALESCE(published_by, ''),
		       deprecated_at, COALESCE(submitted_by, ''), submitted_at,
		       COALESCE(reviewed_by, ''), reviewed_at, COALESCE(review_comment, ''),
		       COALESCE(deprecated_by, ''), previous_version_id, created_at, updated_at
		FROM data_contract_versions
		WHERE data_asset_id = $1
		ORDER BY created_at DESC, id DESC
		LIMIT 1`
	return scanContractVersion(tx.QueryRow(ctx, query, assetID))
}

// FindLatestPublishedVersion 返回资产最新已发布契约版本。
func (r *AssetRepository) FindLatestPublishedVersion(ctx context.Context, tx pgx.Tx, assetID int64) (*entity.ContractVersion, error) {
	const query = `
		SELECT id, data_asset_id, version, status, COALESCE(change_summary, ''),
		       COALESCE(change_grade, ''), published_at, COALESCE(published_by, ''),
		       deprecated_at, COALESCE(submitted_by, ''), submitted_at,
		       COALESCE(reviewed_by, ''), reviewed_at, COALESCE(review_comment, ''),
		       COALESCE(deprecated_by, ''), previous_version_id, created_at, updated_at
		FROM data_contract_versions
		WHERE data_asset_id = $1 AND status = 'published'
		ORDER BY published_at DESC NULLS LAST, id DESC
		LIMIT 1`
	return scanContractVersion(tx.QueryRow(ctx, query, assetID))
}

// ListContractVersions 列出资产的契约版本（时间倒序）。
func (r *AssetRepository) ListContractVersions(ctx context.Context, tx pgx.Tx, assetID int64) ([]entity.ContractVersion, error) {
	const query = `
		SELECT id, data_asset_id, version, status, COALESCE(change_summary, ''),
		       COALESCE(change_grade, ''), published_at, COALESCE(published_by, ''),
		       deprecated_at, COALESCE(submitted_by, ''), submitted_at,
		       COALESCE(reviewed_by, ''), reviewed_at, COALESCE(review_comment, ''),
		       COALESCE(deprecated_by, ''), previous_version_id, created_at, updated_at
		FROM data_contract_versions
		WHERE data_asset_id = $1
		ORDER BY created_at DESC, id DESC`
	rows, err := tx.Query(ctx, query, assetID)
	if err != nil {
		return nil, fmt.Errorf("查询契约版本失败: %w", err)
	}
	defer rows.Close()

	versions := make([]entity.ContractVersion, 0, 8)
	for rows.Next() {
		version, err := scanContractVersion(rows)
		if err != nil {
			return nil, err
		}
		versions = append(versions, *version)
	}
	return versions, rows.Err()
}

// ContractListRow 是契约列表行：版本 + 所属资产编码/名称（供审批与跨资产浏览）。
type ContractListRow struct {
	Version   entity.ContractVersion
	AssetCode string
	AssetName string
}

// ListContracts 按状态分页查询契约版本（status 为空表示不过滤），并带出所属资产编码/名称。
//
// 用途：契约变更审批页的"待审列表"（19 §二 asset:contract.review）与跨资产契约浏览。
// 排序：待审/草稿按提交时间升序（先提交先审），其余按创建时间倒序（最新在前）。
func (r *AssetRepository) ListContracts(ctx context.Context, tx pgx.Tx, status, keyword string, page, pageSize int) ([]ContractListRow, int64, error) {
	// keyword 匹配资产编码 / 资产名（审批页按资产定位待审契约）。
	// count 与 list 共用同一条件，避免"总数与数据口径不一致"。
	const where = `
		WHERE ($1 = '' OR v.status = $1)
		  AND ($2 = '' OR a.code ILIKE '%' || $2 || '%' OR a.name ILIKE '%' || $2 || '%')`
	const countQuery = `
		SELECT COUNT(*)
		FROM data_contract_versions v
		JOIN data_assets a ON a.id = v.data_asset_id` + where
	var total int64
	if err := tx.QueryRow(ctx, countQuery, status, keyword).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计契约列表失败: %w", err)
	}

	const query = `
		SELECT v.id, v.data_asset_id, v.version, v.status, COALESCE(v.change_summary, ''),
		       COALESCE(v.change_grade, ''), v.published_at, COALESCE(v.published_by, ''),
		       v.deprecated_at, COALESCE(v.submitted_by, ''), v.submitted_at,
		       COALESCE(v.reviewed_by, ''), v.reviewed_at, COALESCE(v.review_comment, ''),
		       COALESCE(v.deprecated_by, ''), v.previous_version_id, v.created_at, v.updated_at,
		       a.code, a.name
		FROM data_contract_versions v
		JOIN data_assets a ON a.id = v.data_asset_id` + where + `
		ORDER BY CASE WHEN v.status IN ('in_review', 'draft') THEN v.created_at END ASC NULLS LAST,
		         v.created_at DESC, v.id DESC
		LIMIT $3 OFFSET $4`
	rows, err := tx.Query(ctx, query, status, keyword, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询契约列表失败: %w", err)
	}
	defer rows.Close()

	list := make([]ContractListRow, 0, pageSize)
	for rows.Next() {
		var row ContractListRow
		version := &row.Version
		if err := rows.Scan(&version.ID, &version.DataAssetID, &version.Version, &version.Status,
			&version.ChangeSummary, &version.ChangeGrade, &version.PublishedAt, &version.PublishedBy,
			&version.DeprecatedAt, &version.SubmittedBy, &version.SubmittedAt,
			&version.ReviewedBy, &version.ReviewedAt, &version.ReviewComment,
			&version.DeprecatedBy, &version.PreviousVersionID, &version.CreatedAt, &version.UpdatedAt,
			&row.AssetCode, &row.AssetName); err != nil {
			return nil, 0, fmt.Errorf("扫描契约列表失败: %w", err)
		}
		list = append(list, row)
	}
	return list, total, rows.Err()
}

// UpdateContractStatus 更新契约状态与生命周期元数据。
func (r *AssetRepository) UpdateContractStatus(ctx context.Context, tx pgx.Tx, update entity.ContractStatusUpdate) (*entity.ContractVersion, error) {
	const query = `
		UPDATE data_contract_versions
		SET status = $2::varchar,
		    change_summary = COALESCE(NULLIF($3, ''), change_summary),
		    reviewed_by = COALESCE(NULLIF($4, ''), reviewed_by),
		    reviewed_at = CASE WHEN $4::text IS NULL OR $4::text = '' THEN reviewed_at ELSE NOW() END,
		    review_comment = COALESCE(NULLIF($5, ''), review_comment),
		    published_by = CASE WHEN $2::text = 'published' THEN $6::varchar ELSE published_by END,
		    published_at = CASE WHEN $2::text = 'published' THEN NOW() ELSE published_at END,
		    deprecated_by = CASE WHEN $2::text = 'deprecated' THEN $6::varchar ELSE deprecated_by END,
		    deprecated_at = CASE WHEN $2::text = 'deprecated' THEN NOW() ELSE deprecated_at END,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING id, data_asset_id, version, status, COALESCE(change_summary, ''),
		          COALESCE(change_grade, ''), published_at, COALESCE(published_by, ''),
		          deprecated_at, COALESCE(submitted_by, ''), submitted_at,
		          COALESCE(reviewed_by, ''), reviewed_at, COALESCE(review_comment, ''),
		          COALESCE(deprecated_by, ''), previous_version_id, created_at, updated_at`
	updated, err := scanContractVersion(tx.QueryRow(ctx, query,
		update.ID, update.Status, update.ChangeSummary, update.ReviewedBy, update.ReviewComment, update.Actor))
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// InsertContractFields 批量写入契约字段（保持 field_order）。
func (r *AssetRepository) InsertContractFields(ctx context.Context, tx pgx.Tx, contractVersionID int64, fields []contract.Field) error {
	const query = `
		INSERT INTO data_contract_version_fields (
			contract_version_id, field_code, field_name, field_type, physical_column_name,
			max_length, precision_scale, is_nullable, is_natural_key, default_value,
			validation_rules, dictionary_code, sensitivity_level, is_indexed,
			is_qc_enabled, is_exportable, is_fillable, fill_strategy, field_order, description
		) VALUES (
			$1, $2, $3, $4, $5,
			NULLIF($6, 0), NULLIF($7, ''), $8, $9, NULLIF($10, ''),
			$11, NULLIF($12, ''), NULLIF($13, ''), $14,
			$15, $16, $17, NULLIF($18, ''), $19, NULLIF($20, '')
		)
		ON CONFLICT (contract_version_id, field_code) DO NOTHING`
	for index, field := range fields {
		order := field.FieldOrder
		if order == 0 {
			order = index + 1
		}
		rules := any(nil)
		if len(field.ValidationRules) > 0 {
			rules = field.ValidationRules
		}
		if _, err := tx.Exec(ctx, query,
			contractVersionID, field.FieldCode, field.FieldName, field.FieldType, field.PhysicalColumnName,
			field.MaxLength, field.PrecisionScale, field.IsNullable, field.IsNaturalKey, field.DefaultValue,
			rules, field.DictionaryCode, field.SensitivityLevel, field.IsIndexed,
			field.IsQCEnabled, field.IsExportable, field.IsFillable, field.FillStrategy, order, field.Description,
		); err != nil {
			return fmt.Errorf("写入契约字段 %s 失败: %w", field.FieldCode, err)
		}
	}
	return nil
}

// ListContractFields 读取契约字段（按 field_order）。
func (r *AssetRepository) ListContractFields(ctx context.Context, tx pgx.Tx, contractVersionID int64) ([]contract.Field, error) {
	const query = `
		SELECT field_code, field_name, field_type, physical_column_name,
		       COALESCE(max_length, 0), COALESCE(precision_scale, ''), is_nullable, is_natural_key,
		       COALESCE(default_value, ''), validation_rules, COALESCE(dictionary_code, ''),
		       COALESCE(sensitivity_level, ''), is_indexed, is_qc_enabled, is_exportable,
		       is_fillable, COALESCE(fill_strategy, ''), COALESCE(field_order, 0), COALESCE(description, '')
		FROM data_contract_version_fields
		WHERE contract_version_id = $1
		ORDER BY field_order, id`
	rows, err := tx.Query(ctx, query, contractVersionID)
	if err != nil {
		return nil, fmt.Errorf("查询契约字段失败: %w", err)
	}
	defer rows.Close()

	fields := make([]contract.Field, 0, 32)
	for rows.Next() {
		var (
			field contract.Field
			rules map[string]any
		)
		if err := rows.Scan(&field.FieldCode, &field.FieldName, &field.FieldType, &field.PhysicalColumnName,
			&field.MaxLength, &field.PrecisionScale, &field.IsNullable, &field.IsNaturalKey,
			&field.DefaultValue, &rules, &field.DictionaryCode, &field.SensitivityLevel, &field.IsIndexed,
			&field.IsQCEnabled, &field.IsExportable, &field.IsFillable, &field.FillStrategy,
			&field.FieldOrder, &field.Description); err != nil {
			return nil, fmt.Errorf("扫描契约字段失败: %w", err)
		}
		field.ValidationRules = rules
		fields = append(fields, field)
	}
	return fields, rows.Err()
}

// UpsertStorageBinding 记录资产表存储绑定（publish 时写入）。
func (r *AssetRepository) UpsertStorageBinding(ctx context.Context, tx pgx.Tx, assetID, contractVersionID int64, tableName string) error {
	const query = `
		INSERT INTO data_asset_storage_bindings (
			data_asset_id, contract_version_id, storage_type, table_name, partition_strategy, partition_key
		) VALUES ($1, $2, 'postgres_table', $3, 'hash', 'capture_batch_id')
		ON CONFLICT (data_asset_id, contract_version_id) DO UPDATE
		SET table_name = EXCLUDED.table_name,
		    partition_strategy = EXCLUDED.partition_strategy,
		    partition_key = EXCLUDED.partition_key`
	if _, err := tx.Exec(ctx, query, assetID, contractVersionID, tableName); err != nil {
		return fmt.Errorf("写入存储绑定失败: %w", err)
	}
	return nil
}

// UpsertTenantBinding 建立/更新租户与契约版本的绑定（02 §4.8、06 §13.1 C-3）。
func (r *AssetRepository) UpsertTenantBinding(ctx context.Context, tx pgx.Tx, tenantID, assetID, contractVersionID int64, enabled bool) error {
	const query = `
		INSERT INTO tenant_asset_bindings (tenant_id, data_asset_id, contract_version_id, is_enabled)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (tenant_id, data_asset_id) DO UPDATE
		SET contract_version_id = EXCLUDED.contract_version_id,
		    is_enabled = EXCLUDED.is_enabled,
		    updated_at = NOW()`
	if _, err := tx.Exec(ctx, query, tenantID, assetID, contractVersionID, enabled); err != nil {
		return fmt.Errorf("写入租户资产绑定失败: %w", err)
	}
	return nil
}

// FindBoundContract 返回租户对某资产已绑定且启用的契约版本（字段核验的基准，06 §十七）。
func (r *AssetRepository) FindBoundContract(ctx context.Context, tx pgx.Tx, tenantID, assetID int64) (*entity.ContractVersion, error) {
	const query = `
		SELECT cv.id, cv.data_asset_id, cv.version, cv.status, COALESCE(cv.change_summary, ''),
		       COALESCE(cv.change_grade, ''), cv.published_at, COALESCE(cv.published_by, ''),
		       cv.deprecated_at, COALESCE(cv.submitted_by, ''), cv.submitted_at,
		       COALESCE(cv.reviewed_by, ''), cv.reviewed_at, COALESCE(cv.review_comment, ''),
		       COALESCE(cv.deprecated_by, ''), cv.previous_version_id, cv.created_at, cv.updated_at
		FROM tenant_asset_bindings b
		JOIN data_contract_versions cv ON cv.id = b.contract_version_id
		WHERE b.tenant_id = $1 AND b.data_asset_id = $2 AND b.is_enabled = TRUE
		  AND cv.status = 'published'`
	return scanContractVersion(tx.QueryRow(ctx, query, tenantID, assetID))
}

// InsertObjectChangeLog 写入对象变更审计（11 §4.2/§4.4）。
func (r *AssetRepository) InsertObjectChangeLog(ctx context.Context, tx pgx.Tx, entry ObjectChangeEntry) error {
	const query = `
		INSERT INTO object_change_logs (
			tenant_id, user_id, username, user_agent, request_ip,
			obj_type, obj_code, obj_version_id, obj_version, obj_name,
			action, action_result, error_message,
			before_snapshot, after_snapshot, diff, change_reason,
			source, trace_id, import_batch_id
		) VALUES (
			$1, $2, $3, NULLIF($4, ''), NULLIF($5, ''),
			$6, $7, $8, NULLIF($9, ''), NULLIF($10, ''),
			$11, $12, NULLIF($13, ''),
			$14, $15, $16, NULLIF($17, ''),
			$18, NULLIF($19, ''), $20
		)`
	if _, err := tx.Exec(ctx, query,
		entry.TenantID, entry.UserID, entry.Username, entry.UserAgent, entry.RequestIP,
		entry.ObjType, entry.ObjCode, entry.ObjVersionID, entry.ObjVersion, entry.ObjName,
		entry.Action, entry.ActionResult, entry.ErrorMessage,
		entry.BeforeSnapshot, entry.AfterSnapshot, entry.Diff, entry.ChangeReason,
		entry.Source, entry.TraceID, entry.ImportBatchID,
	); err != nil {
		return fmt.Errorf("写入对象变更日志失败: %w", err)
	}
	return nil
}

// ObjectChangeEntry 是对象变更日志写入参数（11 §4.2）。
type ObjectChangeEntry struct {
	TenantID       *int64
	UserID         *int64
	Username       string
	UserAgent      string
	RequestIP      string
	ObjType        string
	ObjCode        string
	ObjVersionID   *int64
	ObjVersion     string
	ObjName        string
	Action         string
	ActionResult   string
	ErrorMessage   string
	BeforeSnapshot any
	AfterSnapshot  any
	Diff           any
	ChangeReason   string
	Source         string
	// ImportBatchID 记录变更来源的导入批次（12 §11.1 幂等守卫：同一批次的变更可反查）。
	ImportBatchID *int64
	TraceID       string
}

// scanAsset 扫描资产行。
func scanAsset(row pgx.Row) (*entity.DataAsset, error) {
	var asset entity.DataAsset
	err := row.Scan(&asset.ID, &asset.Code, &asset.Name, &asset.Category, &asset.Description,
		&asset.BusinessDomain, &asset.IsSystem, &asset.CreatedBy, &asset.CreatedAt, &asset.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("扫描资产失败: %w", err)
	}
	return &asset, nil
}

// scanContractVersion 扫描契约版本行（pgx.Row 与 pgx.Rows 共用）。
func scanContractVersion(row pgx.Row) (*entity.ContractVersion, error) {
	var version entity.ContractVersion
	err := row.Scan(&version.ID, &version.DataAssetID, &version.Version, &version.Status,
		&version.ChangeSummary, &version.ChangeGrade, &version.PublishedAt, &version.PublishedBy,
		&version.DeprecatedAt, &version.SubmittedBy, &version.SubmittedAt,
		&version.ReviewedBy, &version.ReviewedAt, &version.ReviewComment,
		&version.DeprecatedBy, &version.PreviousVersionID, &version.CreatedAt, &version.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("扫描契约版本失败: %w", err)
	}
	return &version, nil
}

// isUniqueViolation 判断是否为唯一约束冲突（PG SQLSTATE 23505）。
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23505"
	}
	return false
}
