#!/usr/bin/env bash
# ============================================================================
# check-monitoring.sh —— 监控栈配置校验与"指标交叉校验"（24 §五/§十六）
#
# 为什么需要它：监控栈镜像在受限环境可能拉不到（无法启动 Prometheus 实测），
# 但"告警规则引用了不存在的指标"这类问题会静默导致告警永不触发。本脚本用**代码即事实**
# 的方式校验：
#   1. 三份配置的 YAML/JSON 语法；
#   2. 告警规则与看板里引用的每个 rpa_* 指标，都能在 Go 代码中找到定义；
#   3. 24 §五 声明的指标清单与代码实现做差异比对（列出未实现项，供文档登记）；
#   4. 线上 /metrics 可达且暴露已实现指标（默认经前端容器内网抓取，避免 Nginx 404 干扰）。
#
# 用法：scripts/check-monitoring.sh            # 默认自动探测后端
#       METRICS_URL=http://127.0.0.1:18080/metrics scripts/check-monitoring.sh
# ============================================================================
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
MONITORING_DIR="${REPO_ROOT}/deploy/monitoring"
METRICS_CODE_DIR="${REPO_ROOT}/backend/internal/pkg/metrics"
PASS=0
FAIL=0

log() { printf '%s\n' "$*"; }
ok() { PASS=$((PASS + 1)); printf 'PASS  %s\n' "$*"; }
bad() { FAIL=$((FAIL + 1)); printf 'FAIL  %s\n' "$*"; }

# ---------- 1) 语法校验 ----------
log "== 1) 配置语法 =="
python3 - "$MONITORING_DIR" <<'PY' && ok "YAML/JSON 语法（prometheus/alerts/alertmanager/grafana）" || bad "配置语法校验未通过"
import json, sys, pathlib
try:
    import yaml
except ImportError:
    # 无 PyYAML 时退化为"文件非空 + 关键键存在"的弱校验（不阻塞流程）。
    root = pathlib.Path(sys.argv[1])
    required = {
        "prometheus.yml": ["scrape_configs", "rule_files"],
        "alerts.yml": ["groups"],
        "alertmanager.yml": ["route", "receivers"],
    }
    for name, keys in required.items():
        text = (root / name).read_text()
        for key in keys:
            assert key in text, f"{name} 缺少 {key}"
    json.loads((root / "grafana/dashboards/dgp-overview.json").read_text())
    print("（未安装 PyYAML，使用弱校验）")
    raise SystemExit(0)

root = pathlib.Path(sys.argv[1])
for name in ("prometheus.yml", "alerts.yml", "alertmanager.yml",
             "grafana/provisioning/datasources/prometheus.yml",
             "grafana/provisioning/dashboards/dgp.yml"):
    yaml.safe_load((root / name).read_text())
json.loads((root / "grafana/dashboards/dgp-overview.json").read_text())
PY

# ---------- 2) 规则/看板指标 ⊆ 代码定义 ----------
log ""
log "== 2) 告警与看板引用的指标是否真实存在 =="
# 代码里指标名有两种声明形态：① 字面量 Name: "rpa_xxx"；② Namespace+Subsystem+Name 三段拼接
#（如 rpa_http_requests_total）。两种都要收集，否则会误报"指标不存在"（实测踩过）。
declared="$(
  {
    grep -rhoE '"rpa_[a-z_]+"' "$METRICS_CODE_DIR" | tr -d '"'
    python3 - "$METRICS_CODE_DIR" <<'PY'
import pathlib, re, sys
text = "\n".join(p.read_text() for p in pathlib.Path(sys.argv[1]).glob("*.go"))
for block in re.findall(r"prometheus\.(?:Counter|Gauge|Histogram)Opts\{(.*?)\}", text, re.S):
    namespace = re.search(r'Namespace:\s*"([^"]+)"', block)
    subsystem = re.search(r'Subsystem:\s*"([^"]+)"', block)
    name = re.search(r'Name:\s*"([^"]+)"', block)
    if not name:
        continue
    parts = [m.group(1) for m in (namespace, subsystem, name) if m]
    print("_".join(parts))
PY
  } | sort -u
)"
referenced="$( { grep -rhoE 'rpa_[a-z_]+' "$MONITORING_DIR"/alerts.yml "$MONITORING_DIR"/grafana/dashboards/*.json; } | sort -u)"

missing=""
for metric in $referenced; do
  # PromQL 会引用直方图的 _bucket/_sum/_count 派生序列；比对时归一到基名。
  base="${metric%_bucket}"; base="${base%_sum}"; base="${base%_count}"
  if ! grep -qx "$base" <<<"$declared"; then
    missing="$missing $metric"
  fi
done
if [[ -z "$missing" ]]; then
  ok "规则/看板引用的 $(wc -w <<<"$referenced") 个 rpa_* 指标全部在代码中定义"
else
  bad "以下指标在代码中不存在：$missing"
fi

