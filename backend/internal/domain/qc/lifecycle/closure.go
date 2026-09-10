// Package lifecycle 实现 QC 对象版本生命周期与**发布闭包校验**（21 §二/§三）。
//
// 三个对象（rule / rule_group / template）共用同一状态机（21 §2.2）：
//
//	draft → review → published → deprecated
//
// 发布闸口（21 §三）的核心是**闭包校验**：
// 发布模板/规则组前，递归展开其依赖（模板 → 组 → 规则），
// 要求闭包内每个元件都已 published（或同批发布），且每个 custom_sql 规则
// 既 needs_verify=false 又通过沙盒试跑——任一不满足则**整体拒绝**并返回逐对象错误清单。
package lifecycle

import (
	"fmt"
	"sort"
	"strings"
)

// ObjectType 是 QC 对象类型。
type ObjectType string

// 对象类型枚举。
const (
	TypeRule      ObjectType = "rule"
	TypeRuleGroup ObjectType = "rule_group"
	TypeTemplate  ObjectType = "template"
)

// 版本状态（21 §2.2）。
const (
	StatusDraft      = "draft"
	StatusReview     = "review"
	StatusPublished  = "published"
	StatusDeprecated = "deprecated"
)

// RuleType 是规则实现类型。
const (
	RuleTypeBuiltin   = "builtin"
	RuleTypeCustomSQL = "custom_sql"
)

// ObjectRef 是闭包内的对象引用。
type ObjectRef struct {
	Type     ObjectType
	ID       int64
	Code     string
	Name     string
	Version  string
	Status   string
	RuleType string
	// NeedsVerify 为真表示字段核验未通过（12 §5.6 recheck 未清位），禁止发布。
	NeedsVerify bool
	// SQLTemplate 仅 custom_sql 规则有值。
	SQLTemplate string
	// SandboxPassed 表示该规则在最近一次沙盒试跑中通过（21 §3.2）。
	SandboxPassed bool
	// MemberIDs 是 rule_group 的成员规则 id。
	MemberIDs []int64
	// RuleIDs/GroupIDs 是 template 引用的规则与规则组 id。
	RuleIDs  []int64
	GroupIDs []int64
	// AssetCodes 是模板绑定的资产码（用于契约可用性校验，17/12 联动）。
	AssetCodes []string
	// Order 是模板/规则组内的成员顺序（须为 1..n 连续，21 §三.1）。
	Order int
}

// Closure 是展开后的发布闭包。
type Closure struct {
	Target  ObjectRef
	Rules   []ObjectRef
	Groups  []ObjectRef
	Missing []string // 依赖缺失（引用了不存在的对象）
}

// All 返回闭包内全部对象（含目标自身，按类型与 id 排序）。
func (c Closure) All() []ObjectRef {
	all := make([]ObjectRef, 0, len(c.Rules)+len(c.Groups)+1)
	all = append(all, c.Rules...)
	all = append(all, c.Groups...)
	all = append(all, c.Target)
	sort.Slice(all, func(i, j int) bool {
		if all[i].Type != all[j].Type {
			return all[i].Type < all[j].Type
		}
		return all[i].ID < all[j].ID
	})
	return all
}

// Graph 是展开闭包所需的对象索引（由仓储层装配）。
type Graph struct {
	Rules     map[int64]ObjectRef
	Groups    map[int64]ObjectRef
	Templates map[int64]ObjectRef
}

