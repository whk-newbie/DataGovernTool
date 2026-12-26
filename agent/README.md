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
    mtls.py       # mTLS 入网：openssl 生成私钥+CSR、证书安全落盘（register --mtls）
    handlers.py   # 任务处理器注册表（默认 echo，用于链路自检）
    external.py   # 通用外部工作流执行桥（配置解析、协议校验、安全边界）
    runtime.py    # 主循环：心跳 → 补报 spool → 领取 → 执行 → 提交 → 上报日志
    spool.py      # 日志本地 spool（后端不可用时缓冲，恢复后补报）
    __main__.py   # CLI：run | register [--mtls] | register-workflow | doctor
  tests/          # 离线单测（假后端 http.server + 本机 openssl）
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

# 5) 注册工作流（元数据 + 输出契约；详见下方「工作流注册（register-workflow）」）
DGP_API_KEY=<api_key> python3 -m dgp_agent register-workflow --file workflow_manifest.json
```

> 生产主方案是 mTLS（16 §4.1）。由后端内部 CA 签发客户端证书的完整入网步骤见下方
> 「mTLS 入网（后端内部 CA 签发客户端证书）」；只需把上面第 1 步的 `auth_type` 设为 `mtls`，
> 第 2 步换成 `register --mtls`。

## 配置（环境变量）

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `DGP_BACKEND_URL` | `http://127.0.0.1:8080` | 后端基址（机器面为 `<基址>/agent/v1`） |
| `DGP_AGENT_NAME` | `local-agent` | Agent 名称（注册时使用） |
| `DGP_ENROLLMENT_TOKEN` | — | 一次性注册码（首次注册用） |
| `DGP_API_KEY` | — | 已签发凭证（优先于注册码，容器重启直接复用） |
| `DGP_AGENT_CERT_DIR` | `~/.dgp-agent/certs` | `register --mtls` 保存 `agent.key`/`agent.crt`/`ca.crt` 的目录（目录 0700） |
| `DGP_RUN_ID` / `DGP_CAPTURE_BATCH_ID` / `DGP_WORKFLOW_CODE` | 0/0/`capture_basic` | 领取任务的维度（须与下发时一致） |
| `DGP_HEARTBEAT_INTERVAL` / `DGP_POLL_INTERVAL` | 10s / 2s | 心跳与轮询节奏 |
| `DGP_SPOOL_DIR` | `~/.dgp-agent/spool` | 日志本地缓冲目录（不可写时自动降级为不落盘） |
| `DGP_ONCE` | `false` | `true` 时只跑一轮后退出（验收/CI 用） |
| `DGP_AGENT_EXTERNAL_WORKFLOWS` / `DGP_AGENT_EXTERNAL_TIMEOUT_SECONDS` / `DGP_AGENT_EXTERNAL_MAX_OUTPUT_BYTES` | 未设置 / `300` / 8 MiB | 通用外部工作流执行桥（详见下节「通用外部工作流执行桥」） |

## 通用外部工作流执行桥（公开桥 + 仓外私有实现）

真实业务工作流往往需要目标系统的代码、地址、凭据与样例，这些**不应进入公开仓库**。Agent 提供
一个通用的外部工作流执行桥：公开代码只负责「按 `workflow_code` 找到并安全调用配置好的外部命令、
按协议收集结果」，具体实现由部署方以私有命令/脚本的形式在仓外提供（本仓库不包含任何具体目标系统信息）。

### 配置（环境变量）

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `DGP_AGENT_EXTERNAL_WORKFLOWS` | 未设置（关闭） | JSON object：`workflow_code -> argv 数组`。`argv[0]` 必须是绝对路径；直接 `exec`，**不经过 shell、不查 PATH** |
| `DGP_AGENT_EXTERNAL_TIMEOUT_SECONDS` | `300` | 单次外部命令超时（正数，秒） |
| `DGP_AGENT_EXTERNAL_MAX_OUTPUT_BYTES` | `8388608`（8 MiB） | 子进程 stdout 字节上限（正整数） |

示例（占位路径，仅示意格式）：

