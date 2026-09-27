#!/usr/bin/env bash
# ============================================================================
# pitr-drill.sh —— 时间点恢复（PITR）演练（24 §十五：每季度 1 次恢复演练、RTO 实测）
#
# 与 backup-pg.sh（逻辑全量）的分工：
#   - backup-pg.sh   ：pg_dump 逻辑备份，验证"能恢复到某个备份点"；
#   - pitr-drill.sh  ：**WAL 连续归档 + 基础备份 + 恢复到指定时间点**，验证 RPO ≤ 5min 能力。
#
# 为什么用独立容器：演练要开启 archive_mode（需重启实例）并做一次真实恢复启动，
# 直接对开发库操作会造成中断与残留；因此本脚本用同一镜像起一次性容器（含独立卷），
# 全程不触碰现有环境，演练结束自动清理。
#
# 演练步骤（每步都有断言，失败即退出非零）：
#   1. 起一次性 PG 实例（独立卷）→ 开启 archive_mode/archive_command；
#   2. 建表并写入 marker_before（记录时间 T1）→ 等 2s → 写入 marker_after（T2 > T1）；
#   3. pg_basebackup 基础备份（-Fp -Xs -R）→ pg_switch_wal 触发归档并校验归档目录有 WAL；
#   4. 停原实例 → 用基础备份 + WAL 归档启动恢复实例（recovery_target_time = T1+0.5s）→ 计时 RTO；
#   5. 断言：marker_before 在、marker_after **不在**、实例已 promote（pg_is_in_recovery()=false）。
#
# 用法：scripts/pitr-drill.sh          # 依赖本地已有 postgres:15-alpine 镜像
# ============================================================================
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
IMAGE="${PITR_IMAGE:-postgres:15-alpine}"
CONTAINER="${PITR_CONTAINER:-dgp-pitr-drill}"
RESTORE_CONTAINER="${PITR_RESTORE_CONTAINER:-dgp-pitr-restore}"
VOLUME="${PITR_VOLUME:-dgp-pitr-drill-data}"
PG_DATA=/var/lib/postgresql/data
BASE_DIR=/var/lib/postgresql/base
WAL_DIR=/var/lib/postgresql/wal-archive
PASS=0
FAIL=0

log() { printf '%s\n' "$*"; }
ok() { PASS=$((PASS + 1)); printf 'PASS  %s\n' "$*"; }
bad() { FAIL=$((FAIL + 1)); printf 'FAIL  %s\n' "$*"; }

cleanup() {
  docker rm -f "$RESTORE_CONTAINER" >/dev/null 2>&1 || true
  docker rm -f "$CONTAINER" >/dev/null 2>&1 || true
  docker volume rm "$VOLUME" >/dev/null 2>&1 || true
}
trap cleanup EXIT

wait_ready() { # wait_ready <容器> <超时秒>
  local target="$1" timeout="${2:-60}" waited=0
  while (( waited < timeout )); do
    if docker exec "$target" pg_isready -U postgres -q 2>/dev/null; then return 0; fi
    sleep 1; waited=$((waited + 1))
  done
  return 1
}

psql_drill() { docker exec -i "$CONTAINER" psql -U postgres -d postgres -tAc "$1" 2>/dev/null; }
psql_restore() { docker exec -i "$RESTORE_CONTAINER" psql -U postgres -d postgres -tAc "$1" 2>/dev/null; }

log "================ PITR 演练（24 §十五） ================"
docker image inspect "$IMAGE" >/dev/null 2>&1 || { log "SKIP  本地无 $IMAGE 镜像（无法拉取时请预置镜像）"; exit 2; }

cleanup
log "---- 1) 起一次性实例并开启 WAL 归档 ----"
docker volume create "$VOLUME" >/dev/null
docker run -d --name "$CONTAINER" -e POSTGRES_PASSWORD=drill -e POSTGRES_USER=postgres \
  -v "$VOLUME":/var/lib/postgresql "$IMAGE" >/dev/null
wait_ready "$CONTAINER" 60 && ok "演练实例就绪" || { bad "演练实例启动失败"; exit 1; }

# 归档目录必须**预先存在**且 postgres 可写：archive_command 只做 cp，不会自动建目录
#（实测：目录缺失时归档静默失败，`pg_switch_wal()` 也照样返回成功，演练必须显式校验）。
docker exec -u postgres "$CONTAINER" mkdir -p "$WAL_DIR"

docker exec -i "$CONTAINER" psql -U postgres -d postgres -q <<SQL
ALTER SYSTEM SET wal_level = 'replica';
ALTER SYSTEM SET archive_mode = on;
ALTER SYSTEM SET archive_command = 'test ! -f ${WAL_DIR}/%f && cp %p ${WAL_DIR}/%f';
SQL
docker restart "$CONTAINER" >/dev/null
wait_ready "$CONTAINER" 60 || { bad "开启归档后实例未就绪"; exit 1; }
archive_mode="$(psql_drill 'SHOW archive_mode')"
archive_cmd="$(psql_drill 'SHOW archive_command')"
[[ "$archive_mode" == "on" ]] && ok "archive_mode=on" || bad "archive_mode 应为 on，实际 $archive_mode"
grep -q "wal-archive" <<<"$archive_cmd" && ok "archive_command 指向演练归档目录" || bad "archive_command 未生效"

