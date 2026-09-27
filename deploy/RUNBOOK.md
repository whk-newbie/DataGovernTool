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
| PG 物理基础备份（PITR 起点） | `make backup-basebackup` → `scripts/backup-pg-basebackup.sh` | 24 §十五 |
| PITR 时间点恢复演练（归档/恢复/RTO） | `make pitr-drill` → `scripts/pitr-drill.sh` | 24 §十五、§十九-3 |
| 依赖故障降级演练 | `make drill-degradation` → `scripts/degradation-drill.sh` | 24 §七、§十-7 |
| 单元 / 集成测试 | `make test` / `make test-integration` | 27 号 |
| 镜像构建与推送 | `make docker-build` / `make docker-push REGISTRY=…` | 24 §十三 第 1 步 |
| K8s 清单静态校验（无需集群） | `make k8s-check` → `scripts/check-k8s.sh` | 24 §12.1 |
| K8s 清单渲染 | `make k8s-build`（需 kustomize/kubectl） | 24 §12.1 |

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

### 三之二、物理基础备份 + WAL 归档 + PITR（时间点恢复）

逻辑全量只能恢复到"某个备份点"；**RPO ≤ 5min 依赖 WAL 连续归档 + 物理基础备份**（24 §十五）。本仓库已把这条链路做成两个可执行入口：

```bash
make backup-basebackup   # 物理基础备份：pg_basebackup -Ft -z -Xs → .cache/backups/basebackup-<UTC>.tar.gz (+ .sha256)
make pitr-drill          # 时间点恢复演练：一次性容器内 归档 → 基础备份 → 写入标记 → 恢复到指定时间点 → 断言
```

**最近一次实测（dev 数据集，PG15 容器内）**：

| 项 | 量值 |
| --- | --- |
| 基础备份体积 / 耗时 | 38,020,295 字节 / 24s（`pg_basebackup -Ft -z -Xs -P`） |
| 完整性校验 | `pg_verifybackup` → **`backup successfully verified`**（文件 + 校验和 + WAL 解析全通过） |
| PITR 演练断言的归档段数 | ≥ 2（`pg_switch_wal()` 两次强制切换） |
| PITR 恢复 RTO（解包 → `restore_command` → 重放 → `promote`） | **1s**；`recovery_target_action=promote` 生效，实例可写 |
| 恢复正确性 | 目标时间点**前**写入的标记行 = 1（在），目标时间点**后**写入的标记行 = 0（不在）→ 精确到时间点 |

**实测踩坑（已修，脚本内留注释）**：`-Ft` 格式下 `pg_verifybackup` 不能直接对备份目录执行——目录里只有 `*.tar.gz`（报 `xxx is present in the manifest but not on disk`），
且 `backup_manifest` **不在** `base.tar.gz` 内、而与压缩包同级，WAL 又在 `pg_wal.tar.gz` 内且解包后是裸段文件名。
脚本因此先"还原布局"再校验：`base.tar.gz` → 备份根、`backup_manifest` → 备份根、`pg_wal.tar.gz` → 备份根 `pg_wal/`，
最后 `pg_verifybackup --wal-directory=<备份根>/pg_wal <备份根>`。

**开启 WAL 连续归档（当前 dev 容器为 `archive_mode=off`，故脚本会显式告警）**：

```bash
# 方式一：对既有 dev 容器开启（需重启容器生效；演练脚本自带一次性容器，不依赖此步）
docker exec rpa-pg psql -U app -d postgres -c "ALTER SYSTEM SET wal_level='replica'"
docker exec rpa-pg psql -U app -d postgres -c "ALTER SYSTEM SET archive_mode=on"
docker exec rpa-pg sh -c "mkdir -p /var/lib/postgresql/wal-archive && chown postgres /var/lib/postgresql/wal-archive"
docker exec rpa-pg psql -U app -d postgres -c "ALTER SYSTEM SET archive_command='test ! -f /var/lib/postgresql/wal-archive/%f && cp %p /var/lib/postgresql/wal-archive/%f'"
docker restart rpa-pg && docker exec rpa-pg psql -U app -d postgres -tAc "SHOW archive_mode"   # 期望 on
# 方式二：生产（24 §十五）——WAL 归档推到对象存储（S3 兼容），并周期校验归档完整性与可恢复性
```

