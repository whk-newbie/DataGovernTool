# RPA 数据治理平台（前后端分离 · 后端优先）

本仓库是 RPA 数据治理平台的实现代码，设计文档位于上一级目录（`../00-*.md` ~ `../30-development-plan.md`）。

- **后端**：Go 1.25+ / Gin / PostgreSQL 15 / Redis / MongoDB / RabbitMQ（`backend/`）
- **前端**：Vue 3 + Vite + Element Plus + Pinia + Vue Router（`frontend/`，M7 基座已落地：登录/权限守卫/菜单/401 静默刷新）
- **Agent**：Python 多进程运行时（`agent/`，M8 启动）
- **部署**：Docker Compose（`deploy/docker-compose.{dev,prod}.yml`；不使用 K8s）；**数据库（PG/Redis/Mongo）同样容器化**，不依赖宿主安装

## 开发规约

| 主题 | 位置 |
| --- | --- |
| 开发计划与里程碑（M0-M8） | `../30-development-plan.md` |
| Git 分支 / 提交 / 回滚规范 | `../30-development-plan.md` §3 |
| 命名与注释规范 | `../30-development-plan.md` §4 |
| 命令与 API 契约（唯一源） | `../14-command-api-contracts.md` |
| 表清单与迁移登记 | `../29-table-inventory-migrations.md` |
| 测试策略与验收标准 | `../27-testing-acceptance.md` |

**提交信息格式**：`<type>(<scope>): <中文简述>`，例如
`feat(backend/task): 实现 claim 单任务领取与 attempt 自增`。

## 容器化交付（推荐）

前后端与数据库全部容器化，一条命令拉起整套环境（24 §十二）：

```bash
cd deploy
cp .env.example .env      # 生产务必修改全部口令
docker compose -f docker-compose.prod.yml up -d --build
# 前端入口 http://127.0.0.1:8080 （HTTP_PORT 可改）
curl -fsS localhost:8080/readyz   # 依赖就绪检查
```

编排要点：

| 项 | 说明 |
| --- | --- |
| 数据层 | `postgres:15-alpine` / `redis:7` / `mongo:7` 均为容器，仅内网 `dgp-net` 可达，不映射宿主端口 |
| 迁移 | `migrate` 一次性任务（`/app/bin/migrate up`）先于后端启动，后端 `depends_on: service_completed_successfully` |
| 后端镜像 | 多阶段构建，运行阶段 `scratch`，仅静态二进制 + 证书，非 root(65532)，约 29 MB |
| 前端镜像 | `node:22-alpine` 构建 → `nginx:alpine` 托管，Nginx 反代 `/api`、SSE `/api/v1/stream/*`、`/ws/*` |
| 安全边界 | Nginx 显式 `404` 屏蔽 `/agent/` 与 `/metrics`（16 §五、24 §五） |
| 配置注入 | 全部 `DGP_*` 环境变量覆盖 YAML，含 `DGP_*_FILE` 形式读取挂载密钥（见 `backend/internal/config/env.go`） |
| 可选组件 | RabbitMQ / MinIO 位于 `full` profile：`--profile full` |

镜像与运维命令：

```bash
make docker-build                 # 构建 dgp-backend / dgp-frontend 镜像（容器栈实测前必须重建，避免打到旧代码）
make docker-up                    # 起栈（含数据库容器 + 迁移）
make docker-ps / docker-logs      # 状态 / 日志（SERVICE=backend 指定服务）
make docker-migrate               # 栈内执行迁移
make docker-push REGISTRY=registry.example.com/dgp IMAGE_TAG=<sha>
```

## 已实现接口（M1：身份、权限与审计）

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| POST | `/api/v1/auth/login` | 公开 | 登录，返回用户/租户/角色/权限/令牌对 |
| POST | `/api/v1/auth/refresh` | 公开 | 刷新令牌（同会话轮换 jti，旧令牌即刻失效） |
| POST | `/api/v1/auth/logout` | 登录态 | 按 `sid` 废止整会话 |
| GET | `/api/v1/me` | 登录态 | 当前会话（权限与机构范围实时装载） |
| GET | `/api/v1/permissions` | `system:role.manage` | 权限点目录（65 项，按资源分组） |
| GET | `/api/v1/audit/logs` | `audit:view` | 请求级审计检索（action/username/时间范围分页） |
| GET | `/api/v1/audit/objects` | `audit:view` | 对象变更历史（before/after/diff，M4 起写入） |

**演示账号**（000008 种子，仅本地/演示环境，首次登录后请改密）：

| 账号 | 默认口令 | 角色 | 数据范围 |
| --- | --- | --- | --- |
| `sysadmin` | `Platform@12345` | platform_admin（平台级） | 全租户 |
| `admin` | `Admin@12345` | tenant_admin（demo 租户） | 全租户 |
| `org_user` | `Admin@12345` | org_qc_user | 仅质控科（`org_unit_scopes` 裁剪） |

JWT 密钥通过引用注入，配置文件只写 `secret_ref: env:DGP_JWT_SECRET`：

```bash
openssl rand -base64 48                 # 生成密钥
export DGP_JWT_SECRET='<上面的值>'        # 本地：make run 已内置开发用默认值
```

