# 运维手册（RUNBOOK）

> 依据：《24-backend-engineering-ops.md》§七（降级矩阵）、§十二~§十九（部署/发布/备份/监控/容量/SOP/验收）。
> 本文是**实施层**手册：把 24 号的设计条目映射到本仓库的可执行入口（脚本、Makefile 目标、容器栈），
> 并收录实测量值。设计与取舍以 24 号为准，本文只记录"怎么做 + 实测结果 + 已知缺口"。

## 一、可执行入口速查

| 场景 | 入口 | 对应设计 |
| --- | --- | --- |
| 拉起单机全栈（PG/Redis/Mongo + 迁移 + 后端 + 前端） | `make docker-up` | 24 §12.2 |
| 追加 RabbitMQ/MinIO | `make docker-up-full` | 24 §12.2 |
| 查看栈状态与健康 | `make docker-ps` | — |
| 容器内执行迁移（一次性任务） | `make docker-migrate` | 24 §十三 第 2 步 |
| PG 逻辑全量备份 | `make backup` → `scripts/backup-pg.sh` | 24 §十五 |
| 恢复演练（含 RTO 计量与对账） | `make restore-drill` → `scripts/restore-pg.sh` | 24 §十五、§十九-3 |
| 依赖故障降级演练 | `make drill-degradation` → `scripts/degradation-drill.sh` | 24 §七、§十-7 |
| 单元 / 集成测试 | `make test` / `make test-integration` | 27 号 |
| 镜像构建与推送 | `make docker-build` / `make docker-push REGISTRY=…` | 24 §十三 第 1 步 |

演练脚本产物（不入库，均在 `.cache/` 下）：备份 `<repo>/.cache/backups/`、演练日志 `<repo>/.cache/drills/`。

## 二、依赖故障降级矩阵（实测行为）

矩阵骨架见 24 §七；下表为**本实现实测**的行为，含降级路径与恢复方式（`make drill-degradation` 自动核对 18 项断言）。

| 依赖 | 故障表现 | 本实现行为（实测） | 恢复 |
| --- | --- | --- | --- |
| **Redis** | `/readyz` → `redis: down`（503） | ① `/healthz` 仍 200（liveness 不看依赖）；② **既有会话**业务接口仍 200（access token 无状态、无逐请求 Redis 查询，16 §四）；③ **新登录/刷新**返回 `503 COMMON_UNAVAILABLE`「会话存储不可用，无法签发刷新令牌」——fail-closed，不签发无法吊销的 refresh 令牌；④ SSE 票据仍可签发（降级为"仅签名 + 时效"票据，24 §6.1）；⑤ 日志归档暂停、热层保留 | 起回后 `/readyz` 自动回 `up`，**无需重启后端**；归档自动续跑 |
| **MongoDB** | `/readyz` → `mongo: down` | ① 日志检索：热层（Redis）有数据 → 200 且 `source=hot`；热层无该任务数据且冷层不可用 → **5xx 显式失败**，不静默返回空集（合规检索不得把"查不到"伪装成"无日志"）；② 审计检索等 PG 路径不受影响（200）；③ 归档暂停并重试，热层 MAXLEN 保留防丢（11 §5/§七） | 起回后 `/readyz` 回 `up`，归档续跑补齐积压 |
| **PostgreSQL** | `/readyz` → `postgres: down` | ① `/healthz` 仍 200 且进程不退出（**worker 不得当空队列退出**，14 语义）；② 业务接口 5xx（fail-closed，不返回空数据）；③ 作业执行器 `RunOnce` 返回错误、不 panic（集成用例覆盖） | 起回后接口自动恢复 200，无需重启 |
| **RabbitMQ** | 下发走 outbox 落库 | 下发请求成功 + `outbox_events` 积压为 `pending`，relay 恢复后补发（18 §6.2） | relay 自动补发 |
| **S3/MinIO** | 上传/产物 | 上传拒绝、产物生成失败重试（M5 尚未接入对象存储，见 §五 缺口） | 恢复后重试 |

**告警**：`/readyz` 供编排 readiness 使用（依赖 down 时副本自动摘除）；`rpa_alerts_total{type}`、`rpa_sse_*`、
归档 lag 指标见 `/metrics`（24 §五）。建议告警规则：`readyz` 连续 1 分钟非 200；归档 lag > 10min。

## 三、备份与恢复（RPO/RTO）

