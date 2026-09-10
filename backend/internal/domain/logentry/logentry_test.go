package logentry

import (
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// validEntry 构造合法日志条目。
func validEntry() Entry {
	return Entry{
		TaskType: TaskTypeCapture, TaskID: 102345, TaskName: "居民档案采集-张三",
		RunID: 88, CaptureBatchID: 7, AgentID: 3, WorkerID: 0,
		Level: LevelInfo, Message: "登录目标系统成功", TenantID: 1, Seq: 12,
	}
}

// TestNormalizeValid 验证合法条目规范化。
func TestNormalizeValid(t *testing.T) {
	entry := validEntry()
	if err := entry.Normalize(); err != nil {
		t.Fatalf("合法条目不应报错: %v", err)
	}
	if entry.TS.IsZero() {
		t.Fatal("TS 应兜底为当前时间")
	}
}

// TestNormalizeRejectsInvalid 验证必填与枚举校验（任务维度是日志区分的前提）。
func TestNormalizeRejectsInvalid(t *testing.T) {
	cases := map[string]func(*Entry){
		"task_type 非法": func(e *Entry) { e.TaskType = "unknown_task" },
		"缺 task_id":    func(e *Entry) { e.TaskID = 0 },
		"缺 tenant_id":  func(e *Entry) { e.TenantID = 0 },
		"level 非法":     func(e *Entry) { e.Level = "verbose" },
		"message 为空":   func(e *Entry) { e.Message = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			entry := validEntry()
			mutate(&entry)
			if err := entry.Normalize(); err == nil {
				t.Fatal("非法条目应被拒绝")
			}
		})
	}
}

// TestNormalizeDefaultsAndTruncates 验证级别缺省与正文截断。
func TestNormalizeDefaultsAndTruncates(t *testing.T) {
	entry := validEntry()
	entry.Level = ""
	entry.Message = strings.Repeat("x", MaxMessageLength+100)
	if err := entry.Normalize(); err != nil {
		t.Fatalf("规范化失败: %v", err)
	}
	if entry.Level != LevelInfo {
		t.Fatalf("级别应缺省为 info，实际 %s", entry.Level)
	}
	if len(entry.Message) != MaxMessageLength {
		t.Fatalf("正文应被裁剪至 %d，实际 %d", MaxMessageLength, len(entry.Message))
	}
}

// TestStreamKeyAndDocID 验证热层 key 与冷层唯一键（11 §5.3/§11.3）。
func TestStreamKeyAndDocID(t *testing.T) {
	entry := validEntry()
	if key := entry.StreamKey(); key != "log:task:1:capture_task:102345" {
		t.Fatalf("Stream key 不正确: %s", key)
	}
	if docID := entry.DocID(); docID != "1:capture_task:102345:0:12" {
		t.Fatalf("DocID 不正确: %s", docID)
	}
	if StreamKeyFor(1, TaskTypeCapture, 102345) != entry.StreamKey() {
		t.Fatal("StreamKeyFor 与 Entry.StreamKey 口径应一致")
	}
}

// TestDocIDStableWithoutSeq 验证无 seq 时唯一键基于时间与内容稳定生成（幂等 upsert 前提）。
func TestDocIDStableWithoutSeq(t *testing.T) {
	entry := validEntry()
	entry.Seq = 0
	entry.TS = time.Date(2024, 7, 23, 10, 15, 30, 123, time.UTC)

	first := entry.DocID()
	second := entry.DocID()
	if first != second {
		t.Fatalf("相同内容应生成相同 DocID: %s vs %s", first, second)
	}
	if !strings.HasPrefix(first, "1:capture_task:102345:0:") {
		t.Fatalf("DocID 前缀不正确: %s", first)
	}

	changed := entry
	changed.Message = "另一条日志"
	if changed.DocID() == first {
		t.Fatal("内容不同应生成不同 DocID")
	}
}

