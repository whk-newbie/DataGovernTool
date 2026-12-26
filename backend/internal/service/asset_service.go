package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/database"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
)

// AssetService 实现资产与契约生命周期（06 §十一~§十九）。
//
// 关键纪律：
//   - DDL **只**在 publish 触发（C-2），本服务之外没有其他路径可以改表；
//   - published 契约不可变（C-1），变更一律产生新版本；
//   - 每次状态迁移都写 object_change_logs（11 §4.4），保证“谁在何时改了什么”可回溯。
type AssetService struct {
	pool     *pgxpool.Pool
	repo     *repository.AssetRepository
	cfg      config.ContractConfig
	settings *SettingService
	log      *slog.Logger
}

// NewAssetService 构造资产服务。
func NewAssetService(pool *pgxpool.Pool, repo *repository.AssetRepository, cfg config.ContractConfig, log *slog.Logger) *AssetService {
	return &AssetService{pool: pool, repo: repo, cfg: cfg, log: log}
}

// Actor 是动作执行者信息（审计与职责分离判定用）。
type Actor struct {
	UserID   int64
	Username string
	TenantID int64
	// OrgUnitIDs 是会话的机构数据范围（19 §4.2：nil=全租户，空切片=无范围）。
	OrgUnitIDs []int64
	RequestIP  string
	UserAgent  string
	TraceID    string
}

// SubmitContractInput 是契约上报输入（用户面 M2；M3 起由 Agent 注册路径复用同一服务）。
type SubmitContractInput struct {
	AssetCode      string
	AssetName      string
	AssetCategory  string
	BusinessDomain string
	ChangeSummary  string
	Fields         []contract.Field
	Actor          Actor
}

// SubmitContractResult 是上报结果。
type SubmitContractResult struct {
	Asset           entity.DataAsset
	ContractVersion entity.ContractVersion
	Fields          []contract.Field
	Changes         contract.SchemaChanges
	Grade           contract.Grade
	// AutoPublished 表示按策略自动发布并已应用 DDL（兼容变更且开关开启）。
	AutoPublished bool
	PublishPlan   *contract.DDLPlan
	// RequiresReview 表示该变更不兼容，已进入 review 等待 owner 审批。
	RequiresReview bool

	// PolicyAutoApproved 表示不兼容变更按平台配置"免审批"直接通过（评审人记为 policy:auto）。
	// 与 AutoPublished 的区别：后者是兼容变更的策略自动发布，前者是本应送审但审批被配置关闭。
	PolicyAutoApproved bool
}

// CreateAssetInput 是资产创建输入。
type CreateAssetInput struct {
	Code           string
	Name           string
	Category       string
	Description    string
	BusinessDomain string
	Actor          Actor
}

