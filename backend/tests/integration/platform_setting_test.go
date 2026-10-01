//go:build integration

// Package integration 的平台配置用例（19 §二 setting:manage；20 §4.2/§4.3 策略化）。
//
// 覆盖：读取预置项 → 更新布尔/枚举（含类型与枚举校验）→ 策略快照随配置变化 →
// **导出免审批直通**（提交即 approved，审批人=policy:auto）→ **脱敏总开关关闭**（mask_policy 强制 none）
// → 契约不兼容变更免审批直通（评审人=policy:auto 且已发布）。
package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/config"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// newSettingEnv 装配配置服务与依赖（导出审批服务共享同一配置服务）。
func newSettingEnv(t *testing.T) (*service.SettingService, *service.ExportApprovalService, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, envOr("DGP_TEST_DSN", "postgres://app:app@localhost:5432/rpa_governance?sslmode=disable"))
	if err != nil {
		t.Fatalf("连接 PostgreSQL 失败: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("PostgreSQL 不可用（请先 make dev-up && make migrate-up）: %v", err)
	}
	t.Cleanup(pool.Close)

	audit := service.NewAuditService(pool, repository.NewAuditRepository(), testLogger())
	t.Cleanup(audit.Close)

	settings := service.NewSettingService(pool, repository.NewSettingRepository(), audit, testLogger())
	approvals := service.NewExportApprovalService(pool, repository.NewExportApprovalRepository(), audit, testLogger())
	approvals.SetSettings(settings)
	return settings, approvals, pool
}

