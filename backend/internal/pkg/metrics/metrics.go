// Package metrics 提供 Prometheus 指标注册与 HTTP 采集出口。
//
// 指标清单与 SLO 见《24-backend-engineering-ops.md》§五；
// M0 先落地 HTTP 基础指标，业务指标（队列/领取/日志归档等）随后续里程碑补齐。
package metrics

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics 持有全局指标集合。
type Metrics struct {
	registry     *prometheus.Registry
	httpRequests *prometheus.CounterVec
	httpDuration *prometheus.HistogramVec
	httpInFlight prometheus.Gauge

	// 业务指标（24 §五：关键路径必须有可观测量）。
	qcRuns         *prometheus.CounterVec
	qcIssues       *prometheus.CounterVec
	taskDispatch   *prometheus.CounterVec
	agentHeartbeat *prometheus.CounterVec
	logArchived    prometheus.Counter
	sseConnections prometheus.Gauge
	sseEvents      *prometheus.CounterVec
	alerts         *prometheus.CounterVec

	// 24 §五 补齐项：领取时延与结果、run 结果、后台作业时延与重试。
	taskClaimDuration *prometheus.HistogramVec
	taskClaimTotal    *prometheus.CounterVec
	runTotal          *prometheus.CounterVec
	jobDuration       *prometheus.HistogramVec
	jobRetries        *prometheus.CounterVec

	// 24 §五 剩余项：租约回收延迟、队列积压（按批次/龄）、尝试耗尽、审计写入延迟。
	leaseRecoveryLag *prometheus.HistogramVec
	taskPending      *prometheus.GaugeVec
	taskPendingAge   *prometheus.GaugeVec
	leaseExhausted   prometheus.Counter
	auditWriteLag    *prometheus.HistogramVec
}

