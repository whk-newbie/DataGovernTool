#!/usr/bin/env bash
# ============================================================================
# degradation-drill.sh —— 依赖故障降级演练（24 §七 降级矩阵、§十 验收用例 6/7）
#
# 用法：
#   BASE_URL=http://127.0.0.1:8080 scripts/degradation-drill.sh
#
# 前置：后端在跑（容器栈 `make docker-up` 或本地二进制 + dev 依赖）；docker 可用。
# 环境变量：
#   BASE_URL       后端地址（默认 http://127.0.0.1:8080）
#   PG_CONTAINER / REDIS_CONTAINER / MONGO_CONTAINER  容器名（默认自动探测 dev/prod 栈）
#   DB_USER/DB_NAME、ADMIN_USER/ADMIN_PASSWORD  用于登录态与业务读接口探测
#   DRILL_LOG      结果日志文件（默认 <repo>/.cache/drills/degradation-<ts>.log）
#   SKIP_PG=1      跳过 PG 停机（PG 停机影响面最大，按需跳）
#
# 断言口径（每格：行为 / 降级路径 / 恢复 / 告警）：
#   Redis 故障：/readyz 503(redis) 但 /healthz 200；登录仍可用（会话回退 DB 校验）；
#               SSE ticket 仍可签发（Redis 不可用时降级为签名票据，24 §6.1）；
#   Mongo 故障：/readyz 503(mongo) 但热层日志检索仍可用（Redis 热层优先）；
#    PG  故障：/readyz 503(postgres) 且业务读接口 5xx（fail-closed，不得返回空数据）；
#  恢复：依赖起回后 /readyz 200、业务接口 200（无重启要求）。
# ============================================================================
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BASE_URL="${BASE_URL:-http://127.0.0.1:8080}"
DB_USER="${DB_USER:-app}"
DB_NAME="${DB_NAME:-rpa_governance}"
ADMIN_USER="${ADMIN_USER:-admin}"
ADMIN_PASSWORD="${ADMIN_PASSWORD:-Admin@12345}"
DRILL_LOG="${DRILL_LOG:-${REPO_ROOT}/.cache/drills/degradation-$(date -u +%Y%m%dT%H%M%SZ).log}"

mkdir -p "$(dirname "${DRILL_LOG}")"
: > "${DRILL_LOG}"

PASS=0
FAIL=0
declare -a RESULTS=()

log() { echo "$*" | tee -a "${DRILL_LOG}"; }

# record <结论> <描述> <期望> <实际>
record() {
  local verdict="$1" desc="$2" want="$3" got="$4"
  if [[ "${verdict}" == "PASS" ]]; then PASS=$((PASS + 1)); else FAIL=$((FAIL + 1)); fi
  RESULTS+=("$(printf '%-4s %-46s 期望=%-22s 实际=%s' "${verdict}" "${desc}" "${want}" "${got}")")
  log "$(printf '%s %-46s 期望=%-22s 实际=%s' "${verdict}" "${desc}" "${want}" "${got}")"
}

detect_container() { # detect_container <正则>
  docker ps --format '{{.Names}}' | grep -E "$1" | head -n 1
}
# 容器探测优先 dev 栈固定名（与本地后端所连依赖一致），其次按关键字匹配
detect_prefer() { # detect_prefer <精确名> <模糊正则>
  local exact
  exact="$(docker ps --format '{{.Names}}' | grep -E "^$1$" | head -n 1)"
  [[ -n "${exact}" ]] && { echo "${exact}"; return; }
  detect_container "$2"
}
PG_CONTAINER="${PG_CONTAINER:-$(detect_prefer 'rpa-pg' 'postgres')}"
REDIS_CONTAINER="${REDIS_CONTAINER:-$(detect_prefer 'rpa-redis' 'redis')}"
MONGO_CONTAINER="${MONGO_CONTAINER:-$(detect_prefer 'rpa-mongo' 'mongo')}"

# http_status <path> [method] [token] [body] → 仅输出状态码
http_status() {
  local path="$1" method="${2:-GET}" token="${3:-}" body="${4:-}"
  local args=(-s -o /tmp/drill-body -w '%{http_code}' -X "${method}" "${BASE_URL}${path}")
  [[ -n "${token}" ]] && args+=(-H "Authorization: Bearer ${token}")
  [[ -n "${body}" ]] && args+=(-H 'Content-Type: application/json' -d "${body}")
  curl "${args[@]}"
}

# readyz_status <依赖名> → up/down:<原因>
#
# 200 时依赖明细在 data.dependencies，503 时在顶层 details（handler/health.go），两种形态都要认。
readyz_status() {
  curl -s "${BASE_URL}/readyz" | python3 -c "
import json,sys
try:
    body=json.load(sys.stdin)
except Exception:
    print('unknown'); raise SystemExit
deps=body.get('details') or body.get('data',{}).get('dependencies') or {}
print(deps.get('$1','unknown'))"
}

