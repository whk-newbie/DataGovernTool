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

**未实现（待后续里程碑；规则暂不引用，避免"永不适用的告警"）**：

| 声明 | 说明与落地建议 |
| --- | --- |
| `task_lease_recovery_lag` | 需周期任务在回收租约时上报"回收延迟"；可复用 `ConvergenceExecutor` 的 `recover_leases` 结果 |
| `task_pending_by_batch` / `task_pending_age` | 需周期采样队列积压（按批次）；建议纳入同一周期任务（注意标签基数） |
| `task_lease_exhausted_total` | 任务 `attempt` 耗尽时的计数；在 claim/收敛路径可加 |
| `run_cancel_total` | 取消 run 的计数；`POST /runs/{id}/cancel` 路径可加 |
| `audit_write_lag` | 审计异步队列延迟；需在审计服务暴露队列深度/写入延迟 |

## 与告警通道的关系

`alertmanager.yml` 默认接收器指向占位 webhook；生产接入：

```bash
export ALERTMANAGER_CRITICAL_WEBHOOK='https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=...'
export ALERTMANAGER_WARNING_WEBHOOK='https://oapi.dingtalk.com/robot/send?access_token=...'
export ALERTMANAGER_EMAIL_TO='ops@example.com' ALERTMANAGER_SMARTHOST='smtp.example.com:587'
```

站内通知（09 号 AlertService 写告警表 → 前端工作台）与 Prometheus 告警是两条并行通道：
前者面向业务用户（Agent 离线、资源阈值），后者面向运维（可用性/SLO）。
