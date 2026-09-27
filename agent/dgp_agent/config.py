"""Agent 运行配置（环境变量驱动，便于容器化部署）。"""

from __future__ import annotations

import os
from dataclasses import dataclass, field
from pathlib import Path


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

    # 日志 spool 目录（后端不可用时本地缓冲，11 §十二）。
    spool_dir: Path = field(
        default_factory=lambda: Path(_env("DGP_SPOOL_DIR", str(Path.home() / ".dgp-agent" / "spool")))
    )
    spool_max_batches: int = field(default_factory=lambda: _env_int("DGP_SPOOL_MAX_BATCHES", 200))
    http_timeout: float = field(default_factory=lambda: _env_float("DGP_HTTP_TIMEOUT", 15.0))
    # 单轮执行后退出（用于验收/冒烟，不进入常驻循环）。
    once: bool = field(default_factory=lambda: _env("DGP_ONCE", "false").lower() in {"1", "true", "yes"})

    def machine_base(self) -> str:
        """机器面基础地址（去掉尾部斜杠）。"""
        return self.backend_url.rstrip("/") + "/agent/v1"