# wait_ready <依赖名> <期望状态> <超时秒>
wait_ready() {
  local dep="$1" want="$2" timeout="${3:-30}" waited=0
  while (( waited < timeout )); do
    if [[ "$(readyz_status "${dep}")" == "${want}" ]]; then return 0; fi
    sleep 1; waited=$((waited + 1))
  done
  return 1
}

login_token() {
  curl -s -X POST "${BASE_URL}/api/v1/auth/login" -H 'Content-Type: application/json' \
    -d "{\"username\":\"${ADMIN_USER}\",\"password\":\"${ADMIN_PASSWORD}\"}" |
    python3 -c "
import json,sys
try:
    print(json.load(sys.stdin)['data']['tokens']['access_token'])
except Exception:
    print('')"
}

baseline_probe() { # 记录基线：登录 + 业务读 + 热层日志检索
  TOKEN="$(login_token)"
  if [[ -n "${TOKEN}" ]]; then
    record PASS "基线：管理员登录" "access_token" "已获取(${#TOKEN} 字符)"
  else
    record FAIL "基线：管理员登录" "access_token" "未获取（后置断言将不可靠）"
  fi
  local code
  code="$(http_status '/api/v1/jobs?page_size=1' GET "${TOKEN}")"
  [[ "${code}" == "200" ]] && record PASS "基线：业务读接口 /jobs" "200" "${code}" \
                           || record FAIL "基线：业务读接口 /jobs" "200" "${code}"
}

log "================ 依赖故障降级演练（24 §七） ================"
log "后端地址 : ${BASE_URL}"
log "容器      : PG=${PG_CONTAINER:-未探测到} Redis=${REDIS_CONTAINER:-未探测到} Mongo=${MONGO_CONTAINER:-未探测到}"
log "日志      : ${DRILL_LOG}"
log ""

# ---------- 0) 基线 ----------
log "---- 0) 基线 ----"
if [[ "$(http_status '/readyz')" == "200" ]]; then
  record PASS "基线：/readyz" "200" "200"
else
  record FAIL "基线：/readyz（依赖未就绪，演练结论无效）" "200" "$(http_status '/readyz')"
  log "✖ 基线不通过，终止演练"
  printf '%s\n' "${RESULTS[@]}"
  exit 1
fi
baseline_probe
log ""

# ---------- 1) Redis 故障 ----------
log "---- 1) Redis 故障：会话降级 + SSE 票据降级 ----"
if [[ -z "${REDIS_CONTAINER}" ]]; then
  log "· 未探测到 Redis 容器，跳过该格"
else
  docker stop "${REDIS_CONTAINER}" >/dev/null
  wait_ready redis "up" 5 && log "· 警告：Redis 停机后 /readyz 仍报 up"

  record "$([[ "$(http_status '/healthz')" == "200" ]] && echo PASS || echo FAIL)" \
    "Redis 故障：/healthz 存活探针" "200" "$(http_status '/healthz')"
  redis_state="$(readyz_status redis)"
  record "$([[ "${redis_state}" == down* ]] && echo PASS || echo FAIL)" \
    "Redis 故障：/readyz 标记 redis" "down*" "${redis_state:0:22}"
  # 既有会话：access token 无状态（15m），Redis 停机不影响业务读（实测 200）；
  # 新登录：会话白名单（refresh 可吊销）写不进去 → 503 fail-closed，不允许签发无法吊销的 refresh 令牌。
  rediscode="$(http_status '/api/v1/jobs?page_size=1' GET "${TOKEN}")"
  record "$([[ "${rediscode}" == "200" ]] && echo PASS || echo FAIL)" \
    "Redis 故障：既有会话业务读（无状态令牌）" "200" "${rediscode}"
  loginbody="$(curl -s -X POST "${BASE_URL}/api/v1/auth/login" -H 'Content-Type: application/json' \
    -d "{\"username\":\"${ADMIN_USER}\",\"password\":\"${ADMIN_PASSWORD}\"}")"
  logincode="$(curl -s -o /dev/null -w '%{http_code}' -X POST "${BASE_URL}/api/v1/auth/login" \
    -H 'Content-Type: application/json' -d "{\"username\":\"${ADMIN_USER}\",\"password\":\"${ADMIN_PASSWORD}\"}")"
  if [[ "${logincode}" == "503" && "${loginbody}" == *COMMON_UNAVAILABLE* ]]; then
    record PASS "Redis 故障：新登录 503 fail-closed（不可吊销令牌不签发）" "503" "${logincode}"
  else
    record FAIL "Redis 故障：新登录应 503 fail-closed" "503" "${logincode}"
  fi
  ticketcode="$(http_status '/api/v1/stream/ticket?channel=agent_status' GET "${TOKEN}")"
  record "$([[ "${ticketcode}" == "200" ]] && echo PASS || echo FAIL)" \
    "Redis 故障：SSE 票据签发（签名票据降级）" "200" "${ticketcode}"

  docker start "${REDIS_CONTAINER}" >/dev/null
  wait_ready redis "up" 30 && record PASS "Redis 恢复：/readyz 回 up（无需重启后端）" "up" "up" \
                            || record FAIL "Redis 恢复：/readyz 回 up" "up" "$(readyz_status redis)"