// New 创建并注册指标集合。
func New() *Metrics {
	registry := prometheus.NewRegistry()

	m := &Metrics{
		registry: registry,
		httpRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "rpa",
			Subsystem: "http",
			Name:      "requests_total",
			Help:      "HTTP 请求总数（按方法/路径/状态统计）",
		}, []string{"method", "path", "status"}),
		httpDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: "rpa",
			Subsystem: "http",
			Name:      "request_duration_seconds",
			Help:      "HTTP 请求耗时（秒）",
			Buckets:   []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5},
		}, []string{"method", "path"}),
		qcRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rpa_qc_runs_total",
			Help: "质控运行次数（按状态）",
		}, []string{"status"}),
		qcIssues: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rpa_qc_issues_total",
			Help: "质控命中问题数（按严重度）",
		}, []string{"severity"}),
		taskDispatch: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rpa_task_dispatch_total",
			Help: "任务下发次数（按是否命中幂等键）",
		}, []string{"reused"}),
		agentHeartbeat: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rpa_agent_heartbeat_total",
			Help: "Agent 心跳上报次数（按状态）",
		}, []string{"status"}),
		logArchived: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rpa_task_log_archived_total",
			Help: "归档到冷层的运行日志条数",
		}),
		sseConnections: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "rpa_sse_connections_active",
			Help: "当前活跃 SSE 连接数",
		}),
		sseEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rpa_sse_events_total",
			Help: "SSE 推送事件数（按频道）",
		}, []string{"channel"}),
		alerts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rpa_alerts_total",
			Help: "Agent 监控告警数（按类型）",
		}, []string{"type"}),
		taskClaimDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "rpa_task_claim_duration_seconds",
			Help:    "任务领取耗时（秒；SLO p95 < 10ms，24 §五）",
			Buckets: []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5},
		}, []string{"outcome"}),
		taskClaimTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rpa_task_claim_total",
			Help: "任务领取次数（按结果：claimed/empty/error）",
		}, []string{"outcome"}),
		runTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rpa_run_total",
			Help: "任务运行终态次数（按状态：completed/failed/cancelled）",
		}, []string{"status"}),
		jobDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "rpa_background_job_duration_seconds",
			Help:    "后台作业执行耗时（秒）",
			Buckets: []float64{0.05, 0.1, 0.5, 1, 5, 15, 60, 300, 900},
		}, []string{"job_type", "result"}),
		jobRetries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rpa_background_job_retries_total",
			Help: "后台作业重试与终态失败次数（按类型/状态）",
		}, []string{"job_type", "status"}),
		leaseRecoveryLag: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "rpa_task_lease_recovery_lag_seconds",
			Help:    "租约过期到被回收的延迟（秒；SLO < 1min，24 §五）",
			Buckets: []float64{1, 5, 15, 30, 60, 120, 300, 600, 1800},
		}, []string{"outcome"}),
		taskPending: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "rpa_task_pending_by_batch",
			Help: "待领取任务数（按采集批次；仅采样有积压的批次，控制标签基数）",
		}, []string{"capture_batch_id"}),
		taskPendingAge: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "rpa_task_pending_age_seconds",
			Help: "最老待领取任务的等待时长（秒；capture_batch_id=all 为全局最大值，SLO < 5min）",
		}, []string{"capture_batch_id"}),
		leaseExhausted: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "rpa_task_lease_exhausted_total",
			Help: "因尝试次数耗尽被置为失败的任务数（24 §五 队列告警）",
		}),
		auditWriteLag: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "rpa_audit_write_lag_seconds",
			Help:    "审计入队到落库的延迟（秒；24 §五 合规可观测）",
			Buckets: []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 30},
		}, []string{"action"}),
		httpInFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "rpa",
			Subsystem: "http",
			Name:      "in_flight_requests",
			Help:      "当前处理中的 HTTP 请求数",
		}),
	}

	registry.MustRegister(m.httpRequests, m.httpDuration, m.httpInFlight)
	// 业务指标（24 §五）：关键路径可观测。
	registry.MustRegister(m.qcRuns, m.qcIssues, m.taskDispatch, m.agentHeartbeat,
		m.logArchived, m.sseConnections, m.sseEvents, m.alerts)
	registry.MustRegister(m.taskClaimDuration, m.taskClaimTotal, m.runTotal, m.jobDuration, m.jobRetries)
	registry.MustRegister(m.leaseRecoveryLag, m.taskPending, m.taskPendingAge, m.leaseExhausted, m.auditWriteLag)
	// 预初始化"标签域封闭且已知"的向量指标：Prometheus 的 *Vec 在没有子指标时**不输出任何序列**，
	// 会让 Grafana 面板显示 "No data"、让基于计数的告警在首次事件前无数据（实测：8 个业务指标
	// 中 11 个标签组合都查不到）。这里把已知标签显式置 0，保证出口稳定、告警有基线。
	m.preinitializeLabelDomains()

	registry.MustRegister(prometheus.NewGoCollector())
	registry.MustRegister(prometheus.NewProcessCollector(prometheus.ProcessCollectorOpts{}))
	return m
}

// Middleware 采集 HTTP 指标；path 使用路由模板（FullPath）以避免高基数。
func (m *Metrics) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		m.httpInFlight.Inc()
		start := time.Now()
		c.Next()
		m.httpInFlight.Dec()

		path := c.FullPath()
		if path == "" {
			path = "unmatched"
		}
		m.httpRequests.WithLabelValues(c.Request.Method, path, strconv.Itoa(c.Writer.Status())).Inc()
		m.httpDuration.WithLabelValues(c.Request.Method, path).Observe(time.Since(start).Seconds())
	}
}

// Handler 返回 Prometheus 采集端点处理器。
func (m *Metrics) Handler() gin.HandlerFunc {
	return gin.WrapH(promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{}))
}

// RecordQcRun 记录一次质控运行结果（status: completed/failed）。
func (m *Metrics) RecordQcRun(status string) {
	if m == nil || m.qcRuns == nil {
		return
	}
	m.qcRuns.WithLabelValues(status).Inc()
}

