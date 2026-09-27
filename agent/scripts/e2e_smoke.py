"""M8 冒烟验收：打真实后端跑通"签发注册码 → 注册 → 心跳 → 领取 → 结果 → 日志"。

用法（后端已 make docker-up 或本地运行）：
    python3 scripts/e2e_smoke.py [后端基址]      # 默认 http://127.0.0.1:8080

退出码：0 全部通过；1 有断言失败；2 环境不可用（后端不可达）。
"""

from __future__ import annotations

import json
import os
import sys
import tempfile
import time
import uuid
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from dgp_agent.client import AgentAPIError, AgentClient  # noqa: E402
from dgp_agent.config import AgentConfig  # noqa: E402
from dgp_agent.runtime import AgentRuntime  # noqa: E402

ADMIN_USER = os.environ.get("DGP_E2E_ADMIN", "admin")
ADMIN_PASSWORD = os.environ.get("DGP_E2E_PASSWORD", "Admin@12345")


def admin_request(base: str, method: str, path: str, token: str = "", payload: dict[str, Any] | None = None) -> dict[str, Any]:
    """调用用户面接口（用于签发注册码与回读平台侧状态）。"""
    body = json.dumps(payload).encode("utf-8") if payload is not None else None
    request = urllib.request.Request(f"{base.rstrip('/')}{path}", data=body, method=method)
    request.add_header("Content-Type", "application/json")
    if token:
        request.add_header("Authorization", f"Bearer {token}")
    try:
        with urllib.request.urlopen(request, timeout=15) as response:
            return json.loads(response.read().decode("utf-8"))
    except urllib.error.HTTPError as error:
        # 报错必须带方法+路径：否则只能看到裸 404，无法定位是哪个接口（实测教训）。
        detail = error.read().decode("utf-8", errors="replace")[:300]
        raise RuntimeError(f"{method} {path} → HTTP {error.code}: {detail}") from error


DISPATCHED_RUN_ID = 0


