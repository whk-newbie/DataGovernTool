//go:build integration

// Package integration 的质控配置"可新增"用例（21 §二；参考实现 RPA_web_manage_template/qc_rules 经验）。
//
// 覆盖：规则新建（自动编号 + 参数校验 + 枚举校验）→ 编辑草稿 → 已发布不可编辑 →
// 规则组新建（字段级）→ 加/移成员（draft 限制）→ 模板新建 → 加成员（规则/组二选一）→
// 复制模板（含成员）→ 锁定后拒绝编辑 → 删除草稿。
package integration

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
	"github.com/whk-newbie/data-governance-platform/backend/internal/repository"
	"github.com/whk-newbie/data-governance-platform/backend/internal/service"
)

// newQcEditEnv 装配质控配置写路径服务。
func newQcEditEnv(t *testing.T) (*service.QcConfigEditService, *pgxpool.Pool) {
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

	configRepo := repository.NewQcConfigRepository()
	changes := service.NewQcConfigService(pool, configRepo)
	return service.NewQcConfigEditService(pool, configRepo, changes, testLogger()), pool
}

// TestQcRuleCreateEditDelete 覆盖规则的新建/编辑/删除与校验。
func TestQcRuleCreateEditDelete(t *testing.T) {
	svc, _ := newQcEditEnv(t)
	ctx := context.Background()
	actor := testActor()

	// 0) 父子必选：先建模板，再建规则组（挂模板），最后建规则（挂规则组）。
	template, err := svc.CreateTemplate(ctx, service.CreateTemplateInput{
		TenantID: 1, TemplateName: uniqueCode("e2e_tpl_parent"), Actor: actor,
	})
	if err != nil {
		t.Fatalf("建模板失败: %v", err)
	}
	group, err := svc.CreateRuleGroup(ctx, service.CreateRuleGroupInput{
		TenantID: 1, TemplateVersionID: template.ID, GroupName: uniqueCode("e2e_group_parent"),
		TargetAssetCode: "demo_asset", TargetFieldCode: "person_name", Actor: actor,
	})
	if err != nil {
		t.Fatalf("建规则组失败: %v", err)
	}
	defer func() {
		_ = svc.DeleteRuleGroup(ctx, 1, group.ID, actor)
		_ = svc.DeleteTemplate(ctx, 1, template.ID, actor)
	}()

	// 1) 新建：不填编号 → 服务端生成 R 前缀编号（参考实现经验：编号不该手填）。
	created, err := svc.CreateRule(ctx, service.CreateRuleInput{
		TenantID: 1, RuleName: uniqueCode("e2e_rule"), RuleType: "required",
		RuleGroupVersionID: group.ID, TargetAssetCode: "demo_asset",
		TargetFieldCode: "person_name", RuleConfig: map[string]any{"field": "person_name"},
		ErrorMessageTemplate: "姓名不能为空", Severity: "error", Category: "非空校验",
		ScoreDeduction: 2, Actor: actor,
	})
	if err != nil {
		t.Fatalf("新建规则失败: %v", err)
	}
	if !strings.HasPrefix(created.RuleCode, "R") {
		t.Fatalf("应生成 R 前缀编号，实际 %s", created.RuleCode)
	}
	if created.Status != "draft" {
		t.Fatalf("新建规则应为 draft，实际 %s", created.Status)
	}

	// 2) 校验：类型非法 / 严重度非法 / 参数为空 / 名称空 —— 都要给出可操作提示。
	// 父必选：不带规则组直接建规则必须被拒（业务方口径）。
	if _, err := svc.CreateRule(ctx, service.CreateRuleInput{
		TenantID: 1, RuleName: "no_parent", RuleType: "required", RuleConfig: map[string]any{"field": "x"},
		Actor: actor,
	}); err == nil || !strings.Contains(err.Error(), "必须归属于一个规则组") {
		t.Fatalf("缺父规则组应被拒，实际: %v", err)
	}
	// 未知类型 / 暂不支持类型 / 参数缺失：都要给明确提示（不静默降级）。
	if _, err := svc.CreateRule(ctx, service.CreateRuleInput{
		TenantID: 1, RuleName: "bad", RuleType: "not_a_type", RuleGroupVersionID: group.ID,
		RuleConfig: map[string]any{"a": 1}, Actor: actor,
	}); err == nil || !strings.Contains(err.Error(), "未知规则类型") {
		t.Fatalf("未知类型应被拒，实际: %v", err)
	}
	if _, err := svc.CreateRule(ctx, service.CreateRuleInput{
		TenantID: 1, RuleName: "cmp", RuleType: "compare", RuleGroupVersionID: group.ID,
		RuleConfig: map[string]any{"operator": "gt", "compare_field": "age"}, Actor: actor,
	}); err == nil || !strings.Contains(err.Error(), "暂未支持") {
		t.Fatalf("未支持类型应显式拒绝，实际: %v", err)
	}
	if _, err := svc.CreateRule(ctx, service.CreateRuleInput{
		TenantID: 1, RuleName: "regex_no_pattern", RuleType: "regex", RuleGroupVersionID: group.ID,
		RuleConfig: map[string]any{"allow_empty": true}, Actor: actor,
	}); err == nil || !strings.Contains(err.Error(), "pattern") {
		t.Fatalf("regex 缺 pattern 应被拒，实际: %v", err)
	}
	// 目标字段必选（界面下拉选，手填/漏填都要拒绝）。
	if _, err := svc.CreateRule(ctx, service.CreateRuleInput{
		TenantID: 1, RuleName: "no_field", RuleType: "required", RuleGroupVersionID: group.ID, Actor: actor,
	}); err == nil || !strings.Contains(err.Error(), "target_field_code 必填") {
		t.Fatalf("缺目标字段应被拒，实际: %v", err)
	}

	// 3) 编辑草稿。
	updated, err := svc.UpdateRule(ctx, service.UpdateRuleInput{
		TenantID: 1, RuleVersionID: created.ID, RuleName: created.RuleName + "_v2", RuleType: "regex",
		TargetFieldCode: "id_card_no", RuleConfig: map[string]any{"pattern": "^\\d{18}$"},
		Severity: "warning", ScoreDeduction: 1, Actor: actor,
	})
	if err != nil {
		t.Fatalf("编辑草稿失败: %v", err)
	}
	// 业务别名 regex → 规范类型 field_regex（参考实现的叫法在 API 边界被归一化）。
	if updated.RuleName != created.RuleName+"_v2" || updated.RuleType != "field_regex" {
		t.Fatalf("编辑结果不正确（期望 RuleType=field_regex）: %+v", updated)
	}
	if created.RuleType != "not_null" {
		t.Fatalf("required 别名应归一化为 not_null，实际 %s", created.RuleType)
	}

	// 4) 显式编号冲突要报"编号已存在"（而不是笼统冲突）。
	if _, err := svc.CreateRule(ctx, service.CreateRuleInput{
		TenantID: 1, RuleCode: created.RuleCode, RuleName: "dup", RuleType: "required",
		RuleGroupVersionID: group.ID, TargetFieldCode: "person_name",
		RuleConfig: map[string]any{}, Actor: actor,
	}); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("重复编号应给出明确提示，实际: %v", err)
	}

	// 4.5) 参数翻译：业务参数 → 规范 rule_config（编译器零改动）。
	translated, err := svc.CreateRule(ctx, service.CreateRuleInput{
		TenantID: 1, RuleName: uniqueCode("range_rule"), RuleType: "range",
		RuleGroupVersionID: group.ID, TargetFieldCode: "age",
		RuleConfig: map[string]any{"min": "0", "max": "150", "allow_empty": false}, Actor: actor,
	})
	if err != nil {
		t.Fatalf("range 规则创建失败: %v", err)
	}
	if translated.RuleType != "field_range" {
		t.Fatalf("range 应翻译为 field_range，实际 %s", translated.RuleType)
	}
	if translated.RuleConfig["min"] != "0" || translated.RuleConfig["max"] != "150" {
		t.Fatalf("翻译后的参数不正确: %+v", translated.RuleConfig)
	}
	if err := svc.DeleteRule(ctx, 1, translated.ID, actor); err != nil {
		t.Fatalf("清理翻译用例失败: %v", err)
	}

	// 5) 删除草稿。
	if err := svc.DeleteRule(ctx, 1, created.ID, actor); err != nil {
		t.Fatalf("删除草稿失败: %v", err)
	}
	if err := svc.DeleteRule(ctx, 1, created.ID, actor); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("重复删除应报不存在，实际: %v", err)
	}
}