// RecordQcIssues 记录命中问题数（按严重度）。
func (m *Metrics) RecordQcIssues(severity string, count int) {
	if m == nil || m.qcIssues == nil || count <= 0 || severity == "" {
		return
	}
	m.qcIssues.WithLabelValues(severity).Add(float64(count))
}

// RecordDispatch 记录一次任务下发（reused 表示命中幂等键）。
func (m *Metrics) RecordDispatch(reused bool) {
	if m == nil || m.taskDispatch == nil {
		return
	}
	label := "false"
	if reused {
		label = "true"
	}
	m.taskDispatch.WithLabelValues(label).Inc()
}

// RecordAgentHeartbeat 记录 Agent 心跳（按状态）。
func (m *Metrics) RecordAgentHeartbeat(status string) {
	if m == nil || m.agentHeartbeat == nil || status == "" {
		return
	}
	m.agentHeartbeat.WithLabelValues(status).Inc()
}

// AddArchivedLogs 累加归档日志条数。
func (m *Metrics) AddArchivedLogs(count int) {
	if m == nil || m.logArchived == nil || count <= 0 {
		return
	}
	m.logArchived.Add(float64(count))
}

// IncSSEConnection / DecSSEConnection 维护活跃 SSE 连接数。
func (m *Metrics) IncSSEConnection() {
	if m != nil && m.sseConnections != nil {
		m.sseConnections.Inc()
	}
}

// DecSSEConnection 减少活跃 SSE 连接数。
func (m *Metrics) DecSSEConnection() {
	if m != nil && m.sseConnections != nil {
		m.sseConnections.Dec()
	}
}

// RecordSSEEvent 记录推送事件数。
func (m *Metrics) RecordSSEEvent(channel string) {
	if m == nil || m.sseEvents == nil || channel == "" {
		return
	}
	m.sseEvents.WithLabelValues(channel).Inc()
}

// RecordAlert 记录一条监控告警（按类型）。
func (m *Metrics) RecordAlert(alertType string) {
	if m == nil || m.alerts == nil || alertType == "" {
		return
	}
	m.alerts.WithLabelValues(alertType).Inc()
}

// RecordTaskClaim 记录一次任务领取（outcome: claimed/empty/error）与耗时。
//
// 对应 24 §五 的"领取 p95<10ms" SLO：直方图按结果分桶，空队列同样计入（
// 空轮询延迟劣化是 Agent 侧最常见的性能问题）。
func (m *Metrics) RecordTaskClaim(outcome string, duration time.Duration) {
	if m == nil || outcome == "" {
		return
	}
	if m.taskClaimTotal != nil {
		m.taskClaimTotal.WithLabelValues(outcome).Inc()
	}
	if m.taskClaimDuration != nil {
		m.taskClaimDuration.WithLabelValues(outcome).Observe(duration.Seconds())
	}
}

// RecordRunResult 记录 run 终态（completed/failed/cancelled）。
func (m *Metrics) RecordRunResult(status string) {
	if m == nil || m.runTotal == nil || status == "" {
		return
	}
	m.runTotal.WithLabelValues(status).Inc()
}

// RecordBackgroundJob 记录后台作业执行结果与耗时（result: succeeded/failed/retry_wait）。
func (m *Metrics) RecordBackgroundJob(jobType, result string, duration time.Duration) {
	if m == nil || jobType == "" || result == "" {
		return
	}
	if m.jobDuration != nil {
		m.jobDuration.WithLabelValues(jobType, result).Observe(duration.Seconds())
	}
	if m.jobRetries != nil && result != "succeeded" {
		m.jobRetries.WithLabelValues(jobType, result).Inc()
	}
}

