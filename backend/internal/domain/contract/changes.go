package contract

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Grade 是变更分级（06 §十二）。
type Grade string

const (
	// GradePatch：类型扩展等向后兼容的小改动。
	GradePatch Grade = "patch"
	// GradeMinor：新增可空字段/新增带默认值字段等兼容改动。
	GradeMinor Grade = "minor"
	// GradeMajor：删除/重命名/类型收窄等不兼容改动，必须人工 review。
	GradeMajor Grade = "major"
)

// Compatible 判断分级是否可自动合规通过（patch/minor）。
func (g Grade) Compatible() bool { return g == GradePatch || g == GradeMinor }

// FieldModification 描述字段变更前后差异。
type FieldModification struct {
	FieldCode string `json:"field_code"`
	Kind      string `json:"kind"` // type_widen, type_narrow, type_change, nullable_relax, nullable_tighten, default_change, rule_change
	Before    string `json:"before"`
	After     string `json:"after"`
}

// SchemaChanges 是两次字段集对比的结果（06 §5.1）。
type SchemaChanges struct {
	Added     []Field             `json:"added"`
	Removed   []Field             `json:"removed"`
	Modified  []FieldModification `json:"modified"`
	Renamed   []FieldRename       `json:"renamed"`
	IsInitial bool                `json:"is_initial"`
}

// FieldRename 是重命名识别结果（删除 + 新增但物理列名/名称一致）。
type FieldRename struct {
	FromCode string `json:"from_code"`
	ToCode   string `json:"to_code"`
	Column   string `json:"column"`
}

// IsEmpty 判断无任何结构变化（幂等上报：06 §13.2 场景一）。
func (c SchemaChanges) IsEmpty() bool {
	return len(c.Added) == 0 && len(c.Removed) == 0 && len(c.Modified) == 0 && len(c.Renamed) == 0
}

// DetectChanges 对比既有字段集与新字段集。
//
// existing 为 nil 表示首个契约版本：全部字段视为新增，且分级为兼容（建表路径）。
func DetectChanges(existing []Field, incoming []Field) SchemaChanges {
	if existing == nil {
		return SchemaChanges{Added: append([]Field{}, incoming...), IsInitial: true}
	}

	existingByCode := make(map[string]Field, len(existing))
	for _, field := range existing {
		existingByCode[field.FieldCode] = field
	}
	incomingByCode := make(map[string]Field, len(incoming))
	for _, field := range incoming {
		incomingByCode[field.FieldCode] = field
	}

	var changes SchemaChanges
	for code, field := range incomingByCode {
		previous, exists := existingByCode[code]
		if !exists {
			changes.Added = append(changes.Added, field)
			continue
		}
		if modification, changed := diffField(previous, field); changed {
			changes.Modified = append(changes.Modified, modification)
		}
	}
	for code, field := range existingByCode {
		if _, exists := incomingByCode[code]; !exists {
			changes.Removed = append(changes.Removed, field)
		}
	}

	// 重命名识别：删除字段与新增字段共享物理列名或字段名 → 判为重命名（Major）。
	changes.Renamed, changes.Added, changes.Removed = detectRenames(changes.Added, changes.Removed)

	sort.Slice(changes.Added, func(i, j int) bool { return changes.Added[i].FieldCode < changes.Added[j].FieldCode })
	sort.Slice(changes.Removed, func(i, j int) bool { return changes.Removed[i].FieldCode < changes.Removed[j].FieldCode })
	sort.Slice(changes.Modified, func(i, j int) bool { return changes.Modified[i].FieldCode < changes.Modified[j].FieldCode })
	return changes
}

// GradeChanges 按 06 §十二 兼容矩阵给出分级。
func GradeChanges(changes SchemaChanges) Grade {
	// 首版或纯新增：仅当新增字段“必填且无默认值”时才是不兼容（$十二 第 7 行）。
	if changes.IsInitial {
		for _, field := range changes.Added {
			if requiresData(field) {
				return GradeMajor
			}
		}
		return GradeMinor
	}

	grade := GradePatch
	promote := func(candidate Grade) {
		if gradeRank(candidate) > gradeRank(grade) {
			grade = candidate
		}
	}

	// 删除/重命名/类型收窄/非空收紧 → Major。
	if len(changes.Removed) > 0 || len(changes.Renamed) > 0 {
		promote(GradeMajor)
	}
	for _, modification := range changes.Modified {
		switch modification.Kind {
		case "type_narrow", "type_change", "nullable_tighten":
			promote(GradeMajor)
		case "type_widen", "nullable_relax":
			// 06 §十二：类型扩展（VARCHAR(50)→VARCHAR(100)）属 Patch；
			// 放开非空约束对存量数据无影响，同样归入 Patch。
			promote(GradePatch)
		default:
			// 默认值/校验规则变化不影响既有数据可写入性。
			promote(GradePatch)
		}
	}

	// 新增字段：可空或带默认值 → Minor；必填且无默认 → Major。
	for _, field := range changes.Added {
		if requiresData(field) {
			promote(GradeMajor)
		} else {
			promote(GradeMinor)
		}
	}
	return grade
}

// NextVersion 依据分级推进语义化版本（06 §7.1）。
func NextVersion(current string, grade Grade) (string, error) {
	if strings.TrimSpace(current) == "" {
		return "1.0.0", nil
	}
	major, minor, patch, err := ParseVersion(current)
	if err != nil {
		return "", err
	}
	switch grade {
	case GradeMajor:
		return fmt.Sprintf("%d.0.0", major+1), nil
	case GradeMinor:
		return fmt.Sprintf("%d.%d.0", major, minor+1), nil
	default:
		return fmt.Sprintf("%d.%d.%d", major, minor, patch+1), nil
	}
}

