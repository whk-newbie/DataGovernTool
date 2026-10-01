// Package repository 的平台配置仓储（19 §二 setting:manage）。
//
// 存储形态：键值表 + 元数据（类型/分类/显示名/说明/枚举候选），前端据此自动渲染表单，
// 新增配置项无需改前端代码。
//
// 层级：`tenant_id IS NULL` 为平台级（本期唯一使用的层级），RLS 保证租户会话只读可见；
// 预留租户级覆盖（tenant_id 非空），读取时"租户值优先、否则回落平台值"。
package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// PlatformSetting 是一条配置项（含元数据）。
type PlatformSetting struct {
	Key         string       `json:"setting_key"`
	Value       any          `json:"setting_value"`
	ValueType   string       `json:"value_type"`
	Category    string       `json:"category"`
	DisplayName string       `json:"display_name"`
	Description string       `json:"description,omitempty"`
	EnumOptions []EnumOption `json:"enum_options,omitempty"`
	UpdatedBy   string       `json:"updated_by,omitempty"`
	UpdatedAt   time.Time    `json:"updated_at"`
}

// EnumOption 是 enum 类型的候选项。
type EnumOption struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// SettingRepository 提供平台配置读写。
type SettingRepository struct{}

// NewSettingRepository 构造仓储。
func NewSettingRepository() *SettingRepository { return &SettingRepository{} }

const settingColumns = `
	setting_key, setting_value, value_type, category, display_name, COALESCE(description, ''),
	enum_options, COALESCE(updated_by, ''), updated_at`

// ListSettings 读取全部配置项（平台级 + 当前租户覆盖，租户优先）。
func (r *SettingRepository) ListSettings(ctx context.Context, tx pgx.Tx) ([]PlatformSetting, error) {
	// COALESCE(tenant_id,0)=0 是平台行；同 key 的租户覆盖行覆盖平台行（DISTINCT ON 取租户优先）。
	const query = `
		SELECT DISTINCT ON (setting_key) ` + settingColumns + `
		FROM platform_settings
		WHERE tenant_id IS NULL OR tenant_id = app_current_tenant()
		ORDER BY setting_key, tenant_id NULLS LAST`
	rows, err := tx.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("查询平台配置失败: %w", err)
	}
	defer rows.Close()

	list := make([]PlatformSetting, 0, 16)
	for rows.Next() {
		item, err := scanSetting(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, *item)
	}
	return list, rows.Err()
}

// FindSetting 读取单条配置（租户覆盖优先）。
func (r *SettingRepository) FindSetting(ctx context.Context, tx pgx.Tx, key string) (*PlatformSetting, error) {
	const query = `
		SELECT ` + settingColumns + `
		FROM platform_settings
		WHERE setting_key = $1 AND (tenant_id IS NULL OR tenant_id = app_current_tenant())
		ORDER BY tenant_id NULLS LAST
		LIMIT 1`
	item, err := scanSetting(tx.QueryRow(ctx, query, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return item, nil
}

// UpdateSetting 更新平台级配置值（不存在返回 ErrNotFound；不允许改元数据）。
func (r *SettingRepository) UpdateSetting(ctx context.Context, tx pgx.Tx, key string, value any, updatedBy string) (*PlatformSetting, error) {
	valueJSON, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("序列化配置值失败: %w", err)
	}
	const query = `
		UPDATE platform_settings
		SET setting_value = $2::jsonb, updated_by = NULLIF($3, ''), updated_at = NOW()
		WHERE setting_key = $1 AND tenant_id IS NULL
		RETURNING ` + settingColumns
	updated, err := scanSetting(tx.QueryRow(ctx, query, key, string(valueJSON), updatedBy))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("更新平台配置失败: %w", err)
	}
	return updated, nil
}

// scanSetting 扫描一行配置。
func scanSetting(row pgx.Row) (*PlatformSetting, error) {
	var (
		item        PlatformSetting
		valueRaw    []byte
		enumRaw     []byte
		description string
		updatedBy   string
		updatedAt   time.Time
	)
	if err := row.Scan(&item.Key, &valueRaw, &item.ValueType, &item.Category, &item.DisplayName,
		&description, &enumRaw, &updatedBy, &updatedAt); err != nil {
		return nil, err
	}
	item.Description = description
	item.UpdatedBy = updatedBy
	item.UpdatedAt = updatedAt
	if len(valueRaw) > 0 {
		if err := json.Unmarshal(valueRaw, &item.Value); err != nil {
			return nil, fmt.Errorf("解析配置值失败（%s）: %w", item.Key, err)
		}
	}
	if len(enumRaw) > 0 {
		if err := json.Unmarshal(enumRaw, &item.EnumOptions); err != nil {
			return nil, fmt.Errorf("解析枚举候选失败（%s）: %w", item.Key, err)
		}
	}
	return &item, nil
}