// ExpandClosure 递归展开目标对象的依赖闭包（21 §三.1）。
func ExpandClosure(target ObjectRef, graph Graph) Closure {
	closure := Closure{Target: target}
	ruleSeen := map[int64]struct{}{}
	groupSeen := map[int64]struct{}{}

	var addRule func(id int64)
	addRule = func(id int64) {
		if _, ok := ruleSeen[id]; ok {
			return
		}
		ruleSeen[id] = struct{}{}
		rule, exists := graph.Rules[id]
		if !exists {
			closure.Missing = append(closure.Missing, fmt.Sprintf("rule#%d", id))
			return
		}
		closure.Rules = append(closure.Rules, rule)
	}

	var addGroup func(id int64)
	addGroup = func(id int64) {
		if _, ok := groupSeen[id]; ok {
			return
		}
		groupSeen[id] = struct{}{}
		group, exists := graph.Groups[id]
		if !exists {
			closure.Missing = append(closure.Missing, fmt.Sprintf("rule_group#%d", id))
			return
		}
		closure.Groups = append(closure.Groups, group)
		for _, memberID := range group.MemberIDs {
			addRule(memberID)
		}
	}

	switch target.Type {
	case TypeRule:
		// 规则自身即闭包。
	case TypeRuleGroup:
		for _, memberID := range target.MemberIDs {
			addRule(memberID)
		}
	case TypeTemplate:
		for _, groupID := range target.GroupIDs {
			addGroup(groupID)
		}
		for _, ruleID := range target.RuleIDs {
			addRule(ruleID)
		}
	}

	sort.Slice(closure.Rules, func(i, j int) bool { return closure.Rules[i].ID < closure.Rules[j].ID })
	sort.Slice(closure.Groups, func(i, j int) bool { return closure.Groups[i].ID < closure.Groups[j].ID })
	return closure
}