// CreateAsset 创建资产（不产生契约；契约由 SubmitContract 上报）。
func (s *AssetService) CreateAsset(ctx context.Context, input CreateAssetInput) (*entity.DataAsset, error) {
	if err := contract.ValidateAssetCode(strings.ToLower(strings.TrimSpace(input.Code))); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInvalidArgument, "资产码非法", err)
	}
	code := contract.ToSnakeCase(input.Code)
	if strings.TrimSpace(input.Name) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "资产名不能为空")
	}

	var created *entity.DataAsset
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		asset, err := s.repo.InsertAsset(ctx, tx, entity.DataAsset{
			Code:           code,
			Name:           strings.TrimSpace(input.Name),
			Category:       strings.TrimSpace(input.Category),
			Description:    strings.TrimSpace(input.Description),
			BusinessDomain: strings.TrimSpace(input.BusinessDomain),
			CreatedBy:      input.Actor.Username,
		})
		if err != nil {
			if errors.Is(err, repository.ErrConflict) {
				return apperr.Newf(apperr.CodeCommonConflict, "资产码 %s 已存在", code)
			}
			return apperr.Wrap(apperr.CodeCommonInternal, "创建资产失败", err)
		}
		s.writeObjectChange(ctx, tx, objectChangeParams{
			actor:   input.Actor,
			objType: "data_asset",
			objCode: asset.Code,
			objName: asset.Name,
			action:  "data_asset.create",
			after:   map[string]any{"code": asset.Code, "name": asset.Name, "category": asset.Category},
			reason:  "创建数据资产",
		})
		created = asset
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// UpdateAsset 更新资产元数据。
func (s *AssetService) UpdateAsset(ctx context.Context, assetID int64, input CreateAssetInput) (*entity.DataAsset, error) {
	var updated *entity.DataAsset
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		existing, err := s.repo.FindAssetByID(ctx, tx, assetID)
		if err != nil {
			return wrapNotFound(err, "资产不存在")
		}
		next, err := s.repo.UpdateAsset(ctx, tx, entity.DataAsset{
			ID:             assetID,
			Name:           strings.TrimSpace(input.Name),
			Category:       strings.TrimSpace(input.Category),
			Description:    strings.TrimSpace(input.Description),
			BusinessDomain: strings.TrimSpace(input.BusinessDomain),
		})
		if err != nil {
			return apperr.Wrap(apperr.CodeCommonInternal, "更新资产失败", err)
		}
		s.writeObjectChange(ctx, tx, objectChangeParams{
			actor:   input.Actor,
			objType: "data_asset",
			objCode: next.Code,
			objName: next.Name,
			action:  "data_asset.update",
			before:  map[string]any{"name": existing.Name, "category": existing.Category, "description": existing.Description},
			after:   map[string]any{"name": next.Name, "category": next.Category, "description": next.Description},
			reason:  "更新资产元数据",
		})
		updated = next
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// SubmitContract 受理契约上报：解析 → 变更分级 → 建 draft（兼容且开启自动发布时直接 publish）。
//
// 对应 06 §十五 ProcessAgentOutputSchema 的合规流程：
// 上报只产生 draft；Major 永不自动 DDL，必须人工 review。
func (s *AssetService) SubmitContract(ctx context.Context, input SubmitContractInput) (*SubmitContractResult, error) {
	var result *SubmitContractResult
	scope := database.PlatformScope() // 资产与契约是平台级对象（06 §13.1 C-3）
	if err := database.WithTx(ctx, s.pool, scope, func(tx pgx.Tx) error {
		submitted, err := s.SubmitContractTx(ctx, tx, input)
		if err != nil {
			return err
		}
		result = submitted
		return nil
	}); err != nil {
		return nil, err
	}
	return result, nil
}

// SubmitContractTx 在调用方事务内执行契约上报（不自行开事务、不提交）。
//
// 供 Agent 工作流注册等需要把"契约 + 引用链（workflow_versions/workflow_asset_bindings）"
// 原子落库的路径复用；公开的 SubmitContract 只是本方法的平台范围事务包装（行为不变）。
// 调用方必须以 PlatformScope 开启事务并完成前置校验（如已发布版本不可变预检）。
func (s *AssetService) SubmitContractTx(ctx context.Context, tx pgx.Tx, input SubmitContractInput) (*SubmitContractResult, error) {
	normalized, err := normalizeFields(input.Fields)
	if err != nil {
		return nil, err
	}
	if len(normalized) == 0 {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "契约字段不能为空")
	}
	if len(normalized) > s.cfg.MaxFieldsPerContract {
		return nil, apperr.Newf(apperr.CodeCommonInvalidArgument,
			"字段数量 %d 超过上限 %d", len(normalized), s.cfg.MaxFieldsPerContract)
	}

	result := &SubmitContractResult{}
	asset, findErr := s.repo.FindAssetByCode(ctx, tx, input.AssetCode)
	switch {
	case errors.Is(findErr, repository.ErrNotFound):
		if strings.TrimSpace(input.AssetName) == "" {
			return nil, apperr.Newf(apperr.CodeCommonInvalidArgument, "资产 %s 不存在且未提供资产名", input.AssetCode)
		}
		created, createErr := s.repo.InsertAsset(ctx, tx, entity.DataAsset{
			Code:           input.AssetCode,
			Name:           input.AssetName,
			Category:       input.AssetCategory,
			BusinessDomain: input.BusinessDomain,
			CreatedBy:      input.Actor.Username,
		})
		if createErr != nil {
			return nil, apperr.Wrap(apperr.CodeCommonInternal, "创建资产失败", createErr)
		}
		asset = created
	case findErr != nil:
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "查询资产失败", findErr)
	}
	result.Asset = *asset

	// 与最新已发布契约对比（无 published 时取最新版本，仍按“首次”处理）。
	var baseline *entity.ContractVersion
	if published, pubErr := s.repo.FindLatestPublishedVersion(ctx, tx, asset.ID); pubErr == nil {
		baseline = published
	}

	var existingFields []contract.Field
	if baseline != nil {
		fields, fieldErr := s.repo.ListContractFields(ctx, tx, baseline.ID)
		if fieldErr != nil {
			return nil, apperr.Wrap(apperr.CodeCommonInternal, "读取基准契约字段失败", fieldErr)
		}
		existingFields = fields
	}

	changes := contract.DetectChanges(existingFields, normalized)
	grade := contract.GradeChanges(changes)
	result.Changes = changes
	result.Grade = grade

	// 幂等上报（06 §13.2 场景一）：字段集完全一致且已有 published → 复用，不产生新版本。
	if baseline != nil && changes.IsEmpty() {
		result.ContractVersion = *baseline
		result.Fields = existingFields
		return result, nil
	}

	// 版本号推进前先看"是否有未发布的版本占着版本号"。
	//
	// 原因（实现期补正）：版本号只从**已发布**版本推进（`FindLatestPublishedVersion`），
	// 因此只要有未发布版本（submitted/draft/review），再次上报就会算出同一个版本号并撞唯一键，
	// 用户看到的是"契约版本 1.0.0 已存在"——这句话没告诉他该做什么。
	// 按 06 §十一 C-1（published 不可变、新变更一律新版本），正确路径是先把当前版本走完评审并发布。
	if latest, latestErr := s.repo.FindLatestContractVersion(ctx, tx, asset.ID); latestErr == nil && latest != nil {
		switch latest.Status {
		case entity.ContractSubmitted, entity.ContractDraft, entity.ContractReview:
			return nil, apperr.Newf(apperr.CodeCommonConflict,
				"资产 %s 存在未发布的契约版本 %s（%s）：请先完成评审并发布该版本，再上报新版本（06 §十一 C-1）",
				asset.Code, latest.Version, latest.Status)
		}
	}

	baseVersion := ""
	if baseline != nil {
		baseVersion = baseline.Version
	}
	nextVersion, versionErr := contract.NextVersion(baseVersion, grade)
	if versionErr != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInvalidArgument, "版本号推进失败", versionErr)
	}

	// 1) submitted：记录原始上报（可撤回的短暂态）。
	submitted, insertErr := s.repo.InsertContractVersion(ctx, tx, entity.ContractVersion{
		DataAssetID:   asset.ID,
		Version:       nextVersion,
		Status:        entity.ContractSubmitted,
		ChangeSummary: input.ChangeSummary,
		ChangeGrade:   string(grade),
		SubmittedBy:   input.Actor.Username,
	})
	if insertErr != nil {
		if errors.Is(insertErr, repository.ErrConflict) {
			return nil, apperr.Newf(apperr.CodeCommonConflict, "契约版本 %s 已存在", nextVersion)
		}
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "创建契约版本失败", insertErr)
	}
	if err := s.repo.InsertContractFields(ctx, tx, submitted.ID, normalized); err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "写入契约字段失败", err)
	}
	s.writeObjectChange(ctx, tx, objectChangeParams{
		actor:     input.Actor,
		objType:   "data_contract",
		objCode:   asset.Code,
		objName:   asset.Name,
		versionID: submitted.ID,
		version:   submitted.Version,
		action:    "contract.submit",
		after:     &contract.Snapshot{Version: submitted.Version, Status: submitted.Status, ChangeGrade: string(grade), Fields: normalized},
		reason:    input.ChangeSummary,
	})

	// 2) draft：解析后的草稿态（不触发 DDL）。
	draft, draftErr := s.repo.UpdateContractStatus(ctx, tx, entity.ContractStatusUpdate{
		ID: submitted.ID, Status: entity.ContractDraft, Actor: input.Actor.Username,
	})
	if draftErr != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "流转到 draft 失败", draftErr)
	}
	result.ContractVersion = *draft
	result.Fields = normalized

	if !grade.Compatible() {
		// Major：默认进入 review，等待 owner 审批；绝不自动 DDL（06 §十五）。
		reviewing, reviewErr := s.repo.UpdateContractStatus(ctx, tx, entity.ContractStatusUpdate{
			ID: draft.ID, Status: entity.ContractReview, Actor: input.Actor.Username,
		})
		if reviewErr != nil {
			return nil, apperr.Wrap(apperr.CodeCommonInternal, "流转到 review 失败", reviewErr)
		}
		result.ContractVersion = *reviewing
		result.RequiresReview = true

		// 平台配置：关闭"契约/字段变更是否需要审批"时，直接按**已批准**处理（19 §二 setting:manage）。
		// 实现上复用与人工批准完全相同的两步：先记评审（评审人=policy:auto）再 publishLocked，
		// 保证状态机与审计口径一致；职责分离检查在免审批模式下不适用（评审人是策略标识，非自然人）。
		if !s.policies(ctx, input.Actor.TenantID).ApprovalContractChangeRequired {
			reviewed, reviewErr := s.repo.UpdateContractStatus(ctx, tx, entity.ContractStatusUpdate{
				ID: reviewing.ID, Status: entity.ContractReview, Actor: input.Actor.Username,
				ReviewedBy:    autoApproverName,
				ReviewComment: "策略免审批：系统管理员已将「契约/字段变更是否需要审批」配置为关闭（19 §二 setting:manage）",
			})
			if reviewErr != nil {
				return nil, apperr.Wrap(apperr.CodeCommonInternal, "记录策略评审失败", reviewErr)
			}
			published, plan, publishErr := s.publishLocked(ctx, tx, reviewed, normalized, input.Actor)
			if publishErr != nil {
				return nil, publishErr
			}
			result.ContractVersion = *published
			result.PublishPlan = plan
			result.RequiresReview = false
			result.AutoPublished = true
			result.PolicyAutoApproved = true
			s.log.Info("契约不兼容变更按策略免审批通过",
				slog.Int64("contract_version_id", published.ID), slog.String("grade", string(grade)))
			return result, nil
		}
		return result, nil
	}

	// 兼容变更：按策略决定是否自动发布（06 §十五 auto_publish_patch）。
	if !s.cfg.AutoPublishCompatible {
		return result, nil
	}
	published, plan, publishErr := s.publishLocked(ctx, tx, draft, normalized, input.Actor)
	if publishErr != nil {
		return nil, publishErr
	}
	result.ContractVersion = *published
	result.PublishPlan = plan
	result.AutoPublished = true
	return result, nil
}