设计口径（24 §十五）：PG 全量（周日）+ WAL 连续归档（S3）→ **RPO ≤ 5min**、**RTO ≤ 30min**（新实例恢复）。

本仓库落地的是**逻辑全量**部分（WAL 连续归档属生产基础设施配置）：

```bash
make backup                 # pg_dump -Fc -Z6 → .cache/backups/<db>_<UTC>.dump (+ .sha256)
make restore-drill          # 最近一次备份 → 演练库 rpa_governance_drill，校验 + 恢复 + 对账 + 计量 RTO
KEEP_DRILL_DB=1 make restore-drill   # 保留演练库以便人工抽查
DRILL=0 FORCE_PROD=1 scripts/restore-pg.sh <dump> rpa_governance   # 真实灾难恢复（DROP 重建，危险）
```

**最近一次实测（dev 数据集，PG15 容器内）**：

| 项 | 量值 |
| --- | --- |
| 备份体积 / 耗时 | 37,349,360 字节 / 7s（`pg_dump -Fc -Z6`） |
| 恢复 RTO（建库 → `pg_restore` → 对账通过） | **179s** |
| 对账（演练库行数） | tenants 1 / users 3 / roles 8 / permissions 65 / data_assets 342 / data_contract_versions 399 / task_queue 279 / agents 358 / audit_logs 1211 / background_jobs 12 |
| 迁移版本 | `schema_migrations.version = 13`（与源库一致） |

演练脚本在恢复前强制校验 `.sha256`，恢复后打印关键表行数与迁移版本——即 26 号迁移对账口径的最小可用集合。

## 四、发布与回滚 SOP

1. **构建**：镜像 tag = commit sha（`make docker-build IMAGE_TAG=<sha>`）；SBOM/签名入库（CI 侧）。
2. **迁移先行**：`make docker-migrate`（forward-only，加列不加破坏性约束；编号先登记 29 §三）。
3. **灰度**：backend 先起 1 副本 → 观察 `/readyz`、`/metrics`（24 §五 指标）→ 全量；多副本安全由
   `pg_try_advisory_xact_lock`（周期任务）+ `FOR UPDATE SKIP LOCKED`（任务/作业领取）保证，无需主从选举。
4. **回滚**：镜像回退上一 sha；**数据库不回滚已发布 schema**（15/17 版本冻结语义），数据修复走补丁/新版本；
   Redis 热层可重建（从 Mongo 补），Mongo/RabbitMQ 变更需评估。
5. **Agent 升级**：逐 agent `draining` 排空 → 换镜像 → 重新注册（16 号）。

## 四之二、监控告警（Prometheus / Alertmanager / Grafana）

配置位于 `deploy/monitoring/`（抓取、告警规则、路由、Grafana 数据源与总览看板），随
`make docker-up-monitoring` 以 `monitoring` profile 启动（入口仅绑定 127.0.0.1）。

```bash
make monitoring-config      # 配置语法 + 指标交叉校验（无需镜像，随 CI 可跑）
```

**校验方式**（镜像不可得时的替代）：① 三份配置 YAML/JSON 语法；② 告警与看板引用的每个
`rpa_*` 指标都能在 `backend/internal/pkg/metrics` 找到定义（含 `Namespace+Subsystem+Name`
拼接形态与直方图 `_bucket/_sum/_count` 归一化）；③ 24 §五 声明清单与实现的覆盖差异；
④ 线上 `/metrics` 可达且"启动即可见"的指标（非向量计数器/仪表 + 已预初始化标签的向量）都有序列。

**告警分级**：critical（实例不可达、5xx 占比 >5%）→ 10s 首发 + 邮件；warning（/readyz 503、
领取 p95 >10ms、run 失败率 >20%、心跳静默、归档停滞、作业重试、QC 失败、告警激增、SSE 连接饱和）
→ 汇总。实例不可达时抑制派生告警，避免告警风暴。

**指标覆盖**：24 §五 声明的 12 项已**全部实现**（含租约回收延迟、队列积压与等待龄、尝试耗尽、
run 取消、审计写入延迟），并配套 4 条新告警（积压龄 > 5min、尝试耗尽 critical、回收 p90 > 60s、
审计 p95 > 1s）与 2 个新看板面板。按批次打标签只覆盖有积压的批次（上限 50，另有 `all` 全局视图），
避免标签基数失控。

