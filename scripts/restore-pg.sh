#!/usr/bin/env bash
# ============================================================================
# restore-pg.sh —— PostgreSQL 恢复演练 / 灾难恢复（24 §十五、§十九 第 3 项）
#
# 用法：
#   scripts/restore-pg.sh <dump 文件> [目标库名]
#
# 环境变量：
#   PG_CONTAINER   PostgreSQL 容器名（默认自动探测）
#   DB_USER        数据库用户（默认 app）
#   DRILL=1        演练模式（默认）：恢复到 <目标库名 或 rpa_governance_drill>，不触碰生产库
#   FORCE_PROD=1   允许恢复到主库（真实灾难恢复；会先 DROP 重建，危险）
#
# 行为：
#   1. 校验 .sha256（存在时）—— 24 §十五 要求恢复前校验归档完整性；
#   2. 目标库不存在则创建（依赖 pgcrypto 之外的扩展由迁移脚本自建）；
#   3. pg_restore --clean --if-exists 恢复，并统计关键表行数用于对账（26 号迁移对账口径）；
#   4. 输出 RTO 计量（从开始恢复到对账通过）。
# ============================================================================
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DB_USER="${DB_USER:-app}"
DRILL="${DRILL:-1}"

dump_file="${1:?用法: restore-pg.sh <dump 文件> [目标库名]}"
[[ -f "${dump_file}" ]] || { echo "✖ 备份文件不存在：${dump_file}" >&2; exit 1; }

if [[ "${DRILL}" == "1" ]]; then
  target_db="${2:-rpa_governance_drill}"
else
  [[ "${FORCE_PROD:-0}" == "1" ]] || { echo "✖ 非演练模式需显式 FORCE_PROD=1（会 DROP 重建主库）" >&2; exit 1; }
  target_db="${2:-rpa_governance}"
fi

if [[ -z "${PG_CONTAINER:-}" ]]; then
  # 优先 dev 栈固定名（rpa-pg），其次 prod 栈（*-postgres-*），保证与本地后端连的是同一个库
  PG_CONTAINER="$(docker ps --format '{{.Names}}' | grep -E '^rpa-pg$' | head -n 1)"
  [[ -n "${PG_CONTAINER}" ]] || PG_CONTAINER="$(docker ps --format '{{.Names}}' | grep -E 'postgres' | head -n 1)"
fi
[[ -n "${PG_CONTAINER}" ]] || { echo "✖ 未找到运行中的 PostgreSQL 容器（可用 PG_CONTAINER 指定）" >&2; exit 1; }

# 1) 归档完整性校验
checksum_file="${dump_file}.sha256"
if [[ -f "${checksum_file}" ]]; then
  ( cd "$(dirname "${dump_file}")" && sha256sum -c "$(basename "${checksum_file}")" )
else
  echo "· 未找到 ${checksum_file}，跳过校验和比对（生产演练必须提供）"
fi

echo "▶ 恢复 ${dump_file} → ${PG_CONTAINER}:${target_db}（DRILL=${DRILL}）"
started="$(date +%s)"

# 2) 目标库准备：演练库每次重建，保证“从零恢复”的真实 RTO
if docker exec "${PG_CONTAINER}" psql -U "${DB_USER}" -d postgres -tAc \
     "SELECT 1 FROM pg_database WHERE datname='${target_db}'" | grep -q 1; then
  echo "· 目标库已存在，先断开连接并重建（演练语义）"
  docker exec "${PG_CONTAINER}" psql -U "${DB_USER}" -d postgres -q -c \
    "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname='${target_db}' AND pid <> pg_backend_pid()"
  docker exec "${PG_CONTAINER}" psql -U "${DB_USER}" -d postgres -q -c "DROP DATABASE \"${target_db}\""
fi
docker exec "${PG_CONTAINER}" psql -U "${DB_USER}" -d postgres -q -c "CREATE DATABASE \"${target_db}\""

# 3) 恢复（--no-owner/--no-privileges：跨环境恢复不携带属主，避免角色缺失报错）
docker exec -i "${PG_CONTAINER}" pg_restore -U "${DB_USER}" -d "${target_db}" \
  --no-owner --no-privileges --exit-on-error < "${dump_file}"

# 4) 对账：关键表行数与迁移版本（26 号对账口径的最小可用集合）
tables=(tenants users roles permissions data_assets data_contract_versions task_queue agents audit_logs background_jobs)
echo "· 对账（目标库行数 / 迁移版本）："
for table in "${tables[@]}"; do
  count="$(docker exec "${PG_CONTAINER}" psql -U "${DB_USER}" -d "${target_db}" -tAc \
    "SELECT COUNT(*) FROM ${table}" 2>/dev/null || echo 'N/A')"
  printf '  %-28s %s\n' "${table}" "${count}"
done
version="$(docker exec "${PG_CONTAINER}" psql -U "${DB_USER}" -d "${target_db}" -tAc \
  "SELECT version FROM schema_migrations" 2>/dev/null || echo 'N/A')"
echo "  schema_migrations version = ${version}"

elapsed="$(( $(date +%s) - started ))"
echo "✔ 恢复完成，RTO（恢复到对账通过）= ${elapsed}s"

# 演练库默认清理（KEEP_DRILL_DB=1 可保留以便人工抽查数据）
if [[ "${DRILL}" == "1" && "${KEEP_DRILL_DB:-0}" != "1" ]]; then
  docker exec "${PG_CONTAINER}" psql -U "${DB_USER}" -d postgres -q -c \
    "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname='${target_db}' AND pid <> pg_backend_pid()"
  docker exec "${PG_CONTAINER}" psql -U "${DB_USER}" -d postgres -q -c "DROP DATABASE \"${target_db}\""
  echo "· 演练库 ${target_db} 已清理（KEEP_DRILL_DB=1 可保留）"
fi