// SetSettings 注入平台配置服务（装配顺序解耦；未注入时按默认策略"需要审批"处理）。
func (s *AssetService) SetSettings(settings *SettingService) { s.settings = settings }

// policies 读取当前策略（配置服务缺失时返回默认值，fail-safe 到"需要审批"）。
func (s *AssetService) policies(ctx context.Context, tenantID int64) Policies {
	if s.settings == nil {
		return defaultPolicies()
	}
	return s.settings.Policies(ctx, tenantID)
}

// PublishContract 人工发布契约（兼容变更可由 owner 手动发布；Major 需先 approve）。
func (s *AssetService) PublishContract(ctx context.Context, contractVersionID int64, reason string, actor Actor) (*entity.ContractVersion, *contract.DDLPlan, error) {
	var (
		published *entity.ContractVersion
		plan      *contract.DDLPlan
	)
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		version, err := s.repo.FindContractVersionByID(ctx, tx, contractVersionID)
		if err != nil {
			return wrapNotFound(err, "契约版本不存在")
		}
		if version.IsPublished() {
			return apperr.New(apperr.CodeCommonConflict, "契约已发布，published 版本不可变（06 §十一 C-1）")
		}
		if version.Status == entity.ContractDeprecated {
			return apperr.New(apperr.CodeCommonConflict, "已停用契约不能再发布")
		}
		// Major 必须已通过 review（状态机：review → published）。
		if version.ChangeGrade == string(contract.GradeMajor) && version.Status != entity.ContractReview {
			return apperr.New(apperr.CodeCommonConflict, "不兼容变更需先提交 review 并由 owner 批准")
		}
		if version.Status == entity.ContractReview && version.ReviewedBy == "" {
			return apperr.New(apperr.CodePermissionDenied, "该契约尚无 review 记录，需先批准")
		}

		fields, err := s.repo.ListContractFields(ctx, tx, version.ID)
		if err != nil {
			return apperr.Wrap(apperr.CodeCommonInternal, "读取契约字段失败", err)
		}

		publishedVersion, ddlPlan, err := s.publishLocked(ctx, tx, version, fields, actor)
		if err != nil {
			return err
		}
		published = publishedVersion
		plan = ddlPlan
		_ = reason
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return published, plan, nil
}