```bash
export DGP_AGENT_EXTERNAL_WORKFLOWS='{
  "example_workflow": [
    "/opt/example/venv/bin/python",
    "/opt/example/private/run_workflow.py",
    "--config",
    "/etc/example/private/config.yaml"
  ]
}'
export DGP_AGENT_EXTERNAL_TIMEOUT_SECONDS=300
export DGP_AGENT_EXTERNAL_MAX_OUTPUT_BYTES=8388608
```

配置校验**严格且显式失败**：非法 JSON、顶层不是对象、`argv` 为空/非字符串数组/含 NUL、`argv[0]` 非绝对路径、
`workflow_code` 为空或含首尾空白、重复 `workflow_code`、超时非正数、上限非正整数，都会在构造
`AgentConfig` 时抛出 `ExternalWorkflowConfigError`；CLI 启动时打印配置错误并以退出码 2 退出，
**不会静默降级**成「全部走本地 handler」。错误消息不回显 argv 元素（避免把参数里的地址/凭据打进日志）。

### 分派规则与生效范围

- 领取任务后沿用现有 `workflow_code` 解析语义：**任务 payload 中的 `workflow_code` 优先，缺省用 `DGP_WORKFLOW_CODE`**；
- 该 `workflow_code` 在 `DGP_AGENT_EXTERNAL_WORKFLOWS` 映射中 → 执行对应外部命令；
- 不在映射中 → 继续走现有本地 handler（注册表未注册时回退 `echo`），行为不变；
- 分派接在共用执行路径 `worker.execute_task` 上，配置随 `AgentConfig` 传入 worker 子进程，
  因此**单进程（`DGP_ONCE`/`run_once`）与多 worker 池（`worker_main`）都生效**，无需额外开关；
- `python3 -m dgp_agent doctor` 的 `external_workflows` 字段只展示启用状态、workflow_code 列表与限额，不展示 argv。

### 执行协议

stdin 写入任务 payload 的 JSON（UTF-8）；子进程必须把**单个 JSON object** 写到 stdout：

```json
{
  "success": true,
  "source_data": {"record_id": "R-1"},
  "source_system": "external-source",
  "source_record_id": "R-1",
  "error_message": "",
  "logs": [
    {"level": "info", "message": "采集完成", "metadata": {"record_id": "R-1"}}
  ]
}
```

- `success` 必填且必须是布尔值；`source_data` 必须是对象；`source_system`/`source_record_id`/`error_message`
  必须是字符串；`logs` 必须是数组；
- `logs` 逐条做基本结构校验（`level`/`message` 为字符串、`metadata` 为对象，缺省 `{}`）：只有通过校验的条目
  会被转发，额外字段不透传，未通过校验的条目被丢弃并只记录丢弃条数（不记录内容）；
- 最小输出 `{"success": true}` 合法（其余字段取空默认值）；`success=false` 且未给 `error_message` 时由桥补受控兜底描述；
- 失败映射（全部返回失败的 `TaskOutcome`，**不会让 worker 崩溃**）：
  - 非零退出 → `外部工作流执行失败（退出码 N）`（即使 stdout 输出了合法成功 JSON 也以退出码为准）；
  - 超时 → `外部工作流执行超时`；
  - 非法 JSON / 不是单个 JSON object / 字段类型不符 → 受控协议错误描述；
  - stdout 超过 `DGP_AGENT_EXTERNAL_MAX_OUTPUT_BYTES` → `外部工作流输出超过大小上限`
    （读取过程中即判定并终止子进程，不是读完再截断；恰好等于上限允许）；
  - 无法启动（路径不存在、无执行权限等）→ `外部工作流启动失败`；
- 超时与 stdout 上限在读取过程中生效；子进程以独立进程组启动（POSIX），超时/超限会 `SIGKILL` 整个进程组
  并回收，避免遗留孤儿进程或卡死 worker。

### 安全边界

1. **不经过 shell**：argv 直接 `exec`，不拼接命令字符串；shell 元字符/引号按字面传入，不会被执行；
2. **平台日志与错误消息只含受控信息**：任务 payload、子进程 stdout 原文、raw stderr、argv（可能含地址/凭据）
   都不会写入平台日志或任务 `error_message`；错误消息只使用固定受控描述（必要时仅含退出码）；