// GateError 是逐对象的发布闸口错误（21 §三.1：返回逐对象错误清单）。
type GateError struct {
	ObjectType ObjectType `json:"object_type"`
	ObjectID   int64      `json:"object_id"`
	ObjectCode string     `json:"object_code"`
	// Kind 是错误类别：missing_dependency / needs_verify / sandbox_failed /
	// dependency_not_published / invalid_member_order / contract_unavailable。
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// PublishGateReport 是发布闸口结论。
type PublishGateReport struct {
	Passed bool        `json:"passed"`
	Errors []GateError `json:"errors"`
}

// PublishContext 是闸口校验的外部输入。
type PublishContext struct {
	// AvailableContracts：目标租户已发布的资产码集合（17/12 联动）。
	AvailableContracts map[string]struct{}
	// SameBatchPublish：同批发布队列（命中则允许依赖仍为 draft/review）。
	SameBatchPublish map[string]struct{}
	// RequireSandbox 为假时跳过沙盒校验（仅用于无执行环境的预检）。
	RequireSandbox bool
}

// ValidatePublish 执行闭包发布校验（21 §三.1 三种粒度 + 闭包传递）。
func ValidatePublish(closure Closure, ctx PublishContext) PublishGateReport {
	report := PublishGateReport{Passed: true}

	fail := func(ref ObjectRef, kind, message string) {
		report.Passed = false
		report.Errors = append(report.Errors, GateError{
			ObjectType: ref.Type,
			ObjectID:   ref.ID,
			ObjectCode: ref.Code,
			Kind:       kind,
			Message:    message,
		})
	}

	// 0) 依赖缺失：闭包不完整，禁止发布。
	for _, missing := range closure.Missing {
		report.Passed = false
		report.Errors = append(report.Errors, GateError{
			ObjectType: closure.Target.Type,
			ObjectID:   closure.Target.ID,
			ObjectCode: closure.Target.Code,
			Kind:       "missing_dependency",
			Message:    "依赖对象不存在：" + missing,
		})
	}

	// 1) 规则：needs_verify 清位 + custom_sql 沙盒通过。
	//
	// 注意：校验集合必须**包含目标自身**——发布单条规则时同样要过 needs_verify 与沙盒闸口
	// （21 §三.1 第 1 行）；但“已发布”要求只适用于依赖，不适用于正在发布的目标本身。
	rulesForGate := append([]ObjectRef{}, closure.Rules...)
	if closure.Target.Type == TypeRule {
		rulesForGate = append(rulesForGate, closure.Target)
	}
	for _, rule := range rulesForGate {
		if rule.NeedsVerify {
			fail(rule, "needs_verify", "字段核验未通过（needs_verify=true），请先完成复核："+rule.Code)
		}
		if rule.RuleType == RuleTypeCustomSQL {
			if strings.TrimSpace(rule.SQLTemplate) == "" {
				fail(rule, "sandbox_failed", "custom_sql 规则缺少 SQL 模板："+rule.Code)
			} else if ctx.RequireSandbox && !rule.SandboxPassed {
				fail(rule, "sandbox_failed", "custom_sql 沙盒试跑未通过："+rule.Code)
			}
		}
	}
	// 依赖规则必须已发布（或同批发布）。
	for _, rule := range closure.Rules {
		if !isPublishable(rule, ctx) {
			fail(rule, "dependency_not_published", "成员规则未发布（需先发布或纳入同批发布）："+rule.Code)
		}
	}

	// 2) 规则组：依赖状态 + 成员/顺序校验（目标自身只做结构校验）。
	for _, group := range closure.Groups {
		if !isPublishable(group, ctx) {
			fail(group, "dependency_not_published", "规则组未发布（需先发布或纳入同批发布）："+group.Code)
		}
	}
	groupsForStructure := append([]ObjectRef{}, closure.Groups...)
	if closure.Target.Type == TypeRuleGroup {
		groupsForStructure = append(groupsForStructure, closure.Target)
	}
	for _, group := range groupsForStructure {
		if len(group.MemberIDs) == 0 {
			fail(group, "invalid_member_order", "规则组没有成员："+group.Code)
		}
	}

	// 3) 模板：成员存在性 + 顺序 + 资产契约可用（目标自身结构校验）。
	if closure.Target.Type == TypeTemplate {
		target := closure.Target
		if len(target.RuleIDs) == 0 && len(target.GroupIDs) == 0 {
			fail(target, "invalid_member_order", "模板未绑定任何规则或规则组："+target.Code)
		}
		if target.Order < 0 {
			fail(target, "invalid_member_order", "模板成员顺序非法："+target.Code)
		}
		if ctx.AvailableContracts != nil {
			for _, assetCode := range target.AssetCodes {
				if _, ok := ctx.AvailableContracts[assetCode]; !ok {
					fail(target, "contract_unavailable",
						fmt.Sprintf("资产 %s 没有可用的已发布契约（06/17 联动）", assetCode))
				}
			}
		}
	}

	sort.Slice(report.Errors, func(i, j int) bool {
		if report.Errors[i].ObjectType != report.Errors[j].ObjectType {
			return report.Errors[i].ObjectType < report.Errors[j].ObjectType
		}
		return report.Errors[i].ObjectID < report.Errors[j].ObjectID
	})
	return report
}

// isPublishable 判断依赖对象是否满足“已发布或纳入同批发布”。
func isPublishable(ref ObjectRef, ctx PublishContext) bool {
	if ref.Status == StatusPublished {
		return true
	}
	if ref.Status == StatusDeprecated {
		return false
	}
	if ctx.SameBatchPublish != nil {
		if _, ok := ctx.SameBatchPublish[Key(ref)]; ok {
			return true
		}
	}
	return false
}

// Key 返回对象在“同批发布集合”中的键。
func Key(ref ObjectRef) string {
	return fmt.Sprintf("%s#%d", ref.Type, ref.ID)
}

// NextStatus 返回合法状态流转的目标状态（21 §2.2）。
//
// 返回空串表示该流转非法（如 published 不可回 draft）。
func NextStatus(current, action string) string {
	switch action {
	case "submit":
		if current == StatusDraft {
			return StatusReview
		}
	case "approve", "publish":
		if current == StatusDraft || current == StatusReview {
			return StatusPublished
		}
	case "reject":
		if current == StatusReview {
			return StatusDraft
		}
	case "deprecate":
		if current == StatusPublished {
			return StatusDeprecated
		}
	case "reactivate":
		if current == StatusDeprecated {
			return StatusPublished
		}
	}
	return ""
}