## 已实现接口（M2：资产与契约生命周期）

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| POST | `/api/v1/assets` | `asset:create` | 创建数据资产 |
| GET | `/api/v1/assets` | `asset:view` | 资产列表（keyword 模糊 + 分页） |
| GET/PUT | `/api/v1/assets/{asset_id}` | `asset:view` / `asset:create` | 资产详情（含契约版本）/ 更新元数据 |
| POST | `/api/v1/assets/{asset_id}/contracts` | `asset:create` | **契约上报**：submitted→draft，兼容自动 publish、Major 进 review |
| GET | `/api/v1/assets/{asset_id}/contracts` | `asset:view` | 契约版本列表 |
| POST | `/api/v1/assets/{asset_id}/verify-fields` | `asset:view` | 字段核验（基准=租户绑定的 published 契约，12 §5.3） |
| GET | `/api/v1/contracts/{id}` | `asset:view` | 契约版本 + 字段 |
| POST | `/api/v1/contracts/{id}/review` | `asset.contract.review` | 提交评审 |
| POST | `/api/v1/contracts/{id}/approve` | `asset.contract.review` | 批准并发布（触发 DDL；提交人不可自批） |
| POST | `/api/v1/contracts/{id}/reject` | `asset.contract.review` | 驳回回 draft |
| POST | `/api/v1/contracts/{id}/publish` | `asset.contract.publish` | 发布（兼容变更；Major 须先 review） |
| POST | `/api/v1/contracts/{id}/deprecate` | `asset.contract.deprecate` | 停用契约 |
| POST | `/api/v1/tenant-assets/{asset_id}/bind` | `asset.contract.publish` | 租户绑定契约版本 |

契约状态机（06 §十一）：`submitted → draft → review → published → deprecated`，**DDL 只在 publish 触发**；
变更分级（06 §十二）：patch/minor 兼容自动发布，**major 必须人工 review**，且按 C-4 不改旧表（多版本表路由见 P1-8）。
每次状态迁移写 `object_change_logs`（before/after/diff + 原因 + trace_id），可在 `/api/v1/audit/objects` 检索。

## 已实现接口（M3：任务、批次与收敛）

**用户面（/api/v1，JWT + 权限点）**

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| POST | `/api/v1/tasks/dispatch` | `task:dispatch` | 任务下发（幂等键；批次 + run + 队列 + outbox 同事务） |
| GET | `/api/v1/runs` / `/runs/{run_id}` | `task:view` | run 列表 / 详情 |
| POST | `/api/v1/runs/{run_id}/cancel` | `task:cancel` | 取消（outbox 下发 run.cancel） |
| POST | `/api/v1/agents/enrollment` | `agent:register` | 签发一次性注册码（TTL 15min，绑定租户+agent 名） |
| POST | `/api/v1/agents/{agent_id}/revoke` | `agent:revoke` | 吊销 Agent 凭证（吊销后仅心跳可用） |

**机器面（/agent/v1，per-agent 凭证；**不经公网入口**，16 §五）**

| 方法 | 路径 | 鉴权 | 说明 |
| --- | --- | --- | --- |
| POST | `/agent/v1/register` | enrollment_token | 注册并换取 API Key（`agentak_`，仅返回一次） |
| POST | `/agent/v1/workflows/register` | Agent 凭证 | 注册/上报工作流版本与 `output_schema`（产/复用资产契约与 produce 绑定；HTTP 200 可能是 draft，待契约发布后重注册升版） |
| POST | `/agent/v1/credentials:acquire` | Agent 凭证 | 按名称取用当前租户的 active 目标系统凭证（默认关闭：`auth.agent.allow_credential_acquisition`；校验 run 归属/租户/非终态；每次成功取用同步写 `credential.use` 审计，只含引用与用途、不含值；值仅出现在本次响应） |
| POST | `/agent/v1/tasks:claim` | Agent 凭证 | 领取 1 条任务（run 隔离 + attempt 自增 + SKIP LOCKED，空队列 `task=null`） |
| POST | `/agent/v1/capture-results` | Agent 凭证 | 提交结果（重复提交短路 + 租约校验 + 幂等 upsert） |
| POST | `/agent/v1/runs/{id}/accept\|reject\|complete\|failed\|progress` | Agent 凭证 | run 生命周期（幂等、归属校验、排空校验） |
| POST | `/agent/v1/heartbeat` | Agent 凭证 | 心跳 + worker 统计（吊销后仍可上报，便于排空） |

**收敛与中继（周期调度，多实例 advisory lock 互斥）**：过期租约回收（按 attempt 重派或置
`attempt_exhausted`）、孤儿 run 收敛、批次收尾（`capture_completed`）、outbox 中继（指数退避 + 死信）、
Agent 心跳超时置 offline。消息**先落库再发 MQ**，MQ 不可用时事件留在 outbox 由 relay 补发。

## 已实现接口（M4：QC 引擎）

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| POST | `/api/v1/qc/runs` | `qc_run:execute` | 运行质控（`mode=sandbox` 为沙盒试跑，不落库） |
| GET | `/api/v1/qc/runs` | `qc_run:view` | 质控运行列表 |
| GET | `/api/v1/qc/runs/{run_id}` | `qc_run:view` | 运行详情 + 规则汇总（`total_checked/issue_count/pass_rate/扣分`） |
| GET | `/api/v1/qc/issues` | `qc_issue:view` | 问题检索（按 run/asset/status/severity 过滤） |
| POST | `/api/v1/qc/templates/{id}/publish` | `qc_template:publish` | 模板发布（21 号闭包闸口；未通过返回 409 + 逐对象错误清单） |