// preinitializeLabelDomains 预初始化已知标签组合（值 0）。
//
// 原则：只预初始化**标签取值封闭**（枚举/已知频道）的指标；标签是自由文本的
// （如 path、channel 之外的业务码）不做预初始化，避免制造无意义序列。
func (m *Metrics) preinitializeLabelDomains() {
	// run 终态（18 §三）。
	for _, status := range []string{"completed", "failed", "cancelled"} {
		m.runTotal.WithLabelValues(status)
	}
	// 任务领取结果（24 §五 SLO）。
	for _, outcome := range []string{"claimed", "empty", "error"} {
		m.taskClaimTotal.WithLabelValues(outcome)
	}
	// 下发幂等命中与否。
	m.taskDispatch.WithLabelValues("true")
	m.taskDispatch.WithLabelValues("false")
	// 质控运行终态。
	for _, status := range []string{"completed", "failed"} {
		m.qcRuns.WithLabelValues(status)
	}
	// Agent 心跳状态（14 §4.6）。
	for _, status := range []string{"idle", "running", "offline", "draining"} {
		m.agentHeartbeat.WithLabelValues(status)
	}
	// SSE 频道（24 §6.1；与 service 层常量保持一致）。
	for _, channel := range []string{
		"task_logs", "agent_status", "qc_run_progress", "pkg_import_progress", "batch_progress",
	} {
		m.sseEvents.WithLabelValues(channel)
	}
}

// QueueSample 是一次队列积压采样结果（供执行器写入指标，亦便于单测断言）。
type QueueSample struct {
	// MaxPendingAgeSeconds 是全局最老待领取任务的等待时长。
	MaxPendingAgeSeconds float64
	// TotalPending 是待领取任务总数。
	TotalPending int
	// Batches 是"有积压"的批次（已按待领取数倒序，最多 limit 个，控制标签基数）。
	Batches []PendingBatch
	// Truncated 表示还有更多积压批次未纳入标签（仅总量可见）。
	Truncated bool
}

// PendingBatch 是单批次积压。
type PendingBatch struct {
	CaptureBatchID int64
	Pending        int
	MaxAgeSeconds  float64
}

// RecordLeaseRecovery 记录租约回收延迟（outcome: requeued/exhausted）与耗尽计数。
func (m *Metrics) RecordLeaseRecovery(outcome string, lag time.Duration, exhausted int) {
	if m == nil {
		return
	}
	if m.leaseRecoveryLag != nil && outcome != "" && lag > 0 {
		m.leaseRecoveryLag.WithLabelValues(outcome).Observe(lag.Seconds())
	}
	if m.leaseExhausted != nil && exhausted > 0 {
		m.leaseExhausted.Add(float64(exhausted))
	}
}

// RecordQueueSample 写入队列积压与等待时长（先重置，避免已排空批次留下陈旧标签）。
func (m *Metrics) RecordQueueSample(sample QueueSample) {
	if m == nil || m.taskPending == nil || m.taskPendingAge == nil {
		return
	}
	m.taskPending.Reset()
	m.taskPendingAge.Reset()
	for _, batch := range sample.Batches {
		label := strconv.FormatInt(batch.CaptureBatchID, 10)
		m.taskPending.WithLabelValues(label).Set(float64(batch.Pending))
		m.taskPendingAge.WithLabelValues(label).Set(batch.MaxAgeSeconds)
	}
	// 全局视图（标签 all）：即使没有积压也置 0，保证告警有基线。
	m.taskPending.WithLabelValues("all").Set(float64(sample.TotalPending))
	m.taskPendingAge.WithLabelValues("all").Set(sample.MaxPendingAgeSeconds)
}

// RecordAuditWrite 记录审计写入延迟（入队 → 落库）。
func (m *Metrics) RecordAuditWrite(action string, lag time.Duration) {
	if m == nil || m.auditWriteLag == nil || action == "" || lag < 0 {
		return
	}
	m.auditWriteLag.WithLabelValues(action).Observe(lag.Seconds())
}