// ReviewContract 提交 review（draft/review 均可调用，重复提交幂等）。
func (s *AssetService) ReviewContract(ctx context.Context, contractVersionID int64, comment string, actor Actor) (*entity.ContractVersion, error) {
	return s.transition(ctx, contractVersionID, entity.ContractReview, comment, actor, []string{entity.ContractDraft, entity.ContractReview, entity.ContractSubmitted})
}

// ApproveContract 批准 review 并发布（review → published，触发 DDL）。
func (s *AssetService) ApproveContract(ctx context.Context, contractVersionID int64, comment string, actor Actor) (*entity.ContractVersion, *contract.DDLPlan, error) {
	if strings.TrimSpace(comment) == "" {
		return nil, nil, apperr.New(apperr.CodeCommonInvalidArgument, "批准时必须填写评审意见（19 §3.2 职责分离留痕）")
	}

	var (
		published *entity.ContractVersion
		plan      *contract.DDLPlan
	)
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		version, err := s.repo.FindContractVersionByID(ctx, tx, contractVersionID)
		if err != nil {
			return wrapNotFound(err, "契约版本不存在")
		}
		if version.Status != entity.ContractReview {
			return apperr.Newf(apperr.CodeCommonConflict, "仅 review 状态可批准，当前状态 %s", version.Status)
		}
		// 职责分离：Major 变更的评审人不能是提交人（19 §3.2）。
		if version.SubmittedBy != "" && version.SubmittedBy == actor.Username {
			return apperr.New(apperr.CodePermissionDenied, "职责分离：评审人不能是提交人")
		}
		if _, err := s.repo.UpdateContractStatus(ctx, tx, entity.ContractStatusUpdate{
			ID: version.ID, Status: entity.ContractReview, ReviewedBy: actor.Username, ReviewComment: comment, Actor: actor.Username,
		}); err != nil {
			return apperr.Wrap(apperr.CodeCommonInternal, "记录评审意见失败", err)
		}
		fields, err := s.repo.ListContractFields(ctx, tx, version.ID)
		if err != nil {
			return apperr.Wrap(apperr.CodeCommonInternal, "读取契约字段失败", err)
		}
		approved, ddlPlan, err := s.publishLocked(ctx, tx, version, fields, actor)
		if err != nil {
			return err
		}
		published = approved
		plan = ddlPlan
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return published, plan, nil
}