3. **stderr 不转发**：子进程 stderr 只在本地被排空丢弃（防止管道写满阻塞），不保存、不上报；
4. **logs 白名单**：平台日志只包含外部命令自己返回且通过基本结构校验的 `logs` 字段；
5. **凭据建议**：不要把长期凭据直接写进 argv（进程列表对其他用户可见）；推荐私有脚本自行从只读挂载、
   环境变量或密钥管理读取。桥本身不读取、不记录外部命令的配置内容；
6. **部署隔离**：外部命令以 Agent 进程同一用户运行，应限制其可执行文件与配置目录权限（例如仅 Agent 用户可读），
   并把私有实现放在公开仓库与镜像之外（通过只读卷挂载）。

## 工作流注册（register-workflow）

工作流上线前需要把工作流元数据与输出契约（`output_schema`）注册到平台。Agent 提供通用命令：

```bash
python3 -m dgp_agent register-workflow --file workflow_manifest.json
# 简写：python3 -m dgp_agent register-workflow -f workflow_manifest.json
```

命令只做三件事：读取 UTF-8 JSON object manifest → 调用 `POST /agent/v1/workflows/register`
（Agent 鉴权/mTLS 沿用现有机器面配置）→ 把响应的安全摘要输出到 stdout。**不包含任何目标特定逻辑**：
字段解释、契约草稿/发布、变更分级与 DDL 全部由后端治理流程负责；manifest 内容原样上报，客户端不补字段、
不改写、不做目标特定校验。身份与租户由 Agent 凭证解析，请求体不携带自报 `agent_id`/`tenant_id`。

### manifest 示例（占位内容）

`workflow_manifest.json` 必须是 UTF-8 JSON object。`workflow_code`、`workflow_version`、`output_schema`
为必填，常用字段如下（合法取值与校验以平台接口契约为准）：

```json
{
  "workflow_code": "example_workflow",
  "workflow_version": "1.0.0",
  "name": "示例工作流",
  "category": "example_category",
  "task_kind": "capture",
  "execution_mode": "browser",
  "browser_engine": "playwright",
  "session_scope": "task",
  "output_schema": {
    "asset_code": "example_asset",
    "asset_name": "示例资产",
    "fields": [
      {"field_code": "field_a", "field_type": "string", "max_length": 64, "is_nullable": false},
      {"field_code": "field_b", "field_type": "string", "max_length": 32, "is_nullable": true}
    ]
  }
}
```

还支持可选字段 `description`、`input_schema`、`agent_capability`、`retry_policy`、`timeout_policy`
等（详见后端接口契约）。上例全部为**占位字段/占位资产**，仅示意结构；真实 `output_schema` 由部署方
在仓外维护，与「通用外部工作流执行桥」遵循同一边界（公开仓库不包含任何具体目标系统信息）。

### 注册语义

1. **HTTP 200 只表示"注册被受理"**：契约已发布时工作流版本为 `published`；契约处于
   draft/submitted/review（待审）时同样返回 200，但响应中 `workflow_version_status=draft`、
   `requires_review=true`，此时不会产生已发布工作流版本（未发布版本不可被下发调度）；
2. **契约审批后重跑同一命令完成升版**：平台侧完成契约发布后，重新执行同一条
   `register-workflow --file ...` 命令即可把该工作流版本升为 `published`；同一请求重复注册是幂等的，
   不会产生重复版本或新的契约版本；
3. **已发布版本 schema 不可变**：对已发布的工作流版本改动 `output_schema`，后端返回 409 且不改动既有
   资产契约/工作流；需要变更 schema 时请使用新的 `workflow_version`，并按错误信息处理；
4. 退出码：受理成功（**含 draft / `requires_review=true`**）为 `0`；本地 manifest 错误（文件缺失、
   非法 UTF-8/JSON、顶层非 object）、Agent 配置非法或凭证错误为 `2`；后端业务错误（如 409 冲突、
   网络不可达）为 `1`。draft 场景会在 stderr 打印重跑提示，stdout 保持纯 JSON。