> ⚠ 归档目录必须先由 postgres 用户创建：`archive_command` 只用 `cp`，目标目录不存在时 PostgreSQL 会**静默失败**（演练中实际踩到）。

**真实灾难恢复步骤（物理，替代/优先于逻辑恢复）**：

1. 停后端与定时任务（避免恢复期间写入）→ `make docker-ps` 确认只有一个写者停机；
2. 取最近基础备份解包：`tar -xzf basebackup-<UTC>.tar.gz` → 得 `base.tar.gz` / `pg_wal.tar.gz` / `backup_manifest`，`sha256sum -c` 校验；
3. `base.tar.gz` 解到新数据目录（`PGDATA`），`pg_wal.tar.gz` 解到 `PGDATA/pg_wal/`，并确保数据目录属主为 postgres；
4. 写 `postgresql.auto.conf`：`restore_command = 'cp /归档路径/%f %p'`、`recovery_target_time = '<UTC 时间戳>'`、
   `recovery_target_inclusive = off`（恢复到目标时刻**之前**的状态）、`recovery_target_action = 'promote'`；
5. 启动实例 → 日志确认 `recovery stopping before ...` 与 `database system is ready to accept connections`；
6. 校验：目标时间点前的业务行在、之后的业务行不在（`SELECT count(*)` 对账），核对 `schema_migrations.version`；
7. 恢复对外服务 → 重新开启 WAL 归档（恢复期间归档是关闭的）→ 立即做一次新的基础备份作为新起点。

演练脚本 `scripts/pitr-drill.sh` 完整实现了第 2~6 步（在一次性容器 `dgp-pitr-drill` + 独立数据卷内，`trap` 退出即清理，不污染 dev 栈）。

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
| WAL 连续归档 / PITR | 本地已具备：物理基础备份 + `pg_verifybackup` 全量校验 + **PITR 演练 11/11 通过（RTO 1s）**；dev 容器 `archive_mode=off`，演练用一次性容器自行开启 | 生产接 S3 WAL 归档（异地）+ `pgBackRest`/Patroni 自动化，按 §三 口径压到 RPO ≤5min；归档到对象存储后把 `--wal-directory` 指向下载的归档做校验 |
| RabbitMQ 降级演练 | dev 栈默认不含 MQ（`make dev-up-full` 需外网镜像）；已由 outbox 落库路径覆盖代码语义 | 内网镜像就绪后纳入 `drill-degradation` 第 4 格（停机 → outbox 积压 → relay 补发） |
| S3/MinIO 单元格 | M5 明示产物未接对象存储（`artifacts.storage_uri` 为 `pending://` 占位） | 接入后补上传拒绝/产物重试断言的演练格 |
| K8s 清单 | **已落地** `deploy/k8s/`（base + staging/prod 叠加 + monitoring + external 登记），`make k8s-check` 9/9 通过（环境变量/探针/Service/Ingress/镜像/kustomization/Secret 与代码交叉核对）；本机无 kubectl/kustomize，**未在真实集群 apply 验证** | 首次部署时 `kubectl apply -k --dry-run=server` 后再落集群（见 `deploy/k8s/README.md` §四/§五） |
| 监控栈镜像未实测启动 | 配置已就绪并通过交叉校验，但受限环境拉不到 prometheus/grafana/alertmanager 镜像（compose 与 K8s 两套清单同一缺口） | 内网镜像就绪后 `make docker-up-monitoring` 冒烟一次（抓取/告警/看板） |
| 生产容量基线 | 已给出单机容器栈实测基线（见「容量与性能基线」节）；未做多副本/生产规模压测 | 生产环境按同一命令复测并与单机基线比对 |

