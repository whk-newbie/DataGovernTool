package lifecycle

import "testing"

// graph 构造测试用对象图：组 g1 含 r1/r2，模板 t1 引用 g1 与 r3。
func graph(rules map[int64]ObjectRef) Graph {
	return Graph{
		Rules: rules,
		Groups: map[int64]ObjectRef{
			10: {Type: TypeRuleGroup, ID: 10, Code: "GRP_1", Status: StatusPublished, MemberIDs: []int64{1, 2}},
		},
		Templates: map[int64]ObjectRef{
			20: {Type: TypeTemplate, ID: 20, Code: "TPL_1", Status: StatusDraft,
				RuleIDs: []int64{3}, GroupIDs: []int64{10}, AssetCodes: []string{"resident_archive"}},
		},
	}
}

// publishedRule 构造已发布规则。
func publishedRule(id int64, code string) ObjectRef {
	return ObjectRef{Type: TypeRule, ID: id, Code: code, Status: StatusPublished}
}

// TestExpandClosureTemplate 验证模板闭包递归展开（21 §三.1）。
func TestExpandClosureTemplate(t *testing.T) {
	rules := map[int64]ObjectRef{
		1: publishedRule(1, "R1"),
		2: publishedRule(2, "R2"),
		3: publishedRule(3, "R3"),
	}
	closure := ExpandClosure(graph(rules).Templates[20], graph(rules))

	if len(closure.Rules) != 3 {
		t.Fatalf("模板闭包应含 3 条规则，实际 %d", len(closure.Rules))
	}
	if len(closure.Groups) != 1 {
		t.Fatalf("模板闭包应含 1 个规则组，实际 %d", len(closure.Groups))
	}
	if len(closure.Missing) != 0 {
		t.Fatalf("不应有缺失依赖: %v", closure.Missing)
	}
	if len(closure.All()) != 5 {
		t.Fatalf("闭包全部对象应为 5（3 规则 + 1 组 + 目标），实际 %d", len(closure.All()))
	}
}

// TestValidatePublishHappyPath 验证闭包完整且全部合规时通过。
func TestValidatePublishHappyPath(t *testing.T) {
	rules := map[int64]ObjectRef{
		1: publishedRule(1, "R1"),
		2: publishedRule(2, "R2"),
		3: {Type: TypeRule, ID: 3, Code: "R3_SQL", Status: StatusPublished, RuleType: RuleTypeCustomSQL,
			SQLTemplate: "SELECT 1 FROM {{asset:t}}", SandboxPassed: true},
	}
	closure := ExpandClosure(graph(rules).Templates[20], graph(rules))

	report := ValidatePublish(closure, PublishContext{
		AvailableContracts: map[string]struct{}{"resident_archive": {}},
		RequireSandbox:     true,
	})
	if !report.Passed {
		t.Fatalf("应通过发布闸口，实际错误: %+v", report.Errors)
	}
}

// TestValidatePublishNeedsVerifyBlocksTemplate 覆盖 21 §七：闭包内任一元件的
// needs_verify 未清位即整体拒绝，且返回逐对象错误清单。
func TestValidatePublishNeedsVerifyBlocksTemplate(t *testing.T) {
	rules := map[int64]ObjectRef{
		1: {Type: TypeRule, ID: 1, Code: "R1", Status: StatusPublished, NeedsVerify: true},
		2: publishedRule(2, "R2"),
		3: publishedRule(3, "R3"),
	}
	closure := ExpandClosure(graph(rules).Templates[20], graph(rules))

	report := ValidatePublish(closure, PublishContext{RequireSandbox: true})
	if report.Passed {
		t.Fatal("含 needs_verify 规则的模板不应通过发布")
	}
	if len(report.Errors) != 1 || report.Errors[0].Kind != "needs_verify" || report.Errors[0].ObjectCode != "R1" {
		t.Fatalf("错误清单不正确: %+v", report.Errors)
	}
}

// TestValidatePublishSandboxFailedBlocks 覆盖 21 §3.2：custom_sql 沙盒未通过即拒绝。
func TestValidatePublishSandboxFailedBlocks(t *testing.T) {
	rules := map[int64]ObjectRef{
		1: publishedRule(1, "R1"),
		2: publishedRule(2, "R2"),
		3: {Type: TypeRule, ID: 3, Code: "R3_SQL", Status: StatusPublished, RuleType: RuleTypeCustomSQL,
			SQLTemplate: "SELECT 1", SandboxPassed: false},
	}
	closure := ExpandClosure(graph(rules).Templates[20], graph(rules))

	report := ValidatePublish(closure, PublishContext{RequireSandbox: true})
	if report.Passed {
		t.Fatal("沙盒未通过的 custom_sql 不应通过发布")
	}
	found := false
	for _, item := range report.Errors {
		if item.Kind == "sandbox_failed" {
			found = true
		}
	}
	if !found {
		t.Fatalf("应报告 sandbox_failed，实际 %+v", report.Errors)
	}

	// RequireSandbox=false 时（无执行环境的预检）仅校验其它项。
	if relaxed := ValidatePublish(closure, PublishContext{RequireSandbox: false}); !relaxed.Passed {
		t.Fatalf("跳过沙盒校验时应通过，实际 %+v", relaxed.Errors)
	}
}

