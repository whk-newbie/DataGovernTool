# 监控栈配置（Prometheus / Alertmanager / Grafana）

对应设计：`24-backend-engineering-ops.md` §五（指标与 SLO）、§十六（监控告警落地）。

## 文件

| 文件 | 作用 |
| --- | --- |
| `prometheus.yml` | 抓取配置：`dgp-backend`（内网 `backend:8080/metrics`）、预留 `dgp-agent`；加载 `alerts.yml`、指向 Alertmanager |
| `alerts.yml` | 告警规则：可用性 / 任务面 / 日志审计 / 平台作业 四组，分级 critical/warning |
| `alertmanager.yml` | 路由（critical 10s 首发 + 邮件；warning 汇总）、抑制规则（实例不可达时抑制派生告警）；地址与凭据走环境变量 |
| `grafana/provisioning/**` | Grafana 数据源与看板自动加载 |
| `grafana/dashboards/dgp-overview.json` | 平台总览看板（8 个面板：HTTP、领取 p95、下发/领取、run 终态、QC、作业耗时、Agent、SSE/归档） |

## 启动

```bash
make monitoring-config     # 配置校验 + 指标交叉校验（无需镜像）
make docker-up-monitoring  # 随容器栈启动 prometheus/alertmanager/grafana（需能拉取镜像）
```

入口（默认不映射公网，只在本机可用）：Prometheus `:9090`、Alertmanager `:9093`、Grafana `:3000`。

## 校验方式（`make monitoring-config`）

镜像受限时无法真启动 Prometheus，因此用**代码即事实**的方式校验配置正确性：

1. 三份配置的 YAML/JSON 语法；
2. 告警规则与看板引用的每个 `rpa_*` 指标都能在 `backend/internal/pkg/metrics` 中找到定义
   （含 `Namespace+Subsystem+Name` 拼接形态与直方图 `_bucket/_sum/_count` 归一化）；
3. 24 §五 声明清单与实现的覆盖差异（未实现项在下方登记，不写进规则）；
4. 线上 `/metrics` 可达，且**启动即可见**的指标（非向量计数器/仪表 + 已预初始化标签的向量）都有序列。

> 为什么强调"启动即可见"：Prometheus 客户端的 `*Vec` 在没有子指标时**不输出任何序列**，
> 会让 Grafana 面板显示 "No data"、让基于计数的告警在首次事件前无数据。因此对标签域封闭的指标
> （run 终态、领取结果、下发幂等、QC 终态、心跳状态、SSE 频道）在 `metrics.New()` 中显式预初始化为 0。

## 24 §五 指标覆盖情况

已实现（映射到代码指标）：

| 24 §五 声明 | 代码指标 |
| --- | --- |
| `task_claim_duration_seconds` `task_claim_qps` | `rpa_task_claim_duration_seconds`（直方图，按 outcome）/ `rpa_task_claim_total` |
| `run_duration_seconds` `run_failed_total` | `rpa_run_total{status}`（终态计数，含 failed） |
| `background_job_duration` `background_job_retries` | `rpa_background_job_duration_seconds` / `rpa_background_job_retries_total` |
| （已有）| `rpa_qc_runs_total`、`rpa_qc_issues_total`、`rpa_task_dispatch_total`、`rpa_agent_heartbeat_total`、`rpa_task_log_archived_total`、`rpa_sse_connections_active`、`rpa_sse_events_total`、`rpa_alerts_total` |

**24 §五 指标已全部实现（12/12）**——先前登记的 6 项缺口已补齐，规则同步启用：

| 24 §五 声明 | 代码指标 | 打点位置 |
| --- | --- | --- |
| `task_lease_recovery_lag` | `rpa_task_lease_recovery_lag_seconds{outcome}` | 收敛执行器 `RecoverExpiredLeases`（以"回收时最久过期租约"近似延迟） |
| `task_pending_by_batch` | `rpa_task_pending_by_batch{capture_batch_id}` | 周期任务 `sample_queue_metrics`（只采样有积压的批次，默认上限 50 个，另有 `all` 全局视图） |
| `task_pending_age` | `rpa_task_pending_age_seconds{capture_batch_id}` | 同上（`all` 为全局最老等待） |
| `task_lease_exhausted_total` | `rpa_task_lease_exhausted_total` | 租约回收中"尝试耗尽置失败"的计数 |
| `run_cancel_total` | `rpa_run_total{status="cancelled"}` | `CancelRun`（同一语义不重复建指标） |
| `audit_write_lag` | `rpa_audit_write_lag_seconds{action}` | 审计异步队列：入队 → 落库耗时 |

对应新增告警：`DgpTaskQueueBacklog`（积压龄 > 5min）、`DgpTaskLeaseExhausted`（critical）、
`DgpLeaseRecoveryLagHigh`（回收 p90 > 60s）、`DgpAuditWriteLagHigh`（审计 p95 > 1s）；
看板新增「队列积压与等待龄」「租约回收与审计延迟」两个面板。

> **标签基数控制**：按批次打标签只覆盖"有积压"的批次且默认上限 50 个，同时始终输出
> `capture_batch_id="all"`；超限时日志告警，避免大批量租户把 Prometheus 打爆。

## 与告警通道的关系

`alertmanager.yml` 默认接收器指向占位 webhook；生产接入：

```bash
export ALERTMANAGER_CRITICAL_WEBHOOK='https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=...'
export ALERTMANAGER_WARNING_WEBHOOK='https://oapi.dingtalk.com/robot/send?access_token=...'
export ALERTMANAGER_EMAIL_TO='ops@example.com' ALERTMANAGER_SMARTHOST='smtp.example.com:587'
```

站内通知（09 号 AlertService 写告警表 → 前端工作台）与 Prometheus 告警是两条并行通道：
前者面向业务用户（Agent 离线、资源阈值），后者面向运维（可用性/SLO）。
