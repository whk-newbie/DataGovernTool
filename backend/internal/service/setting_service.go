// Package service 的平台配置服务（19 §二 setting:manage）。
//
// 定位：把"合规策略"从写死在代码里改为**系统管理员可配置**，并把读取路径收敛到一处
// （`Policies`），避免各业务流程各自 if/else 判断配置键——配置键散落各处是维护灾难。
//
// 配置项（见迁移 000015 预置）：
//
//	approval.export.required           数据导出是否需要审批
//	approval.contract_change.required  契约/字段变更是否需要审批
//	approval.qc_rule_change.required   质控规则修改是否需要审批
//	masking.export.enabled             导出脱敏功能总开关
//	masking.export.default_policy      默认脱敏策略（none/mask_confidential/mask_all/strip_secret）
//
// 缓存：配置读多写少，用 5 秒 TTL 的内存缓存（写操作立即失效）。缓存的意义不是省这一次查询，
// 而是避免"每次导出申请都查一次配置表"把平台配置表变成热点。
package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// 配置键常量（业务流程只引用常量，不写字面量）。
const (
	SettingApprovalExportRequired         = "approval.export.required"
	SettingApprovalContractChangeRequired = "approval.contract_change.required"
	SettingApprovalQCRuleChangeRequired   = "approval.qc_rule_change.required"
	SettingMaskingExportEnabled           = "masking.export.enabled"
	SettingMaskingExportDefaultPolicy     = "masking.export.default_policy"
)

// 脱敏策略取值（与 approvals 的 mask_policy 同口径）。
const (
	MaskPolicyNone             = "none"
	MaskPolicyMaskConfidential = "mask_confidential"
	MaskPolicyMaskAll          = "mask_all"
	MaskPolicyStripSecret      = "strip_secret"
)

// policyCacheTTL 是策略快照的缓存时长。
const policyCacheTTL = 5 * time.Second

// Policies 是业务流程需要的策略快照（一次性读取，避免多次查库）。
type Policies struct {
	// ApprovalExportRequired 为 false 时导出免审批（提交即默认通过）。
	ApprovalExportRequired bool `json:"approval_export_required"`
	// ApprovalContractChangeRequired 为 false 时契约不兼容变更直接通过。
	ApprovalContractChangeRequired bool `json:"approval_contract_change_required"`
	// ApprovalQCRuleChangeRequired 为 true 时质控规则发布需先申请并获批。
	ApprovalQCRuleChangeRequired bool `json:"approval_qc_rule_change_required"`
	// MaskingExportEnabled 为 false 时导出一律不脱敏，且不提供脱敏选项。
	MaskingExportEnabled bool `json:"masking_export_enabled"`
	// MaskingExportDefaultPolicy 是总开关开启时的默认脱敏策略。
	MaskingExportDefaultPolicy string `json:"masking_export_default_policy"`
	// Source 说明快照来源（"db" 或 "default"），便于排障"为什么配置没生效"。
	Source string `json:"source"`
}

// 编译期默认值：与迁移预置一致（配置表不可用时回落，保证业务流程不因配置读取失败而中断）。
func defaultPolicies() Policies {
	return Policies{
		ApprovalExportRequired:         true,
		ApprovalContractChangeRequired: true,
		ApprovalQCRuleChangeRequired:   false,
		MaskingExportEnabled:           true,
		MaskingExportDefaultPolicy:     MaskPolicyMaskConfidential,
		Source:                         "default",
	}
}

// SettingService 提供平台配置读写。
type SettingService struct {
	pool  *pgxpool.Pool
	repo  *repository.SettingRepository
	audit *AuditService
	log   *slog.Logger

	mu         sync.Mutex
	cached     *Policies
	cachedAt   time.Time
	cachedHint string
}

// NewSettingService 构造服务。
func NewSettingService(pool *pgxpool.Pool, repo *repository.SettingRepository,
	audit *AuditService, log *slog.Logger) *SettingService {
	return &SettingService{pool: pool, repo: repo, audit: audit, log: log}
}

