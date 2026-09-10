package contract

import "testing"

// TestGradeCompatibleChanges 验证兼容变更判定（06 §十二、§十九 用例 1）。
func TestGradeCompatibleChanges(t *testing.T) {
	existing := []Field{
		mustField(t, "name", TypeString, func(f *Field) { f.MaxLength = 50 }),
		mustField(t, "age", TypeInteger),
	}

	cases := []struct {
		name     string
		incoming []Field
		expected Grade
	}{
		{
			name: "新增可空字段 → minor",
			incoming: []Field{
				existing[0], existing[1],
				mustField(t, "phone", TypeString),
			},
			expected: GradeMinor,
		},
		{
			name: "新增必填带默认字段 → minor",
			incoming: []Field{
				existing[0], existing[1],
				mustField(t, "status", TypeString, func(f *Field) {
					f.IsNullable = false
					f.DefaultValue = "active"
				}),
			},
			expected: GradeMinor,
		},
		{
			name: "VARCHAR 扩展 → patch",
			incoming: []Field{
				mustField(t, "name", TypeString, func(f *Field) { f.MaxLength = 100 }),
				existing[1],
			},
			expected: GradePatch,
		},
		{
			name:     "无任何变化 → patch（幂等上报由 IsEmpty 单独识别）",
			incoming: []Field{existing[0], existing[1]},
			expected: GradePatch,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			changes := DetectChanges(existing, tc.incoming)
			if grade := GradeChanges(changes); grade != tc.expected {
				t.Fatalf("期望 %s，实际 %s（changes=%+v）", tc.expected, grade, changes)
			}
		})
	}
}

// TestGradeBreakingChanges 验证不兼容变更判定（06 §十二、§十九 用例 2）。
func TestGradeBreakingChanges(t *testing.T) {
	existing := []Field{
		mustField(t, "name", TypeString, func(f *Field) { f.MaxLength = 100 }),
		mustField(t, "age", TypeInteger),
		mustField(t, "gender", TypeString),
	}

	cases := []struct {
		name     string
		incoming []Field
	}{
		{
			name:     "删除字段 → major",
			incoming: []Field{existing[0], existing[1]},
		},
		{
			name: "类型收窄 → major",
			incoming: []Field{
				mustField(t, "name", TypeString, func(f *Field) { f.MaxLength = 50 }),
				existing[1], existing[2],
			},
		},
		{
			name: "可空转必填 → major",
			incoming: []Field{
				existing[0], existing[1],
				mustField(t, "gender", TypeString, func(f *Field) { f.IsNullable = false }),
			},
		},
		{
			name: "新增必填无默认 → major",
			incoming: append(append([]Field{}, existing...),
				mustField(t, "id_card", TypeString, func(f *Field) { f.IsNullable = false })),
		},
		{
			name: "跨类型替换 → major",
			incoming: []Field{
				existing[0],
				mustField(t, "age", TypeString),
				existing[2],
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			changes := DetectChanges(existing, tc.incoming)
			grade := GradeChanges(changes)
			if grade != GradeMajor {
				t.Fatalf("期望 major，实际 %s", grade)
			}
			if grade.Compatible() {
				t.Fatal("major 不应被判定为兼容")
			}
		})
	}
}

// TestDetectRenameAsMajor 验证重命名识别（同物理列名/同字段名 → major，06 §十二）。
func TestDetectRenameAsMajor(t *testing.T) {
	existing := []Field{
		mustField(t, "person_name", TypeString, func(f *Field) { f.FieldName = "姓名" }),
	}
	incoming := []Field{
		mustField(t, "full_name", TypeString, func(f *Field) {
			f.FieldName = "姓名"
			f.PhysicalColumnName = "person_name"
		}),
	}

	changes := DetectChanges(existing, incoming)
	if len(changes.Renamed) != 1 {
		t.Fatalf("应识别出 1 处重命名，实际 %+v", changes)
	}
	if len(changes.Added) != 0 || len(changes.Removed) != 0 {
		t.Fatalf("重命名字段不应同时算作增删: added=%d removed=%d", len(changes.Added), len(changes.Removed))
	}
	if grade := GradeChanges(changes); grade != GradeMajor {
		t.Fatalf("重命名应判 major，实际 %s", grade)
	}
}

