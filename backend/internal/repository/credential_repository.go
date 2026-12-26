// Package repository 的目标系统凭证仓储（20 §七、25 §3.6；迁移 000027）。
//
// 安全约定（20 §七）：
//   - 本仓储只读写 **secret 引用**（env:VAR / file:///abs/path / vault://<mount>/<path>#<field>），**明文不落库**；
//   - 所有查询都显式带 `tenant_id` 条件（与 RLS 双重保险，严格租户边界）；
//   - 轮换：旧版本置 retired 保留、新版本置 active、主表推进 current_version；
//   - 吊销：版本置 retired、主表置 revoked；记录保留，不可恢复（服务层拒绝后续变更）。
package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// 凭证状态（target_credentials.status）。
const (
	CredentialStatusActive  = "active"
	CredentialStatusRevoked = "revoked"
)

// 凭证版本状态（credential_versions.status）。
const (
	CredentialVersionActive  = "active"
	CredentialVersionRetired = "retired"
)

// Credential 是目标系统凭证登记（只含 secret 引用，不含明文）。
type Credential struct {
	ID             int64
	TenantID       int64
	Name           string
	TargetSystem   string
	Description    string
	SecretRef      string
	Status         string
	CurrentVersion int
	LastRotatedAt  *time.Time
	NextRotationAt *time.Time
	RevokedAt      *time.Time
	RevokedBy      string
	RevokeReason   string
	CreatedBy      string
	UpdatedBy      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// CredentialVersion 是一个历史版本（轮换/吊销后保留，供审计追溯）。
type CredentialVersion struct {
	ID           int64
	TenantID     int64
	CredentialID int64
	Version      int
	SecretRef    string
	Status       string
	Note         string
	CreatedBy    string
	CreatedAt    time.Time
	RetiredAt    *time.Time
	RetiredBy    string
	RetireReason string
}

// CredentialFilter 是凭证列表过滤条件（租户必填）。
type CredentialFilter struct {
	TenantID     int64
	Keyword      string
	TargetSystem string
	Status       string
	Page         int
	PageSize     int
}

// CredentialMetadataUpdate 是元数据修改入参（不包含 secret_ref：引用只能通过轮换变更）。
type CredentialMetadataUpdate struct {
	TenantID       int64
	CredentialID   int64
	Name           string
	TargetSystem   string
	Description    string
	NextRotationAt *time.Time
	UpdatedBy      string
}

// CredentialRotation 是轮换入参（登记新引用并推进版本；旧版本退役保留）。
type CredentialRotation struct {
	TenantID       int64
	CredentialID   int64
	FromVersion    int
	ToVersion      int
	NewSecretRef   string
	NextRotationAt *time.Time
	Reason         string
	Actor          string
}

// CredentialRevocation 是吊销入参（终态：不可恢复）。
type CredentialRevocation struct {
	TenantID        int64
	CredentialID    int64
	ExpectedVersion int
	Reason          string
	Actor           string
}

// CredentialRepository 提供凭证登记、版本与生命周期写操作。
type CredentialRepository struct{}

// NewCredentialRepository 构造仓储。
func NewCredentialRepository() *CredentialRepository { return &CredentialRepository{} }

// credentialColumns 是凭证主表查询列（列表/详情/写入共用）。
const credentialColumns = `
	id, tenant_id, name, target_system, COALESCE(description, ''), secret_ref, status, current_version,
	last_rotated_at, next_rotation_at, revoked_at, COALESCE(revoked_by, ''), COALESCE(revoke_reason, ''),
	COALESCE(created_by, ''), COALESCE(updated_by, ''), created_at, updated_at`

// credentialVersionColumns 是版本表查询列。
const credentialVersionColumns = `
	id, tenant_id, credential_id, version, secret_ref, status, COALESCE(note, ''),
	COALESCE(created_by, ''), created_at, retired_at, COALESCE(retired_by, ''), COALESCE(retire_reason, '')`

// scanCredential 扫描一行凭证（无行返回 ErrNotFound）。
func scanCredential(row pgx.Row) (*Credential, error) {
	var item Credential
	err := row.Scan(&item.ID, &item.TenantID, &item.Name, &item.TargetSystem, &item.Description, &item.SecretRef,
		&item.Status, &item.CurrentVersion, &item.LastRotatedAt, &item.NextRotationAt, &item.RevokedAt,
		&item.RevokedBy, &item.RevokeReason, &item.CreatedBy, &item.UpdatedBy, &item.CreatedAt, &item.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("扫描凭证失败: %w", err)
	}
	return &item, nil
}

// scanCredentialVersion 扫描一行凭证版本（无行返回 ErrNotFound）。
func scanCredentialVersion(row pgx.Row) (*CredentialVersion, error) {
	var item CredentialVersion
	err := row.Scan(&item.ID, &item.TenantID, &item.CredentialID, &item.Version, &item.SecretRef, &item.Status,
		&item.Note, &item.CreatedBy, &item.CreatedAt, &item.RetiredAt, &item.RetiredBy, &item.RetireReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("扫描凭证版本失败: %w", err)
	}
	return &item, nil
}

// List 分页查询凭证（租户内；支持关键字/目标系统/状态过滤）。
func (r *CredentialRepository) List(ctx context.Context, tx pgx.Tx, filter CredentialFilter) ([]Credential, int64, error) {
	page, pageSize := filter.Page, filter.PageSize
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 200 {
		pageSize = 200
	}

	// 关键字匹配名称/目标系统/引用/说明；引用本身不是明文，检索它便于定位登记项。
	const where = `
		WHERE tenant_id = $1
		  AND ($2 = '' OR status = $2)
		  AND ($3 = '' OR target_system = $3)
		  AND ($4 = '' OR name ILIKE '%' || $4 || '%'
		       OR target_system ILIKE '%' || $4 || '%'
		       OR secret_ref ILIKE '%' || $4 || '%'
		       OR COALESCE(description, '') ILIKE '%' || $4 || '%')`

	var total int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM target_credentials`+where,
		filter.TenantID, filter.Status, filter.TargetSystem, filter.Keyword).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计凭证失败: %w", err)
	}

	rows, err := tx.Query(ctx, `SELECT `+credentialColumns+`
		FROM target_credentials`+where+`
		ORDER BY updated_at DESC, id DESC
		LIMIT $5 OFFSET $6`,
		filter.TenantID, filter.Status, filter.TargetSystem, filter.Keyword,
		pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("查询凭证列表失败: %w", err)
	}
	defer rows.Close()

	items := make([]Credential, 0, pageSize)
	for rows.Next() {
		item, err := scanCredential(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, *item)
	}
	return items, total, rows.Err()
}

// Find 按 id 查询当前租户的凭证（跨租户不可见 → ErrNotFound）。
func (r *CredentialRepository) Find(ctx context.Context, tx pgx.Tx, tenantID, credentialID int64) (*Credential, error) {
	const query = `SELECT ` + credentialColumns + `
		FROM target_credentials
		WHERE id = $1 AND tenant_id = $2`
	return scanCredential(tx.QueryRow(ctx, query, credentialID, tenantID))
}

// FindByName 按名称精确查询当前租户的凭证（跨租户不可见 → ErrNotFound）。
//
// 用途：Agent 运行时按凭证名取用目标凭证（POST /agent/v1/credentials:acquire）。
// 显式带 tenant_id 条件（与 RLS 双重保险）；调用方仍需校验 status=active。
func (r *CredentialRepository) FindByName(ctx context.Context, tx pgx.Tx, tenantID int64, name string) (*Credential, error) {
	const query = `SELECT ` + credentialColumns + `
		FROM target_credentials
		WHERE tenant_id = $1 AND name = $2`
	return scanCredential(tx.QueryRow(ctx, query, tenantID, name))
}

// ListVersions 列出一个凭证的全部版本（新版本在前；含已退役版本，供审计追溯）。
func (r *CredentialRepository) ListVersions(ctx context.Context, tx pgx.Tx, tenantID, credentialID int64) ([]CredentialVersion, error) {
	const query = `SELECT ` + credentialVersionColumns + `
		FROM credential_versions
		WHERE tenant_id = $1 AND credential_id = $2
		ORDER BY version DESC`
	rows, err := tx.Query(ctx, query, tenantID, credentialID)
	if err != nil {
		return nil, fmt.Errorf("查询凭证版本失败: %w", err)
	}
	defer rows.Close()

	items := make([]CredentialVersion, 0, 4)
	for rows.Next() {
		item, err := scanCredentialVersion(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *item)
	}
	return items, rows.Err()
}

// ExistsByName 判断租户内是否已有同名凭证（excludeID>0 时排除自身，供改名用）。
func (r *CredentialRepository) ExistsByName(ctx context.Context, tx pgx.Tx, tenantID int64, name string, excludeID int64) (bool, error) {
	var exists bool
	const query = `
		SELECT EXISTS(
			SELECT 1 FROM target_credentials
			WHERE tenant_id = $1 AND name = $2 AND ($3 = 0 OR id <> $3)
		)`
	if err := tx.QueryRow(ctx, query, tenantID, name, excludeID).Scan(&exists); err != nil {
		return false, fmt.Errorf("校验凭证名称唯一性失败: %w", err)
	}
	return exists, nil
}

// RefExists 判断租户内是否已登记过该 secret 引用（含历史版本与已吊销凭证——同一租户引用唯一）。
func (r *CredentialRepository) RefExists(ctx context.Context, tx pgx.Tx, tenantID int64, secretRef string) (bool, error) {
	var exists bool
	const query = `
		SELECT EXISTS(SELECT 1 FROM credential_versions WHERE tenant_id = $1 AND secret_ref = $2)
		    OR EXISTS(SELECT 1 FROM target_credentials WHERE tenant_id = $1 AND secret_ref = $2)`
	if err := tx.QueryRow(ctx, query, tenantID, secretRef).Scan(&exists); err != nil {
		return false, fmt.Errorf("校验密钥引用唯一性失败: %w", err)
	}
	return exists, nil
}

// Insert 新建凭证主记录（初始状态 active、版本 1；版本行由 InsertVersion 单独写入）。
func (r *CredentialRepository) Insert(ctx context.Context, tx pgx.Tx, cred Credential) (*Credential, error) {
	const query = `
		INSERT INTO target_credentials (
			tenant_id, name, target_system, description, secret_ref, status, current_version,
			last_rotated_at, next_rotation_at, created_by, updated_by
		) VALUES (
			$1, $2, $3, NULLIF($4, ''), $5, 'active', 1,
			NULL, $6, NULLIF($7, ''), NULLIF($7, '')
		)
		RETURNING ` + credentialColumns
	inserted, err := scanCredential(tx.QueryRow(ctx, query,
		cred.TenantID, cred.Name, cred.TargetSystem, cred.Description, cred.SecretRef,
		cred.NextRotationAt, cred.CreatedBy))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		if errors.Is(err, ErrNotFound) {
			return nil, err
		}
		return nil, fmt.Errorf("写入凭证失败: %w", err)
	}
	return inserted, nil
}

// InsertVersion 写入一个版本记录（状态 active；注释/原因可空）。
func (r *CredentialRepository) InsertVersion(ctx context.Context, tx pgx.Tx, version CredentialVersion) (*CredentialVersion, error) {
	const query = `
		INSERT INTO credential_versions (tenant_id, credential_id, version, secret_ref, status, note, created_by)
		VALUES ($1, $2, $3, $4, 'active', NULLIF($5, ''), NULLIF($6, ''))
		RETURNING ` + credentialVersionColumns
	inserted, err := scanCredentialVersion(tx.QueryRow(ctx, query,
		version.TenantID, version.CredentialID, version.Version, version.SecretRef, version.Note, version.CreatedBy))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		if errors.Is(err, ErrNotFound) {
			return nil, err
		}
		return nil, fmt.Errorf("写入凭证版本失败: %w", err)
	}
	return inserted, nil
}

// UpdateMetadata 修改凭证元数据（不触碰 secret_ref/版本；服务层已校验可变更状态）。
func (r *CredentialRepository) UpdateMetadata(ctx context.Context, tx pgx.Tx, in CredentialMetadataUpdate) (*Credential, error) {
	const query = `
		UPDATE target_credentials
		SET name = $3, target_system = $4, description = NULLIF($5, ''),
		    next_rotation_at = $6, updated_by = NULLIF($7, ''), updated_at = NOW()
		WHERE id = $1 AND tenant_id = $2
		RETURNING ` + credentialColumns
	updated, err := scanCredential(tx.QueryRow(ctx, query,
		in.CredentialID, in.TenantID, in.Name, in.TargetSystem, in.Description, in.NextRotationAt, in.UpdatedBy))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		if errors.Is(err, ErrNotFound) {
			return nil, err
		}
		return nil, fmt.Errorf("更新凭证失败: %w", err)
	}
	return updated, nil
}

// Rotate 轮换：退役旧版本 → 登记新版本 → 推进主表（同一事务内完成）。
//
// 乐观并发：只有 current_version 仍为 FromVersion 且 active 时才推进；
// 任一状态变化（并发的轮换/吊销）都会让本方法返回 ErrConflict，由调用方提示刷新重试。
func (r *CredentialRepository) Rotate(ctx context.Context, tx pgx.Tx, in CredentialRotation) (*Credential, error) {
	// 1) 退役旧版本（旧引用保留在版本表，供审计追溯）。
	tag, err := tx.Exec(ctx, `
		UPDATE credential_versions
		SET status = 'retired', retired_at = NOW(),
		    retired_by = NULLIF($4, ''), retire_reason = NULLIF($5, '')
		WHERE tenant_id = $1 AND credential_id = $2 AND version = $3 AND status = 'active'`,
		in.TenantID, in.CredentialID, in.FromVersion, in.Actor, in.Reason)
	if err != nil {
		return nil, fmt.Errorf("退役旧凭证版本失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrConflict
	}

	// 2) 登记新版本（新引用在同一租户内必须唯一，唯一约束冲突返回 ErrConflict）。
	if _, err := tx.Exec(ctx, `
		INSERT INTO credential_versions (tenant_id, credential_id, version, secret_ref, status, note, created_by)
		VALUES ($1, $2, $3, $4, 'active', NULLIF($5, ''), NULLIF($6, ''))`,
		in.TenantID, in.CredentialID, in.ToVersion, in.NewSecretRef, in.Reason, in.Actor); err != nil {
		if isUniqueViolation(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("登记新凭证版本失败: %w", err)
	}

	// 3) 推进主表（乐观并发条件：current_version 仍为 FromVersion 且 active）。
	const query = `
		UPDATE target_credentials
		SET secret_ref = $3, current_version = $4, last_rotated_at = NOW(), next_rotation_at = $5,
		    updated_by = NULLIF($6, ''), updated_at = NOW()
		WHERE id = $1 AND tenant_id = $2 AND current_version = $7 AND status = 'active'
		RETURNING ` + credentialColumns
	updated, err := scanCredential(tx.QueryRow(ctx, query,
		in.CredentialID, in.TenantID, in.NewSecretRef, in.ToVersion, in.NextRotationAt, in.Actor, in.FromVersion))
	if err != nil {
		if isUniqueViolation(err) || errors.Is(err, ErrNotFound) {
			return nil, ErrConflict
		}
		return nil, err
	}
	return updated, nil
}

// Revoke 吊销：退役当前版本 → 主表置 revoked（终态、不可恢复；记录保留）。
//
// 乐观并发：current_version 仍为 ExpectedVersion 且 active 才生效，否则 ErrConflict。
func (r *CredentialRepository) Revoke(ctx context.Context, tx pgx.Tx, in CredentialRevocation) (*Credential, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE credential_versions
		SET status = 'retired', retired_at = NOW(),
		    retired_by = NULLIF($4, ''), retire_reason = NULLIF($5, '')
		WHERE tenant_id = $1 AND credential_id = $2 AND version = $3 AND status = 'active'`,
		in.TenantID, in.CredentialID, in.ExpectedVersion, in.Actor, in.Reason)
	if err != nil {
		return nil, fmt.Errorf("退役凭证版本失败: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrConflict
	}

	const query = `
		UPDATE target_credentials
		SET status = 'revoked', revoked_at = NOW(),
		    revoked_by = NULLIF($3, ''), revoke_reason = NULLIF($4, ''),
		    updated_by = NULLIF($3, ''), updated_at = NOW()
		WHERE id = $1 AND tenant_id = $2 AND status = 'active' AND current_version = $5
		RETURNING ` + credentialColumns
	revoked, err := scanCredential(tx.QueryRow(ctx, query,
		in.CredentialID, in.TenantID, in.Actor, in.Reason, in.ExpectedVersion))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrConflict
		}
		return nil, err
	}
	return revoked, nil
}