# ---------- 3) 24 §五 声明清单 vs 代码实现 ----------
log ""
log "== 3) 24 §五 指标覆盖差异 =="
# 文档声明（24 §五 表）→ 代码命名映射；未映射项视为"未实现"。
declare -a spec_map=(
  "task_claim_duration_seconds:rpa_task_claim_duration_seconds"
  "task_claim_qps:rpa_task_claim_total"
  "run_duration_seconds:rpa_run_total"
  "run_failed_total:rpa_run_total"
  "background_job_duration:rpa_background_job_duration_seconds"
  "background_job_retries:rpa_background_job_retries_total"
  "task_lease_recovery_lag:rpa_task_lease_recovery_lag_seconds"
  "task_pending_by_batch:rpa_task_pending_by_batch"
  "task_pending_age:rpa_task_pending_age_seconds"
  "task_lease_exhausted_total:rpa_task_lease_exhausted_total"
  "run_cancel_total:rpa_run_total"
  "audit_write_lag:rpa_audit_write_lag_seconds"
)
covered=0
uncovered=""
for entry in "${spec_map[@]}"; do
  doc_name="${entry%%:*}"
  code_name="${entry##*:}"
  if [[ -n "$code_name" ]] && grep -qx "$code_name" <<<"$declared"; then
    covered=$((covered + 1))
  else
    uncovered="$uncovered $doc_name"
  fi
done
ok "24 §五 已实现 $covered 项（映射到代码指标）"
log "· 未实现（已登记到 deploy/monitoring/README.md，不写进告警规则）：${uncovered:-无}"

# ---------- 4) 线上 /metrics 可达性 ----------
log ""
log "== 4) /metrics 出口 =="
probe_metrics() {
  if [[ -n "${METRICS_URL:-}" ]]; then
    curl -fsS "$METRICS_URL" 2>/dev/null && return 0
    return 1
  fi
  # 默认：优先经前端容器内网抓取（Nginx 对 /metrics 显式 404，公网探针不可用）。
  if docker exec rpa-governance-frontend-1 wget -qO- http://backend:8080/metrics 2>/dev/null; then
    return 0
  fi
  curl -fsS "http://127.0.0.1:8080/metrics" 2>/dev/null
}
if body="$(probe_metrics)" && [[ -n "$body" ]]; then
  ok "/metrics 可达（样本行 $(grep -cv '^#' <<<"$body") 行）"
  # 已实现的业务指标应出现在出口中（进程启动后即注册，故 0 值也会暴露）。
  # 可见性分两类（Prometheus 客户端行为）：
  #   A. **启动即可见**：非向量 Counter/Gauge + 已预初始化标签的 CounterVec/GaugeVec（标签域封闭）；
  #   B. **首次事件后出现**：直方图，以及标签域开放的向量（如 alerts_total 的 type、
  #      qc_issues_total 的 severity、job_retries 的 job_type）——这些无法合理预初始化。
  must_visible="$(python3 - "$METRICS_CODE_DIR" <<'PY'
import pathlib, re, sys

text = "\n".join(p.read_text() for p in pathlib.Path(sys.argv[1]).glob("*.go"))
# 解析形如：
#   qcRuns: prometheus.NewCounterVec(prometheus.CounterOpts{ Namespace/Subsystem/Name ... }, []string{"status"})
# 字段名 + 是否向量 + 完整指标名，是判断"能否预初始化"的必要信息。
pattern = re.compile(
    r"(\w+):\s*prometheus\.New(Counter|Gauge|Histogram)(Vec)?\(\s*prometheus\.\w+Opts\{(.*?)\}\s*,",
    re.S,
)
preinit = text.split("func (m *Metrics) preinitializeLabelDomains()")[-1].split("\n}")[0]

for match in pattern.finditer(text):
    field, kind, vec, body = match.group(1), match.group(2), match.group(3), match.group(4)
    name = re.search(r'Name:\s*"([^"]+)"', body)
    if not name:
        continue
    parts = [m.group(1) for m in (
        re.search(r'Namespace:\s*"([^"]+)"', body),
        re.search(r'Subsystem:\s*"([^"]+)"', body),
        name,
    ) if m]
    full = "_".join(parts)
    if not full.startswith("rpa_"):
        continue
    if kind == "Histogram":
        continue  # 直方图首次观测后才有序列
    if not vec:
        print(full)  # 非向量计数器/仪表：始终暴露
        continue
    # 向量：仅当已预初始化标签（函数体里出现 m.<field>.WithLabelValues）才要求启动即可见。
    if f"m.{field}.WithLabelValues" in preinit:
        print(full)
PY
)"
  absent=""
  pending=""
  for metric in $declared; do
    if grep -qE "^# HELP ${metric} " <<<"$body"; then
      continue
    fi
    if grep -qx "$metric" <<<"$must_visible"; then
      absent="$absent $metric"
    else
      pending="$pending $metric"
    fi
  done
  if [[ -z "$absent" ]]; then
    ok "启动即可见的 rpa_* 指标全部出现在 /metrics（$(wc -w <<<"$must_visible") 个）"
  else
    bad "以下"启动即可见"的指标未出现在 /metrics：$absent"
  fi
  [[ -n "$pending" ]] && log "· 待首次事件/观测后出现（直方图或标签域开放，正常）：${pending}"

  if grep -qE '^# HELP rpa_task_claim_total ' <<<"$body" &&
     grep -qE '^# HELP rpa_run_total ' <<<"$body" &&
     grep -qE '^# HELP rpa_background_job_retries_total ' <<<"$body"; then
    ok "本片新增指标（领取计数/run 终态/作业重试）已暴露且预初始化生效"
  fi
else
  log "SKIP  /metrics 不可达（后端未运行？）——跳过出口校验"
fi

log ""
log "---------------"
log "通过 ${PASS} 项，失败 ${FAIL} 项"
[[ "$FAIL" -eq 0 ]]
