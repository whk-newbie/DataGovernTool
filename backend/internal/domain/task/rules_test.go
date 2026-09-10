package task

import (
	"testing"
	"time"
)

// TestDecideExpiredLease 验证租约回收决策（18 §3.1、§八 用例 1/3）。
func TestDecideExpiredLease(t *testing.T) {
	cases := []struct {
		attemptCount int
		maxAttempts  int
		expected     LeaseDecision
	}{
		{1, 3, LeaseRequeue},
		{2, 3, LeaseRequeue},
		{3, 3, LeaseExhaust},
		{4, 3, LeaseExhaust},
		{1, 0, LeaseRequeue}, // 上限缺省按 1 处理 → 1 >= 1 应 exhaust？见下
	}
	for _, tc := range cases {
		actual := DecideExpiredLease(tc.attemptCount, tc.maxAttempts)
		if tc.maxAttempts == 0 {
			// 上限非法时按 1 处理：attempt=1 即达上限。
			if actual != LeaseExhaust {
				t.Errorf("attempt=%d max=0 期望 exhaust，实际 %s", tc.attemptCount, actual)
			}
			continue
		}
		if actual != tc.expected {
			t.Errorf("attempt=%d max=%d 期望 %s，实际 %s", tc.attemptCount, tc.maxAttempts, tc.expected, actual)
		}
	}
}

// TestIsFinalOutcome 验证 is_final 唯一权威规则（18 §4.2、§八 用例 2/3）。
func TestIsFinalOutcome(t *testing.T) {
	cases := []struct {
		outcome     string
		attemptNo   int
		maxAttempts int
		expected    bool
	}{
		{OutcomeSucceeded, 1, 3, true},
		{OutcomeSkipped, 1, 3, true},
		{OutcomeFailed, 1, 3, false},
		{OutcomeFailed, 2, 3, false},
		{OutcomeFailed, 3, 3, true},
		{OutcomeFailed, 4, 3, true},
	}
	for _, tc := range cases {
		if actual := IsFinalOutcome(tc.outcome, tc.attemptNo, tc.maxAttempts); actual != tc.expected {
			t.Errorf("outcome=%s attempt=%d max=%d 期望 %v，实际 %v",
				tc.outcome, tc.attemptNo, tc.maxAttempts, tc.expected, actual)
		}
	}
	if IsValidOutcome("unknown") {
		t.Error("未知 outcome 应判为非法")
	}
	if !IsValidOutcome(OutcomeSucceeded) || !IsValidOutcome(OutcomeFailed) {
		t.Error("succeeded/failed 应判为合法")
	}
}

// TestNextRunStatusAfterResult 验证 run 收尾状态推导（18 §3.2）。
func TestNextRunStatusAfterResult(t *testing.T) {
	cases := []struct {
		remaining   int
		failedCount int
		expected    string
	}{
		{3, 0, "running"},
		{0, 0, "completed"},
		{0, 1, "failed"},
		{1, 2, "running"},
	}
	for _, tc := range cases {
		if actual := NextRunStatusAfterResult(tc.remaining, tc.failedCount); actual != tc.expected {
			t.Errorf("remaining=%d failed=%d 期望 %s，实际 %s", tc.remaining, tc.failedCount, tc.expected, actual)
		}
	}
}