### 输出摘要（安全白名单）

stdout 为单行 JSON，只输出白名单中的标量字段（响应中存在才输出）：
`workflow_code`、`workflow_name`、`workflow_definition_id`、`workflow_version_id`、`workflow_version`、
`workflow_version_status`、`execution_mode`、`browser_engine`、`asset_id`、`asset_code`、
`contract_version_id`、`contract_version`、`contract_status`、`auto_published`、`requires_review`、
`binding_id`、`binding_type`、`is_required`。

示例（占位值，draft 场景）：

```json
{"workflow_code":"example_workflow","workflow_name":"example_workflow","workflow_definition_id":11,"workflow_version_id":21,"workflow_version":"1.0.0","workflow_version_status":"draft","execution_mode":"browser","browser_engine":"playwright","asset_id":31,"asset_code":"example_asset","contract_version_id":41,"contract_version":"1.0","contract_status":"draft","auto_published":false,"requires_review":true,"binding_id":51,"binding_type":"produce","is_required":true}
```

`output_schema` 等字段定义不会出现在摘要里；未知响应字段也不会被透传。

### 权限与安全边界

- 机器面端点要求**已注册且未吊销/未 offline** 的 Agent 身份（`DGP_API_KEY` 或 mTLS 客户端证书，
  与现有机器面一致）；`/agent/v1/*` 不暴露公网（部署边界见「机器面 mTLS」与「引导入口安全」）；
- manifest 中的 `output_schema` 是业务元数据，**不要把凭据/密钥写进 manifest**；CLI 不打印 manifest
  正文，解析失败只报告行/列，不回显文件内容；
- stdout 仅输出白名单安全摘要；错误消息只含错误码、后端业务消息与 trace_id，不包含 `Authorization`
  头、API Key 或证书/私钥正文；`-v` 调试日志同样不打印请求体与凭据；
- 客户端不做目标特定的字段解释或校验，也不在本地保存 manifest；工作流元数据与契约的落库、审批、
  DDL 均由后端负责（注册本身不直接建表/改表）。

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

## 日志 spool：配额与限速（11 §十二）

后端不可用时日志落本地 JSONL 批次（`<spool_dir>/<时间戳>-<序号>.jsonl`），恢复后补报、成功即删。
**四道空间闸 + 一道时间闸**，避免"日志兜底"本身变成故障：

| 变量 | 默认 | 作用 |
| --- | --- | --- |
| `DGP_SPOOL_MAX_BATCHES` | 200 | 批次数上限 |
| `DGP_SPOOL_MAX_BYTES` | 64 MiB | 目录总字节上限（与批次数双约束，先到者淘汰） |
| `DGP_SPOOL_MAX_BATCH_BYTES` | 4 MiB | 单批次上限：超限**按条截断**（保留尽可能多日志）并计数 |
| `DGP_SPOOL_MIN_FREE_BYTES` | 256 MiB | 磁盘余量下限：低于则**停止落盘**并计数告警（宁可丢兜底，也不能写满节点磁盘） |
| `DGP_SPOOL_REPLAY_INTERVAL` | 5 s | 补报最小间隔；连续失败按 2 倍指数退避（上限 60 s） |
| `DGP_SPOOL_REPLAY_MAX_BATCHES` | 5 | 每轮最多补报批次数（不让补报拖慢主循环） |

行为要点：

1. **一律丢最旧**：新日志价值高于旧日志（排障看的是最近一次运行）；每次丢弃/截断都计数。
2. **计数器随心跳上报**：`spool_batches/spool_entries/spool_bytes/spool_enabled`（可选
   `spool_dropped_batches/spool_dropped_entries/spool_trimmed_entries/spool_replay_failures`）。
   **静默丢日志是不可接受的**——平台侧据此告警"某 Agent 的日志兜底已在丢数据"。
