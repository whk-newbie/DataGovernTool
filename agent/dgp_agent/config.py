"""Agent 运行配置（环境变量驱动，便于容器化部署）。"""

from __future__ import annotations

import os
from dataclasses import dataclass, field
from pathlib import Path

from .credentials import parse_credential_bindings, validate_credential_bindings
from .external import (
    DEFAULT_EXTERNAL_MAX_OUTPUT_BYTES,
    DEFAULT_EXTERNAL_TIMEOUT_SECONDS,
    ExternalWorkflowConfigError,
    parse_external_workflows,
    validate_external_max_output_bytes,
    validate_external_workflows,
    validate_external_timeout,
)


def _env(name: str, default: str = "") -> str:
    return os.environ.get(name, default).strip()


def _env_int(name: str, default: int) -> int:
    raw = _env(name)
    if not raw:
        return default
    try:
        return int(raw)
    except ValueError:
        return default


def _env_float(name: str, default: float) -> float:
    raw = _env(name)
    if not raw:
        return default
    try:
        return float(raw)
    except ValueError:
        return default


def _env_external_workflows() -> dict[str, list[str]]:
    """解析外部工作流映射；非法配置在构造 `AgentConfig` 时即明确失败（不静默降级）。"""
    return parse_external_workflows(os.environ.get("DGP_AGENT_EXTERNAL_WORKFLOWS", ""))


def _env_credential_bindings() -> dict[str, dict[str, str]]:
    """解析运行时凭证绑定映射（只含映射标签，不含值）；非法配置构造时即明确失败。"""
    return parse_credential_bindings(os.environ.get("DGP_AGENT_CREDENTIAL_BINDINGS", ""))


def _env_external_timeout() -> float:
    """`DGP_AGENT_EXTERNAL_TIMEOUT_SECONDS`：正数秒；非法配置明确失败。"""
    raw = _env("DGP_AGENT_EXTERNAL_TIMEOUT_SECONDS")
    if not raw:
        return DEFAULT_EXTERNAL_TIMEOUT_SECONDS
    try:
        value: float = float(raw)
    except ValueError:
        raise ExternalWorkflowConfigError(
            "DGP_AGENT_EXTERNAL_TIMEOUT_SECONDS 必须是正数（秒）"
        ) from None
    return validate_external_timeout(value)


def _env_external_max_output_bytes() -> int:
    """`DGP_AGENT_EXTERNAL_MAX_OUTPUT_BYTES`：正整数字节；非法配置明确失败。"""
    raw = _env("DGP_AGENT_EXTERNAL_MAX_OUTPUT_BYTES")
    if not raw:
        return DEFAULT_EXTERNAL_MAX_OUTPUT_BYTES
    try:
        value = int(raw)
    except ValueError:
        raise ExternalWorkflowConfigError(
            "DGP_AGENT_EXTERNAL_MAX_OUTPUT_BYTES 必须是正整数（字节）"
        ) from None
    return validate_external_max_output_bytes(value)