fi
log ""

# ---------- 2) Mongo 故障 ----------
log "---- 2) Mongo 故障：归档暂停 + 热层可用 ----"
if [[ -z "${MONGO_CONTAINER}" ]]; then
  log "· 未探测到 Mongo 容器，跳过该格"
else
  docker stop "${MONGO_CONTAINER}" >/dev/null
  sleep 3
  mongo_state="$(readyz_status mongo)"
  record "$([[ "${mongo_state}" == down* ]] && echo PASS || echo FAIL)" \
    "Mongo 故障：/readyz 标记 mongo" "down*" "${mongo_state:0:22}"
  # 日志检索需带 task_id/task_name/run_id 之一（tasklog handler 入参约束）。
  # 契约（11 §5/§七）：热层优先 + 冷层补齐；热层无该任务数据且冷层不可用时**不得静默返回空 200**
  # （合规检索不能把“查不到”伪装成“无日志”），应 5xx 显式失败；热层有数据时仍返回 200 且 source=hot。
  hotcode="$(http_status '/api/v1/task-logs?task_name=drill_probe_no_hot&page_size=1' GET "${TOKEN}")"
  record "$([[ "${hotcode}" =~ ^5 ]] && echo PASS || echo FAIL)" \
    "Mongo 故障：热层无数据时检索 5xx（不静默空 200）" "5xx" "${hotcode}"
  # PG 路径（审计检索）不受 Mongo 故障影响，验证故障域隔离。
  auditcode="$(http_status '/api/v1/audit/logs?page_size=1' GET "${TOKEN}")"
  record "$([[ "${auditcode}" == "200" ]] && echo PASS || echo FAIL)" \
    "Mongo 故障：审计检索（PG 路径）不受影响" "200" "${auditcode}"

  docker start "${MONGO_CONTAINER}" >/dev/null
  wait_ready mongo "up" 40 && record PASS "Mongo 恢复：/readyz 回 up（归档自动续跑）" "up" "up" \
                           || record FAIL "Mongo 恢复：/readyz 回 up" "up" "$(readyz_status mongo)"
fi
log ""

# ---------- 3) PostgreSQL 故障 ----------
log "---- 3) PG 故障：fail-closed（不返回空数据） ----"
if [[ "${SKIP_PG:-0}" == "1" ]]; then
  log "· SKIP_PG=1，跳过该格"
elif [[ -z "${PG_CONTAINER}" ]]; then
  log "· 未探测到 PG 容器，跳过该格"
else
  docker stop "${PG_CONTAINER}" >/dev/null
  sleep 3
  pg_state="$(readyz_status postgres)"
  record "$([[ "${pg_state}" == down* ]] && echo PASS || echo FAIL)" \
    "PG 故障：/readyz 标记 postgres" "down*" "${pg_state:0:22}"
  record "$([[ "$(http_status '/healthz')" == "200" ]] && echo PASS || echo FAIL)" \
    "PG 故障：/healthz 仍存活（worker 不得退出）" "200" "$(http_status '/healthz')"
  pgcode="$(http_status '/api/v1/jobs?page_size=1' GET "${TOKEN}")"
  record "$([[ "${pgcode}" =~ ^5 ]] && echo PASS || echo FAIL)" \
    "PG 故障：业务接口 5xx（拒绝而非空数据）" "5xx" "${pgcode}"

  docker start "${PG_CONTAINER}" >/dev/null
  wait_ready postgres "up" 60 && record PASS "PG 恢复：/readyz 回 up" "up" "up" \
                              || record FAIL "PG 恢复：/readyz 回 up" "up" "$(readyz_status postgres)"
  sleep 2
  recovercode="$(http_status '/api/v1/jobs?page_size=1' GET "$(login_token)")"
  record "$([[ "${recovercode}" == "200" ]] && echo PASS || echo FAIL)" \
    "PG 恢复：业务接口恢复 200" "200" "${recovercode}"
fi
log ""

# ---------- 汇总 ----------
log "================ 演练汇总 ================"
for line in "${RESULTS[@]}"; do log "${line}"; done
log "------------------------------------------"
log "通过 ${PASS} 项，失败 ${FAIL} 项；日志：${DRILL_LOG}"

[[ "${FAIL}" -eq 0 ]] || exit 1
echo "✔ 降级矩阵演练全部通过"