3. **写入原子化**：先写 `.tmp` 再 `os.replace`，进程被杀不会留下半截批次；补报时仍会跳过损坏行。
4. **崩溃恢复**：进程重启后先扫描目录（`rescan`）把已有积压计入配额，否则新进程会以为目录是空的。
5. **失败保留**：补报失败**不删**批次（磁盘是最后一道防线），只退避重试。
6. `python3 -m dgp_agent doctor` 会打印 `spool` 现状与 `spool_limits`，是排查磁盘问题的第一入口。

## 机器面 mTLS（16 §4.1：生产主方案）

Agent 支持用**客户端证书**证明身份（无需 API Key）：

| 变量 | 说明 |
| --- | --- |
| `DGP_AGENT_TLS_CERT` | 客户端证书（PEM） |
| `DGP_AGENT_TLS_KEY` | 客户端私钥（PEM，容器里应为 0400/挂载只读） |
| `DGP_AGENT_TLS_CA` | 服务端证书的签发 CA（用于校验后端身份；缺省用系统信任库） |
| `DGP_AGENT_TLS_INSECURE_SKIP_VERIFY` | 仅本地自签调试；开启会打 WARNING（关掉校验等于"加密但不可信"） |

行为要点：

1. **三者齐备即启用 HTTPS + 双向认证**（`ssl.SSLContext` + `load_cert_chain`，纯标准库）；
2. **mTLS 下不需要也不发送 `Authorization` 头**——身份来自证书指纹，后端按
   `agents.cert_fingerprint` 解析；配置了证书时 `DGP_API_KEY` 可留空；
3. 后端若开启 mTLS 且关闭 token 回退（默认），不带证书的请求会在 **TLS 握手阶段**被拒；
4. 证书有两种来源（都通过 `agents.cert_fingerprint` 解析身份）：
   - **后端内部 CA 签发（推荐，M8 已实现）**：平台签发 `auth_type=mtls` 的注册码 →
     Agent 执行 `register --mtls` 提交 CSR → 后端返回客户端证书并自动写入
     `cert_fingerprint/cert_serial/cert_not_after/auth_type=mtls`（见下一节）；
   - **外部签发**：证书由 cert-manager/Vault/`scripts/gen-agent-mtls-certs.sh` 在集群外签发，
     指纹经 `POST /api/v1/agents/{id}/certificate` 绑定（16 §4.1 兼容路径）。

> ⚠️ 实测教训：用 `openssl req -x509` 生成 CA 时**必须**带
> `basicConstraints=critical,CA:TRUE` 与 `keyUsage=critical,keyCertSign,cRLSign`（RFC 5280）。
> 缺了 keyUsage 时 Go 的 `crypto/x509` 会接受、而 OpenSSL 3.x / Python `ssl` 会直接拒绝，
> 表现为 Agent 报 `CERTIFICATE_VERIFY_FAILED: CA cert does not include key usage extension`
> 而 Go 侧客户端却握手成功——极易误判为 Agent 侧问题。仓库脚本已按此修正。

## mTLS 入网（后端内部 CA 签发客户端证书，16 §3.1/§4.1）

后端持有内部签发 CA 的私钥（仅从文件/secret 挂载读取），Agent 在本机生成私钥与 CSR，
由后端用同一套 CA 签发客户端证书；证书 CN 固定为注册码绑定的 `agent_name`（不采信 CSR 自报身份），
KeyUsage 仅 `digitalSignature`、ExtKeyUsage 仅 `clientAuth`、BasicConstraints `CA:FALSE`，
有效期默认约 1 年（`auth.agent.cert_validity`，默认 `8760h`）。

### 前提

1. 后端配置（与机器面 TLS 校验共用同一套 CA，16 §4.1）：
   - `auth.agent.mtls_enabled: true`
   - `auth.agent.ca_cert_path`：CA 证书（同时是机器面 TLS 的 `ClientCAs` 信任根）
   - `auth.agent.ca_key_path`：**同一 CA 的私钥路径**（仅挂载 secret 文件，权限 0600；禁止写进配置正文/仓库/数据库）
   - `server.agent_tls_addr`（如 `:8443`）+ `auth.agent.server_cert_path/server_key_path`，
     或由受信前置终止 TLS 并开启 `auth.agent.trusted_proxy_header` 透传 `X-Agent-Cert-Fingerprint`；
   - 对应环境变量：`DGP_AUTH_AGENT_MTLS_ENABLED` / `DGP_AUTH_AGENT_CA_CERT_PATH` /
     `DGP_AUTH_AGENT_CA_KEY_PATH` / `DGP_AUTH_AGENT_CERT_VALIDITY` 等（见 `backend/configs/config.yaml`）。
   未配置 CA 或未启用 mTLS 时，签发 `auth_type=mtls` 注册码会返回 503 与可操作错误；token 注册不受影响。
