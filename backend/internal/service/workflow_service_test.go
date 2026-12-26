package service

import (
	"testing"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/pkg/apperr"
)

// validWorkflowRegisterInput 构造通过校验的注册输入（Agent 身份由测试按需覆盖）。
func validWorkflowRegisterInput() WorkflowRegisterInput {
	return WorkflowRegisterInput{
		WorkflowCode:    "wf_unit",
		WorkflowVersion: "1.0.0",
		OutputSchema: WorkflowOutputSchema{
			AssetCode: "it_unit_asset",
			AssetName: "单元测试资产",
			Fields:    []contract.Field{{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: true}},
		},
	}
}

// TestNormalizeWorkflowRegistrationDefaults 验证缺省值：task_kind=capture、execution_mode=api、
// browser_engine=none、session_scope=task，且 output_schema 进入规范 JSON 形状。
func TestNormalizeWorkflowRegistrationDefaults(t *testing.T) {
	registration, err := normalizeWorkflowRegistration(validWorkflowRegisterInput())
	if err != nil {
		t.Fatalf("合法输入不应失败: %v", err)
	}
	if registration.taskKind != "capture" {
		t.Fatalf("task_kind 缺省应为 capture，实际 %s", registration.taskKind)
	}
	if registration.executionMode != "api" || registration.browserEngine != "none" {
		t.Fatalf("执行配置缺省不正确: mode=%s engine=%s", registration.executionMode, registration.browserEngine)
	}
	if registration.sessionScope != "task" {
		t.Fatalf("session_scope 缺省应为 task，实际 %s", registration.sessionScope)
	}
	if registration.outputMap["asset_code"] != "it_unit_asset" {
		t.Fatalf("output_schema 缺少 asset_code: %+v", registration.outputMap)
	}
	fields, ok := registration.outputMap["fields"].([]any)
	if !ok || len(fields) != 1 {
		t.Fatalf("output_schema.fields 形状不正确: %+v", registration.outputMap["fields"])
	}
}

// TestNormalizeWorkflowRegistrationRejectsUnsupportedValues 验证枚举与组合校验的明确 400 语义。
func TestNormalizeWorkflowRegistrationRejectsUnsupportedValues(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*WorkflowRegisterInput)
	}{
		{"fill 本轮不支持", func(in *WorkflowRegisterInput) { in.TaskKind = "fill" }},
		{"task_kind 非法", func(in *WorkflowRegisterInput) { in.TaskKind = "import" }},
		{"execution_mode 非法", func(in *WorkflowRegisterInput) { in.ExecutionMode = "native" }},
		{"api 配浏览器引擎", func(in *WorkflowRegisterInput) {
			in.ExecutionMode = "api"
			in.BrowserEngine = "playwright"
		}},
		{"browser 无引擎", func(in *WorkflowRegisterInput) {
			in.ExecutionMode = "browser"
			in.BrowserEngine = "none"
		}},
		{"browser_engine 非法", func(in *WorkflowRegisterInput) {
			in.ExecutionMode = "browser"
			in.BrowserEngine = "puppeteer"
		}},
		{"session_scope 非法", func(in *WorkflowRegisterInput) { in.SessionScope = "global" }},
		{"缺少 workflow_code", func(in *WorkflowRegisterInput) { in.WorkflowCode = " " }},
		{"缺少 workflow_version", func(in *WorkflowRegisterInput) { in.WorkflowVersion = "" }},
		{"缺少 asset_code", func(in *WorkflowRegisterInput) { in.OutputSchema.AssetCode = "" }},
		{"缺少 fields", func(in *WorkflowRegisterInput) { in.OutputSchema.Fields = nil }},
		{"字段类型非法", func(in *WorkflowRegisterInput) {
			in.OutputSchema.Fields = []contract.Field{{FieldCode: "x", FieldType: "blob"}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := validWorkflowRegisterInput()
			tc.mutate(&input)
			if _, err := normalizeWorkflowRegistration(input); err == nil {
				t.Fatal("期望校验失败")
			} else if apperr.CodeOf(err) != apperr.CodeCommonInvalidArgument {
				t.Fatalf("期望 COMMON_INVALID_ARGUMENT，实际 %s: %v", apperr.CodeOf(err), err)
			}
		})
	}
}