// RejectContract 驳回 review（review → draft），保留评审意见。
func (s *AssetService) RejectContract(ctx context.Context, contractVersionID int64, comment string, actor Actor) (*entity.ContractVersion, error) {
	if strings.TrimSpace(comment) == "" {
		return nil, apperr.New(apperr.CodeCommonInvalidArgument, "驳回时必须填写原因")
	}
	return s.transition(ctx, contractVersionID, entity.ContractDraft, comment, actor, []string{entity.ContractReview})
}

// DeprecateContract 停用已发布契约（published → deprecated）。
//
// 存量批次通过 capture_batch_assets.contract_version_id 钉住版本，不受影响（C-1/T4）。
func (s *AssetService) DeprecateContract(ctx context.Context, contractVersionID int64, reason string, actor Actor) (*entity.ContractVersion, error) {
	return s.transition(ctx, contractVersionID, entity.ContractDeprecated, reason, actor, []string{entity.ContractPublished})
}

// publishLocked 在事务内执行发布：DDL 应用 + 状态流转 + 存储绑定 + 审计。
//
// 调用方必须已持有事务并完成状态前置校验。
func (s *AssetService) publishLocked(ctx context.Context, tx pgx.Tx, version *entity.ContractVersion, fields []contract.Field, actor Actor) (*entity.ContractVersion, *contract.DDLPlan, error) {
	asset, err := s.repo.FindAssetByID(ctx, tx, version.DataAssetID)
	if err != nil {
		return nil, nil, apperr.Wrap(apperr.CodeCommonInternal, "查询资产失败", err)
	}

	// 已有 published 版本时按“增量变更”生成 ALTER；否则建表。
	var existing []contract.Field
	isNewTable := true
	if previous, prevErr := s.repo.FindLatestPublishedVersion(ctx, tx, asset.ID); prevErr == nil {
		previousFields, fieldErr := s.repo.ListContractFields(ctx, tx, previous.ID)
		if fieldErr != nil {
			return nil, nil, apperr.Wrap(apperr.CodeCommonInternal, "读取上一发布版本字段失败", fieldErr)
		}
		existing = previousFields
		isNewTable = false
	}

	changes := contract.DetectChanges(existing, fields)
	grade := contract.GradeChanges(changes)

	var plan *contract.DDLPlan
	if grade.Compatible() {
		generated, _, generatedGrade, err := contract.BuildPublishPlan(asset.Code, existing, fields)
		if err != nil {
			return nil, nil, apperr.Wrap(apperr.CodeCommonInvalidArgument, "生成 DDL 计划失败", err)
		}
		plan = generated
		plan.IsNewTable = isNewTable
		grade = generatedGrade
	} else {
		// C-4：不兼容变更**不改旧表**。多版本表（capture_{asset}_v{major}）与按批次路由
		// 属 P1-8 范畴，本期仅发布契约版本状态，存量表与存量批次完全不受影响。
		s.log.Warn("不兼容契约发布：按 C-4 不执行破坏性 DDL（多版本表路由见 P1-8）",
			slog.String("asset_code", asset.Code),
			slog.String("version", version.Version),
			slog.String("grade", string(grade)),
		)
		plan = &contract.DDLPlan{
			AssetCode:  asset.Code,
			Table:      contract.CaptureTableName(asset.Code),
			IsNewTable: false,
			Statements: []string{},
			Note:       "不兼容变更按 C-4 不执行破坏性 DDL（不改旧表）；多版本表路由见 P1-8",
		}
	}

	// 执行 DDL（单事务内逐条），失败即整体回滚——绝不留下“状态已发布但表未建”的不一致。
	for _, statement := range plan.Statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return nil, nil, apperr.Wrap(apperr.CodeCommonInternal, "执行 DDL 失败: "+statement, err)
		}
	}

	if err := s.repo.UpsertStorageBinding(ctx, tx, asset.ID, version.ID, plan.Table); err != nil {
		return nil, nil, apperr.Wrap(apperr.CodeCommonInternal, "写入存储绑定失败", err)
	}
	// 提交租户默认绑定该版本（租户级可另行切换，见 BindTenantContract）。
	if actor.TenantID > 0 {
		if err := s.repo.UpsertTenantBinding(ctx, tx, actor.TenantID, asset.ID, version.ID, true); err != nil {
			return nil, nil, apperr.Wrap(apperr.CodeCommonInternal, "写入租户绑定失败", err)
		}
	}

	published, err := s.repo.UpdateContractStatus(ctx, tx, entity.ContractStatusUpdate{
		ID: version.ID, Status: entity.ContractPublished, Actor: actor.Username,
	})
	if err != nil {
		return nil, nil, apperr.Wrap(apperr.CodeCommonInternal, "流转到 published 失败", err)
	}

	s.writeObjectChange(ctx, tx, objectChangeParams{
		actor:     actor,
		objType:   "data_contract",
		objCode:   asset.Code,
		objName:   asset.Name,
		versionID: published.ID,
		version:   published.Version,
		action:    "contract.publish",
		before:    &contract.Snapshot{Version: version.Version, Status: version.Status, ChangeGrade: string(grade), Fields: existing},
		after:     &contract.Snapshot{Version: published.Version, Status: published.Status, ChangeGrade: string(grade), Fields: fields},
		reason:    fmt.Sprintf("DDL %d 条，变更分级 %s", len(plan.Statements), grade),
	})
	s.log.Info("契约已发布",
		slog.String("asset_code", asset.Code),
		slog.String("version", published.Version),
		slog.String("grade", string(grade)),
		slog.Int("ddl_statements", len(plan.Statements)),
		slog.Bool("new_table", plan.IsNewTable),
	)
	return published, plan, nil
}

