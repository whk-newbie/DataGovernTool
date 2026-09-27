#!/usr/bin/env bash
# ============================================================================
# backup-pg-basebackup.sh —— PostgreSQL 基础备份（物理备份，PITR 的起点；24 §十五）
#
# 与 backup-pg.sh（pg_dump 逻辑备份）的分工：
#   逻辑备份：单库、可选择性恢复、体积小，用于"某个备份点的数据"；
#   基础备份：整个实例的物理副本 + WAL 连续归档 = **可恢复到任意时间点（PITR）**，
#             生产 RPO ≤ 5min 依赖它（WAL 归档到对象存储）。
#
# 用法：scripts/backup-pg-basebackup.sh [输出目录]
# 环境变量：PG_CONTAINER / DB_USER / BACKUP_DIR / RETENTION_DAYS
#
# 产物：<BACKUP_DIR>/basebackup-<UTC 时间戳>.tar.gz（含 backup_manifest，可用 pg_verifybackup 校验）
# ============================================================================
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DB_USER="${DB_USER:-app}"
BACKUP_DIR="${BACKUP_DIR:-${REPO_ROOT}/.cache/backups}"
RETENTION_DAYS="${RETENTION_DAYS:-14}"
WAL_DIR="${WAL_DIR:-/var/lib/postgresql/wal-archive}"

if [[ -z "${PG_CONTAINER:-}" ]]; then
  PG_CONTAINER="$(docker ps --format '{{.Names}}' | grep -E '^rpa-pg$' | head -n 1)"
  [[ -n "$PG_CONTAINER" ]] || PG_CONTAINER="$(docker ps --format '{{.Names}}' | grep -E 'postgres' | head -n 1)"
fi
[[ -n "$PG_CONTAINER" ]] || { echo "✖ 未找到运行中的 PostgreSQL 容器" >&2; exit 1; }

mkdir -p "$BACKUP_DIR"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
dump_file="${BACKUP_DIR}/basebackup-${stamp}.tar.gz"
work_dir="/tmp/dgp-basebackup-${stamp}"

echo "▶ 基础备份 ${PG_CONTAINER} → $(basename "$dump_file")"
started="$(date +%s)"

archive_mode="$(docker exec "$PG_CONTAINER" psql -U "$DB_USER" -d postgres -tAc 'SHOW archive_mode' 2>/dev/null | tr -d ' ')"
wal_level="$(docker exec "$PG_CONTAINER" psql -U "$DB_USER" -d postgres -tAc 'SHOW wal_level' 2>/dev/null | tr -d ' ')"
echo "· archive_mode=${archive_mode:-未知} wal_level=${wal_level:-未知}"
if [[ "$archive_mode" != "on" ]]; then
  # 没有 WAL 归档时基础备份只能恢复到备份完成点，达不到 PITR 语义——如实提示而不是假装成功。
  echo "⚠ archive_mode 未开启：本次备份仅能恢复到备份完成点（PITR 需开启 WAL 归档，见 RUNBOOK §三）"
fi

# -Ft 打包（含 backup_manifest）；-z 压缩；-Xs 流式包含备份期间所需 WAL；-P 打印进度。
docker exec "$PG_CONTAINER" rm -rf "$work_dir"
docker exec "$PG_CONTAINER" mkdir -p "$work_dir"
docker exec "$PG_CONTAINER" pg_basebackup -U "$DB_USER" -D "$work_dir" -Ft -z -Xs -P 2>&1 | tail -2
docker exec "$PG_CONTAINER" tar -C "$work_dir" -cf - . | gzip > "$dump_file"

size="$(stat -c '%s' "$dump_file" 2>/dev/null || echo 0)"
if [[ "$size" -le 0 ]]; then
  echo "✖ 备份文件为空，备份失败" >&2
  docker exec "$PG_CONTAINER" rm -rf "$work_dir"
  rm -f "$dump_file"
  exit 1
fi
( cd "$BACKUP_DIR" && sha256sum "$(basename "$dump_file")" > "$(basename "$dump_file").sha256" )

# pg_verifybackup 校验（PG13+；manifest 随包生成）——基础备份必须可校验，否则不可信。
# 实测坑（-Ft 格式）：① 备份目录里只有 *.tar.gz，直接对它校验会报
# "xxx is present in the manifest but not on disk"；② backup_manifest 不在 base.tar.gz 内，
# 而是与压缩包同级；③ WAL 在 pg_wal.tar.gz 内且解包后为裸段文件名。故必须先"还原布局"再校验：
# base.tar.gz → verify_dir（PGDATA）、backup_manifest → verify_dir/、pg_wal.tar.gz → verify_dir/pg_wal/。
verify_dir="${work_dir}-verify"
docker exec "$PG_CONTAINER" rm -rf "$verify_dir"
docker exec "$PG_CONTAINER" mkdir -p "${verify_dir}/pg_wal"
docker exec "$PG_CONTAINER" tar -C "$verify_dir" -xzf "${work_dir}/base.tar.gz"
docker exec "$PG_CONTAINER" cp "${work_dir}/backup_manifest" "${verify_dir}/backup_manifest" 2>/dev/null \
  || echo "· 警告：备份目录缺少 backup_manifest，无法用 pg_verifybackup 校验"
docker exec "$PG_CONTAINER" tar -C "${verify_dir}/pg_wal" -xzf "${work_dir}/pg_wal.tar.gz" 2>/dev/null \
  || echo "· 提示：无 pg_wal.tar.gz（未用 -X 参数），WAL 校验将跳过"
if docker exec "$PG_CONTAINER" test -f "${verify_dir}/backup_manifest"; then
  # 注意：管道会吞掉退出码（$? 变成 tail 的），故先整体捕获输出再取状态。
  verify_out="$(docker exec "$PG_CONTAINER" pg_verifybackup \
    --wal-directory="${verify_dir}/pg_wal" "$verify_dir" 2>&1)"
  verify_ok=$?
  verify_log="$(printf '%s\n' "$verify_out" | tail -2)"
  if [ "$verify_ok" -ne 0 ]; then
    verify_out="$(docker exec "$PG_CONTAINER" pg_verifybackup --no-parse-wal "$verify_dir" 2>&1)"
    if [ $? -eq 0 ]; then
      verify_log="（仅文件/校验和，WAL 未校验）$(printf '%s\n' "$verify_out" | tail -2)"
    fi
  fi
  echo "· pg_verifybackup：${verify_log:-✔ 校验通过（无输出即通过）}"
else
  echo "· 警告：备份包内未找到 backup_manifest，无法用 pg_verifybackup 校验"
fi
docker exec "$PG_CONTAINER" rm -rf "$verify_dir"

docker exec "$PG_CONTAINER" rm -rf "$work_dir"

elapsed="$(( $(date +%s) - started ))"
echo "✔ 基础备份完成：$(basename "$dump_file")（${size} 字节，耗时 ${elapsed}s）"
if [[ "${RETENTION_DAYS}" -gt 0 ]]; then
  removed="$(find "$BACKUP_DIR" -name 'basebackup-*.tar.gz*' -type f -mtime "+${RETENTION_DAYS}" -print -delete | wc -l)"
  [[ "$removed" -gt 0 ]] && echo "· 清理超过 ${RETENTION_DAYS} 天的本地基础备份：${removed} 个文件"
fi
echo "· 恢复方式：解包到空数据目录 + restore_command 指向 WAL 归档 + recovery_target_*（见 scripts/pitr-drill.sh）"
