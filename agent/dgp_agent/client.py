"""机器面 HTTP 客户端（14 §4.3~§4.6；只用标准库 urllib）。

约定与后端一致：
    - 响应统一包络 `{code, message, trace_id, details, data}`；code != OK 抛 `AgentAPIError`（含 trace_id）；
    - 401/403 → `AgentAuthError`（凭证失效或越权，需重新注册/排查）；
    - 409 → 由调用方按业务语义处理（如租约冲突、重复提交）。
"""

from __future__ import annotations

import json
import urllib.error
import urllib.request
from dataclasses import dataclass
from typing import Any

from .config import AgentConfig


class AgentAPIError(RuntimeError):
    """机器面业务错误（保留 code/trace_id 便于定位）。"""

    def __init__(self, code: str, message: str, trace_id: str = "", status: int = 0) -> None:
        super().__init__(f"{code}: {message}" + (f" (trace_id={trace_id})" if trace_id else ""))
        self.code = code
        self.message = message
        self.trace_id = trace_id
        self.status = status


class AgentAuthError(AgentAPIError):
    """凭证类错误（401/403 或后端返回 AUTH_* 码）。"""


@dataclass
class ClaimedTask:
    """领取到的任务（14 §4.4 TaskItem）。"""

    task_id: int
    attempt_no: int
    lease_token: str
    lease_expires_at: str
    payload: dict[str, Any]
    task_name: str = ""


class AgentClient:
    """机器面客户端：注册、心跳、领取、结果提交、日志上报、run 生命周期回调。"""

    def __init__(self, config: AgentConfig) -> None:
        self.config = config
        self.api_key = config.api_key

    # ---------- 基础请求 ----------

    def _request(
        self,
        method: str,
        path: str,
        payload: dict[str, Any] | None = None,
        *,
        authorized: bool = True,
    ) -> dict[str, Any]:
        url = f"{self.config.machine_base()}{path}"
        body = json.dumps(payload).encode("utf-8") if payload is not None else None
        request = urllib.request.Request(url, data=body, method=method)
        request.add_header("Content-Type", "application/json")
        request.add_header("Accept", "application/json")
        if authorized:
            if not self.api_key:
                raise AgentAuthError("AGENT_NO_CREDENTIAL", "缺少 API Key：请先注册或配置 DGP_API_KEY")
            request.add_header("Authorization", f"Bearer {self.api_key}")

        try:
            with urllib.request.urlopen(request, timeout=self.config.http_timeout) as response:
                raw = response.read().decode("utf-8")
                status = response.status
        except urllib.error.HTTPError as error:  # 4xx/5xx：后端仍返回统一包络
            raw = error.read().decode("utf-8", errors="replace")
            status = error.code
        except urllib.error.URLError as error:  # 网络不可达
            raise AgentAPIError("AGENT_NETWORK_ERROR", f"请求失败：{error.reason}") from error

        envelope: dict[str, Any] = {}
        if raw:
            try:
                envelope = json.loads(raw)
            except json.JSONDecodeError:
                envelope = {"code": "AGENT_BAD_RESPONSE", "message": raw[:200]}

        code = str(envelope.get("code", ""))
        if code != "OK":
            message = str(envelope.get("message", f"HTTP {status}"))
            trace_id = str(envelope.get("trace_id", ""))
            if status in (401, 403) or code.startswith("AUTH") or code.startswith("AGENT_UNAUTHORIZED"):
                raise AgentAuthError(code or "AUTH_DENIED", message, trace_id, status)
            raise AgentAPIError(code or f"HTTP_{status}", message, trace_id, status)

        data = envelope.get("data")
        return data if isinstance(data, dict) else {"data": data}

    # ---------- 机器面端点 ----------

    def register(self, enrollment_token: str = "") -> dict[str, Any]:
        """注册并换取 API Key（16 §3.1；注册码一次性）。"""
        token = enrollment_token or self.config.enrollment_token
        if not token:
            raise AgentAPIError("AGENT_NO_ENROLLMENT_TOKEN", "缺少注册码：请设置 DGP_ENROLLMENT_TOKEN")
        data = self._request(
            "POST",
            "/register",
            {
                "enrollment_token": token,
                "agent_name": self.config.agent_name,
                "display_name": self.config.display_name,
                "image_version": self.config.image_version,
            },
            authorized=False,
        )
        api_key = str(data.get("api_key", ""))
        if not api_key:
            raise AgentAPIError("AGENT_REGISTER_NO_KEY", "注册响应缺少 api_key")
        self.api_key = api_key
        return data

    def heartbeat(self, payload: dict[str, Any]) -> dict[str, Any]:
        """心跳（吊销后仍可用：排空状态机，16 §3.3）。"""
        return self._request("POST", "/heartbeat", payload)

    def claim_task(self, run_id: int, capture_batch_id: int, workflow_code: str) -> ClaimedTask | None:
        """领取 1 条任务；队列为空时后端返回 `task=null`（14 §4.4）。"""
        data = self._request(
            "POST",
            "/tasks:claim",
            {"run_id": run_id, "capture_batch_id": capture_batch_id, "workflow_code": workflow_code},
        )
        task = data.get("task")
        if not task:
            return None
        return ClaimedTask(
            task_id=int(task.get("id", 0)),
            attempt_no=int(task.get("attempt_no", 0)),
            lease_token=str(task.get("lease_token", "")),
            lease_expires_at=str(task.get("lease_expires_at", "")),
            payload=task.get("payload") or {},
            task_name=str(task.get("task_name", "")),
        )

    def submit_result(
        self,
        task: ClaimedTask,
        outcome: str,
        *,
        source_data: dict[str, Any] | None = None,
        source_system: str = "",
        source_record_id: str = "",
        error_message: str = "",
        execution_time_ms: int = 0,
    ) -> dict[str, Any]:
        """提交任务结果（租约 + attempt 校验；重复提交由后端幂等处理，14 §4.5）。

        `outcome` 只接受 `succeeded` / `failed`（后端 task 包枚举；`skipped` 不允许由 Agent 提交）。
        """
        return self._request(
            "POST",
            "/capture-results",
            {
                "queue_item_id": task.task_id,
                "attempt_no": task.attempt_no,
                "lease_token": task.lease_token,
                "outcome": outcome,
                "source_data": source_data or {},
                "source_system": source_system,
                "source_record_id": source_record_id,
                "error_message": error_message,
                "execution_time_ms": execution_time_ms,
            },
        )

    def report_logs(self, entries: list[dict[str, Any]]) -> dict[str, Any]:
        """批量上报运行日志（11 §5.3；tenant/agent 由凭证解析）。"""
        return self._request("POST", "/logs", {"entries": entries})

    def run_lifecycle(self, run_id: int, stage: str) -> dict[str, Any]:
        """run 生命周期回调：accept/reject/complete/failed/progress（18 §三）。"""
        return self._request("POST", f"/runs/{run_id}/{stage}", {})