// transition 执行通用状态流转（含前置状态校验与审计）。
func (s *AssetService) transition(ctx context.Context, contractVersionID int64, target, comment string, actor Actor, allowed []string) (*entity.ContractVersion, error) {
	var updated *entity.ContractVersion
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		version, err := s.repo.FindContractVersionByID(ctx, tx, contractVersionID)
		if err != nil {
			return wrapNotFound(err, "契约版本不存在")
		}
		if !containsString(allowed, version.Status) {
			return apperr.Newf(apperr.CodeCommonConflict, "当前状态 %s 不允许流转到 %s", version.Status, target)
		}
		if version.Status == entity.ContractPublished && target != entity.ContractDeprecated {
			return apperr.New(apperr.CodeCommonConflict, "published 版本不可变（06 §十一 C-1）")
		}

		asset, err := s.repo.FindAssetByID(ctx, tx, version.DataAssetID)
		if err != nil {
			return apperr.Wrap(apperr.CodeCommonInternal, "查询资产失败", err)
		}

		progressed, err := s.repo.UpdateContractStatus(ctx, tx, entity.ContractStatusUpdate{
			ID:            version.ID,
			Status:        target,
			ReviewedBy:    reviewerFor(target, actor.Username),
			ReviewComment: comment,
			Actor:         actor.Username,
		})
		if err != nil {
			return apperr.Wrap(apperr.CodeCommonInternal, "状态流转失败", err)
		}

		action := map[string]string{
			entity.ContractReview:     "contract.review",
			entity.ContractDraft:      "contract.reject",
			entity.ContractDeprecated: "contract.deprecate",
		}[target]
		s.writeObjectChange(ctx, tx, objectChangeParams{
			actor:     actor,
			objType:   "data_contract",
			objCode:   asset.Code,
			objName:   asset.Name,
			versionID: progressed.ID,
			version:   progressed.Version,
			action:    action,
			before:    &contract.Snapshot{Version: version.Version, Status: version.Status, ChangeGrade: version.ChangeGrade},
			after:     &contract.Snapshot{Version: progressed.Version, Status: progressed.Status, ChangeGrade: progressed.ChangeGrade},
			reason:    comment,
		})
		updated = progressed
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// ListAssets 列出资产。
func (s *AssetService) ListAssets(ctx context.Context, filter repository.AssetListFilter, page, pageSize int) ([]entity.DataAsset, int64, error) {
	var (
		assets []entity.DataAsset
		total  int64
	)
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		list, count, err := s.repo.ListAssets(ctx, tx, filter, page, pageSize)
		if err != nil {
			return err
		}
		assets, total = list, count
		return nil
	})
	if err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询资产列表失败", err)
	}
	return assets, total, nil
}

// GetAsset 返回资产与其契约版本列表、字段。
func (s *AssetService) GetAsset(ctx context.Context, assetID int64) (*entity.DataAsset, []entity.ContractVersion, error) {
	var (
		asset    *entity.DataAsset
		versions []entity.ContractVersion
	)
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		found, err := s.repo.FindAssetByID(ctx, tx, assetID)
		if err != nil {
			return err
		}
		list, err := s.repo.ListContractVersions(ctx, tx, assetID)
		if err != nil {
			return err
		}
		asset, versions = found, list
		return nil
	})
	if err != nil {
		return nil, nil, wrapNotFound(err, "资产不存在")
	}
	return asset, versions, nil
}