2. 平台签发**一次性 mTLS 注册码**（`auth_type=mtls`；Web「Agent 管理」页选择 mTLS，或 API 指定）：

```bash
curl -s -X POST http://127.0.0.1:8080/api/v1/agents/enrollment \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"tenant_id":1,"agent_name":"browser-pool-01","auth_type":"mtls","ttl_minutes":15}'
```

3. **Agent 主机需要 `openssl` 命令**（仅入网时用于 `openssl req` 生成 RSA 2048 私钥与 CSR；
   Agent 运行时仍只用 Python 标准库，不需要 openssl/pip）。缺失时 `register --mtls` 会以退出码 2
   给出清晰错误，且不会落盘任何凭证。

### 步骤

```bash
# 1) 在 Agent 主机执行 mTLS 入网。此时 Agent 还没有客户端证书，须走**引导入口**
#    （后端内网 8080 的 /agent/v1/register，无客户端证书要求；生产由网络 ACL 限制仅 Agent 网络可达）。
DGP_BACKEND_URL=http://backend:8080 \
DGP_AGENT_NAME=browser-pool-01 \
DGP_ENROLLMENT_TOKEN=<上一步的 enrollment_token> \
  python3 -m dgp_agent register --mtls

# 输出（stdout）为摘要 JSON（不含私钥/证书正文）；stderr 打印后续运行所需环境变量：
#   export DGP_AGENT_TLS_CERT=.../agent.crt
#   export DGP_AGENT_TLS_KEY=.../agent.key
#   export DGP_AGENT_TLS_CA=.../ca.crt

# 2) 保存上述环境变量后运行（mTLS 身份，无需 DGP_API_KEY）
export DGP_AGENT_TLS_CERT=~/.dgp-agent/certs/agent.crt
export DGP_AGENT_TLS_KEY=~/.dgp-agent/certs/agent.key
export DGP_AGENT_TLS_CA=~/.dgp-agent/certs/ca.crt
DGP_BACKEND_URL=https://backend:8443 DGP_AGENT_NAME=browser-pool-01 \
DGP_RUN_ID=<task_run_id> DGP_CAPTURE_BATCH_ID=<batch_id> DGP_WORKFLOW_CODE=<wf_code> \
  python3 -m dgp_agent run
```

> 引导入口与运行入口不同：**首次注册**走无客户端证书要求的引导入口（内网 `:8080`，
> 只用一次性注册码防护）；**运行期**走机器面 mTLS 端口（`:8443`，`RequireAndVerifyClientCert`）。
> 若部署上必须让引导注册也走 HTTPS（例如 `:8443` 配置 `allow_token_fallback: true` 使客户端证书可选），
> 可在入网时只设置 `DGP_AGENT_TLS_CA=<ca.crt>`（无需客户端证书/私钥）用于校验服务端证书。

行为要点：

1. **产物与权限**：默认写入 `~/.dgp-agent/certs`（`DGP_AGENT_CERT_DIR` 可覆盖）：`agent.key`（0600）、
   `agent.crt`（0644）、`ca.crt`（0644），目录 0700；临时工作目录用完即删。
2. **私钥不出本机**：注册请求只上传 CSR（仅公钥）；私钥/证书正文不打印、不写日志；
   stdout 摘要只包含路径与序列号/指纹/过期时间。
3. **注册码一次性**：无效 CSR、错误租户（请求 `tenant_id` 与注册码不匹配）、`agent_name` 不匹配、
   CA 不可用都不会消耗注册码；成功注册后复用注册码返回 `AGENT_AUTH_UNAUTHORIZED`（已使用/不存在）。
   mTLS 注册成功后后端不返回 API Key（若误用 token `register` 会提示改用 `register --mtls`）。