**执行链路**：模板闭包（模板→组→规则）→ 05 编译器（宏展开 + 范围 CTE + 参数绑定 + 安全校验）→
**READ ONLY 事务 + `statement_timeout`** 执行 → `record_id` 列契约校验 → `max_issues` 截断告警 →
写 `qc_snapshots/qc_runs/qc_summaries/qc_issues` → 审计 `qc.run.execute`。

**机构范围语义**（19 §4.2 / 20 §六）：`org_unit_scope_ids` 为 NULL（全租户）→ 展开为本租户全部机构；
显式空清单 → 缺省拒绝（查不到任何数据）。用户 SQL 无法影响范围与表名——两者都由服务端注入。

## 已实现接口（M5：任务运行日志链路）

| 方法 | 路径 | 鉴权 | 说明 |
| --- | --- | --- | --- |
| POST | `/agent/v1/logs` | Agent 凭证 | 批量上报运行日志（≤500 条/批；tenant/agent 取自凭证） |
| GET | `/api/v1/task-logs` | `task_log:view` | 按 `task_id` / `task_name` / `run_id` + `level`/`keyword`/时间范围检索（热层优先，自动回退冷层） |
| GET | `/api/v1/task-logs/stream` | `task_log:view` | SSE 实时订阅任务日志（`?task_type=&task_id=&since=`） |

**链路**（11 §十 单一事实源）：Agent/Executor → `Write`（Redis Stream `log:task:{tenant}:{type}:{id}`，`XTRIM MAXLEN ~ 50000`）
→ 归档执行器消费组 `archive`（XREADGROUP + XACK）→ MongoDB `task_logs`（稳定 `_id` + replaceOne 幂等，四类索引）
→ 消费完清理空 key。检索时热层优先、冷层回退，并按 `doc_id` 去重合并（响应含 `source: hot | hot+cold`）。

**任务名/run 检索**：写入时维护租户任务索引（`log:index:{tenant}`）与 run 索引（`log:run:{tenant}:{run_id}`）
及任务元数据（`log:meta:*` 的 `task_name`/`run_id`），故"刚跑完尚未归档"的日志同样可检索。

## 已实现接口（M5：回填（补救）闭环）

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| POST | `/api/v1/fill/batches` | `qc_issue:resolve` | 由 QC 运行生成补救批次与补救项（快照原始值与源版本） |
| GET | `/api/v1/fill/batches` / `{batch_id}` | `qc_issue:view` | 批次列表 / 批次详情（含补救项、原值与回填值） |
| POST | `/api/v1/fill/batches/{batch_id}/values` | `qc_issue:resolve` | 提交回填值并按**已发布契约**校验（越权字段/只读/必填/类型） |
| POST | `/api/v1/fill/batches/{batch_id}/execute` | `qc_issue:resolve` | 执行回填（stale 检测 → 写 `capture_*` → `fill_execution_logs`） |
| POST | `/api/v1/fill/batches/{batch_id}/recheck` | `qc_run:execute` | 复检：重跑质控 → 按问题身份结算 `resolved`/`remaining` |

闭环：`QC 问题 → 补救批次/项 → 提交+校验 → 执行回填 → 复检结算`。
**stale 保护**：源记录缺失或契约版本变化时拒绝写入并标记 `stale`（保留证据，不覆盖新数据）。

## 已实现接口（M5：规则包导入导出）

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| POST | `/api/v1/qc/packages/import` | `qc_package:import` | 上传并预览规则包（multipart `file` 或原始 YAML 包体） |
| GET | `/api/v1/qc/packages/imports` / `{id}` | `qc_package:preview` | 导入批次列表 / 详情 |
| POST | `/api/v1/qc/packages/imports/{id}/apply?preview_token=` | `qc_package:import` | 确认执行，落**草稿**规则/组/模板；`&async=true` 转为后台作业 |
| GET | `/api/v1/qc/packages/imports/{id}/field-report` | `qc_package:preview` | 字段核验明细（含缺失字段/未同步资产清单） |
| POST | `/api/v1/qc/packages/imports/{id}/recheck` | `qc_package:recheck` | **复核**：按当前已发布契约重新核验；通过才清 `needs_verify`（发布闸口放行），未通过返回缺失清单且**不清位** |
| POST | `/api/v1/qc/packages/export` | `qc_package:export` | 导出已发布对象为 YAML 包（含字段依赖） |
| GET | `/api/v1/qc/packages/exports` | `qc_package:export` | 导出作业列表 |

预览阶段返回：`static_check_status`、`field_check_status`（`verified`/`missing_fields`/`asset_missing` + 逐资产缺失清单）、
`conflict_analysis`（`will_create`/`new_version`）与 30 分钟有效期的 `preview_token`（确认执行必须携带）。
`strict_field_check=true` 时字段核验未通过即整包拒绝。导入只产生 **draft**，发布仍需走 21 号闸口。

**异步执行**（03 §7.1 / 12 §5.5）：`apply?async=true` 不入库执行，而是把入参（`import_batch_id`/`preview_token`/包体）
写入 `background_jobs.payload` 并入队，立即返回 `{job_id, status:"queued", progress_channel:"pkg_import_progress"}`；
作业由调度器在数秒内领取执行，进度经 SSE `pkg_import_progress` 推送（`started`→`applying`→`applied`），
批次回写 `background_job_id` 便于追溯。注意预览令牌 30 分钟有效，作业需在该窗口内被调度。