// ListContracts 按状态分页查询契约（status 为空表示全部），供审批页与契约浏览（19 §二）。
//
// 权限说明：查看用 `asset:view`；审批动作仍各自校验 `asset:contract.review`（在 handler 层）。
func (s *AssetService) ListContracts(ctx context.Context, status, keyword string, page, pageSize int) ([]repository.ContractListRow, int64, error) {
	var (
		list  []repository.ContractListRow
		total int64
	)
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		rows, count, err := s.repo.ListContracts(ctx, tx, strings.TrimSpace(status), strings.TrimSpace(keyword), page, pageSize)
		if err != nil {
			return err
		}
		list, total = rows, count
		return nil
	})
	if err != nil {
		return nil, 0, apperr.Wrap(apperr.CodeCommonInternal, "查询契约列表失败", err)
	}
	return list, total, nil
}

// GetContract 返回契约版本与其字段。
func (s *AssetService) GetContract(ctx context.Context, contractVersionID int64) (*entity.ContractVersion, []contract.Field, error) {
	var (
		version *entity.ContractVersion
		fields  []contract.Field
	)
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		found, err := s.repo.FindContractVersionByID(ctx, tx, contractVersionID)
		if err != nil {
			return err
		}
		list, err := s.repo.ListContractFields(ctx, tx, contractVersionID)
		if err != nil {
			return err
		}
		version, fields = found, list
		return nil
	})
	if err != nil {
		return nil, nil, wrapNotFound(err, "契约版本不存在")
	}
	return version, fields, nil
}

// BindTenantContract 把租户绑定到指定契约版本（02 §4.8、06 §13.1）。
func (s *AssetService) BindTenantContract(ctx context.Context, tenantID, assetID, contractVersionID int64, enabled bool, actor Actor) error {
	return database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		version, err := s.repo.FindContractVersionByID(ctx, tx, contractVersionID)
		if err != nil {
			return wrapNotFound(err, "契约版本不存在")
		}
		if version.DataAssetID != assetID {
			return apperr.New(apperr.CodeCommonInvalidArgument, "契约版本不属于该资产")
		}
		if !version.IsPublished() {
			return apperr.Newf(apperr.CodeCommonConflict, "只能绑定已发布契约，当前状态 %s", version.Status)
		}
		if err := s.repo.UpsertTenantBinding(ctx, tx, tenantID, assetID, contractVersionID, enabled); err != nil {
			return apperr.Wrap(apperr.CodeCommonInternal, "写入租户绑定失败", err)
		}
		asset, err := s.repo.FindAssetByID(ctx, tx, assetID)
		if err != nil {
			return apperr.Wrap(apperr.CodeCommonInternal, "查询资产失败", err)
		}
		tenant := tenantID
		s.writeObjectChange(ctx, tx, objectChangeParams{
			actor:     actor,
			tenantID:  &tenant,
			objType:   "tenant_asset_binding",
			objCode:   asset.Code,
			objName:   asset.Name,
			versionID: version.ID,
			version:   version.Version,
			action:    "tenant_asset.bind",
			after:     map[string]any{"tenant_id": tenantID, "contract_version_id": contractVersionID, "is_enabled": enabled},
			reason:    "租户绑定契约版本（字段核验与 QC 执行的基准）",
		})
		return nil
	})
}

// VerifyFieldsInput 是字段核验输入（12 §5.3，基准为租户绑定的 published 契约）。
type VerifyFieldsInput struct {
	TenantID       int64
	AssetCode      string
	RequiredFields []string
}

// VerifyFieldsResult 是字段核验结论。
type VerifyFieldsResult struct {
	Status              string   `json:"status"` // verified | missing_fields | asset_missing
	AssetCode           string   `json:"asset_code"`
	ContractVersion     string   `json:"contract_version,omitempty"`
	MissingFields       []string `json:"missing_fields,omitempty"`
	AvailableFieldCount int      `json:"available_field_count"`
}

// VerifyFields 以“目标租户绑定的已发布契约”为基准核验依赖字段是否存在（06 §十七、12 §5.3）。
func (s *AssetService) VerifyFields(ctx context.Context, input VerifyFieldsInput) (*VerifyFieldsResult, error) {
	result := &VerifyFieldsResult{AssetCode: input.AssetCode}
	err := database.WithTx(ctx, s.pool, database.PlatformScope(), func(tx pgx.Tx) error {
		asset, err := s.repo.FindAssetByCode(ctx, tx, input.AssetCode)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				result.Status = "asset_missing"
				return nil
			}
			return err
		}

		bound, err := s.repo.FindBoundContract(ctx, tx, input.TenantID, asset.ID)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				result.Status = "asset_missing"
				return nil
			}
			return err
		}
		fields, err := s.repo.ListContractFields(ctx, tx, bound.ID)
		if err != nil {
			return err
		}
		result.ContractVersion = bound.Version
		result.AvailableFieldCount = len(fields)

		available := make(map[string]struct{}, len(fields))
		byColumn := make(map[string]struct{}, len(fields))
		for _, field := range fields {
			available[field.FieldCode] = struct{}{}
			byColumn[field.PhysicalColumnName] = struct{}{}
		}
		for _, required := range input.RequiredFields {
			code := strings.ToLower(strings.TrimSpace(required))
			if code == "" {
				continue
			}
			if _, ok := available[code]; ok {
				continue
			}
			if _, ok := byColumn[code]; ok {
				continue
			}
			result.MissingFields = append(result.MissingFields, code)
		}
		if len(result.MissingFields) > 0 {
			result.Status = "missing_fields"
			return nil
		}
		result.Status = "verified"
		return nil
	})
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeCommonInternal, "字段核验失败", err)
	}
	return result, nil
}

