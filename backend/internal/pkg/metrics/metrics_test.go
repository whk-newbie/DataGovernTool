package metrics

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// gather 采集指定指标的全部样本（测试辅助）。
func gather(t *testing.T, registry *prometheus.Registry, name string) []*dto.Metric {
	t.Helper()
	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("采集指标失败: %v", err)
	}
	for _, family := range families {
		if family.GetName() == name {
			return family.GetMetric()
		}
	}
	return nil
}

// TestPreinitializedMetricsAreVisible 覆盖"启动即可见"：封闭标签域的向量指标在无事件时也应输出序列。
//
// 背景（实测缺陷）：Prometheus 的 *Vec 无子指标时不输出任何序列，Grafana 面板显示 No data、
// 计数类告警在首次事件前无数据；故对标签域封闭的指标显式预初始化。
func TestPreinitializedMetricsAreVisible(t *testing.T) {
	m := New()
	cases := map[string]int{
		"rpa_run_total":             3, // completed/failed/cancelled
		"rpa_task_claim_total":      3, // claimed/empty/error
		"rpa_task_dispatch_total":   2, // true/false
		"rpa_qc_runs_total":         2, // completed/failed
		"rpa_agent_heartbeat_total": 4, // idle/running/offline/draining
		"rpa_sse_events_total":      5, // 五个频道
	}
	for name, want := range cases {
		got := len(gather(t, m.registry, name))
		if got != want {
			t.Fatalf("%s 预初始化样本数应为 %d，实际 %d", name, want, got)
		}
	}
}

// TestRecordQueueSample 覆盖队列积压采样：先重置再写入，全局视图始终存在。
func TestRecordQueueSample(t *testing.T) {
	m := New()
	m.RecordQueueSample(QueueSample{
		TotalPending: 7, MaxPendingAgeSeconds: 123.5,
		Batches: []PendingBatch{
			{CaptureBatchID: 11, Pending: 5, MaxAgeSeconds: 123.5},
			{CaptureBatchID: 12, Pending: 2, MaxAgeSeconds: 30},
		},
	})
	if got := len(gather(t, m.registry, "rpa_task_pending_by_batch")); got != 3 { // 2 批次 + all
		t.Fatalf("积压样本数应为 3（含 all），实际 %d", got)
	}

	// 二次采样：只有 1 个批次积压 → 旧批次标签必须被清掉（避免陈旧积压被误读）。
	m.RecordQueueSample(QueueSample{
		TotalPending: 1, MaxPendingAgeSeconds: 5,
		Batches: []PendingBatch{{CaptureBatchID: 12, Pending: 1, MaxAgeSeconds: 5}},
	})
	if got := len(gather(t, m.registry, "rpa_task_pending_by_batch")); got != 2 {
		t.Fatalf("重置后样本数应为 2（1 批次 + all），实际 %d", got)
	}
}

// TestRecordLeaseRecoveryAndAuditWrite 覆盖租约回收/耗尽计数与审计延迟打点，且 nil 安全。
func TestRecordLeaseRecoveryAndAuditWrite(t *testing.T) {
	m := New()
	m.RecordLeaseRecovery("requeued", 90*time.Second, 2)
	m.RecordLeaseRecovery("exhausted", 120*time.Second, 3)
	if got := len(gather(t, m.registry, "rpa_task_lease_recovery_lag_seconds")); got != 2 {
		t.Fatalf("回收延迟应有两个 outcome 序列，实际 %d", got)
	}
	counter := gather(t, m.registry, "rpa_task_lease_exhausted_total")
	if len(counter) != 1 || counter[0].GetCounter().GetValue() != 5 {
		t.Fatalf("耗尽计数应为 5，实际 %+v", counter)
	}

	m.RecordAuditWrite("auth.login", 3*time.Millisecond)
	if got := len(gather(t, m.registry, "rpa_audit_write_lag_seconds")); got != 1 {
		t.Fatalf("审计延迟应有 1 个序列，实际 %d", got)
	}

	// nil 接收者与非正值输入不得 panic（装配缺失时业务路径仍要安全）。
	var nilMetrics *Metrics
	nilMetrics.RecordQueueSample(QueueSample{})
	nilMetrics.RecordLeaseRecovery("requeued", time.Second, 1)
	nilMetrics.RecordAuditWrite("x", time.Second)
	nilMetrics.RecordTaskClaim("claimed", time.Millisecond)
	nilMetrics.RecordRunResult("completed")
	nilMetrics.RecordBackgroundJob("t", "succeeded", time.Millisecond)
	m.RecordAuditWrite("", time.Second)
	m.RecordLeaseRecovery("", -time.Second, 0)
}