## 已实现接口（M6：实时推送与运维）

| 方法 | 路径 | 鉴权 | 说明 |
| --- | --- | --- | --- |
| GET | `/api/v1/stream/ticket?channel=` | 登录态 + 频道权限 | 签发一次性 SSE 握手票据（默认 60s，绑定频道） |
| GET | `/api/v1/stream/{channel}?ticket=&task_type=&task_id=&since=` | ticket | SSE 订阅（EventSource 无法带 Header） |
| GET | `/api/v1/task-logs/export` | `task_log:export` | 导出运行日志（制表符文本附件） |

频道：`task_logs`（Redis Stream 直读，支持 `since` 游标续传）、`agent_status`、`qc_run_progress`、
`pkg_import_progress`、`batch_progress`（Redis Pub/Sub，租户隔离频道 `sse:{tenant}:{channel}`）。
服务端心跳 15s、空闲 60s 回收；`/metrics` 输出业务指标（质控运行/问题、任务下发、Agent 心跳、日志归档、SSE 连接与事件）。

## 已实现接口（M7：系统管理）

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/api/v1/system/users?keyword=&is_active=&page=` | `system:user.manage` | 用户列表（**含角色聚合与机构范围**；平台管理员跨租户） |
| PATCH | `/api/v1/system/users/{user_id}/status` | `system:user.manage` | 启停用户（**平台管理员账号不可停用**，避免把平台锁死） |
| GET | `/api/v1/system/roles?platform_only=` | `system:role.manage` | 角色列表（含权限点与绑定用户数） |
| PUT | `/api/v1/system/roles/{role_id}/permissions` | `system:role.manage` | 替换角色权限点（**未知编码拒绝**；平台级角色仅平台管理员可改；空集合=清空） |
| GET | `/api/v1/system/permissions` | `system:role.manage` | 权限点目录（65 项，按 `group_code` 分组，供授权界面） |
| GET | `/api/v1/system/tenants` | `system:tenant.manage` | 租户列表（**仅平台管理员**，含有效成员数与绑定资产数） |
| GET | `/api/v1/system/orgs` | `org:view` | 组织单元（含层级/类型/成员数） |
| GET | `/api/v1/system/dicts?keyword=` | `dictionary:view` | 字典列表（含条目数） |
| GET | `/api/v1/system/dicts/{dict_id}/entries` | `dictionary:view` | 字典条目（含租户归属校验，越权返回 404） |

启停用户与角色授权都会写审计（`system.user.enable|disable`、`system.role.grant`，11 §4.2）。
未实现：用户/租户创建、组织与字典编辑、机构范围分配。

## 已实现接口（M7：采集批次）

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/api/v1/batches?status=&keyword=&page=` | `batch:view` | 采集批次列表（含资产数、任务状态统计、未完成数、质控运行数；**机构数据范围裁剪**） |
| GET | `/api/v1/batches/{batch_id}` | `batch:view` | 批次详情 + 各资产执行情况（预期/成功/失败任务数、采集记录数） |
| POST | `/api/v1/batches/{batch_id}/seal` | `batch:seal` | 封存（draft→capturing→capture_completed→**sealed**）：**排空闸口**——存在 `pending`/`leased` 任务时拒绝并附明细（18 §3.2） |
| POST | `/api/v1/batches/{batch_id}/unseal` | `batch:unseal` | 解封（sealed→capture_completed，原因必填）：用于补采/修正，写审计并经 SSE `batch_progress` 推送 |

**机构数据范围三态语义**（19 §4.2）：`nil`（平台管理员）不过滤；**空切片**显式无范围 → 结果为空（fail-closed）；
非空 → 机构在范围内**或**批次为租户级（`org_unit_id IS NULL`）。最后一条是实测修正：租户级批次不属于任何机构，
若只按"机构 = 列表值"过滤会被整体隐藏。