// ParseVersion 解析三段式语义化版本。
func ParseVersion(value string) (major, minor, patch int, err error) {
	parts := strings.Split(strings.TrimSpace(strings.TrimPrefix(value, "v")), ".")
	if len(parts) != 3 {
		return 0, 0, 0, fmt.Errorf("版本号 %q 非语义化三段式（期望 x.y.z）", value)
	}
	numbers := make([]int, 3)
	for i, part := range parts {
		number, convErr := strconv.Atoi(strings.TrimSpace(part))
		if convErr != nil || number < 0 {
			return 0, 0, 0, fmt.Errorf("版本号 %q 的第 %d 段不是非负整数", value, i+1)
		}
		numbers[i] = number
	}
	return numbers[0], numbers[1], numbers[2], nil
}

// requiresData 判断新增字段是否要求存量数据补齐（必填且无默认值）。
func requiresData(field Field) bool {
	return !field.IsNullable && strings.TrimSpace(field.DefaultValue) == ""
}

// gradeRank 给出分级严重度排序。
func gradeRank(grade Grade) int {
	switch grade {
	case GradeMajor:
		return 3
	case GradeMinor:
		return 2
	default:
		return 1
	}
}

// diffField 比较同名字段，返回变更描述。
func diffField(previous, current Field) (FieldModification, bool) {
	beforeType, beforeErr := previous.PGType()
	afterType, afterErr := current.PGType()
	if beforeErr != nil || afterErr != nil || beforeType != afterType {
		return FieldModification{
			FieldCode: current.FieldCode,
			Kind:      typeChangeKind(previous, current),
			Before:    beforeType,
			After:     afterType,
		}, true
	}
	if previous.IsNullable != current.IsNullable {
		kind := "nullable_tighten"
		if current.IsNullable {
			kind = "nullable_relax"
		}
		return FieldModification{
			FieldCode: current.FieldCode,
			Kind:      kind,
			Before:    nullableLabel(previous.IsNullable),
			After:     nullableLabel(current.IsNullable),
		}, true
	}
	if strings.TrimSpace(previous.DefaultValue) != strings.TrimSpace(current.DefaultValue) {
		return FieldModification{
			FieldCode: current.FieldCode,
			Kind:      "default_change",
			Before:    previous.DefaultValue,
			After:     current.DefaultValue,
		}, true
	}
	if !sameRules(previous.ValidationRules, current.ValidationRules) {
		return FieldModification{
			FieldCode: current.FieldCode,
			Kind:      "rule_change",
			Before:    formatRules(previous.ValidationRules),
			After:     formatRules(current.ValidationRules),
		}, true
	}
	return FieldModification{}, false
}

// typeChangeKind 判定类型变化是扩展、收窄还是跨类型替换。
func typeChangeKind(previous, current Field) string {
	if previous.FieldType != current.FieldType {
		return "type_change"
	}
	switch previous.FieldType {
	case TypeString:
		if current.MaxLength > previous.MaxLength {
			return "type_widen"
		}
		return "type_narrow"
	case TypeFloat:
		beforePrecision, beforeScale, errBefore := ParsePrecisionScale(previous.PrecisionScale)
		afterPrecision, afterScale, errAfter := ParsePrecisionScale(current.PrecisionScale)
		if errBefore != nil || errAfter != nil {
			return "type_change"
		}
		// 精度提高或小数位不变而整数位扩大 → 扩展；否则收窄。
		if afterPrecision-afterScale >= beforePrecision-beforeScale && afterScale >= beforeScale {
			return "type_widen"
		}
		return "type_narrow"
	default:
		return "type_change"
	}
}

// detectRenames 从新增/删除集合中识别重命名（共享物理列名或字段名）。
func detectRenames(added, removed []Field) (renames []FieldRename, remainingAdded, remainingRemoved []Field) {
	usedAdded := make([]bool, len(added))
	usedRemoved := make([]bool, len(removed))

	for i, incoming := range added {
		for j, outgoing := range removed {
			if usedRemoved[j] {
				continue
			}
			sameColumn := incoming.PhysicalColumnName == outgoing.PhysicalColumnName
			sameName := strings.EqualFold(strings.TrimSpace(incoming.FieldName), strings.TrimSpace(outgoing.FieldName))
			if !sameColumn && !sameName {
				continue
			}
			renames = append(renames, FieldRename{
				FromCode: outgoing.FieldCode,
				ToCode:   incoming.FieldCode,
				Column:   outgoing.PhysicalColumnName,
			})
			usedAdded[i] = true
			usedRemoved[j] = true
			break
		}
	}

	for i, field := range added {
		if !usedAdded[i] {
			remainingAdded = append(remainingAdded, field)
		}
	}
	for j, field := range removed {
		if !usedRemoved[j] {
			remainingRemoved = append(remainingRemoved, field)
		}
	}
	return renames, remainingAdded, remainingRemoved
}

// nullableLabel 返回可空性的可读标签。
func nullableLabel(nullable bool) string {
	if nullable {
		return "nullable"
	}
	return "not null"
}

// sameRules 比较校验规则（缺失与空对象等价）。
func sameRules(left, right map[string]any) bool {
	return formatRules(left) == formatRules(right)
}

// formatRules 把校验规则序列化为稳定字符串（键排序）。
func formatRules(rules map[string]any) string {
	if len(rules) == 0 {
		return ""
	}
	keys := make([]string, 0, len(rules))
	for key := range rules {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var builder strings.Builder
	for _, key := range keys {
		fmt.Fprintf(&builder, "%s=%v;", key, rules[key])
	}
	return builder.String()
}
