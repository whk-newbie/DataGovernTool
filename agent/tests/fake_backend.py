"""最小假后端（http.server）：用于离线验证 Agent 客户端/运行时逻辑。

只实现机器面被用到的端点，并把收到的请求记录下来供断言：
    POST /agent/v1/register
    POST /agent/v1/heartbeat
    POST /agent/v1/tasks:claim
    POST /agent/v1/capture-results
    POST /agent/v1/logs
    POST /agent/v1/workflows/register
    POST /agent/v1/credentials:acquire
"""

from __future__ import annotations

import json
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any


class FakeBackend:
    """可编排的假后端。"""

    def __init__(self) -> None:
        self.requests: list[dict[str, Any]] = []
        # 编排点：领取返回的任务（None 表示空队列）、是否要求鉴权、日志端点是否失败。
        self.task: dict[str, Any] | None = None
        # tasks 非空时按队列逐个返回（多进程 worker 用例需要多条任务）；取尽后视为空队列。
        self.tasks: list[dict[str, Any]] = []
        self._tasks_lock = threading.Lock()
        self.require_auth = True
        self.logs_fail = False
        self.register_status = 200
        self.last_api_key = "agentak_test_key"
        # 工作流注册编排：默认 200 且契约已发布；置为 draft / requires_review 可模拟待审受理，
        # 非 200 状态配合 workflow_register_error 模拟 409/401 等错误。
        self.workflow_register_status = 200
        self.workflow_register_error: dict[str, Any] = {
            "code": "COMMON_CONFLICT",
            "message": "已发布工作流版本不可修改 schema",
        }
        self.workflow_register_data: dict[str, Any] = {
            "workflow_code": "example_workflow",
            "workflow_name": "example_workflow",
            "workflow_definition_id": 11,
            "workflow_version_id": 21,
            "workflow_version": "1.0.0",
            "workflow_version_status": "published",
            "execution_mode": "browser",
            "browser_engine": "playwright",
            "asset_id": 31,
            "asset_code": "example_asset",
            "contract_version_id": 41,
            "contract_version": "1.0",
            "contract_status": "published",
            "auto_published": True,
            "requires_review": False,
            "binding_id": 51,
            "binding_type": "produce",
            "is_required": True,
        }
        # 运行时凭证获取编排（默认 200；按请求 names 顺序返回；缺失凭证名返回 404）。
        #   - credentials：凭证名 -> {credential_id, target_system, version, value}
        #   - credential_acquire_status/error：模拟开关关闭 503、鉴权 403、run 等错误
        #   - credential_acquire_override：直接替换响应 data（用于模拟缺字段/类型错误等协议异常）
        self.credentials: dict[str, dict[str, Any]] = {
            "example_credential": {
                "credential_id": 1,
                "target_system": "example-system",
                "version": 1,
                "value": "example-value",
            },
        }
        self.credential_acquire_status = 200
        self.credential_acquire_error: dict[str, Any] = {
            "code": "COMMON_UNAVAILABLE",
            "message": "凭证获取功能未启用",
        }
        self.credential_acquire_override: dict[str, Any] | None = None
        # 注册码认证方式编排：token（默认）| mtls（模拟平台签发了 auth_type=mtls 的注册码）。
        #   - mtls 模式下 token register（不带 csr_pem）返回 auth_type=mtls 且无 api_key；
        #   - 带 csr_pem 的注册返回证书材料（除非 mtls_missing_cert=True 模拟后端缺证书响应）。
        self.register_auth_type = "token"
        self.mtls_missing_cert = False
        self.mtls_certificate_pem = (
            "-----BEGIN CERTIFICATE-----\nMIIBfakeClientCertificate\n-----END CERTIFICATE-----\n"
        )
        self.mtls_ca_pem = "-----BEGIN CERTIFICATE-----\nMIIBfakeCACertificate\n-----END CERTIFICATE-----\n"
        self._server: ThreadingHTTPServer | None = None
        self._thread: threading.Thread | None = None

    # ---------- 生命周期 ----------

    def start(self) -> str:
        backend = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *args: Any) -> None:  # 静默访问日志
                return

            def do_POST(self) -> None:  # noqa: N802（http.server 约定）
                length = int(self.headers.get("Content-Length", "0"))
                raw = self.rfile.read(length).decode("utf-8") if length else ""
                try:
                    payload = json.loads(raw) if raw else {}
                except json.JSONDecodeError:
                    payload = {"_raw": raw}
                auth = self.headers.get("Authorization", "")
                backend.requests.append({"path": self.path, "payload": payload, "auth": auth})

                status, body = backend.handle(self.path, payload, auth)
                encoded = json.dumps(body).encode("utf-8")
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(encoded)))
                self.end_headers()
                self.wfile.write(encoded)

        self._server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)
        self._thread.start()
        host, port = self._server.server_address[:2]
        return f"http://{host}:{port}"

    def stop(self) -> None:
        if self._server is not None:
            self._server.shutdown()
            self._server.server_close()
            self._server = None

    # ---------- 路由 ----------

    def handle(self, path: str, payload: dict[str, Any], auth: str) -> tuple[int, dict[str, Any]]:
        if path == "/agent/v1/register":
            if self.register_status != 200:
                return self.register_status, {"code": "AGENT_ENROLLMENT_INVALID", "message": "注册码无效"}
            if payload.get("csr_pem"):
                if self.register_auth_type != "mtls":
                    return 400, {
                        "code": "COMMON_INVALID_ARGUMENT",
                        "message": "该注册码为 token 模式，不接受 csr_pem",
                    }
                data: dict[str, Any] = {
                    "agent_id": 1,
                    "tenant_id": 1,
                    "agent_name": payload.get("agent_name", ""),
                    "auth_type": "mtls",
                    "cert_serial": "ABCDEF0123456789",
                    "cert_fingerprint": "a" * 64,
                    "cert_not_after": "2027-12-26T00:00:00Z",
                }
                if not self.mtls_missing_cert:
                    data["certificate_pem"] = self.mtls_certificate_pem
                    data["ca_certificate_pem"] = self.mtls_ca_pem
                return 200, {"code": "OK", "message": "success", "data": data}
            if self.register_auth_type == "mtls":
                # 模拟"该注册码是 mTLS 模式"：token 注册拿不到 API Key（客户端应提示改用 --mtls）。
                return 200, {
                    "code": "OK",
                    "message": "success",
                    "data": {
                        "agent_id": 1,
                        "tenant_id": 1,
                        "agent_name": payload.get("agent_name", ""),
                        "auth_type": "mtls",
                    },
                }
            return 200, {
                "code": "OK",
                "message": "success",
                "data": {
                    "agent_id": 1,
                    "tenant_id": 1,
                    "agent_name": payload.get("agent_name", ""),
                    "auth_type": "api_key",
                    "api_key": self.last_api_key,
                    "expires_at": "2027-01-01T00:00:00Z",
                },
            }

        if self.require_auth and not auth.startswith("Bearer "):
            return 401, {"code": "AUTH_UNAUTHORIZED", "message": "缺少凭证"}
        if self.require_auth and auth != f"Bearer {self.last_api_key}":
            return 401, {"code": "AUTH_UNAUTHORIZED", "message": "凭证无效"}

        if path == "/agent/v1/heartbeat":
            return 200, {"code": "OK", "message": "success", "data": {"status": "ok"}}
        if path == "/agent/v1/tasks:claim":
            task = self.task
            if self.tasks:
                with self._tasks_lock:  # 多 worker 并发领取：取一条少一条
                    task = self.tasks.pop(0) if self.tasks else None
            return 200, {"code": "OK", "message": "success", "data": {"task": task}}
        if path == "/agent/v1/capture-results":
            return 200, {
                "code": "OK",
                "message": "success",
                "data": {"task_result_id": 1, "accepted": True, "is_final": True},
            }
        if path == "/agent/v1/logs":
            if self.logs_fail:
                return 503, {"code": "COMMON_UNAVAILABLE", "message": "日志服务不可用"}
            return 200, {"code": "OK", "message": "success", "data": {"accepted": len(payload.get("entries", []))}}
        if path == "/agent/v1/workflows/register":
            if self.workflow_register_status != 200:
                return self.workflow_register_status, dict(self.workflow_register_error)
            return 200, {
                "code": "OK",
                "message": "success",
                "data": dict(self.workflow_register_data),
            }
        if path == "/agent/v1/credentials:acquire":
            if self.credential_acquire_status != 200:
                return self.credential_acquire_status, dict(self.credential_acquire_error)
            if self.credential_acquire_override is not None:
                return 200, {
                    "code": "OK",
                    "message": "success",
                    "data": dict(self.credential_acquire_override),
                }
            items: list[dict[str, Any]] = []
            for name in payload.get("names", []):
                entry = self.credentials.get(name)
                if entry is None:
                    return 404, {"code": "COMMON_NOT_FOUND", "message": f"凭证不存在：{name}"}
                items.append({
                    "name": name,
                    "credential_id": entry.get("credential_id", 1),
                    "target_system": entry.get("target_system", "example-system"),
                    "version": entry.get("version", 1),
                    "value": entry.get("value", ""),
                })
            return 200, {"code": "OK", "message": "success", "data": {"credentials": items}}
        return 404, {"code": "COMMON_NOT_FOUND", "message": f"未知路径 {path}"}

    # ---------- 断言辅助 ----------

    def paths(self) -> list[str]:
        return [item["path"] for item in self.requests]

    def last(self, path: str) -> dict[str, Any] | None:
        for item in reversed(self.requests):
            if item["path"] == path:
                return item
        return None