// TestValidatePublishDependencyNotPublished 验证依赖未发布被拦截（可同批发布放行）。
func TestValidatePublishDependencyNotPublished(t *testing.T) {
	rules := map[int64]ObjectRef{
		1: {Type: TypeRule, ID: 1, Code: "R1", Status: StatusDraft},
		2: publishedRule(2, "R2"),
		3: publishedRule(3, "R3"),
	}
	graphValue := graph(rules)
	closure := ExpandClosure(graphValue.Templates[20], graphValue)

	report := ValidatePublish(closure, PublishContext{})
	if report.Passed {
		t.Fatal("依赖未发布时不应通过")
	}
	if report.Errors[0].Kind != "dependency_not_published" {
		t.Fatalf("错误类别不正确: %+v", report.Errors)
	}

	// 同批发布队列命中该规则 → 放行。
	sameBatch := map[string]struct{}{Key(ObjectRef{Type: TypeRule, ID: 1}): {}}
	if relaxed := ValidatePublish(closure, PublishContext{SameBatchPublish: sameBatch}); !relaxed.Passed {
		t.Fatalf("同批发布应放行，实际 %+v", relaxed.Errors)
	}
}

// TestValidatePublishContractUnavailable 验证模板资产无可用契约时拦截（17/12 联动）。
func TestValidatePublishContractUnavailable(t *testing.T) {
	rules := map[int64]ObjectRef{
		1: publishedRule(1, "R1"),
		2: publishedRule(2, "R2"),
		3: publishedRule(3, "R3"),
	}
	closure := ExpandClosure(graph(rules).Templates[20], graph(rules))

	report := ValidatePublish(closure, PublishContext{AvailableContracts: map[string]struct{}{}})
	if report.Passed {
		t.Fatal("资产无可用契约时不应通过")
	}
	found := false
	for _, item := range report.Errors {
		if item.Kind == "contract_unavailable" {
			found = true
		}
	}
	if !found {
		t.Fatalf("应报告 contract_unavailable，实际 %+v", report.Errors)
	}
}

// TestValidatePublishMissingDependency 验证依赖缺失（脏数据）被拦截。
func TestValidatePublishMissingDependency(t *testing.T) {
	// 组内成员 1、2 与模板引用的 3 中，仅提供 1 和 3（缺 2）。
	rules := map[int64]ObjectRef{1: publishedRule(1, "R1"), 3: publishedRule(3, "R3")}
	graphValue := graph(rules)
	closure := ExpandClosure(graphValue.Templates[20], graphValue)

	report := ValidatePublish(closure, PublishContext{})
	if report.Passed {
		t.Fatal("依赖缺失不应通过")
	}
	if len(closure.Missing) != 1 || closure.Missing[0] != "rule#2" {
		t.Fatalf("缺失依赖识别不正确: %v", closure.Missing)
	}
}

// TestValidatePublishRuleGroupEmpty 验证空规则组不可发布。
func TestValidatePublishRuleGroupEmpty(t *testing.T) {
	graphValue := Graph{
		Rules: map[int64]ObjectRef{},
		Groups: map[int64]ObjectRef{
			10: {Type: TypeRuleGroup, ID: 10, Code: "GRP_EMPTY", Status: StatusDraft, MemberIDs: nil},
		},
	}
	closure := ExpandClosure(graphValue.Groups[10], graphValue)

	report := ValidatePublish(closure, PublishContext{})
	if report.Passed {
		t.Fatal("空规则组不应通过")
	}
	if report.Errors[0].Kind != "invalid_member_order" {
		t.Fatalf("错误类别不正确: %+v", report.Errors)
	}
}

// TestNextStatusStateMachine 验证状态机只允许合法流转（21 §2.2）。
func TestNextStatusStateMachine(t *testing.T) {
	cases := []struct {
		current string
		action  string
		want    string
	}{
		{StatusDraft, "submit", StatusReview},
		{StatusDraft, "publish", StatusPublished},
		{StatusReview, "approve", StatusPublished},
		{StatusReview, "reject", StatusDraft},
		{StatusPublished, "deprecate", StatusDeprecated},
		{StatusDeprecated, "reactivate", StatusPublished},
		// 非法流转。
		{StatusPublished, "submit", ""},
		{StatusPublished, "reject", ""},
		{StatusDeprecated, "publish", ""},
		{StatusDraft, "deprecate", ""},
	}
	for _, tc := range cases {
		if got := NextStatus(tc.current, tc.action); got != tc.want {
			t.Errorf("NextStatus(%s, %s) = %q，期望 %q", tc.current, tc.action, got, tc.want)
		}
	}
}
