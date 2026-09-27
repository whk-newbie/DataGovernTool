# DGP Agent 运行时（M8）

Python 实现的机器面 Agent，跑通「注册 → 心跳 → 领取任务 → 执行 → 回传结果 → 上报日志」闭环。
**只用标准库**（离线环境无需 pip 安装依赖）。

> 设计对照：`07-agent-multiprocess-runtime-design-revised.md`（运行时/多进程）、
> `14-command-api-contracts.md` §4.3~§4.6（机器面契约）、`16-agent-plane-security.md` §三（注册与凭证）、
> `18-crash-convergence-idempotency.md` §三（租约与收敛）、`11-log-audit-module-design.md` §十二（本地日志缓冲）。

## 目录结构

```
agent/
  dgp_agent/
    config.py     # 环境变量配置（DGP_*）
    client.py     # 机器面 HTTP 客户端（统一包络解包 / 错误分类）
    handlers.py   # 任务处理器注册表（默认 echo，用于链路自检）
    runtime.py    # 主循环：心跳 → 补报 spool → 领取 → 执行 → 提交 → 上报日志
    spool.py      # 日志本地 spool（后端不可用时缓冲，恢复后补报）
    __main__.py   # CLI：run | register | doctor
  tests/          # 离线单测（假后端 http.server，20 个用例）
  scripts/
    e2e_smoke.py  # 打真实后端的一键冒烟验收（13 项断言）
```

## 快速开始

```bash
# 1) 平台侧签发一次性注册码（需 agent:register 权限；Web 界面见「Agent 监控 → 签发注册码」）
curl -s -X POST http://127.0.0.1:8080/api/v1/agents/enrollment \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"tenant_id":1,"agent_name":"browser-pool-01","ttl_minutes":30}'

# 2) 注册并打印 API Key（仅返回一次，请立即保存为 DGP_API_KEY）
DGP_BACKEND_URL=http://127.0.0.1:8080 DGP_AGENT_NAME=browser-pool-01 \
DGP_ENROLLMENT_TOKEN=<上一步的 enrollment_token> python3 -m dgp_agent register

# 3) 自检（配置/凭证/心跳体/处理器/spool）
DGP_API_KEY=<api_key> python3 -m dgp_agent doctor

# 4) 常驻运行（SIGTERM/SIGINT 触发排空退出）
DGP_API_KEY=<api_key> DGP_RUN_ID=<task_run_id> DGP_CAPTURE_BATCH_ID=<batch_id> \
DGP_WORKFLOW_CODE=<wf_code> python3 -m dgp_agent run
```

## 配置（环境变量）

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `DGP_BACKEND_URL` | `http://127.0.0.1:8080` | 后端基址（机器面为 `<基址>/agent/v1`） |
| `DGP_AGENT_NAME` | `local-agent` | Agent 名称（注册时使用） |
| `DGP_ENROLLMENT_TOKEN` | — | 一次性注册码（首次注册用） |
| `DGP_API_KEY` | — | 已签发凭证（优先于注册码，容器重启直接复用） |
| `DGP_RUN_ID` / `DGP_CAPTURE_BATCH_ID` / `DGP_WORKFLOW_CODE` | 0/0/`capture_basic` | 领取任务的维度（须与下发时一致） |
| `DGP_HEARTBEAT_INTERVAL` / `DGP_POLL_INTERVAL` | 10s / 2s | 心跳与轮询节奏 |
| `DGP_SPOOL_DIR` | `~/.dgp-agent/spool` | 日志本地缓冲目录（不可写时自动降级为不落盘） |
| `DGP_ONCE` | `false` | `true` 时只跑一轮后退出（验收/CI 用） |

## 多进程 worker 池（07 §二/§三）

生产形态下 Agent 以「父进程 + N 个 worker 子进程」运行（`python3 -m dgp_agent run`）：

| 角色 | 职责 |
| --- | --- |
| 父进程（监督者） | 心跳（含 `workers` 数组与资源指标）、**聚合上报日志**、spool 兜底、worker 生命周期（拉起/重启/优雅停止） |
| worker 子进程 | 独立循环「**领取 1 条 → 执行处理器 → 提交结果**」，日志与自身统计经队列回传父进程 |