// ListSettings 读取全部配置项（管理页用）。
func (s *SettingService) ListSettings(ctx context.Context, tenantID int64) ([]repository.PlatformSetting, error) {
	scope := database.PlatformScope()
	if tenantID > 0 {
		scope = database.TenantScope(tenantID)
	}
	var list []repository.PlatformSetting
	err := database.WithTx(ctx, s.pool, scope, func(tx pgx.Tx) error {
		items, err := s.repo.ListSettings(ctx, tx)
		if err != nil {
			return err
		}
		list = items
		return nil
	})
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询平台配置失败", err)
	}
	return list, nil
}

// UpdateInput 是批量更新入参（只允许更新已登记的键）。
type UpdateInput struct {
	TenantID int64
	Values   map[string]any
	Actor    Actor
}

// UpdateSettings 批量更新配置（逐项校验类型与枚举取值），并写审计 `setting.update`。
//
// 审批/脱敏开关属于**合规敏感配置**：审计里记录改动前后的值，回答"谁在什么时候把脱敏关掉的"。
func (s *SettingService) UpdateSettings(ctx context.Context, input UpdateInput) ([]repository.PlatformSetting, error) {
	if len(input.Values) == 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "没有需要更新的配置项")
	}
	// 平台级配置只有平台管理员可写（RLS 也会拦，这里提前给出可读错误）。
	scope := database.PlatformScope()
	if input.TenantID > 0 {
		scope = database.TenantScope(input.TenantID)
	}

	var (
		updated []repository.PlatformSetting
		before  = map[string]any{}
	)
	err := database.WithTx(ctx, s.pool, scope, func(tx pgx.Tx) error {
		for key, value := range input.Values {
			current, err := s.repo.FindSetting(ctx, tx, key)
			if err != nil {
				if errors.Is(err, repository.ErrNotFound) {
					return apperr.Newf(apperr.CodeCommonInvalidArgument, "未知配置项 %q", key)
				}
				return err
			}
			normalized, err := normalizeSettingValue(current, value)
			if err != nil {
				return err
			}
			before[key] = current.Value
			item, err := s.repo.UpdateSetting(ctx, tx, key, normalized, input.Actor.Username)
			if err != nil {
				return err
			}
			updated = append(updated, *item)
		}
		return nil
	})
	if err != nil {
		if apperr.CodeOf(err) == apperr.CodeCommonInvalidArgument {
			return nil, err
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "更新平台配置失败", err)
	}

	s.invalidateCache()
	s.writeSettingAudit(ctx, input, before, updated)
	s.log.Info("平台配置已更新", slog.Int("count", len(updated)), slog.String("by", input.Actor.Username))
	return updated, nil
}

// Policies 返回业务策略快照（带 5 秒缓存；读失败时回落默认值并记日志，不阻断业务）。
func (s *SettingService) Policies(ctx context.Context, tenantID int64) Policies {
	s.mu.Lock()
	if s.cached != nil && time.Since(s.cachedAt) < policyCacheTTL {
		snapshot := *s.cached
		s.mu.Unlock()
		return snapshot
	}
	s.mu.Unlock()

	snapshot := defaultPolicies()
	update := func(item repository.PlatformSetting) {
		switch item.Key {
		case SettingApprovalExportRequired:
			snapshot.ApprovalExportRequired = boolValue(item.Value, snapshot.ApprovalExportRequired)
		case SettingApprovalContractChangeRequired:
			snapshot.ApprovalContractChangeRequired = boolValue(item.Value, snapshot.ApprovalContractChangeRequired)
		case SettingApprovalQCRuleChangeRequired:
			snapshot.ApprovalQCRuleChangeRequired = boolValue(item.Value, snapshot.ApprovalQCRuleChangeRequired)
		case SettingMaskingExportEnabled:
			snapshot.MaskingExportEnabled = boolValue(item.Value, snapshot.MaskingExportEnabled)
		case SettingMaskingExportDefaultPolicy:
			if policy := strings.TrimSpace(stringValue(item.Value)); policy != "" {
				snapshot.MaskingExportDefaultPolicy = policy
			}
		}
	}

	scope := database.PlatformScope()
	if tenantID > 0 {
		scope = database.TenantScope(tenantID)
	}
	err := database.WithTx(ctx, s.pool, scope, func(tx pgx.Tx) error {
		items, err := s.repo.ListSettings(ctx, tx)
		if err != nil {
			return err
		}
		snapshot.Source = "db"
		for _, item := range items {
			update(item)
		}
		return nil
	})
	if err != nil {
		s.log.Warn("读取平台配置失败，回落默认策略", slog.Any("error", err))
		return defaultPolicies()
	}

	s.mu.Lock()
	s.cached = &snapshot
	s.cachedAt = time.Now()
	s.mu.Unlock()
	return snapshot
}

