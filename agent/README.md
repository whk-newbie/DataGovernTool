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
