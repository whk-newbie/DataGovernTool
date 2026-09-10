package contract

import (
	"fmt"
	"sort"
	"strings"
)

// ChangeDiffItem 是字段级差异项（11 §4.3 diff 生成规则：[{field, before, after}]）。
type ChangeDiffItem struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// BuildDiff 生成契约版本间的字段级 diff（写入 object_change_logs.diff）。
//
// 覆盖：字段新增/删除/重命名/类型变化/可空性/默认值/校验规则，
// 以及版本级元数据（version、status、change_summary）的变化。
func BuildDiff(before, after Snapshot) []ChangeDiffItem {
	items := make([]ChangeDiffItem, 0, 16)

	if before.Version != after.Version {
		items = append(items, ChangeDiffItem{Field: "version", Before: before.Version, After: after.Version})
	}
	if before.Status != after.Status {
		items = append(items, ChangeDiffItem{Field: "status", Before: before.Status, After: after.Status})
	}
	if before.ChangeSummary != after.ChangeSummary {
		items = append(items, ChangeDiffItem{Field: "change_summary", Before: before.ChangeSummary, After: after.ChangeSummary})
	}
	if before.ChangeGrade != after.ChangeGrade {
		items = append(items, ChangeDiffItem{Field: "change_grade", Before: before.ChangeGrade, After: after.ChangeGrade})
	}

	beforeFields := snapshotFieldMap(before.Fields)
	afterFields := snapshotFieldMap(after.Fields)

	codes := make([]string, 0, len(beforeFields)+len(afterFields))
	seen := map[string]struct{}{}
	for code := range beforeFields {
		seen[code] = struct{}{}
		codes = append(codes, code)
	}
	for code := range afterFields {
		if _, ok := seen[code]; !ok {
			codes = append(codes, code)
		}
	}
	sort.Strings(codes)

	for _, code := range codes {
		previous, hadBefore := beforeFields[code]
		current, hasAfter := afterFields[code]
		switch {
		case !hadBefore && hasAfter:
			items = append(items, ChangeDiffItem{Field: "field:" + code, Before: nil, After: describeField(current)})
		case hadBefore && !hasAfter:
			items = append(items, ChangeDiffItem{Field: "field:" + code, Before: describeField(previous), After: nil})
		case describeField(previous) != describeField(current):
			items = append(items, ChangeDiffItem{
				Field:  "field:" + code,
				Before: describeField(previous),
				After:  describeField(current),
			})
		}
	}
	return items
}

// Snapshot 是写入 object_change_logs 的对象快照（before/after 同构）。
type Snapshot struct {
	Version       string  `json:"version"`
	Status        string  `json:"status"`
	ChangeSummary string  `json:"change_summary,omitempty"`
	ChangeGrade   string  `json:"change_grade,omitempty"`
	Fields        []Field `json:"fields"`
}

// snapshotFieldMap 把字段列表转为 code → 字段的映射。
func snapshotFieldMap(fields []Field) map[string]Field {
	result := make(map[string]Field, len(fields))
	for _, field := range fields {
		result[field.FieldCode] = field
	}
	return result
}

// describeField 生成字段的可读描述（用于 diff 与界面展示）。
func describeField(field Field) string {
	parts := []string{field.FieldType}
	if field.FieldType == TypeString && field.MaxLength > 0 {
		parts[0] = fmt.Sprintf("string(%d)", field.MaxLength)
	}
	if field.FieldType == TypeFloat && field.PrecisionScale != "" {
		parts[0] = "float(" + field.PrecisionScale + ")"
	}
	if !field.IsNullable {
		parts = append(parts, "not null")
	}
	if field.DefaultValue != "" {
		parts = append(parts, "default="+field.DefaultValue)
	}
	if !field.IsQCEnabled {
		parts = append(parts, "qc=off")
	}
	if field.IsFillable {
		parts = append(parts, "fillable")
	}
	return strings.Join(parts, " ")
}
