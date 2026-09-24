# 上线检查清单（PRODUCTION CHECKLIST）

> 依据：《24-backend-engineering-ops.md》§十二（部署清单）、§十三（发布/回滚）、§十四（密钥与配置）、
> §十五（备份恢复）、§十六（监控告警）、§十七（容量）、§十九（验收清单）。
> 用法：每个环境上线前逐项勾选；不可用项必须记录豁免理由与补偿措施（默认"未勾选即不上线"）。

## A. 交付物与镜像

- [ ] `make docker-build IMAGE_TAG=<commit-sha>` 构建成功；镜像 tag 为 commit sha（可回溯）
- [ ] 后端运行阶段为 `scratch` + 非 root（`USER 65532`）；健康检查用 `server -health-check`
- [ ] 前端 nginx 反代 `/api`、`/api/v1/stream/*`（关闭缓冲）、`/ws/*`；`/agent/*`、`/metrics` 返回 404（16 §五）
- [ ] `make compose-config` 校验通过；`.env` 由 `deploy/.env.example` 派生且**不入库**

## B. 配置与密钥（24 §十四）

- [ ] `configs/config.yaml` 中**无任何明文密钥**（仅 `*_ref`）
- [ ] `DGP_JWT_SECRET` 以 Secret/Vault 注入（compose 用 `${JWT_SECRET:?}` fail-fast，缺值即启动失败）
- [ ] DB/Redis/Mongo/MQ 口令走 Secret；目标系统凭证走 Vault/KMS（20 §七）
- [ ] 配置文件权限不影响非 root 运行（容器内 0644/属主正确）
- [ ] 证书/token 轮换周期已登记（证书 1 年 / token 90 天 / DB 口令定期）

## C. 数据库与迁移（24 §十三）

- [ ] 迁移版本与发布版本匹配：`make migrate-version` → `version=<N>, dirty=false`
- [ ] 迁移 forward-only：新表/新列先登记《29-table-inventory-migrations.md》§三
- [ ] 破坏性变更走"新表/新版本"，未修改已发布 schema（15/17 冻结语义）
- [ ] RLS 生效：租户隔离用例通过（`make test-integration`）
- [ ] 迁移在**备份完成之后**执行（不可回滚 schema，需有还原落点）

## D. 备份与恢复（24 §十五、§十九-3）

- [ ] 周期备份已配置（全量 + WAL 归档），保留策略与 §十五 表一致
- [ ] 演练通过：`make backup && make restore-drill`，RTO 实测 ≤30min 且对账一致（记录数值）
- [ ] 恢复脚本校验 `.sha256`；演练库默认自动清理
- [ ] 季度恢复演练与域割接回退演练（26 §5.3）已排期

## E. 监控与告警（24 §五、§十六）

- [ ] `/metrics` 可抓取，业务指标齐备：`rpa_qc_runs_total`、`rpa_qc_issues_total`、`rpa_task_dispatch_total`、
      `rpa_agent_heartbeat_total`、`rpa_task_log_archived_total`、`rpa_sse_connections_active`、`rpa_sse_events_total`、`rpa_alerts_total`
- [ ] 告警规则上线：`/readyz` 非 200 持续 1min、归档 lag >10min、作业失败率、领取 p95 >10ms
- [ ] 通知路由可达（邮件/webhook），分级 critical/warning 已确认
- [ ] `/healthz`=liveness、`/readyz`=readiness 已正确配置到编排（避免依赖抖动误杀副本）

## F. 降级与演练（24 §七、§十-7）

- [ ] `make drill-degradation` 全绿（当前基线：18/18）；结果日志归档到 `.cache/drills/`
- [ ] 已确认关键语义：PG down → 5xx fail-closed 且 worker 不退出；Redis down → 既有会话可用、新登录 503；
      Mongo down → 热层可用、热层无数据时显式失败
- [ ] 运维手册 `deploy/RUNBOOK.md` §二 行为与实测一致（版本升级后重跑演练）

## G. 安全与合规（16/19/20）

- [ ] `/agent/v1/*` 不经前端/Ingress 暴露；Agent 面仅内网可达（mTLS/凭证）
- [ ] 权限点与角色矩阵已按 19 号落库（65 权限点 / 8 角色），越权用例通过
- [ ] 审计写链路可用（登录、写操作、权限变更、导出）；`audit_logs.trace_id` 与访问日志可关联
- [ ] 导出/下载走审批与签名 URL（20）；敏感级禁止导出明文
- [ ] 日志脱敏与保留期符合 20/11 号（热层 TTL、冷层 180 天、spool 积压告警）

## H. 容量与性能（24 §十七）

- [ ] PG 连接池上限与实例数匹配；分区表（audit_logs、agent_metrics_history、capture_*）预建到位
- [ ] Redis `MAXLEN`（热日志）与内存上限已按基线配置
- [ ] Mongo 冷层容量与索引（`EnsureIndexes`）已就绪，保留 180 天策略生效
- [ ] 容量评审触发条件已登记（批次数/租户数翻倍、单日任务量超基线 3 倍）

## I. 上线后 24h 观察

- [ ] `/readyz` 无长时间非 200；无 5xx 突增
- [ ] 作业成功率与任务下发热点符合预期；无长期 `retry_wait`/`failed` 堆积
- [ ] 归档 lag 正常回落；无热层丢弃（`MAXLEN` 截断）告警
- [ ] 备份任务首次执行成功且校验通过