## 已实现接口（M7：QC 配置读取）

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/api/v1/qc/rules?status=&severity=&category=&rule_type=&rule_code=&keyword=&page=` | `qc_rule:view` | 规则版本列表（含 `status_stats` 状态统计） |
| GET | `/api/v1/qc/rules/{rule_version_id}` | `qc_rule:view` | 规则版本详情（含 `sql_template` 与生命周期审计列） |
| GET | `/api/v1/qc/rule-codes/{rule_code}/versions` | `qc_rule:view` | 同一编码的版本历史（新→旧，供变更历史时间线） |
| GET | `/api/v1/qc/templates?status=&category=&keyword=&page=` | `qc_template:view` | 模板版本列表（含绑定规则数 `rule_count` 与 `asset_codes`） |
| GET | `/api/v1/qc/rule-groups?status=&keyword=&page=` | `qc_rule_group:view` | 规则组版本列表（含成员数 `rule_count` 与启用数 `enabled_rule_count`） |
| GET | `/api/v1/qc/rule-groups/{group_version_id}/rules` | `qc_rule_group:view` | 组成员规则（按组内 `rule_order` 排序） |

**写路径（21 §二 状态机、§三 发布闸口）**：

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| PUT | `/api/v1/qc/rules/{rule_version_id}/draft` | `qc_rule:edit` | 保存草稿内容（仅 `draft` 可编辑；已发布需克隆为新草稿，暂未实现） |
| POST | `/api/v1/qc/rules/{rule_version_id}/publish` | `qc_rule:publish` | 单规则发布闸口：①状态为草稿 ②字段合法 ③`needs_verify=false` ④custom_sql 经 05 编译器校验（含**别名闭包**：SQL 只能引用引用方模板已声明的 `{{asset:alias}}`）；未通过返回逐项明细且**不改状态** |
| POST | `/api/v1/qc/rules/{rule_version_id}/deprecate` | `qc_rule:deprecate` | 停用已发布版本（原因必填）：`published → deprecated`，存量 run 结果照旧 |

**闸口失败的响应契约**：`POST .../publish` 在闸口未通过时返回 **409**，`details` 即闸口报告
（`{passed:false, items:[{check,passed,message,skipped}]}`），前端据此渲染失败项清单（21 §3.1 逐项错误清单）；
通过时返回 200 + 同一结构。前端规则详情页已接线三个动作：编辑草稿（表单含 SQL 模板）、发布（展示闸口逐项明细）、
废弃（原因必填），写操作后自动刷新版本历史与变更历史时间线。

三个动作都写 `object_change_logs`（`qc_rule.save_draft` / `qc_rule.publish` / `qc_rule.deprecate`，
含 before/after 快照与字段级 diff）。未实现：克隆新草稿、重新启用（reactivate）、删除草稿、沙盒试跑、
组/模板的原子闭包发布（模板发布的闭包校验已由 M4 覆盖）。

**变更历史**（11 §4.5）：查询 `GET /api/v1/audit/objects?obj_type=qc_rule|qc_template&obj_code=`（`audit:view`），
返回 before/after 快照 + 字段级 `diff` + `import_batch_id`（可反查来源批次）。导入落草稿（`qc_rule.import_draft` /
`qc_template.import_draft`）与模板发布（`qc_template.publish`）现在都会写 `object_change_logs`
（此前该表只有 `data_contract` 条目，规则变更历史无数据源，属实现缺口，已补齐）。

> 路由注意：gin 同一路径位置不允许不同名通配符，故"按编码查版本"使用独立前缀
> `/qc/rule-codes/:rule_code/versions`；`router_test.go` 会在单测阶段构建完整路由，防止此类注册冲突
> 只在容器启动时才暴露（会 panic 导致反复重启）。

## 已实现接口（M6：后台作业）

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/api/v1/jobs?job_type=&status=&page=&page_size=` | `task:view` | 后台作业列表（按类型/状态过滤） |
| GET | `/api/v1/jobs/{job_id}` | `task:view` | 作业详情（状态/重试次数/起止时间/错误信息） |

**状态机**（03 §7.1）：`queued → running → succeeded`；失败未达 `max_retries` 进入 `retry_wait`
（退避 `30s × retry_count` 后由调度器重新入队），超过上限置 `failed` 并记录 `error_message`；
租约过期（实例崩溃）的 `running` 作业被回收为 `queued`（18 §3.3）。每次执行写 `background_job_attempts`。
领取按 `FOR UPDATE SKIP LOCKED` + `pg_try_advisory_xact_lock` 双重保证多实例不重复执行。
`pool_name` 按作业类型映射（`qc_config_import → importPool` 等）。