// TestNormalizeWorkflowRegistrationAcceptsBrowserWithEngine 验证 browser+引擎组合合法。
func TestNormalizeWorkflowRegistrationAcceptsBrowserWithEngine(t *testing.T) {
	input := validWorkflowRegisterInput()
	input.ExecutionMode = "browser"
	input.BrowserEngine = "playwright"
	input.SessionScope = "run"
	registration, err := normalizeWorkflowRegistration(input)
	if err != nil {
		t.Fatalf("browser+playwright 应合法: %v", err)
	}
	if registration.executionMode != "browser" || registration.browserEngine != "playwright" ||
		registration.sessionScope != "run" {
		t.Fatalf("归一化结果不正确: %+v", registration)
	}
}

// TestWorkflowOutputSchemaEqual 验证已发布版本 schema 预检的比对语义：
// 键顺序可忽略、fields 数组顺序必须一致、值变化视为不一致。
func TestWorkflowOutputSchemaEqual(t *testing.T) {
	fieldA := map[string]any{"field_code": "a", "field_type": "string", "is_nullable": true}
	fieldB := map[string]any{"field_code": "b", "field_type": "date", "is_nullable": true}

	stored := map[string]any{
		"asset_code":     "asset_one",
		"asset_name":     "资产一",
		"fields":         []any{fieldA, fieldB},
		"change_summary": "",
	}
	// 相同语义但键插入顺序不同（模拟 JSONB/请求 JSON 的键顺序差异）。
	requested := map[string]any{
		"fields":         []any{map[string]any{"is_nullable": true, "field_type": "string", "field_code": "a"}, map[string]any{"field_type": "date", "field_code": "b", "is_nullable": true}},
		"change_summary": "",
		"asset_name":     "资产一",
		"asset_code":     "asset_one",
	}
	if !workflowOutputSchemaEqual(stored, requested) {
		t.Fatal("键顺序不同但语义相同应判为一致")
	}

	reordered := map[string]any{
		"asset_code":     "asset_one",
		"asset_name":     "资产一",
		"change_summary": "",
		"fields":         []any{fieldB, fieldA},
	}
	if workflowOutputSchemaEqual(stored, reordered) {
		t.Fatal("fields 顺序变化应判为不一致（字段顺序必须一致）")
	}

	changed := map[string]any{
		"asset_code":     "asset_one",
		"asset_name":     "资产一",
		"change_summary": "",
		"fields":         []any{fieldA, map[string]any{"field_code": "b", "field_type": "string", "is_nullable": true}},
	}
	if workflowOutputSchemaEqual(stored, changed) {
		t.Fatal("字段类型变化应判为不一致")
	}

	if workflowOutputSchemaEqual(nil, requested) {
		t.Fatal("历史无 output_schema 的版本与请求应判为不一致")
	}
}

// TestContractFieldsEquivalent 验证 review 期间幂等重注册的字段比较（空校验规则等价于 nil）。
func TestContractFieldsEquivalent(t *testing.T) {
	stored := []contract.Field{
		{FieldCode: "person_name", FieldName: "person_name", FieldType: contract.TypeString, PhysicalColumnName: "person_name", MaxLength: contract.DefaultMaxLength, IsNullable: true, IsQCEnabled: true, IsExportable: true, FieldOrder: 1},
	}
	requested := []contract.Field{
		{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: true, IsQCEnabled: true, IsExportable: true, ValidationRules: map[string]any{}},
	}
	if !contractFieldsEquivalent(stored, requested) {
		t.Fatal("归一化后字段应等价（空 validation_rules 等价于 nil）")
	}

	changed := []contract.Field{
		{FieldCode: "person_name", FieldType: contract.TypeString, IsNullable: false, IsQCEnabled: true, IsExportable: true},
	}
	if contractFieldsEquivalent(stored, changed) {
		t.Fatal("可空性变化应判为不等价")
	}
}