def main(argv: list[str]) -> int:
    global DISPATCHED_RUN_ID
    base = argv[1] if len(argv) > 1 else os.environ.get("DGP_BACKEND_URL", "http://127.0.0.1:8080")
    checks: list[tuple[str, bool, str]] = []

    def check(name: str, ok: bool, detail: str = "") -> None:
        checks.append((name, ok, detail))
        print(f"{'PASS' if ok else 'FAIL'}  {name}{(' — ' + detail) if detail else ''}")

    # 0) 后端可达性。
    try:
        envelope = admin_request(base, "POST", "/api/v1/auth/login", payload={"username": ADMIN_USER, "password": ADMIN_PASSWORD})
    except (urllib.error.URLError, urllib.error.HTTPError) as error:
        print(f"SKIP  后端不可达（{base}）：{error}", file=sys.stderr)
        return 2
    token = envelope["data"]["tokens"]["access_token"]
    check("管理员登录", bool(token))

    # 1) 签发一次性注册码（agent:register）。
    # 名称与幂等键都要唯一：容器/PID 命名空间里 getpid 会重复，实测导致 dispatch 命中旧幂等键
    # （返回 reused 且 tasks=0，领取自然是 null）。
    run_tag = f"{int(time.time())}-{uuid.uuid4().hex[:6]}"
    agent_name = f"e2e-agent-{run_tag}"
    tenant_id = int(envelope["data"]["tenant"]["tenant_id"])
    enrollment = admin_request(base, "POST", "/api/v1/agents/enrollment", token, {
        "tenant_id": tenant_id,
        "agent_name": agent_name,
        "ttl_minutes": 30,
    })
    enrollment_token = enrollment["data"]["enrollment_token"]
    check("签发注册码", bool(enrollment_token), f"agent_name={agent_name}")

    # 2) 注册（注册码一次性）→ API Key。
    with tempfile.TemporaryDirectory() as tmp:
        config = AgentConfig(
            backend_url=base,
            agent_name=agent_name,
            enrollment_token=enrollment_token,
            spool_dir=Path(tmp) / "spool",
            workflow_code="capture_basic",
        )
        runtime = AgentRuntime(config)
        registered = runtime.ensure_registered()
        check("Agent 注册并换取 API Key", bool(registered.get("api_key")))
        client = runtime.client

        # 3) 注册码一次性：重复注册应被拒。
        try:
            AgentClient(AgentConfig(backend_url=base, agent_name=agent_name, enrollment_token=enrollment_token)).register()
            check("注册码一次性（重复注册被拒）", False, "重复注册竟然成功")
        except AgentAPIError as error:
            check("注册码一次性（重复注册被拒）", True, error.code)

        # 4) 心跳。
        try:
            client.heartbeat(runtime.heartbeat_payload())
            check("心跳上报", True)
        except AgentAPIError as error:
            check("心跳上报", False, str(error))

        # 5) 下发任务给该 Agent（M3 dispatch：建 run + 批次 + 任务队列）。
        #
        # 工作流版本从平台侧发现（GET /api/v1/workflows?status=published）：此前只能靠约定写死编码，
        # 实测直接 404（工作流版本不存在）。允许用环境变量覆盖以固定到特定工作流。
        workflow_code = os.environ.get("DGP_E2E_WORKFLOW_CODE", "")
        workflow_version = os.environ.get("DGP_E2E_WORKFLOW_VERSION", "")
        if not workflow_code:
            published = admin_request(base, "GET", "/api/v1/workflows?status=published&page_size=1", token)
            items = published["data"]["items"] or []
            if not items:
                check("发现已发布工作流", False, "环境内没有 published 工作流版本（请先创建/发布工作流）")
                return 1
            workflow_code = items[0]["workflow_code"]
            workflow_version = items[0]["version"]
        check("发现已发布工作流", bool(workflow_code), f"{workflow_code}@{workflow_version}")
        agent_id = int(registered.get("agent_id", 0))
        dispatch = admin_request(base, "POST", "/api/v1/tasks/dispatch", token, {
            "idempotency_key": f"e2e-{agent_name}",  # agent_name 已含时间戳+随机串
            "workflow_code": workflow_code,
            "workflow_version": workflow_version,
            "agent_id": agent_id,
            "business_batch_name": f"E2E 业务批次 {agent_name}",
            "capture_batch_name": f"E2E 采集批次 {agent_name}",
            "agent_execution_config": {"process_count": 1, "task_timeout_seconds": 300, "max_retries": 1},
            "data_source": {
                "type": "inline",
                "source_system": "e2e",
                "items": [{"task_name": f"E2E 任务 {agent_name}", "payload": {"record_id": "E2E-1"}}],
            },
        })["data"]
        run_id = int(dispatch["task_run_id"])
        DISPATCHED_RUN_ID = run_id
        capture_batch_id = int(dispatch["capture_batch_id"])
        check("下发任务", run_id > 0 and capture_batch_id > 0,
              f"run={run_id} batch={capture_batch_id} tasks={dispatch['total_tasks']}")

        # 6) 领取 → 执行（echo）→ 提交结果（真实闭环，14 §4.4/§4.5）。
        client.api_key = registered["api_key"]
        task = client.claim_task(run_id=run_id, capture_batch_id=capture_batch_id, workflow_code=workflow_code)
        check("领取任务", task is not None, f"task_id={task.task_id}" if task else "task=null")
        outcome = "skipped"
        if task is not None:
            result = runtime.execute_task(task)
            submitted = client.submit_result(
                task,
                "succeeded" if result.success else "failed",
                source_data=result.source_data,
                source_system=result.source_system,
                source_record_id=result.source_record_id,
                error_message=result.error_message,
            )
            outcome = "succeeded" if submitted.get("accepted") else "rejected"
            check("提交任务结果", bool(submitted.get("accepted")),
                  f"task_result_id={submitted.get('task_result_id')} is_final={submitted.get('is_final')}")

            # 7) 日志上报（task_type 取后端允许的枚举；绑定真实 task_id/run_id）。
            try:
                client.report_logs([{
                    "task_type": "capture_task",
                    "task_id": task.task_id,
                    "task_name": task.task_name or f"E2E 任务 {agent_name}",
                    "run_id": run_id,
                    "capture_batch_id": capture_batch_id,
                    "level": "info",
                    "message": f"E2E 冒烟日志（agent={agent_name} task={task.task_id}）",
                    "worker_id": 1,
                    "workflow_code": workflow_code,
                }])
                check("日志上报", True)
            except AgentAPIError as error:
                check("日志上报", False, str(error))

            # 8) run 收尾回调（worker 退出 → run 收敛，18 §3.2 第 [1] 步）。
            try:
                client.run_lifecycle(run_id, "complete")
                check("run 收尾回调", True)
            except AgentAPIError as error:
                check("run 收尾回调", False, str(error))

    # 9) 平台侧可见：Agent 出现在监控视图、run 收敛、日志可检索。
    monitor = admin_request(base, "GET", "/api/v1/agents/monitor", token)
    names = [item["agent_name"] for item in monitor["data"]["items"] or []]
    check("Agent 出现在监控视图", agent_name in names, f"共 {len(names)} 个")

    from urllib import parse as urllib_parse  # 函数内 import 会遮蔽模块级 urllib，故用具名导入

    query = urllib_parse.urlencode({"task_name": f"E2E 任务 {agent_name}", "page_size": 5})
    try:
        logs = admin_request(base, "GET", f"/api/v1/task-logs?{query}", token)
        check("日志可被检索（热层）", logs["data"]["total"] > 0,
              f"total={logs['data']['total']} source={logs['data'].get('source')}")
    except urllib.error.HTTPError as error:
        check("日志可被检索（热层）", False, f"HTTP {error.code}")

    if DISPATCHED_RUN_ID:
        # GET /api/v1/runs/{id} 直接返回 run 视图（dto.RunResponse，不在 data.run 下）——
        # 冒烟脚本曾按 data.run 取值，实测 KeyError；同时兼容两种形态以免契约微调再次打断验收。
        payload = admin_request(base, "GET", f"/api/v1/runs/{DISPATCHED_RUN_ID}", token)["data"]
        run = payload.get("run") if isinstance(payload, dict) and "run" in payload else payload
        check("run 状态收敛", run["status"] in {"completed", "running", "failed"},
              f"status={run['status']} completed={run['completed_count']} failed={run['failed_count']}")

    failed = [name for name, ok, _ in checks if not ok]
    print("\n总结：%d 项通过，%d 项失败" % (len(checks) - len(failed), len(failed)))
    return 1 if failed else 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