// TestFieldsAndParseRoundTrip 验证热层写入/读取往返一致（11 §5.3 平铺字段）。
func TestFieldsAndParseRoundTrip(t *testing.T) {
	entry := validEntry()
	entry.Metadata = map[string]any{"page": "basic_info", "retry": 1}
	entry.WorkflowCode = "resident_archive_capture_playwright"
	entry.ProcessName = "worker-0"
	if err := entry.Normalize(); err != nil {
		t.Fatalf("规范化失败: %v", err)
	}

	parsed, err := ParseStreamFields(entry.Fields())
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if parsed.TaskType != entry.TaskType || parsed.TaskID != entry.TaskID || parsed.TaskName != entry.TaskName {
		t.Fatalf("任务维度字段丢失: %+v", parsed)
	}
	if parsed.TenantID != entry.TenantID || parsed.AgentID != entry.AgentID || parsed.RunID != entry.RunID {
		t.Fatalf("上下文字段丢失: %+v", parsed)
	}
	if parsed.Level != entry.Level || parsed.Message != entry.Message {
		t.Fatalf("日志本体字段丢失: %+v", parsed)
	}
	if parsed.Metadata["page"] != "basic_info" {
		t.Fatalf("metadata 丢失: %+v", parsed.Metadata)
	}
	if parsed.WorkflowCode != entry.WorkflowCode || parsed.ProcessName != entry.ProcessName {
		t.Fatalf("辅助字段丢失: %+v", parsed)
	}
	if !parsed.TS.UTC().Truncate(time.Millisecond).Equal(entry.TS.UTC().Truncate(time.Millisecond)) {
		t.Fatalf("时间字段不一致: %s vs %s", parsed.TS, entry.TS)
	}
}

// TestFromDocHandlesBSONDateTime 验证 Mongo 驱动解码出的 primitive.DateTime 能被还原。
//
// 回归用例：早期实现只断言 time.Time，导致归档日志时间归零、冷层排序错乱。
func TestFromDocHandlesBSONDateTime(t *testing.T) {
	entry := validEntry()
	entry.TS = time.Date(2024, 7, 23, 10, 15, 30, 123000000, time.UTC)
	archivedAt := time.Date(2024, 7, 24, 0, 0, 0, 0, time.UTC)
	doc := entry.ToDoc(archivedAt, "")

	// 模拟 mongo-driver 解码 map 后的真实类型。
	doc["ts"] = primitive.NewDateTimeFromTime(entry.TS.UTC())
	restored := FromDoc(doc)
	if restored.TS.IsZero() {
		t.Fatal("primitive.DateTime 未被还原（时间归零会导致冷层排序错乱）")
	}
	if !restored.TS.UTC().Truncate(time.Millisecond).Equal(entry.TS.UTC().Truncate(time.Millisecond)) {
		t.Fatalf("时间还原不一致: %s vs %s", restored.TS, entry.TS)
	}

	// 同时兼容 time.Time 与毫秒数形态。
	doc["ts"] = entry.TS.UTC()
	if FromDoc(doc).TS.IsZero() {
		t.Fatal("time.Time 形态未被还原")
	}
	doc["ts"] = entry.TS.UTC().UnixMilli()
	if FromDoc(doc).TS.IsZero() {
		t.Fatal("毫秒数形态未被还原")
	}
}

// TestMongoDocRoundTrip 验证冷层文档往返一致（11 §5.4）。
func TestMongoDocRoundTrip(t *testing.T) {
	entry := validEntry()
	entry.Metadata = map[string]any{"retry": 2}
	archivedAt := time.Date(2024, 7, 24, 0, 0, 0, 0, time.UTC)

	doc := entry.ToDoc(archivedAt, "1700000000000-0")
	if doc["_id"] != entry.DocID() {
		t.Fatalf("冷层 _id 应为稳定唯一键，实际 %v", doc["_id"])
	}
	if doc["task_name"] != entry.TaskName || doc["task_id"] != entry.TaskID {
		t.Fatalf("任务维度字段未写入: %+v", doc)
	}

	restored := FromDoc(doc)
	if restored.TaskType != entry.TaskType || restored.TaskID != entry.TaskID || restored.Message != entry.Message {
		t.Fatalf("还原失败: %+v", restored)
	}
	if restored.AgentID != entry.AgentID || restored.CaptureBatchID != entry.CaptureBatchID {
		t.Fatalf("上下文还原失败: %+v", restored)
	}
	if restored.Metadata["retry"] != 2 {
		t.Fatalf("metadata 还原失败: %+v", restored.Metadata)
	}
}
