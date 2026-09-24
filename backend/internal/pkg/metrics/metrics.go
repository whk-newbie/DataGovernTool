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