// TestInitialContractGrade 验证首版契约分级。
func TestInitialContractGrade(t *testing.T) {
	nullableFields := []Field{mustField(t, "name", TypeString)}
	if grade := GradeChanges(DetectChanges(nil, nullableFields)); grade != GradeMinor {
		t.Fatalf("首版（全可空字段）期望 minor，实际 %s", grade)
	}

	requiredField := []Field{mustField(t, "id_card", TypeString, func(f *Field) { f.IsNullable = false })}
	if grade := GradeChanges(DetectChanges(nil, requiredField)); grade != GradeMajor {
		t.Fatalf("首版含必填无默认字段期望 major，实际 %s", grade)
	}
}

// TestIsEmptyForIdenticalSchema 验证幂等上报识别（06 §13.2 场景一）。
func TestIsEmptyForIdenticalSchema(t *testing.T) {
	fields := []Field{
		mustField(t, "name", TypeString),
		mustField(t, "age", TypeInteger),
	}
	if changes := DetectChanges(fields, fields); !changes.IsEmpty() {
		t.Fatalf("相同字段集应无变更，实际 %+v", changes)
	}
}

// TestNextVersion 验证语义化版本推进（06 §7.1）。
func TestNextVersion(t *testing.T) {
	cases := []struct {
		current  string
		grade    Grade
		expected string
	}{
		{"1.0.0", GradePatch, "1.0.1"},
		{"1.0.0", GradeMinor, "1.1.0"},
		{"1.0.0", GradeMajor, "2.0.0"},
		{"1.2.3", GradeMajor, "2.0.0"},
		{"", GradeMinor, "1.0.0"},
		{"v2.3.4", GradePatch, "2.3.5"},
	}
	for _, tc := range cases {
		actual, err := NextVersion(tc.current, tc.grade)
		if err != nil {
			t.Fatalf("NextVersion(%q, %s) 失败: %v", tc.current, tc.grade, err)
		}
		if actual != tc.expected {
			t.Errorf("NextVersion(%q, %s) 期望 %s，实际 %s", tc.current, tc.grade, tc.expected, actual)
		}
	}

	if _, err := NextVersion("1.0", GradePatch); err == nil {
		t.Fatal("非法版本号应报错")
	}
}

// TestBuildDiff 验证契约变更 diff 生成（11 §4.3）。
func TestBuildDiff(t *testing.T) {
	before := Snapshot{
		Version: "1.0.0",
		Status:  "draft",
		Fields: []Field{
			mustField(t, "name", TypeString, func(f *Field) { f.MaxLength = 50 }),
			mustField(t, "age", TypeInteger),
		},
	}
	after := Snapshot{
		Version:       "1.1.0",
		Status:        "published",
		ChangeSummary: "新增手机号",
		Fields: []Field{
			mustField(t, "name", TypeString, func(f *Field) { f.MaxLength = 100 }),
			mustField(t, "phone", TypeString),
		},
	}

	diff := BuildDiff(before, after)
	index := map[string]ChangeDiffItem{}
	for _, item := range diff {
		index[item.Field] = item
	}

	if _, ok := index["version"]; !ok {
		t.Error("缺少 version 差异")
	}
	if _, ok := index["status"]; !ok {
		t.Error("缺少 status 差异")
	}
	if item, ok := index["field:name"]; !ok || item.Before != "string(50)" || item.After != "string(100)" {
		t.Errorf("name 字段差异不正确: %+v", item)
	}
	if item, ok := index["field:phone"]; !ok || item.Before != nil {
		t.Errorf("新增字段应为 before=nil: %+v", item)
	}
	if item, ok := index["field:age"]; !ok || item.After != nil {
		t.Errorf("删除字段应为 after=nil: %+v", item)
	}
}