log ""
log "---- 2) 建表并写入恢复点之前的标记 ----"
docker exec -i "$CONTAINER" psql -U postgres -d postgres -q <<'SQL'
CREATE TABLE pitr_probe (id int primary key, note text, at timestamptz NOT NULL DEFAULT now());
SQL
psql_drill "INSERT INTO pitr_probe (id, note) VALUES (1, 'before')" >/dev/null
t1="$(psql_drill 'SELECT at FROM pitr_probe WHERE id = 1')"
log "· marker_before 时间：$t1"
[[ -n "$t1" ]] && ok "marker_before 写入成功" || bad "marker_before 写入失败"

log ""
log "---- 3) 基础备份（必须早于恢复点之后的写入） ----"
# 顺序至关重要：基础备份必须在"目标时间之后的那次写入"**之前**完成，
# 否则该写入会直接包含在备份里，恢复就无法区分"WAL 重放"与"备份自带"（实测踩过）。
docker exec "$CONTAINER" pg_basebackup -U postgres -D "$BASE_DIR" -Fp -Xs -R -P 2>&1 | tail -2
[[ "$(docker exec "$CONTAINER" test -f "$BASE_DIR/PG_VERSION" && echo yes)" == "yes" ]] \
  && ok "基础备份生成（$BASE_DIR）" || { bad "基础备份失败"; exit 1; }

log ""
log "---- 3b) 备份之后写入 marker_after，并归档其 WAL ----"
sleep 2
psql_drill "INSERT INTO pitr_probe (id, note) VALUES (2, 'after')" >/dev/null
t2="$(psql_drill 'SELECT at FROM pitr_probe WHERE id = 2')"
log "· marker_after  时间：$t2"
[[ -n "$t2" ]] && ok "marker_after 写入成功（仅存在于 WAL 中）" || bad "marker_after 写入失败"

psql_drill "SELECT pg_switch_wal()" >/dev/null
psql_drill "SELECT pg_switch_wal()" >/dev/null
sleep 2
archived="$(docker exec "$CONTAINER" sh -c "ls ${WAL_DIR} 2>/dev/null | wc -l" | tr -d ' ')"
if [[ "${archived:-0}" -gt 0 ]]; then
  ok "WAL 已归档（${archived} 个段）"
else
  bad "归档目录为空：archive_command 未成功执行"
fi

log "---- 4) 恢复到指定时间点（recovery_target_time = T1 + 0.5s）----"
# 注意：psql 输出已含时区（如 +00），这里必须一次性产出完整字符串；
# 早期版本在模板里又拼了一次 "+00"，导致 recovery_target_time 非法（实测）。
target_time="$(python3 - "$t1" <<'PY'
import datetime, sys
raw = sys.argv[1].strip().replace(' ', 'T')
dt = datetime.datetime.fromisoformat(raw.replace('+00', '+00:00'))
target = dt + datetime.timedelta(seconds=0.5)
print(target.strftime('%Y-%m-%d %H:%M:%S.%f+00'))
PY
)"
log "· 恢复目标时间：$target_time"

docker stop "$CONTAINER" >/dev/null
# 写入恢复参数（standby.signal 由 -R 生成；此处追加目标时间与恢复动作）。
docker run --rm -v "$VOLUME":/var/lib/postgresql "$IMAGE" sh -c "
  cat >> ${BASE_DIR}/postgresql.auto.conf <<CONF
restore_command = 'cp ${WAL_DIR}/%f %p'
recovery_target_time = '${target_time}'
recovery_target_inclusive = off
recovery_target_action = 'promote'
CONF
  touch ${BASE_DIR}/standby.signal
  chown -R postgres:postgres ${BASE_DIR}
  chmod 700 ${BASE_DIR}
" || { bad "写入恢复配置失败"; exit 1; }

started="$(date +%s)"
docker run -d --name "$RESTORE_CONTAINER" -e POSTGRES_PASSWORD=drill \
  -e PGDATA="$BASE_DIR" -v "$VOLUME":/var/lib/postgresql "$IMAGE" >/dev/null
rto=0
if wait_ready "$RESTORE_CONTAINER" 120; then
  rto="$(( $(date +%s) - started ))"
  ok "恢复实例可用（RTO=${rto}s）"
else
  bad "恢复实例未在 120s 内就绪"
  docker logs "$RESTORE_CONTAINER" 2>&1 | tail -5
  exit 1
fi

# 等恢复动作结束（promote）后再断言数据。
waited=0
while (( waited < 60 )); do
  in_recovery="$(psql_restore 'SELECT pg_is_in_recovery()')"
  [[ "$in_recovery" == "f" ]] && break
  sleep 1; waited=$((waited + 1))
done
[[ "${in_recovery:-t}" == "f" ]] && ok "已 promote（脱离恢复模式）" || bad "实例仍处于恢复模式"

log ""
log "---- 5) 时间点正确性断言 ----"
before="$(psql_restore "SELECT COUNT(*) FROM pitr_probe WHERE id = 1")"
after="$(psql_restore "SELECT COUNT(*) FROM pitr_probe WHERE id = 2")"
[[ "${before:-0}" == "1" ]] && ok "恢复点之前的写入存在（marker_before=1）" \
                           || bad "恢复点之前的写入丢失（before=${before:-空}）"
[[ "${after:-1}" == "0" ]] && ok "恢复点之后的写入被正确丢弃（marker_after=0）" \
                          || bad "恢复点之后的写入不应存在（after=${after:-空}）"

log ""
log "---------------"
log "通过 ${PASS} 项，失败 ${FAIL} 项；RTO=${rto}s"
[[ "$FAIL" -eq 0 ]]