## 五、已知缺口（待补，诚实登记）

| 项 | 现状 | 补法 |
| --- | --- | --- |
| WAL 连续归档 / PITR | 仅逻辑全量（容器内 `pg_dump`） | 生产接 S3 WAL 归档 + `pgBackRest`/Patroni，按 §三 口径压到 RPO ≤5min |
| RabbitMQ 降级演练 | dev 栈默认不含 MQ（`make dev-up-full` 需外网镜像）；已由 outbox 落库路径覆盖代码语义 | 内网镜像就绪后纳入 `drill-degradation` 第 4 格（停机 → outbox 积压 → relay 补发） |
| S3/MinIO 单元格 | M5 明示产物未接对象存储（`artifacts.storage_uri` 为 `pending://` 占位） | 接入后补上传拒绝/产物重试断言的演练格 |
| K8s 清单 | 交付形态为单机 compose（含 `monitoring` profile） | 按 24 §12.1 落 manifests（监控配置已就绪，可直接复用） |
| 监控栈镜像未实测启动 | 配置已就绪并通过交叉校验，但受限环境拉不到 prometheus/grafana 镜像 | 内网镜像就绪后 `make docker-up-monitoring` 冒烟一次（抓取/告警/看板） |
| 生产容量基线 | 已给出单机容器栈实测基线（见「容量与性能基线」节）；未做多副本/生产规模压测 | 生产环境按同一命令复测并与单机基线比对 |

## 四之三、容量与性能基线（24 §五 SLO、§十七 容量规划）

两个可复现的入口（无需 wrk/ab，标准库实现）：

```bash
make capacity-test        # 性能基线：默认 8 并发 20s 打读接口，输出 p50/p95/p99 与 5xx
make capacity-snapshot    # 容量快照：PG 库/表/行数/分区、Redis 内存与键数、Mongo 冷层、容器资源
```

**实测基线（单机容器栈，PG15 + Redis7 + Mongo7 + 后端 1 副本；数据集：697 资产 / 743 批次 / 571 队列任务）**：

| 并发 | 吞吐 | p50 | p95 | p99 | 5xx |
| --- | --- | --- | --- | --- | --- |
| 8 | **3514 req/s** | 1.7–2.8 ms | **2.4–3.7 ms** | 2.9–4.1 ms | 0 |
| 32 | **3419 req/s** | 8.1–9.2 ms | 14.7–16.2 ms | 22.9–25.6 ms | 0 |

结论与解读：
- 单副本读路径在 8 并发下已远超 24 §五 的领取 p95 < 10ms 量级要求；32 并发时吞吐不再增长而延迟线性上升，
  说明瓶颈在单副本事件循环/连接池而非数据库（PG 缓存命中率 0.989、后端常驻内存 ~17MB）。
- **容量评审触发条件**按 24 §十七 执行：批次数/租户数翻倍、或单日任务量超基线 3 倍时，重跑上述两条命令并与本表比对。

**容量快照要点（当前环境）**：PG 库 1223 MB（其中 `capture_batch_assets` 24 MB、月分区的
`object_change_logs`/`audit_logs` 各 ~2-3 MB）、Redis 热层 1.68 MB / 319 键、Mongo 冷层 5 篇文档
（测试数据）、`audit_logs` 分区 24 个、PG 连接 6 条。

## 六、日常 SOP 索引

| 场景 | 处置 |
| --- | --- |
| 依赖 down（PG/Redis/Mongo） | 先看 `/readyz` 明细定位依赖 → 按 §二 行为判断影响面 → 起回后确认自动恢复，无需重启后端 |
| 归档停滞 / lag 告警 | 查 `rpa_task_log_archive_lag`、Mongo 健康 → 热层 MAXLEN 已保留，恢复后自动补归档 |
| 队列积压 | 定位批次/run → 调 `process_count` / 增 Agent → 18 号收敛 |
| MQ 死信 | 查 `agent.{name}.dlq` → 重投或人工处理（24 §八） |
| 作业长期 `retry_wait` | `GET /api/v1/jobs?status=retry_wait` 看 `error_message`；退避 `30s × retry_count`，超 `max_retries` 置 `failed` |
| 恢复演练 | 每季度 `make backup && make restore-drill`，留存演练日志与 RTO 记录 |
| 降级演练 | 每次涉及依赖交互的版本发布前 `make drill-degradation` |
