#!/usr/bin/env bash
# ============================================================================
# backup-pg.sh —— PostgreSQL 逻辑全量备份（24 §十五：全量 + WAL 归档；本脚本负责全量）
#
# 用法：
#   scripts/backup-pg.sh [输出目录]
#
# 环境变量：
#   PG_CONTAINER   PostgreSQL 容器名（默认自动探测 rpa-pg / *postgres*）
#   DB_USER        数据库用户（默认 app）
#   DB_NAME        数据库名（默认 rpa_governance）
#   BACKUP_DIR     备份目录（默认 <repo>/.cache/backups）
#   RETENTION_DAYS 本地保留天数（默认 14；生产以对象存储生命周期策略为准）
#
# 产物：<BACKUP_DIR>/<db>_<UTC 时间戳>.dump（pg_dump 自定义格式，支持并行恢复）
#      同名 .sha256 校验文件 —— 恢复前必须校验（24 §十五 演练要求）。
# 说明：逻辑备份对应 RPO≤5min 的“全量”部分；分钟级 RPO 由 WAL 连续归档承担（生产 S3）。
# ============================================================================
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DB_USER="${DB_USER:-app}"
DB_NAME="${DB_NAME:-rpa_governance}"
BACKUP_DIR="${BACKUP_DIR:-${REPO_ROOT}/.cache/backups}"
RETENTION_DAYS="${RETENTION_DAYS:-14}"

# 容器探测：dev 栈为 rpa-pg，prod 栈为 rpa-governance-postgres-1
if [[ -z "${PG_CONTAINER:-}" ]]; then
  # 优先 dev 栈固定名（rpa-pg），其次 prod 栈（*-postgres-*），保证与本地后端连的是同一个库
  PG_CONTAINER="$(docker ps --format '{{.Names}}' | grep -E '^rpa-pg$' | head -n 1)"
  [[ -n "${PG_CONTAINER}" ]] || PG_CONTAINER="$(docker ps --format '{{.Names}}' | grep -E 'postgres' | head -n 1)"
fi
[[ -n "${PG_CONTAINER}" ]] || { echo "✖ 未找到运行中的 PostgreSQL 容器（可用 PG_CONTAINER 指定）" >&2; exit 1; }

mkdir -p "${BACKUP_DIR}"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
dump_file="${BACKUP_DIR}/${DB_NAME}_${stamp}.dump"

echo "▶ 备份 ${PG_CONTAINER}:${DB_NAME} → ${dump_file}"
started="$(date +%s)"

# -Fc 自定义格式：支持 pg_restore 选择性/并行恢复；-Z6 平衡体积与耗时
docker exec "${PG_CONTAINER}" pg_dump -U "${DB_USER}" -d "${DB_NAME}" -Fc -Z6 > "${dump_file}"

size="$(stat -c '%s' "${dump_file}")"
[[ "${size}" -gt 0 ]] || { echo "✖ 备份文件为空，备份失败" >&2; rm -f "${dump_file}"; exit 1; }

# 校验和：恢复前比对，避免半截/损坏归档被当作有效备份
( cd "${BACKUP_DIR}" && sha256sum "$(basename "${dump_file}")" > "$(basename "${dump_file}").sha256" )

elapsed="$(( $(date +%s) - started ))"
echo "✔ 备份完成：$(basename "${dump_file}")（${size} 字节，耗时 ${elapsed}s）"

# 保留清理（仅本地副本；S3 版本化保留 90 天见 24 §十五）
if [[ "${RETENTION_DAYS}" -gt 0 ]]; then
  removed="$(find "${BACKUP_DIR}" -name "${DB_NAME}_*.dump*" -type f -mtime "+${RETENTION_DAYS}" -print -delete | wc -l)"
  [[ "${removed}" -gt 0 ]] && echo "· 清理超过 ${RETENTION_DAYS} 天的本地备份：${removed} 个文件"
fi

echo "· 校验：cd ${BACKUP_DIR} && sha256sum -c $(basename "${dump_file}").sha256"