// TestDeriveCaptureKeys 验证 capture 去重键派生（18 §5.1/§5.2、§八 用例 4）。
func TestDeriveCaptureKeys(t *testing.T) {
	rowNumber := 42

	t.Run("请求提供完整键", func(t *testing.T) {
		sourceSystem, recordID, err := DeriveCaptureKeys("request_sys", "rec-1", "run_sys", nil, nil)
		if err != nil {
			t.Fatalf("派生失败: %v", err)
		}
		if sourceSystem != "request_sys" || recordID != "rec-1" {
			t.Fatalf("派生结果不正确: %s/%s", sourceSystem, recordID)
		}
	})

	t.Run("缺失时从 run 与 payload 派生", func(t *testing.T) {
		sourceSystem, recordID, err := DeriveCaptureKeys("", "", "run_sys",
			map[string]any{"id_card": "110101199001011234"}, nil)
		if err != nil {
			t.Fatalf("派生失败: %v", err)
		}
		if sourceSystem != "run_sys" || recordID != "110101199001011234" {
			t.Fatalf("派生结果不正确: %s/%s", sourceSystem, recordID)
		}
	})

	t.Run("payload 无业务键时回退行号", func(t *testing.T) {
		_, recordID, err := DeriveCaptureKeys("", "", "run_sys", map[string]any{"note": "x"}, &rowNumber)
		if err != nil {
			t.Fatalf("派生失败: %v", err)
		}
		if recordID != "row-42" {
			t.Fatalf("应回退为行号键，实际 %s", recordID)
		}
	})

	t.Run("无法派生时拒绝（不落 NULL 去重键）", func(t *testing.T) {
		if _, _, err := DeriveCaptureKeys("", "", "", nil, nil); err == nil {
			t.Fatal("无 source_system 应报错")
		}
		if _, _, err := DeriveCaptureKeys("", "", "run_sys", map[string]any{"note": "x"}, nil); err == nil {
			t.Fatal("无业务键且无行号应报错")
		}
	})
}

// TestBackoffForRetry 验证 outbox 指数退避与死信判定（18 §6.2）。
func TestBackoffForRetry(t *testing.T) {
	cases := []struct {
		retryCount int
		expected   time.Duration
	}{
		{0, 1 * time.Second},
		{1, 2 * time.Second},
		{3, 8 * time.Second},
		{20, 5 * time.Minute},
	}
	for _, tc := range cases {
		if actual := BackoffForRetry(tc.retryCount); actual != tc.expected {
			t.Errorf("retry=%d 期望 %s，实际 %s", tc.retryCount, tc.expected, actual)
		}
	}

	if !ShouldDeadLetter(10, 10) || ShouldDeadLetter(9, 10) {
		t.Error("死信判定不正确")
	}
	// maxRetries 缺省回退为 10：retry=1 不入死信，retry=10 入死信。
	if ShouldDeadLetter(1, 0) || !ShouldDeadLetter(10, 0) {
		t.Error("maxRetries 缺省回退为 10 的判定不正确")
	}
}

// TestValidateRunStart 验证 run.start 载荷自检（14 §4.2 / §七 用例 1）。
func TestValidateRunStart(t *testing.T) {
	valid := RunStartMessage{
		Command:              "run.start",
		MessageID:            "11111111-1111-1111-1111-111111111111",
		RunID:                88,
		TenantID:             1,
		AgentID:              3,
		WorkflowCode:         "resident_archive_capture_playwright",
		WorkflowVersion:      "1.2",
		AgentExecutionConfig: AgentExecutionConfig{ProcessCount: 3, TaskTimeoutSeconds: 300, MaxRetries: 3},
		IssuedAt:             time.Now(),
	}
	if err := valid.ValidateRunStart(); err != nil {
		t.Fatalf("合法载荷应通过: %v", err)
	}

	invalid := map[string]RunStartMessage{
		"command 错误":    func() RunStartMessage { m := valid; m.Command = "run.stop"; return m }(),
		"缺少 message_id": func() RunStartMessage { m := valid; m.MessageID = ""; return m }(),
		"run_id 非法":     func() RunStartMessage { m := valid; m.RunID = 0; return m }(),
		"进程数为 0":        func() RunStartMessage { m := valid; m.AgentExecutionConfig.ProcessCount = 0; return m }(),
		"超时过短":          func() RunStartMessage { m := valid; m.AgentExecutionConfig.TaskTimeoutSeconds = 5; return m }(),
	}
	for name, message := range invalid {
		t.Run(name, func(t *testing.T) {
			if err := message.ValidateRunStart(); err == nil {
				t.Fatal("非法载荷应被拒绝")
			}
		})
	}

	if RoutingKey("agent-a") != "agent.agent-a" {
		t.Errorf("路由键不正确: %s", RoutingKey("agent-a"))
	}
}