@dataclass
class AgentConfig:
    """Agent 配置。

    必填其一：`enrollment_token`（首次注册）或 `api_key`（已注册，直接复用）；
    两者都缺时 `register` 会失败并给出明确提示。
    """

    # 后端机器面地址（不含 /agent/v1 前缀，例如 http://127.0.0.1:8080）。
    backend_url: str = field(default_factory=lambda: _env("DGP_BACKEND_URL", "http://127.0.0.1:8080"))
    # Agent 名称：注册时使用；已注册后与凭证绑定（不一致会以后端记录为准）。
    agent_name: str = field(default_factory=lambda: _env("DGP_AGENT_NAME", "local-agent"))
    display_name: str = field(default_factory=lambda: _env("DGP_AGENT_DISPLAY_NAME", ""))
    image_version: str = field(default_factory=lambda: _env("DGP_IMAGE_VERSION", "dgp-agent-0.1.0"))
    # 一次性注册码（16 §3.1）；注册成功后会被 API Key 取代。
    enrollment_token: str = field(default_factory=lambda: _env("DGP_ENROLLMENT_TOKEN"))
    # 已签发的 API Key（优先于注册码；容器重启时直接复用，避免重复注册）。
    api_key: str = field(default_factory=lambda: _env("DGP_API_KEY"))
    # 目标租户（注册码已绑定租户，此处仅用于本地校验与日志）。
    tenant_id: int = field(default_factory=lambda: _env_int("DGP_TENANT_ID", 0))

    # 轮询与心跳节奏（秒）。
    heartbeat_interval: float = field(default_factory=lambda: _env_float("DGP_HEARTBEAT_INTERVAL", 10.0))
    poll_interval: float = field(default_factory=lambda: _env_float("DGP_POLL_INTERVAL", 2.0))
    # 领取任务时提交的 run/batch/workflow 维度（14 §4.4 claim 需要）。
    run_id: int = field(default_factory=lambda: _env_int("DGP_RUN_ID", 0))
    capture_batch_id: int = field(default_factory=lambda: _env_int("DGP_CAPTURE_BATCH_ID", 0))
    workflow_code: str = field(default_factory=lambda: _env("DGP_WORKFLOW_CODE", "capture_basic"))

    # ---------- 机器面 mTLS（16 §4.1：主方案） ----------
    # 三者齐备即启用 HTTPS + 客户端证书（仅用标准库 ssl，不引入第三方依赖）。
    tls_cert_file: str = field(default_factory=lambda: _env("DGP_AGENT_TLS_CERT"))
    tls_key_file: str = field(default_factory=lambda: _env("DGP_AGENT_TLS_KEY"))
    tls_ca_file: str = field(default_factory=lambda: _env("DGP_AGENT_TLS_CA"))
    # 仅本地自签调试可用：跳过服务端证书校验（生产禁用，会在日志中告警）。
    tls_insecure_skip_verify: bool = field(
        default_factory=lambda: _env("DGP_AGENT_TLS_INSECURE_SKIP_VERIFY", "false").lower() in {"1", "true", "yes"}
    )
    # mTLS 入网证书落盘目录（`register --mtls` 生成/保存 agent.key、agent.crt、ca.crt）：
    # 目录 0700、私钥 0600；私钥只在本机生成与保存，不写日志、不上传后端。
    cert_dir: Path = field(
        default_factory=lambda: Path(_env("DGP_AGENT_CERT_DIR", str(Path.home() / ".dgp-agent" / "certs")))
    )

    # 日志 spool 目录（后端不可用时本地缓冲，11 §十二）。
    spool_dir: Path = field(
        default_factory=lambda: Path(_env("DGP_SPOOL_DIR", str(Path.home() / ".dgp-agent" / "spool")))
    )
    spool_max_batches: int = field(default_factory=lambda: _env_int("DGP_SPOOL_MAX_BATCHES", 200))
    # ---- spool 空间配额（11 §十二；防止写爆节点磁盘）----
    # 目录总字节上限（默认 64 MiB）：与批次数双约束，取先到者淘汰最旧批次。
    spool_max_bytes: int = field(
        default_factory=lambda: _env_int("DGP_SPOOL_MAX_BYTES", 64 * 1024 * 1024)
    )
    # 单批次上限（默认 4 MiB）：超限按条截断并计数（保留尽可能多的日志）。
    spool_max_batch_bytes: int = field(
        default_factory=lambda: _env_int("DGP_SPOOL_MAX_BATCH_BYTES", 4 * 1024 * 1024)
    )
    # 磁盘剩余空间下限（默认 256 MiB）：低于则停止落盘并告警（宁可丢兜底也不能写满节点）。
    spool_min_free_bytes: int = field(
        default_factory=lambda: _env_int("DGP_SPOOL_MIN_FREE_BYTES", 256 * 1024 * 1024)
    )
    # 补报最小间隔（秒）：配合指数退避，避免后端不可达时每轮都重试。
    spool_replay_interval: float = field(
        default_factory=lambda: _env_float("DGP_SPOOL_REPLAY_INTERVAL", 5.0)
    )
    # 每轮最多补报批次数（避免一次心跳处理过多批次拖慢主循环）。
    spool_replay_max_batches: int = field(
        default_factory=lambda: _env_int("DGP_SPOOL_REPLAY_MAX_BATCHES", 5)
    )

    # ---------- 通用外部工作流执行桥（目标系统实现留在仓外） ----------
    # workflow_code -> argv 数组（DGP_AGENT_EXTERNAL_WORKFLOWS，JSON object）。
    # 直接 exec（shell=False），argv[0] 必须是绝对路径；非法配置在构造时明确失败。
    external_workflows: dict[str, list[str]] = field(default_factory=_env_external_workflows)
    # 单次外部命令的超时（秒）与 stdout 字节上限。
    external_timeout_seconds: float = field(default_factory=_env_external_timeout)
    external_max_output_bytes: int = field(default_factory=_env_external_max_output_bytes)
    # 运行时目标凭证绑定：workflow_code -> {credential_name: ENV_VAR_NAME}。
    # 只保存映射标签（不保存/不读取凭证值）；仅对同时配置了外部 argv 的 workflow 生效。
    credential_bindings: dict[str, dict[str, str]] = field(default_factory=_env_credential_bindings)

    http_timeout: float = field(default_factory=lambda: _env_float("DGP_HTTP_TIMEOUT", 15.0))
    # 单轮执行后退出（用于验收/冒烟，不进入常驻循环）。
    once: bool = field(default_factory=lambda: _env("DGP_ONCE", "false").lower() in {"1", "true", "yes"})

    # ---------- 多进程 worker 池（07 §二/§三） ----------
    # 本机 worker 子进程数（并发执行度）：每次领取 1 条任务，故并发度 ≈ process_count。
    # 说明：14 §4.1 的下发请求也带 process_count（按运行指定）；当前以本机配置为准，
    # 后续接入下发放开动态调整时以 dispatch 值为准（07 §二）。
    process_count: int = field(default_factory=lambda: _env_int("DGP_PROCESS_COUNT", 2))
    # 空队列/领取失败时的退避上限（秒）：避免无任务时高频轮询打爆后端。
    idle_backoff_max: float = field(default_factory=lambda: _env_float("DGP_IDLE_BACKOFF_MAX", 10.0))
    # 连续领取异常达此次数即让 worker 退出（父进程按 worker_restart_limit 决定是否重启）。
    max_claim_errors: int = field(default_factory=lambda: _env_int("DGP_MAX_CLAIM_ERRORS", 5))
    # worker 异常退出后的最大重启次数（超过则父进程放弃该槽位并告警，避免无限重启风暴）。
    worker_restart_limit: int = field(default_factory=lambda: _env_int("DGP_WORKER_RESTART_LIMIT", 3))
    # 优雅停止时等待 worker 收尾的秒数（超过则强制终止；对应 16 §3.3 排空语义）。
    worker_stop_timeout: float = field(default_factory=lambda: _env_float("DGP_WORKER_STOP_TIMEOUT", 30.0))

    def mtls_enabled(self) -> bool:
        """是否启用 mTLS（证书 + 私钥齐备即启用；CA 缺失时用系统信任库）。"""
        return bool(self.tls_cert_file.strip() and self.tls_key_file.strip())

    def __post_init__(self) -> None:
        """校验外部工作流配置（含直接构造 `AgentConfig(...)` 的调用方，防止绕过环境变量校验）。"""
        # 直接构造时也走同一套校验：映射非法 / argv 非绝对路径 / 超时非正数 / 上限非正整数均明确失败。
        self.external_workflows = validate_external_workflows(self.external_workflows)
        self.external_timeout_seconds = validate_external_timeout(self.external_timeout_seconds)
        self.external_max_output_bytes = validate_external_max_output_bytes(self.external_max_output_bytes)
        # 直接构造时同样校验凭证绑定映射（非法结构/空名称/非法 env 名/同 workflow env 重名）。
        self.credential_bindings = validate_credential_bindings(self.credential_bindings)

    def machine_base(self) -> str:
        """机器面基础地址（去掉尾部斜杠）。"""
        return self.backend_url.rstrip("/") + "/agent/v1"