设计要点与实测结论：

1. **日志集中上报**：worker 不直接调 `/agent/v1/logs`，避免连接数随 `process_count` 线性增长，
   也保证 spool 兜底（后端不可用时落盘补报）只有一条实现路径；worker 发现日志队列满时自行落 spool，日志不丢。
2. **并发度 = process_count**：每个 worker 每轮只领 1 条（14 §4.4 租约语义），父进程按槽位聚合
   `tasks_executed/tasks_succeeded/tasks_failed/current_task_id`，随心跳落到 `agent_worker_stats`（14 §4.8）。
3. **run 终态属于正常生命周期**：一次下发跑完后，worker 遇到的 `RUN_ALREADY_TERMINATED`/`RUN_NOT_FOUND`
   等业务错误按「待命」处理（继续轮询），**不计入失败退避、也不退出**——否则父进程会反复重启又立刻退出的
   worker（实测踩到该 churn：修复前 10 秒窗口内出现 3 轮「退出→重启」，修复后重启事件为 0）。
4. **崩溃重启有上限**：worker 因鉴权失败或连续领取异常退出时，父进程按 `DGP_WORKER_RESTART_LIMIT` 重启，
   超过上限则放弃该槽位并打 ERROR（避免无限重启风暴）。
5. **优雅停止**：SIGTERM/SIGINT → 置位停止事件 → worker 跑完当前任务退出 → 父进程最后一次心跳置
   `draining` 并尽力补报 spool（16 §3.3 排空语义）；超过 `DGP_WORKER_STOP_TIMEOUT` 才强制终止。

> 与设计的一处实现取舍：07 §二描述「按下发事件动态 spawn、空队列退避后退出」。当前机器面是**拉取式**
> （worker 主动 claim，没有下发长连接），故采用**常驻 worker 池 + 空队列退避**：并发语义等价，
> 代价是空闲时保留进程；后续接入下发长连接后可平滑切到按需 spawn（协议已按 `worker_id` 维度设计）。

### 多进程相关环境变量

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `DGP_PROCESS_COUNT` | `2` | worker 子进程数（并发执行度） |
| `DGP_IDLE_BACKOFF_MAX` | `10` | 领取失败退避上限（秒） |
| `DGP_MAX_CLAIM_ERRORS` | `5` | 连续领取异常达此数让 worker 退出（父进程按下面上限决定是否重启） |
| `DGP_WORKER_RESTART_LIMIT` | `3` | 单槽位最大重启次数，超过则放弃并告警 |
| `DGP_WORKER_STOP_TIMEOUT` | `30` | 优雅停止时等待 worker 收尾的秒数 |

## 关键语义

- **身份以凭证为准**：请求体不含 `agent_id`，服务端从凭证解析租户与 Agent（16 §3.2）；
  注册码**一次性**，重复注册返回 `AGENT_AUTH_UNAUTHORIZED`。
- **结果提交**：`outcome` 只能是 `succeeded` / `failed`；携带 `queue_item_id + attempt_no + lease_token`
  做租约校验，重复提交由后端幂等处理（14 §4.5）。
- **日志上报失败不丢**：落本地 spool（JSONL），下一轮先补报再领任务；spool 目录不可写时降级为不落盘并告警。
- **排空与收敛**：收到 SIGTERM/SIGINT 后不再领取新任务，退出前尽力补报 spool 并回调 `runs/{id}/complete`。
- **机器面不暴露公网**：容器栈的 Nginx 对 `/agent/v1/*` 返回 404（16 §五），Agent 必须与后端同网络部署。

## 测试与验收

```bash
python3 -m unittest discover -s tests -v          # 离线单测（20 用例，假后端）
python3 scripts/e2e_smoke.py http://127.0.0.1:8080  # 真实后端冒烟（13 项断言；/agent/v1 需可达）
```

`e2e_smoke.py` 覆盖：管理员登录 → 签发注册码 → 注册换 API Key → 注册码一次性 →
心跳 → **发现已发布工作流**（`GET /api/v1/workflows?status=published`）→ 下发任务 →
领取 → 执行（echo）→ 提交结果 → 上报日志 → run 收尾回调 → 平台侧可见（监控视图 + 日志检索）。