## 四之二之三、K8s 集群交付（24 §12.1）

单机 compose 与集群清单**共用同一批镜像、同一份前端反代配置、同一套监控配置**，差别只在编排：

```bash
make k8s-check     # 静态交叉核对（无需集群）：9 项，含"每个 DGP_* 变量都存在于代码侧"
make k8s-build     # 渲染 overlays/prod（需 kustomize 或 kubectl；本机未安装时给出提示）
kubectl apply -k deploy/k8s/base          # 应用层（首次 apply 会创建迁移 Job）
kubectl -n dgp wait --for=condition=complete job/dgp-migrate --timeout=15m
kubectl apply -k deploy/k8s/monitoring    # 监控栈（可选）
```

**实测（静态）**：`make k8s-check` **9/9 通过**——34 个对象可解析；7 个工作负载的探针路径与代码一致
（后端 `/healthz`/`/readyz` 在 router 中注册、前端 `/nginx-health` 在 nginx location 中定义）；
5 个 Service 的 selector/targetPort 有效；Ingress 未暴露 `/agent` 与 `/metrics`；7 个容器镜像命名与 compose 一致且无 `latest`；
4 份 kustomization 引用文件齐全；清单引用的 5 个 Secret 全部在 `external/secret.example.yaml` 登记且示例值全为占位。

**校验过程中发现并修复的真实缺陷（值得记录）**：

1. **`DGP_RABBITMQ_URL` 拼写错误 → 静默失效**：`config.RabbitMQ` 按 CamelCase→SNAKE 规则生成的是
   `DGP_RABBIT_MQ_URL`，而 `docker-compose.prod.yml` 一直写 `DGP_RABBITMQ_URL`——该覆盖从未生效，
   容器内 MQ 一直用配置文件里的 `localhost:5672`（因 MQ 可选、下发会退回 outbox，故一直未被发现）。
   已修 compose 与 K8s 清单，并把该检查固化为 `make k8s-check` 的第 2 项；
2. **缩写词环境变量拼写**：`envKey` 原实现把 `CPUWarn` 拼成 `CPUWARN`、`MTLSEnabled` 拼成 `MTLSENABLED`——
   运维按直觉写 `DGP_ALERTS_CPU_WARN` 不会报错、只会静默失效。已修正规则（缩写后重新开始单词则插下划线），
   并保留**旧拼写兼容**（`legacyEnvKey` 回退），既有部署不失效；
3. 监控栈三个容器原先只有就绪探针、Agent 只有存活探针 → 已补齐（否则容器僵死时不会被重启/摘流）；
4. **后端 `preStop` 命令参数写错**：`server -health-check` 的取值是 **URL**（`cmd/server/main.go`），
   原先写成 `-health-check -config /app/configs/config.yaml`，实测 `docker exec` 报
   `Get "-config": unsupported protocol scheme ""` —— 探测必然失败、preStop 静默失效、Pod 收到 SIGTERM 直接退出。
   已改为 `-health-check http://127.0.0.1:8080/readyz`（容器内实测 exit=0），并把该校验固化为
   `k8scheck` 的生命周期命令检查（含反例单测）。

**边界（未验证）**：本机无 kubectl/kustomize，清单**未在真实集群 apply**；NetworkPolicy 需支持它的 CNI
（kind/minikube 默认不生效，此时第一道拦阻是前端 nginx 的 `/agent/v1` 404）；Agent 镜像与 mTLS 仍是缺口（见 `deploy/k8s/README.md` §五）。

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
| 时间点恢复演练 | 每季度 `make backup-basebackup && make pitr-drill`（自带一次性容器，安全）；生产每次大版本前加做一次 |
| WAL 归档停滞 | `SELECT * FROM pg_stat_archiver` 看 `failed_count`/`last_failed_wal` → 查 `archive_command` 目标目录权限与空间 → 修好后积压会自动补齐（归档不丢则 RPO 不受影响） |
| 降级演练 | 每次涉及依赖交互的版本发布前 `make drill-degradation` |