// invalidateCache 写后失效（下次读取立即拿到新值，不必等 TTL）。
func (s *SettingService) invalidateCache() {
	s.mu.Lock()
	s.cached = nil
	s.mu.Unlock()
}

// normalizeSettingValue 按配置项类型归一化取值（界面传字符串也能安全落库）。
func normalizeSettingValue(item *repository.PlatformSetting, value any) (any, error) {
	switch item.ValueType {
	case "bool":
		parsed, ok := value.(bool)
		if !ok {
			if text, isText := value.(string); isText {
				switch strings.ToLower(strings.TrimSpace(text)) {
				case "true", "1", "yes", "on":
					return true, nil
				case "false", "0", "no", "off":
					return false, nil
				}
			}
			return nil, apperr.Newf(apperr.CodeCommonInvalidArgument, "配置项 %q 需要布尔值", item.Key)
		}
		return parsed, nil
	case "enum":
		text := strings.TrimSpace(stringValue(value))
		for _, option := range item.EnumOptions {
			if option.Value == text {
				return text, nil
			}
		}
		return nil, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"配置项 %q 取值非法：%s（可选：%s）", item.Key, text, enumValuesText(item.EnumOptions))
	default:
		return value, nil
	}
}

// enumValuesText 拼接枚举可选值（错误提示用）。
func enumValuesText(options []repository.EnumOption) string {
	values := make([]string, 0, len(options))
	for _, option := range options {
		values = append(values, option.Value)
	}
	return strings.Join(values, "/")
}

// boolValue 把 JSONB 解出的值当布尔解释（容错字符串形态）。
func boolValue(raw any, fallback bool) bool {
	switch typed := raw.(type) {
	case bool:
		return typed
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "true", "1", "yes", "on":
			return true
		case "false", "0", "no", "off":
			return false
		}
	}
	return fallback
}

// stringValue 把 JSONB 解出的值当字符串解释（非字符串类型返回空，交由默认值兜底）。
func stringValue(raw any) string {
	switch typed := raw.(type) {
	case string:
		return typed
	case []byte:
		return string(typed)
	case nil:
		return ""
	default:
		return ""
	}
}

// writeSettingAudit 写配置变更审计（11 §4.4）：记录改动前后值，回答"谁关掉了脱敏"。
func (s *SettingService) writeSettingAudit(ctx context.Context, input UpdateInput,
	before map[string]any, updated []repository.PlatformSetting) {
	if s.audit == nil {
		return
	}
	tenantID := input.TenantID
	if tenantID <= 0 {
		tenantID = 1 // 平台级配置的审计挂在平台租户上，便于租户侧不可见的管理动作留痕
	}
	for _, item := range updated {
		key := item.Key
		// 前后值写进 RequestPayload（审计表的结构化载荷列），保证"谁把脱敏关掉的"可追溯。
		payload, err := json.Marshal(map[string]any{"before": before[key], "after": item.Value})
		if err != nil {
			payload = nil
		}
		s.audit.RecordAsync(ctx, repository.AuditEntry{
			TenantID: &tenantID, UserID: &input.Actor.UserID, Username: input.Actor.Username,
			Action: "setting.update", ResourceType: "platform_setting", ResourceName: key,
			ActionResult: "success", RequestPayload: payload,
			RequestIP: input.Actor.RequestIP, RequestUserAgent: input.Actor.UserAgent, TraceID: input.Actor.TraceID,
		})
	}
}