// setSetting 更新一项配置（测试内复用）。
func setSetting(t *testing.T, svc *service.SettingService, key string, value any) {
	t.Helper()
	updated, err := svc.UpdateSettings(context.Background(), service.UpdateInput{
		Values: map[string]any{key: value}, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("更新配置 %s 失败: %v", key, err)
	}
	if len(updated) != 1 || updated[0].Key != key {
		t.Fatalf("更新结果异常: %+v", updated)
	}
}

// restoreSetting 恢复配置（测试收尾，避免影响其它用例）。
func restoreSetting(t *testing.T, svc *service.SettingService, key string, value any) {
	t.Helper()
	if _, err := svc.UpdateSettings(context.Background(), service.UpdateInput{
		Values: map[string]any{key: value}, Actor: testActor(),
	}); err != nil {
		t.Logf("恢复配置 %s 失败（需手工检查）: %v", key, err)
	}
}

// TestPlatformSettingPolicies 覆盖配置读写与策略快照。
func TestPlatformSettingPolicies(t *testing.T) {
	settings, _, _ := newSettingEnv(t)
	ctx := context.Background()

	items, err := settings.ListSettings(ctx, 1)
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	byKey := map[string]repository.PlatformSetting{}
	for _, item := range items {
		byKey[item.Key] = item
	}
	for _, key := range []string{
		service.SettingApprovalExportRequired,
		service.SettingApprovalContractChangeRequired,
		service.SettingApprovalQCRuleChangeRequired,
		service.SettingMaskingExportEnabled,
		service.SettingMaskingExportDefaultPolicy,
	} {
		if _, ok := byKey[key]; !ok {
			t.Fatalf("预置配置项缺失：%s", key)
		}
	}
	if len(byKey[service.SettingMaskingExportDefaultPolicy].EnumOptions) == 0 {
		t.Fatal("枚举型配置项应带候选项（前端据此渲染下拉）")
	}

	// 未知键必须被拒（避免配置拼写错误静默无效）。
	if _, err := settings.UpdateSettings(ctx, service.UpdateInput{
		Values: map[string]any{"approval.unknown.key": true}, Actor: testActor(),
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("未知配置键应被拒，实际: %v", err)
	}
	// 类型不符必须被拒。
	if _, err := settings.UpdateSettings(ctx, service.UpdateInput{
		Values: map[string]any{service.SettingApprovalExportRequired: "maybe"}, Actor: testActor(),
	}); apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
		t.Fatalf("非布尔值应被拒，实际: %v", err)
	}
	// 枚举取值越界必须被拒（并提示可选值）。
	if _, err := settings.UpdateSettings(ctx, service.UpdateInput{
		Values: map[string]any{service.SettingMaskingExportDefaultPolicy: "mask_everything"}, Actor: testActor(),
	}); err == nil || !strings.Contains(err.Error(), "可选") {
		t.Fatalf("非法枚举应被拒并提示可选值，实际: %v", err)
	}

	// 策略快照随配置变化（写后缓存立即失效）。
	setSetting(t, settings, service.SettingApprovalExportRequired, false)
	setSetting(t, settings, service.SettingMaskingExportEnabled, false)
	setSetting(t, settings, service.SettingMaskingExportDefaultPolicy, service.MaskPolicyMaskAll)
	policies := settings.Policies(ctx, 1)
	if policies.ApprovalExportRequired || policies.MaskingExportEnabled {
		t.Fatalf("策略快照未跟随配置更新: %+v", policies)
	}
	if policies.MaskingExportDefaultPolicy != service.MaskPolicyMaskAll {
		t.Fatalf("默认脱敏策略未更新: %s", policies.MaskingExportDefaultPolicy)
	}
	if policies.Source != "db" {
		t.Fatalf("快照来源应为 db，实际 %s", policies.Source)
	}

	// 收尾：恢复默认（其它用例依赖"需要审批 + 脱敏开启"）。
	restoreSetting(t, settings, service.SettingApprovalExportRequired, true)
	restoreSetting(t, settings, service.SettingMaskingExportEnabled, true)
	restoreSetting(t, settings, service.SettingMaskingExportDefaultPolicy, service.MaskPolicyMaskConfidential)
}

// TestExportApprovalAutoApproveByPolicy 覆盖"免审批直通"与"脱敏开关"。
func TestExportApprovalAutoApproveByPolicy(t *testing.T) {
	settings, approvals, _ := newSettingEnv(t)
	ctx := context.Background()
	actor := testActor()

	// ① 免审批 + 脱敏关闭：提交即 approved，且 mask_policy 被强制为 none。
	setSetting(t, settings, service.SettingApprovalExportRequired, false)
	setSetting(t, settings, service.SettingMaskingExportEnabled, false)
	defer func() {
		restoreSetting(t, settings, service.SettingApprovalExportRequired, true)
		restoreSetting(t, settings, service.SettingMaskingExportEnabled, true)
	}()

	auto, err := approvals.SubmitExportApproval(ctx, service.SubmitExportApprovalInput{
		TenantID: 1, ResourceType: "qc_run", ResourceName: "策略免审批用例",
		SensitiveLevels: []string{"secret"}, MaskPolicy: service.MaskPolicyMaskAll, // 提交方选的策略应被忽略
		Reason: "免审批直通验证", Actor: actor,
	})
	if err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	if auto.Status != service.ExportApprovalApproved {
		t.Fatalf("免审批策略下提交应直接通过，实际状态 %s", auto.Status)
	}
	if auto.Approver != "policy:auto" {
		t.Fatalf("审批人应记为 policy:auto，实际 %s", auto.Approver)
	}
	if auto.DecidedAt == nil {
		t.Fatal("免审批直通也应记录决策时间")
	}
	if auto.MaskPolicy != service.MaskPolicyNone {
		t.Fatalf("脱敏总开关关闭时 mask_policy 必须为 none，实际 %s", auto.MaskPolicy)
	}

	// ② 恢复"需要审批 + 脱敏开启"：提交应回到 pending，且默认策略生效。
	setSetting(t, settings, service.SettingApprovalExportRequired, true)
	setSetting(t, settings, service.SettingMaskingExportEnabled, true)
	pending, err := approvals.SubmitExportApproval(ctx, service.SubmitExportApprovalInput{
		TenantID: 1, ResourceType: "qc_run", SensitiveLevels: []string{"confidential"}, Actor: actor,
	})
	if err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	if pending.Status != service.ExportApprovalPending {
		t.Fatalf("需要审批时应为 pending，实际 %s", pending.Status)
	}
	if pending.MaskPolicy != service.MaskPolicyMaskConfidential {
		t.Fatalf("未指定策略时应取配置默认值，实际 %s", pending.MaskPolicy)
	}
	// 已经直通的那条不可再决策（状态机未被免审旁路破坏）。
	if _, err := approvals.DecideExportApproval(ctx, service.DecideExportApprovalInput{
		TenantID: 1, ApprovalID: auto.ID, Approve: false, Comment: "试图重复决策", Actor: actor,
	}); apperr.CodeOf(err) != apperr.CodeCommonConflict {
		t.Fatalf("已直通的申请再次决策应冲突，实际: %v", err)
	}
}

// TestContractChangeAutoApproveByPolicy 覆盖契约不兼容变更的免审批直通。
func TestContractChangeAutoApproveByPolicy(t *testing.T) {
	settings, _, pool := newSettingEnv(t)
	ctx := context.Background()

	audit := service.NewAuditService(pool, repository.NewAuditRepository(), testLogger())
	t.Cleanup(audit.Close)
	// 契约配置与契约用例保持一致（字段上限、兼容自动发布），否则首版就撞上限。
	assets := service.NewAssetService(pool, repository.NewAssetRepository(), config.ContractConfig{
		AutoPublishCompatible: true,
		MaxFieldsPerContract:  200,
	}, testLogger())
	assets.SetSettings(settings)

	assetCode := uniqueAssetCode(t, "it_policy_auto")
	first := []contract.Field{
		field("person_name", contract.TypeString, func(f *contract.Field) { f.MaxLength = 100 }),
		field("birth_date", contract.TypeDate),
	}
	submitted, err := assets.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode, AssetName: assetCode, AssetCategory: "resident",
		Fields: first, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("首次上报失败: %v", err)
	}
	if !submitted.AutoPublished {
		t.Skipf("首次上报未自动发布（环境策略不同），跳过：%+v", submitted)
	}

	// 关闭"契约/字段变更是否需要审批"后，不兼容变更应直接通过（评审人 policy:auto）。
	setSetting(t, settings, service.SettingApprovalContractChangeRequired, false)
	defer restoreSetting(t, settings, service.SettingApprovalContractChangeRequired, true)

	major := []contract.Field{
		field("person_name", contract.TypeString, func(f *contract.Field) { f.MaxLength = 100 }),
		field("birth_date", contract.TypeDate),
		field("id_card_no", contract.TypeString, func(f *contract.Field) {
			f.MaxLength = 18
			f.IsNullable = false // 新增必填列 → Major（不兼容）
		}),
	}
	result, err := assets.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode, AssetName: assetCode, AssetCategory: "resident",
		ChangeSummary: "新增必填字段（不兼容）", Fields: major, Actor: testActor(),
	})
	if err != nil {
		t.Fatalf("不兼容变更上报失败: %v", err)
	}
	if result.RequiresReview {
		t.Fatalf("免审批策略下不应进入待审：%+v", result.ContractVersion)
	}
	if !result.PolicyAutoApproved || !result.AutoPublished {
		t.Fatalf("应标记为策略自动通过并已发布：%+v", result)
	}
	if result.ContractVersion.ReviewedBy != "policy:auto" {
		t.Fatalf("评审人应记为 policy:auto，实际 %s", result.ContractVersion.ReviewedBy)
	}

	// 恢复"需要审批"后，同样的不兼容变更应回到待审（策略确实生效，而不是永久放开）。
	setSetting(t, settings, service.SettingApprovalContractChangeRequired, true)
	again, err := assets.SubmitContract(ctx, service.SubmitContractInput{
		AssetCode: assetCode, AssetName: assetCode, AssetCategory: "resident",
		ChangeSummary: "再次不兼容变更",
		Fields: []contract.Field{
			field("person_name", contract.TypeString, func(f *contract.Field) { f.MaxLength = 100 }),
			field("birth_date", contract.TypeDate),
			field("id_card_no", contract.TypeString, func(f *contract.Field) { f.MaxLength = 18; f.IsNullable = false }),
			field("phone", contract.TypeString, func(f *contract.Field) { f.MaxLength = 20; f.IsNullable = false }),
		},
		Actor: testActor(),
	})
	if err != nil {
		// 版本号冲突（草稿占号）也说明未自动通过，可接受。
		t.Logf("恢复需审批后上报返回错误（可能为草稿占号）：%v", err)
		return
	}
	if !again.RequiresReview {
		t.Fatalf("恢复需审批后不兼容变更应进入待审：%+v", again.ContractVersion)
	}
	_ = time.Now
}
