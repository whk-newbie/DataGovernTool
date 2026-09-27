#!/usr/bin/env bash
# ============================================================================
# capacity-snapshot.sh —— 容量基线快照（24 §十七 容量规划基线）
#
# 采集项：PostgreSQL（库大小、Top 表、关键表行数、分区数）、Redis（内存与键数）、
#         MongoDB（冷层集合与文档数）、容器资源占用（CPU/内存）。
# 用途：① 上线/扩容前的现状留档；② 复核"批次数/租户数翻倍、单日任务量超基线 3 倍"触发条件。
#
# 用法：scripts/capacity-snapshot.sh [输出文件]   # 默认打印到 stdout，可重定向留档
# ============================================================================
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${1:-}"

# 容器探测：优先 dev 栈固定名，其次 prod 栈
detect() {
  local exact
  exact="$(docker ps --format '{{.Names}}' | grep -E "^$1$" | head -n 1)"
  [[ -n "$exact" ]] && { echo "$exact"; return; }
  docker ps --format '{{.Names}}' | grep -E "$2" | head -n 1
}
PG_CONTAINER="${PG_CONTAINER:-$(detect rpa-pg 'postgres')}"
REDIS_CONTAINER="${REDIS_CONTAINER:-$(detect rpa-redis 'redis')}"
MONGO_CONTAINER="${MONGO_CONTAINER:-$(detect rpa-mongo 'mongo')}"
DB_USER="${DB_USER:-app}"
DB_NAME="${DB_NAME:-rpa_governance}"

emit() { [[ -n "$OUT" ]] && tee -a "$OUT" || cat; }
: > "${OUT:-/dev/null}" 2>/dev/null || true

{
  echo "================ DGP 容量基线快照 ================"
  echo "时间      : $(date -Is)"
  echo "PG 容器   : ${PG_CONTAINER:-未探测到}"
  echo "Redis     : ${REDIS_CONTAINER:-未探测到}"
  echo "Mongo     : ${MONGO_CONTAINER:-未探测到}"
  echo

  echo "---- PostgreSQL ----"
  if [[ -n "$PG_CONTAINER" ]]; then
    echo "[库大小]"
    docker exec "$PG_CONTAINER" psql -U "$DB_USER" -d "$DB_NAME" -tAc \
      "SELECT pg_size_pretty(pg_database_size(current_database()))" | sed 's/^/  /'
    echo "[Top 10 表（含索引）]"
    docker exec "$PG_CONTAINER" psql -U "$DB_USER" -d "$DB_NAME" -tAc "
      SELECT relname || '  ' || pg_size_pretty(pg_total_relation_size(c.oid))
      FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
      WHERE n.nspname = 'public' AND c.relkind IN ('r','p')
      ORDER BY pg_total_relation_size(c.oid) DESC LIMIT 10" | sed 's/^/  /'
    echo "[关键表行数]"
    docker exec "$PG_CONTAINER" psql -U "$DB_USER" -d "$DB_NAME" -tAc "
      SELECT 'tenants=' || (SELECT COUNT(*) FROM tenants)
          || ' users=' || (SELECT COUNT(*) FROM users)
          || ' assets=' || (SELECT COUNT(*) FROM data_assets)
          || ' contracts=' || (SELECT COUNT(*) FROM data_contract_versions)
          || ' agents=' || (SELECT COUNT(*) FROM agents)
          || ' task_runs=' || (SELECT COUNT(*) FROM task_runs)
          || ' task_queue=' || (SELECT COUNT(*) FROM task_queue)
          || ' capture_batches=' || (SELECT COUNT(*) FROM capture_batches)
          || ' qc_runs=' || (SELECT COUNT(*) FROM qc_runs)
          || ' qc_issues=' || (SELECT COUNT(*) FROM qc_issues)
          || ' audit_logs=' || (SELECT COUNT(*) FROM audit_logs)" | sed 's/^/  /'
    echo "[分区表与分区数]"
    docker exec "$PG_CONTAINER" psql -U "$DB_USER" -d "$DB_NAME" -tAc "
      SELECT parent.relname || '  分区数=' || COUNT(*)
      FROM pg_inherits i
      JOIN pg_class parent ON parent.oid = i.inhparent
      JOIN pg_class child ON child.oid = i.inhrelid
      GROUP BY parent.relname ORDER BY COUNT(*) DESC LIMIT 10" | sed 's/^/  /'
    echo "[连接数 / 缓存命中率]"
    docker exec "$PG_CONTAINER" psql -U "$DB_USER" -d "$DB_NAME" -tAc "
      SELECT 'connections=' || COUNT(*) FROM pg_stat_activity" | sed 's/^/  /'
    docker exec "$PG_CONTAINER" psql -U "$DB_USER" -d "$DB_NAME" -tAc "
      SELECT 'cache_hit_ratio=' || ROUND(SUM(blks_hit)::numeric / GREATEST(SUM(blks_hit + blks_read), 1), 4)
      FROM pg_stat_database" | sed 's/^/  /'
  else
    echo "  SKIP 未探测到 PG 容器"
  fi
  echo

  echo "---- Redis（热层） ----"
  if [[ -n "$REDIS_CONTAINER" ]]; then
    docker exec "$REDIS_CONTAINER" redis-cli INFO memory 2>/dev/null |
      grep -E "used_memory_human|used_memory_peak_human|maxmemory_human" | sed 's/^/  /'
    echo "  db0_keys=$(docker exec "$REDIS_CONTAINER" redis-cli DBSIZE 2>/dev/null | tr -d '\r')"
  else
    echo "  SKIP 未探测到 Redis 容器"
  fi
  echo

  echo "---- MongoDB（冷层日志） ----"
  if [[ -n "$MONGO_CONTAINER" ]]; then
    # 认证参数与后端配置一致（见 configs/config.yaml 的 mongo.uri）；容器内 mongosh 需显式 --username/--password。
    MONGO_URI_DB="${MONGO_DB:-rpa_logs}"
    mongo_out="$(docker exec "$MONGO_CONTAINER" mongosh --quiet \
      "mongodb://${MONGO_USER:-app}:${MONGO_PASSWORD:-app}@127.0.0.1:27017/${MONGO_URI_DB}?authSource=admin" --eval '
      const stats = db.stats();
      print("  dataSize=" + stats.dataSize + " storageSize=" + stats.storageSize);
      db.getCollectionNames().forEach(function (name) {
        print("  " + name + " docs=" + db.getCollection(name).countDocuments({}));
      });' 2>&1)" || true
    if grep -q "docs=" <<<"$mongo_out" || grep -q "dataSize=" <<<"$mongo_out"; then
      grep -E "dataSize=|docs=" <<<"$mongo_out"
    else
      # 认证/URI 不匹配时如实说明，不假装成功（冷层容量是容量评审的输入项之一）。
      echo "  SKIP mongosh 连接失败：$(head -1 <<<"$mongo_out" | cut -c1-120)"
    fi
  else
    echo "  SKIP 未探测到 Mongo 容器"
  fi
  echo

  echo "---- 容器资源占用 ----"
  docker stats --no-stream --format '  {{.Name}}  CPU={{.CPUPerc}}  MEM={{.MemUsage}}' \
    $(docker ps --format '{{.Names}}' | grep -E 'governance|^rpa-' | head -10) 2>/dev/null || echo "  SKIP"
  echo "================================================="
} | emit