// TestQcRuleGroupAndTemplateEditable 覆盖规则组（字段级）+ 模板成员 + 复制 + 锁定。
func TestQcRuleGroupAndTemplateEditable(t *testing.T) {
	svc, _ := newQcEditEnv(t)
	ctx := context.Background()
	actor := testActor()

	// 父必选：先模板 → 再规则组 → 再规则（本用例主线即验证这条链）。
	parentTemplate, err := svc.CreateTemplate(ctx, service.CreateTemplateInput{
		TenantID: 1, TemplateName: uniqueCode("tpl_for_group"), Actor: actor,
	})
	if err != nil {
		t.Fatalf("建模板失败: %v", err)
	}
	// 1) 字段级规则组（参考实现 FieldRuleGroup 经验：组绑定目标字段 + AND/OR + 组扣分），
	//    父模板必选。
	group, err := svc.CreateRuleGroup(ctx, service.CreateRuleGroupInput{
		TenantID: 1, TemplateVersionID: parentTemplate.ID, GroupName: uniqueCode("e2e_group"),
		LogicOperator: "or", TargetAssetCode: "demo_asset",
		TargetFieldCode: "person_name", GroupScoreDeduction: 3, Actor: actor,
	})
	if err != nil {
		t.Fatalf("新建规则组失败: %v", err)
	}
	if group.LogicOperator != "OR" {
		t.Fatalf("逻辑应归一化为大写 OR，实际 %s", group.LogicOperator)
	}
	if group.TargetFieldCode != "person_name" {
		t.Fatalf("字段级规则组的目标字段未落库：%+v", group)
	}
	if _, err := svc.CreateRuleGroup(ctx, service.CreateRuleGroupInput{
		TenantID: 1, TemplateVersionID: parentTemplate.ID, GroupName: "bad", LogicOperator: "XOR",
		TargetAssetCode: "demo_asset", Actor: actor,
	}); err == nil || !strings.Contains(err.Error(), "AND 或 OR") {
		t.Fatalf("非法逻辑应被拒，实际: %v", err)
	}
	// 规则组缺父模板必须被拒（业务方口径）。
	if _, err := svc.CreateRuleGroup(ctx, service.CreateRuleGroupInput{
		TenantID: 1, GroupName: "no_parent", Actor: actor,
	}); err == nil || !strings.Contains(err.Error(), "必须归属于一个模板") {
		t.Fatalf("缺父模板应被拒，实际: %v", err)
	}

	rule, err := svc.CreateRule(ctx, service.CreateRuleInput{
		TenantID: 1, RuleName: uniqueCode("grp_member_rule"), RuleType: "required",
		RuleGroupVersionID: group.ID, TargetAssetCode: "demo_asset", TargetFieldCode: "person_name",
		RuleConfig: map[string]any{}, Actor: actor,
	})
	if err != nil {
		t.Fatalf("建规则失败: %v", err)
	}
	defer func() { _ = svc.DeleteRule(ctx, 1, rule.ID, actor) }()

	// 2) 组内成员增删（draft 允许）。
	if err := svc.AddRuleGroupMember(ctx, 1, group.ID, rule.ID, 1, actor); err != nil {
		t.Fatalf("加入组成员失败: %v", err)
	}
	if err := svc.RemoveRuleGroupMember(ctx, 1, group.ID, rule.ID, actor); err != nil {
		t.Fatalf("移除组成员失败: %v", err)
	}
	// 成员不存在 → 404 语义。
	if err := svc.AddRuleGroupMember(ctx, 1, group.ID, 999999999, 1, actor); apperr.CodeOf(err) != apperr.CodeCommonNotFound {
		t.Fatalf("不存在的规则应报 404，实际: %v", err)
	}

	// 3) 模板：新建 → 加成员（规则）→ 复制（含成员）→ 锁定后一切编辑被拒。
	template, err := svc.CreateTemplate(ctx, service.CreateTemplateInput{
		TenantID: 1, TemplateName: uniqueCode("e2e_tpl"), Category: "居民档案", Description: "集成用例", Actor: actor,
	})
	if err != nil {
		t.Fatalf("新建模板失败: %v", err)
	}
	if !strings.HasPrefix(template.TemplateCode, "T") {
		t.Fatalf("模板编号应带 T 前缀，实际 %s", template.TemplateCode)
	}
	if err := svc.AddTemplateMember(ctx, 1, template.ID, &rule.ID, nil, 1, actor); err != nil {
		t.Fatalf("加模板成员失败: %v", err)
	}
	// 两个都传 / 都不传 → 明确拒绝（成员二选一）。
	if err := svc.AddTemplateMember(ctx, 1, template.ID, &rule.ID, &group.ID, 2, actor); err == nil {
		t.Fatal("同时传规则与规则组应被拒")
	}
	if err := svc.AddTemplateMember(ctx, 1, template.ID, nil, nil, 2, actor); err == nil {
		t.Fatal("不传成员应被拒")
	}

	copied, err := svc.DuplicateTemplate(ctx, 1, template.ID, "", "", actor)
	if err != nil {
		t.Fatalf("复制模板失败: %v", err)
	}
	if copied.ID == template.ID || !strings.Contains(copied.TemplateName, "副本") {
		t.Fatalf("复制结果不正确: %+v", copied)
	}
	// 副本应带上成员（复制的是成员关系）。
	members, err := svc.ListTemplateMembers(ctx, 1, copied.ID)
	if err != nil {
		t.Fatalf("读取副本成员失败: %v", err)
	}
	if len(members) != 1 {
		t.Fatalf("副本应含 1 个成员，实际 %d", len(members))
	}

	locked, err := svc.SetTemplateLock(ctx, 1, copied.ID, true, actor)
	if err != nil || !locked.IsLocked {
		t.Fatalf("锁定失败: %+v err=%v", locked, err)
	}
	if _, err := svc.UpdateTemplate(ctx, service.UpdateTemplateInput{
		TenantID: 1, TemplateVersionID: copied.ID, TemplateName: "改名", Actor: actor,
	}); err == nil || !strings.Contains(err.Error(), "锁定") {
		t.Fatalf("锁定后编辑应被拒，实际: %v", err)
	}
	if err := svc.DeleteTemplate(ctx, 1, copied.ID, actor); err == nil {
		t.Fatal("锁定后删除应被拒")
	}

	// 4) 清理：解锁后删除测试对象。
	if _, err := svc.SetTemplateLock(ctx, 1, copied.ID, false, actor); err != nil {
		t.Fatalf("解锁失败: %v", err)
	}
	if err := svc.DeleteTemplate(ctx, 1, copied.ID, actor); err != nil {
		t.Fatalf("删除模板草稿失败: %v", err)
	}
	if err := svc.DeleteTemplate(ctx, 1, template.ID, actor); err != nil {
		t.Fatalf("删除模板草稿失败: %v", err)
	}
	if err := svc.DeleteRuleGroup(ctx, 1, group.ID, actor); err != nil {
		t.Fatalf("删除规则组草稿失败: %v", err)
	}
	if err := svc.DeleteTemplate(ctx, 1, parentTemplate.ID, actor); err != nil {
		t.Fatalf("删除父模板草稿失败: %v", err)
	}
	if err := svc.DeleteRule(ctx, 1, rule.ID, actor); err != nil {
		t.Fatalf("删除规则草稿失败: %v", err)
	}
}