4. **证书续期**：当前证书认证下可调 `POST /agent/v1/certificate/renew`（需携带当前客户端证书，
   body `{"csr_pem":"..."}`）；成功后新指纹生效、旧证书立即失效。Agent CLI 的自动续期/到期提醒列为后续
   （`cert_not_after` 已随注册响应与心跳可见，可供平台侧提前提醒）。
5. **镜像依赖**：`agent/Dockerfile` **不安装 openssl**（保持纯标准库与离线可构建）；`register --mtls`
   在带 openssl 的入网主机/一次性容器中执行，运行时镜像只需通过 `DGP_AGENT_TLS_CERT/KEY/CA`
   （或只读挂载 `/etc/dgp/certs`）使用已签发证书。若必须在镜像内入网，需在构建时从基础镜像源
   安装 openssl 并重新验证离线构建（会增大镜像并引入系统包依赖，不推荐）。
6. **引导入口安全**：`/agent/v1/register` 是无凭证引导接口（仅靠一次性注册码防护，16 §3.1），
   不能暴露公网；生产 compose 中 Agent 与后端同内网直连，Nginx 对 `/agent/v1/*` 返回 404（16 §五）。

## 容器镜像（24 §12.1）

`agent/Dockerfile`（纯标准库、非 root、无监听端口）：

```bash
make agent-image                                   # 默认 python:3.13-slim 基础镜像
AGENT_BASE_IMAGE=<本地可用 python 镜像> make agent-image   # 离线/内网环境
docker run --rm dgp-agent:dev doctor               # 探针自检（镜像 HEALTHCHECK 同款）
```

镜像内已带 `python3 -m dgp_agent doctor` 健康检查（Agent 无 HTTP 端口，故不用 httpGet 探针），
证书目录 `/etc/dgp/certs` 预留只读挂载点；镜像**不包含任何凭证**。

## 关键语义

- **身份以凭证为准**：请求体不含 `agent_id`，服务端从凭证解析租户与 Agent（16 §3.2）；
  注册码**一次性**，重复注册返回 `AGENT_AUTH_UNAUTHORIZED`。
- **工作流注册**：`register-workflow --file <manifest.json>` 只上报元数据与 `output_schema`，200 可能是
  draft 受理；契约发布后重跑同一命令升版；已发布版本改 schema 返回 409（详见「工作流注册」）。
- **结果提交**：`outcome` 只能是 `succeeded` / `failed`；携带 `queue_item_id + attempt_no + lease_token`
  做租约校验，重复提交由后端幂等处理（14 §4.5）。
- **日志上报失败不丢**：落本地 spool（JSONL），下一轮先补报再领任务；spool 目录不可写时降级为不落盘并告警。
- **排空与收敛**：收到 SIGTERM/SIGINT 后不再领取新任务，退出前尽力补报 spool 并回调 `runs/{id}/complete`。
- **机器面不暴露公网**：容器栈的 Nginx 对 `/agent/v1/*` 返回 404（16 §五），Agent 必须与后端同网络部署。

## 测试与验收

```bash
python3 -m unittest discover -s tests -v          # 离线单测（假后端；mTLS 入网用例需本机 openssl，缺失自动跳过）
python3 -m unittest discover -s tests -p 'test_external.py' -v  # 仅外部工作流桥用例（占位命令为本机 Python 脚本）
python3 -m unittest discover -s tests -p 'test_workflow_register.py' -v  # 仅工作流注册客户端/CLI 用例
python3 scripts/e2e_smoke.py http://127.0.0.1:8080  # 真实后端冒烟（13 项断言；/agent/v1 需可达）
```

`e2e_smoke.py` 覆盖：管理员登录 → 签发注册码 → 注册换 API Key → 注册码一次性 →
心跳 → **发现已发布工作流**（`GET /api/v1/workflows?status=published`）→ 下发任务 →
领取 → 执行（echo）→ 提交结果 → 上报日志 → run 收尾回调 → 平台侧可见（监控视图 + 日志检索）。