## 已实现接口（M6：Agent 监控与告警）

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/api/v1/agents/monitor` | `agent:view` | Agent 监控视图（资源、心跳年龄、**实时告警**） |
| GET | `/api/v1/agents/{agent_id}/metrics?hours=6` | `agent:view` | Agent 资源指标曲线（分钟级，含租户归属校验） |

**指标与告警**：心跳（`POST /agent/v1/heartbeat`）接收 `cpu_usage_percent`/`memory_usage_mb`/
`memory_total_mb`/`disk_usage_percent`/`browser_process_count`，写入 `agents` 资源列并按**分钟幂等**落
`agent_metrics_history`（同分钟多次心跳合并一行）。周期任务 `evaluate_alerts` 按 `config.Alerts`
阈值评估 `agent_offline`/`high_cpu`/`high_memory`/`browser_leak`/`low_disk`：心跳超时会把 Agent
置 `offline` 并联动 run 收敛，告警写 `audit_logs`、计数 `rpa_alerts_total{type}` 并经 SSE
`agent_status` 频道推送。

## Python Agent 运行时（M8）

标准库实现（无 pip 依赖），跑通「注册 → 心跳 → 领取 → 执行 → 回传结果 → 上报日志」闭环：

```bash
make agent-test                     # 离线单测（假后端，139 用例）
make agent-doctor                   # 自检：配置/凭证/心跳体/处理器/spool
AGENT_BASE=http://127.0.0.1:8080 make agent-smoke   # 真实后端冒烟（13 项断言）
```

能力：一次性注册码换取 per-agent API Key（身份以凭证为准）、心跳（含 CPU/内存/磁盘资源）、
按 `run_id + capture_batch_id + workflow_code` 领取任务（租约 + attempt）、处理器按工作流分派（默认 echo）、
结果回传（`succeeded`/`failed`，租约校验 + 后端幂等）、日志上报失败**落本地 spool** 并在恢复后补报、
SIGTERM/SIGINT 排空退出（退出前补报 + run 收尾回调）、外部工作流桥与运行时目标凭证注入
（`DGP_AGENT_CREDENTIAL_BINDINGS` 映射到 `DGP_CRED_*` 环境变量，值只注入外部子进程；服务端默认关闭，需显式启用）。
注意：`/agent/v1/*` 由 Nginx 显式 404（16 §五），Agent 必须与后端**同网络**部署；详见 `agent/README.md`。

```bash
DGP_BACKEND_URL=http://127.0.0.1:8080 DGP_AGENT_NAME=browser-pool-01 \
DGP_ENROLLMENT_TOKEN=<注册码> python3 -m dgp_agent register   # 打印 API Key（仅一次）

# 注册工作流（元数据 + output_schema；契约待审时返回 draft，发布后重跑同一命令升版）
DGP_BACKEND_URL=http://127.0.0.1:8080 DGP_API_KEY=<api_key> \
python3 -m dgp_agent register-workflow --file workflow_manifest.json
```

## 前端基座（M7，25-frontend-page-map.md §二/§三）

| 能力 | 落点 | 说明 |
| --- | --- | --- |
| 统一包络拆包 + trace_id | `src/api/client.ts` | 每个请求带 `X-Request-ID`；非 OK 抛 `ApiError`（含后端错误码与 trace_id） |
| **401 静默刷新（单飞）** | `src/api/client.ts` + `src/api/refresh.ts` | access token 过期 → refresh 换新令牌 → **重放原请求一次**；并发 401 只刷新一次（刷新是令牌轮换语义，重复刷新会把用户踢下线） |
| 认证状态 | `src/stores/auth.ts` | 令牌、画像、角色、权限点、org 范围；`hasPermission/hasAnyPermission`（平台管理员放行） |
| 路由权限守卫 | `src/router/index.ts` | 未登录 → `/login?redirect=`；画像未装载 → 拉 `/me`；权限不足 → `/403`（带缺失权限点与来源路径） |
| 菜单生成 | `src/router/menu.ts` + `AppSidebar` | 按 `meta.menuGroup` 分组、按 `meta.permission` 过滤，与守门同口径（纯函数，可单测） |
| 按钮级权限 | `src/directives/permission.ts` | `v-permission="'qc_rule:publish'"`：无权限**移除元素**（不泄漏"此处有操作"） |
| 状态色板 | `src/components/StatusTag.vue` | 任务/批次/run/契约/版本/作业/Agent/问题状态统一色板，未登记状态回落中性色 |
| 存储容错 | `src/utils/storage.ts` | localStorage 不可用（隐私模式/受限环境）时退回内存，不阻塞页面 |

页面：`/login` 登录、`/dashboard` 工作台、`/batch/list` 采集批次、`/batch/:id` 批次详情、
`/qc/groups` 规则组、`/qc/templates` 模板、
`/system/users` 用户管理、`/system/roles` 角色与权限、`/system/orgs` 组织机构、`/system/dicts` 字典管理、
`/system/tenants` 租户管理（仅平台管理员）、
`/task/monitor` 任务监控、`/agent/list` Agent 监控、
`/qc/rules` 质控规则、`/qc/rules/:code` 规则详情（版本历史 + 变更历史）、`/qc/packages/import` 规则包导入向导、`/qc/runs` 质控运行、
`/qc/runs/:id/result` 质控结果、`/qc/issues` 质控问题、`/system/health` 系统健康、
`/system/task-logs` 运行日志检索、`/profile` 个人中心、`/403`、`/404`。

**系统管理页**（`src/api/systemManage.ts`、`src/views/System/Users|Roles|Orgs|Dicts|Tenants.vue`、
`src/views/System/manage.ts`，19 §五/§六 / 25 §3.6）：用户管理（关键字/启停检索、角色与机构范围展示、
启停用户——平台管理员账号后端拒绝）；角色与权限（角色列表含权限点数与绑定用户数，
**按 `group_code` 分组的权限点勾选授权**，保存前用 `diffPermissions` 预览新增/移除，平台级角色仅平台管理员可改）；
组织机构（`buildOrgTree` 按 `parent_id` 还原层级，父节点缺失时保留为根，展示类型/层级/成员数）；
字典管理（列表含条目数 + 条目明细抽屉）；租户管理（仅平台管理员，含有效成员数与绑定资产数）。
用户创建/编辑、组织与字典编辑属后续实现（页面内有提示条）。

**采集批次页**（`src/api/batch.ts`、`src/views/Batch/List.vue`、`src/views/Batch/Detail.vue`、
`src/views/Batch/status.ts`，18 §3.2 / 25 §3.2）：列表（状态/关键词检索、任务完成率进度条、资产数、
质控运行数）、详情（批次概要 + **资产执行情况**：预期/成功/失败任务与采集记录数）；
**封存/解封**按 `batch:seal` / `batch:unseal` 显示，封存前用 `sealReadiness` 前端预判
（状态需 `capture_completed` 且无 `pending`/`leased`，不满足则禁用并提示原因，最终仍由后端闸口裁决）；
解封原因必填；订阅 SSE `batch_progress` 实时刷新并提示进度阶段。

**导入批次复核页**（`src/views/Qc/PackageRecheck.vue`，`/qc/packages/import/:id`，12 §5.3.3）：
展示批次核验结论与**缺失字段/未同步资产清单**（键为资产编码）+ 字段依赖表；「发起复核」按钮按
`qc_package:recheck` 显示；复核为**重新核验**语义（先同步资产契约再复核），通过后提示清位的对象数，
未通过则提示"标记保留、无法发布"。

**质控模板与规则组页**（`src/views/Qc/Templates.vue`、`src/views/Qc/RuleGroups.vue`，21 §二 / 25 §3.4）：
模板列表（状态/关键字检索、绑定规则数与资产标签、发布/废弃信息、需复核标记）；
规则组列表（逻辑运算、组扣分、成员数与启用数）+ 组成员抽屉（按组内顺序展示成员规则与状态）。
两者当前为**只读**：模板编辑与闭包发布预览、规则组新建/编辑/发布属后续实现（页面内有提示条）。

**质控规则页**（`src/api/qcConfig.ts`、`src/views/Qc/Rules.vue`、`src/views/Qc/RuleDetail.vue`、
`src/components/DiffViewer.vue`，21 §二 / 25 §3.4 / 11 §4.3-§4.5）：
规则列表（状态统计标签、状态/严重度/类型/关键字检索、分页）；规则详情（当前版本元数据 + SQL 模板宏文本 +
**版本历史**切换查看 + **变更历史**时间线）。变更历史读 `GET /audit/objects?obj_type=qc_rule&obj_code=`
（`audit:view`），用 `DiffViewer` 渲染字段级 before/after（新增/修改/删除着色，默认隐藏未变字段），
并展示来源动作、导入批次号与变更原因。无 `audit:view` 权限时该 Tab 显示为禁用占位。
当前为**只读视图**：草稿编辑/试跑/发布/废弃属 21 号写路径，尚未接入（页面顶部有提示条）。

**规则包导入向导**（`src/api/qcPackage.ts`、`src/views/Qc/PackageImport.vue`、`src/views/Qc/wizard.ts`，12 §5.5 / 25 §3.4）：
上传即预览（multipart 或原始包体）→ 展示解析/静态校验/字段核验结论与冲突分析（绿=新建、黄=新版本）+
缺失字段清单 → 策略开关（严格字段核验、允许部分导入、异步执行）→ 确认执行（预览令牌 30 分钟，页面实时倒计时）
→ 进度（SSE `pkg_import_progress` + 作业状态轮询兜底）→ 结果与批次回看；另提供「导出当前包」以便往返验证。
历史批次不含预览令牌，仅可回看结论，再次执行需重新上传预览。

**Agent 监控与管理**（`src/api/agent.ts`、`src/views/Agent/List.vue`，09 §5 / 16 §3 / 25 §3.6）：
列表展示状态、镜像、CPU/内存/磁盘、心跳年龄与实时告警（订阅 SSE `agent_status` 自动刷新）；
资源曲线抽屉按 1/6/24 小时查询 CPU、内存（按总容量同刻度）与 worker 数，用内联 SVG（`SparkLine` +
`utils/chart.ts` 纯函数）绘制，不引入图表库；管理动作：注册码签发（`agent:register`，令牌仅展示一次并提示立即保存）
与吊销（`agent:revoke`，需填原因）。机器面 `/agent/v1/*` 仍由 Nginx 404 隔离，**前端页面 `/agent/list` 不受影响**。

**任务监控**（`src/api/monitor.ts`、`src/views/Task/Monitor.vue`，09 §5 / 14 §4.8 / 25 §3.2）：
Agent 状态面板（CPU 进度条、内存、磁盘、浏览器进程、**心跳年龄**、实时告警标签）订阅 SSE `agent_status` 自动刷新；
任务运行列表（状态过滤、完成/失败计数、耗时、取消需 `task:cancel` 二次确认）；行内「日志」抽屉复用
`LogTimeline` + 运行日志接口并订阅 SSE `task_logs` 增量（按 `run_id` 过滤，断线按游标续传）。

**质控结果与问题**（`src/api/qc.ts`、`src/views/Qc/*`，02 §5 / 25 §3.5）：运行列表（状态色板、耗时计算、
跳转结果页、`qc_run_progress` 实时订阅提示）→ 结果页（运行概要 + 规则汇总：检查数/问题数/通过率/扣分/耗时
+ 该运行的问题列表，可按状态与严重度过滤）→ 问题管理（按运行/资产/状态/严重度检索）；
`field_value` 等敏感值经 `FieldMask` **默认掩码**、点击揭示并提示读取审计（20 §三）。

**SSE 客户端**（`src/api/sse.ts`、`src/composables/useSseChannel.ts`，24 §6.1 / 23）：
不使用原生 `EventSource`，而是 fetch + ReadableStream 自行解析 SSE 帧，因为网关要求
**一次性 ticket**（60s）与 **`since` 游标续传**，且 Node 侧也要能跑（联调用例）。已实现：
ticket 签发（登录态 + 频道权限）→ 订阅 → 解析 `ready` 首帧与业务事件 → 游标随事件推进 →
流结束/出错按指数退避（1s→30s）**重新签发 ticket 并以最新游标重连** → 鉴权类失败立即停止重试并回调
（避免 401 重试风暴）；`close()` 用 `reader.cancel()` 结束连接（不依赖 realm 相关的 AbortSignal）。
运行日志页在此基础上提供"实时订阅"开关与"已断线，正在续传（游标 …）"提示，并按 `hot`/`hot+cold` 标注数据来源。

```bash
cd frontend
npm ci && npm test          # 单元测试（vitest：菜单过滤/权限指令/store/401 单飞/存储容错）
npm run build               # 类型检查（vue-tsc）+ 生产构建
VITE_E2E_API_BASE=http://127.0.0.1:8080/api/v1 npx vitest run src/stores/auth.integration.spec.ts
                            # 前后端联调：真实登录、/me 恢复、失效令牌自动刷新重放
```

## 运维入口（24 §七 / §十五；详见 `deploy/RUNBOOK.md`）

| 目标 | 命令 | 说明 |
| --- | --- | --- |
| PG 逻辑全量备份 | `make backup` | `pg_dump -Fc -Z6` → `.cache/backups/`（含 `.sha256`） |
| 恢复演练（RTO 计量 + 对账） | `make restore-drill` | 恢复到 `rpa_governance_drill`，校验和 → 恢复 → 对账 → 自动清理 |
| 依赖降级演练 | `make drill-degradation` | 停机 Redis/Mongo/PG，核对 24 §七 矩阵（当前基线 18/18 通过） |
| 上线前检查 | `deploy/PRODUCTION-CHECKLIST.md` | §十二/§十四/§十五/§十六/§十九 逐项勾选 |
| 监控配置校验 | `make monitoring-config` | 配置语法 + 告警/看板指标与代码、线上 `/metrics` 交叉校验 |
| 启动监控栈 | `make docker-up-monitoring` | Prometheus/Alertmanager/Grafana（`monitoring` profile，仅绑定 127.0.0.1） |
| 容量基线快照 | `make capacity-snapshot` | PG 库/表/行数/分区、Redis 内存、Mongo 冷层、容器资源（24 §十七） |
| 性能基线压测 | `make capacity-test` | 标准库压测：p50/p95/p99 与 5xx；`CAPACITY_CONCURRENCY/DURATION` 可调 |

**降级语义（实测）**：PG down → 业务接口 5xx fail-closed 且进程不退出；Redis down → 既有会话可用、
新登录 503（不签发不可吊销的 refresh 令牌）、SSE 票据降级为签名票据；Mongo down → 热层日志可查、
热层无数据时显式失败（不静默返回空）。容器级停机演练与进程内故障用例（`tests/integration/degradation_test.go`）互补。

## 本地开发（不使用容器运行后端）

```bash
# 1) 启动依赖（PG15/Redis/Mongo 核心三件套；--profile full 追加 MQ/MinIO/Vault）
make dev-up

# 2) 执行数据库迁移
make migrate-up

# 3) 运行后端（默认 :8080）
make run

# 4) 前端开发服务器（Vite 代理 /api 到本机后端）
cd frontend && npm ci && npm run dev   # http://127.0.0.1:5173

# 5) 健康检查
curl -s localhost:8080/healthz   # 存活
curl -s localhost:8080/readyz    # 就绪（检查 PG/Redis/Mongo）
curl -s localhost:8080/metrics   # Prometheus 指标

# 6) M1 鉴权冒烟 + 集成测试（需 dev-up + migrate-up）
TOKEN=$(curl -s -X POST localhost:8080/api/v1/auth/login -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"Admin@12345"}' | python3 -c 'import sys,json;print(json.load(sys.stdin)["data"]["tokens"]["access_token"])')
curl -s localhost:8080/api/v1/me -H "Authorization: Bearer $TOKEN"
make test-integration
```

## 常用命令

`make help` 查看全部；核心命令：

| 命令 | 说明 |
| --- | --- |
| `make dev-up` / `dev-down` / `dev-reset` | 启停开发依赖 |
| `make migrate-up` / `migrate-down` / `migrate-version` | 迁移（forward-only） |
| `make build` / `run` | 构建 / 运行后端 |
| `make fmt` / `lint` / `test` / `check` | 格式化 / 静态检查 / 单元测试 / 全量检查 |
| `make test-integration` | 集成测试（M1 认证/权限/审计/RLS，需 dev-up + migrate-up） |
| `make docker-build` / `docker-up` / `docker-down` | 镜像构建 / 全栈起停 |
| `make docker-ps` / `docker-logs` / `docker-migrate` | 容器栈状态 / 日志 / 栈内迁移 |
| `make compose-config` | 校验生产编排文件 |

## 离线/受限网络构建说明

本环境无法访问 `proxy.golang.org`，因此：

- Makefile 默认把 Go 模块缓存与构建缓存放在仓库内 `.cache/`（已 gitignore）；
- 首次拉取依赖时设置：`export GOPROXY=https://goproxy.cn,direct GOSUMDB=off`（`go.sum` 仍会记录校验和）；
- 正常联网环境无需上述设置，可直接 `make tidy`。

## 目录结构（后端）

```
backend/
├── cmd/{server,migrate}/        # 入口：HTTP 服务 / 迁移工具
├── configs/                     # config.yaml（结构见 24 §三）
├── internal/
│   ├── api/{router,middleware,handler,dto}/
│   ├── service/                 # 业务服务（M1 起逐步实现）
│   ├── repository/              # 数据访问（pgx）
│   ├── executor/                # 后台作业与周期任务（M3/M6）
│   ├── domain/entity/           # 领域实体
│   ├── config/                  # 配置加载
│   └── pkg/{apperr,logger,database,migrate}/
├── migrations/                  # 0000NN_*.up.sql / .down.sql（编号见 29 号登记）
└── tests/{contract,integration}/ # 契约一致性 / 集成测试
```
