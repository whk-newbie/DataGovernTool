"""机器面 HTTP 客户端（14 §4.3~§4.6；只用标准库 urllib）。

约定与后端一致：
    - 响应统一包络 `{code, message, trace_id, details, data}`；code != OK 抛 `AgentAPIError`（含 trace_id）；
    - 401/403 → `AgentAuthError`（凭证失效或越权，需重新注册/排查）；
    - 409 → 由调用方按业务语义处理（如租约冲突、重复提交）。
"""

from __future__ import annotations

import json
import logging
import ssl
import urllib.error
import urllib.request
from dataclasses import dataclass
from typing import Any

from .config import AgentConfig

logger = logging.getLogger("dgp_agent")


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
    """机器面客户端：注册、工作流注册、心跳、领取、结果提交、日志上报、run 生命周期回调。"""

    def __init__(self, config: AgentConfig) -> None:
        self.config = config
        # 请求器缓存：SSLContext 构建有开销，且 client 在 worker 生命周期内复用。
        self._opener_cached: urllib.request.OpenerDirector | None = None
        self.api_key = config.api_key

    # ---------- 基础请求 ----------

    def _opener(self) -> urllib.request.OpenerDirector:
        """构造请求器：启用 mTLS 时走 HTTPS + 客户端证书（16 §4.1）。

        为什么不用 `urlopen`：配置了客户端证书后必须带上自定义 SSLContext，
        而 `urlopen` 不接受 context + opener 组合；统一用 OpenerDirector 便于两条路径共用一套重试/解析。
        """
        if self._opener_cached is not None:
            return self._opener_cached
        cert_ready = self.config.mtls_enabled()
        # 只配置了 CA（尚无客户端证书）时也走 HTTPS：用于 mTLS 入网的引导注册
        # （register --mtls 时 Agent 还没有证书，但仍需校验后端服务端证书）。
        has_tls_material = (
            cert_ready
            or bool(self.config.tls_ca_file.strip())
            or self.config.tls_insecure_skip_verify
        )
        if not has_tls_material:
            self._opener_cached = urllib.request.build_opener()
            return self._opener_cached

        context = ssl.create_default_context(ssl.Purpose.SERVER_AUTH)
        if cert_ready:
            context.load_cert_chain(certfile=self.config.tls_cert_file, keyfile=self.config.tls_key_file)
        if self.config.tls_ca_file.strip():
            context.load_verify_locations(cafile=self.config.tls_ca_file)
        if self.config.tls_insecure_skip_verify:
            # 仅本地自签调试：关闭校验会让 mTLS 退化为"加密但不可信"，必须告警留痕。
            logger.warning("已启用 DGP_AGENT_TLS_INSECURE_SKIP_VERIFY：不校验服务端证书，仅限本地调试")
            context.check_hostname = False
            context.verify_mode = ssl.CERT_NONE
        else:
            context.verify_mode = ssl.CERT_REQUIRED
            context.check_hostname = True
        self._opener_cached = urllib.request.build_opener(urllib.request.HTTPSHandler(context=context))
        if cert_ready:
            logger.info("机器面已启用 mTLS（cert=%s）", self.config.tls_cert_file)
        else:
            logger.info("机器面 HTTPS 已启用（仅校验服务端证书；尚未配置客户端证书，仅用于引导注册）")
        return self._opener_cached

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
            if self.api_key:
                request.add_header("Authorization", f"Bearer {self.api_key}")
            elif not self.config.mtls_enabled():
                raise AgentAuthError("AGENT_NO_CREDENTIAL", "缺少 API Key：请先注册或配置 DGP_API_KEY")
            # mTLS 场景（16 §4.1 主方案）：身份来自客户端证书，不需要也不敢发 Authorization 头
            # （后端 mTLS 模式下 token 回退默认关闭，发了也只会得到"缺少客户端证书"的误导性响应）。

        opener = self._opener()
        try:
            with opener.open(request, timeout=self.config.http_timeout) as response:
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
        payload: dict[str, Any] = {
            "enrollment_token": token,
            "agent_name": self.config.agent_name,
            "display_name": self.config.display_name,
            "image_version": self.config.image_version,
        }
        # 自报租户仅用于服务端与注册码绑定租户比对（错误租户明确拒绝）；缺省不发。
        if self.config.tenant_id > 0:
            payload["tenant_id"] = self.config.tenant_id
        data = self._request(
            "POST",
            "/register",
            payload,
            authorized=False,
        )
        api_key = str(data.get("api_key", ""))
        if not api_key:
            # 注册码为 mTLS 模式时后端不返回 API Key：给出明确指引而不是笼统报错。
            if str(data.get("auth_type", "")) == "mtls":
                raise AgentAPIError(
                    "AGENT_REGISTER_MTLS_REQUIRED",
                    "该注册码为 mTLS 模式：请改用 `python3 -m dgp_agent register --mtls`（本地生成 CSR 后由后端 CA 签发客户端证书）",
                )
            raise AgentAPIError("AGENT_REGISTER_NO_KEY", "注册响应缺少 api_key")
        self.api_key = api_key
        return data

    def register_mtls(self, csr_pem: str, enrollment_token: str = "") -> dict[str, Any]:
        """mTLS 入网：提交 CSR，由后端内部 CA 签发客户端证书（16 §3.1 第 2 步）。

        与 token 注册的差异：
          - 请求体携带 `csr_pem`，不接收也不保存 API Key；
          - 响应必须包含 `certificate_pem` 与 `ca_certificate_pem`（以及序列号/指纹/过期时间），
            缺失即视为注册失败（不会把残缺材料落盘）；
          - 私钥从不发送给后端（CSR 只含公钥）。
        """
        token = (enrollment_token or self.config.enrollment_token or "").strip()
        if not token:
            raise AgentAPIError(
                "AGENT_NO_ENROLLMENT_TOKEN",
                "缺少注册码：请设置 DGP_ENROLLMENT_TOKEN（须为平台签发的 auth_type=mtls 注册码）",
            )
        if not (csr_pem or "").strip():
            raise AgentAPIError("AGENT_NO_CSR", "缺少 CSR：请先生成客户端私钥与 CSR")
        payload: dict[str, Any] = {
            "enrollment_token": token,
            "agent_name": self.config.agent_name,
            "display_name": self.config.display_name,
            "image_version": self.config.image_version,
            "csr_pem": csr_pem,
        }
        if self.config.tenant_id > 0:
            payload["tenant_id"] = self.config.tenant_id
        data = self._request("POST", "/register", payload, authorized=False)
        if str(data.get("auth_type", "")) != "mtls":
            raise AgentAPIError(
                "AGENT_REGISTER_NOT_MTLS",
                "注册码不是 mTLS 模式：请让平台签发 auth_type=mtls 的注册码（token 注册码请用 register 不带 --mtls）",
            )
        if not str(data.get("certificate_pem", "")).strip() or not str(data.get("ca_certificate_pem", "")).strip():
            raise AgentAPIError(
                "AGENT_REGISTER_NO_CERT",
                "mTLS 注册响应缺少 certificate_pem/ca_certificate_pem（请确认后端已配置内部签发 CA）",
            )
        # mTLS 身份来自证书，不使用也不保存 API Key。
        self.api_key = ""
        return data

    def heartbeat(self, payload: dict[str, Any]) -> dict[str, Any]:
        """心跳（吊销后仍可用：排空状态机，16 §3.3）。"""
        return self._request("POST", "/heartbeat", payload)

    def register_workflow(self, payload: dict[str, Any]) -> dict[str, Any]:
        """注册/上报工作流（POST /agent/v1/workflows/register）。

        请求体由调用方（Agent 启动/部署脚本、CLI manifest）组装，原样上报：
        `workflow_code`、`workflow_version`、`execution_mode`、`browser_engine`、
        `output_schema` 等字段及其校验由后端负责；客户端不做任何目标特定处理，
        也不改写/补全字段。

        HTTP 200 仅表示"注册被受理"：契约待审时工作流版本为 draft（`requires_review=true`），
        契约发布后重跑同一注册请求才会升为 published；已发布版本改 schema 由后端返回 409，
        按既有错误语义抛 `AgentAPIError`。身份/租户由 Agent 凭证解析，请求体不携带 `agent_id`。
        """
        if not isinstance(payload, dict):
            raise AgentAPIError("AGENT_INVALID_PAYLOAD", "工作流注册请求体必须是 JSON 对象")
        return self._request("POST", "/workflows/register", payload)

    def acquire_credentials(
        self,
        run_id: int,
        workflow_code: str,
        names: list[str] | tuple[str, ...],
        purpose: str = "",
    ) -> dict[str, str]:
        """获取当前 run 的目标系统凭证（POST /agent/v1/credentials:acquire）。

        请求体只含 `run_id`/`workflow_code`/`purpose`/`names`（不携带 agent_id/tenant_id，
        身份与租户由 Agent 凭证解析）。响应 `data.credentials` 解析为 `name -> value`；
        明文 value 只返回给调用方，本方法不打印、不记录、不写日志、不落盘、不做本地缓存。

        异常沿用机器面语义：401/403 抛 `AgentAuthError`，其余业务错误（如开关关闭 503、
        run 不存在/已终态、凭证不存在/已吊销）抛 `AgentAPIError`；响应结构不符合协议时抛
        受控的 `AgentAPIError`（消息不回显任何响应内容）。
        """
        payload: dict[str, Any] = {
            "run_id": int(run_id),
            "workflow_code": str(workflow_code),
            "purpose": str(purpose),
            "names": [str(name) for name in names],
        }
        data = self._request("POST", "/credentials:acquire", payload)
        raw_credentials = data.get("credentials")
        if not isinstance(raw_credentials, list):
            raise AgentAPIError("AGENT_INVALID_CREDENTIAL_RESPONSE", "凭证获取响应不符合协议")
        result: dict[str, str] = {}
        for item in raw_credentials:
            if not isinstance(item, dict):
                raise AgentAPIError("AGENT_INVALID_CREDENTIAL_RESPONSE", "凭证获取响应不符合协议")
            name = item.get("name")
            value = item.get("value")
            if not isinstance(name, str) or not name or not isinstance(value, str):
                raise AgentAPIError("AGENT_INVALID_CREDENTIAL_RESPONSE", "凭证获取响应不符合协议")
            result[name] = value
        return result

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