// objectChangeParams 是对象变更审计写入参数。
type objectChangeParams struct {
	actor     Actor
	tenantID  *int64
	objType   string
	objCode   string
	objName   string
	versionID int64
	version   string
	action    string
	before    any
	after     any
	reason    string
}

// writeObjectChange 写对象变更审计（11 §4.4：before/after/diff 三者齐备）。
//
// 审计失败不阻断业务：记录 error 日志并由 11 §4.6 的核对作业兜底。
func (s *AssetService) writeObjectChange(ctx context.Context, tx pgx.Tx, params objectChangeParams) {
	beforeSnapshot, afterSnapshot := contract.Snapshot{}, contract.Snapshot{}
	if typed, ok := params.before.(*contract.Snapshot); ok && typed != nil {
		beforeSnapshot = *typed
	}
	if typed, ok := params.after.(*contract.Snapshot); ok && typed != nil {
		afterSnapshot = *typed
	}

	diff := contract.BuildDiff(beforeSnapshot, afterSnapshot)
	username := params.actor.Username
	if strings.TrimSpace(username) == "" {
		username = "system"
	}
	traceID := params.actor.TraceID
	if traceID != "" && len(traceID) > 64 {
		traceID = traceID[:64]
	}

	entry := repository.ObjectChangeEntry{
		TenantID:       params.tenantID,
		Username:       username,
		UserAgent:      params.actor.UserAgent,
		RequestIP:      params.actor.RequestIP,
		ObjType:        params.objType,
		ObjCode:        params.objCode,
		ObjVersionID:   &params.versionID,
		ObjVersion:     params.version,
		ObjName:        params.objName,
		Action:         params.action,
		ActionResult:   "success",
		BeforeSnapshot: snapshotJSON(beforeSnapshot),
		AfterSnapshot:  snapshotJSON(afterSnapshot),
		Diff:           diff,
		ChangeReason:   params.reason,
		Source:         "ui",
		TraceID:        traceID,
	}
	if params.actor.UserID > 0 {
		userID := params.actor.UserID
		entry.UserID = &userID
	}
	if params.tenantID == nil && params.actor.TenantID > 0 {
		tenantID := params.actor.TenantID
		entry.TenantID = &tenantID
	}
	if err := s.repo.InsertObjectChangeLog(ctx, tx, entry); err != nil {
		s.log.Error("写入对象变更审计失败",
			slog.Any("error", err),
			slog.String("action", params.action),
			slog.String("obj_code", params.objCode),
		)
	}
}

// snapshotJSON 把快照转为可 NULL 的 JSON 值（空快照写 NULL）。
func snapshotJSON(snapshot contract.Snapshot) any {
	if snapshot.Version == "" && len(snapshot.Fields) == 0 {
		return nil
	}
	return snapshot
}

// normalizeFields 规范化并去重字段集合。
func normalizeFields(fields []contract.Field) ([]contract.Field, error) {
	normalized := make([]contract.Field, 0, len(fields))
	seen := make(map[string]string, len(fields))
	for index, raw := range fields {
		field, err := raw.Normalize()
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeCommonInvalidArgument, "字段定义非法", err)
		}
		if previous, exists := seen[field.PhysicalColumnName]; exists {
			return nil, apperr.Newf(apperr.CodeCommonInvalidArgument,
				"物理列名 %s 重复（字段 %s 与 %s）", field.PhysicalColumnName, previous, field.FieldCode)
		}
		seen[field.PhysicalColumnName] = field.FieldCode
		if field.FieldOrder == 0 {
			field.FieldOrder = index + 1
		}
		normalized = append(normalized, field)
	}
	return normalized, nil
}

// reviewerFor 在 review 目标态记录评审人（驳回/提交 review 时留痕）。
func reviewerFor(target, username string) string {
	if target == entity.ContractReview {
		return username
	}
	return ""
}

// containsString 判断切片是否包含目标值。
func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// wrapNotFound 把仓储的 ErrNotFound 转换为业务错误。
func wrapNotFound(err error, message string) error {
	if errors.Is(err, repository.ErrNotFound) {
		return apperr.New(apperr.CodeCommonNotFound, message)
	}
	return apperr.Wrap(apperr.CodeCommonInternal, message, err)
}
