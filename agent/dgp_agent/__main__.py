"""Agent CLI：`python -m dgp_agent <run|register|doctor>`。"""

from __future__ import annotations

import argparse
import json
import logging
import sys

from .client import AgentAPIError, AgentAuthError
from .config import AgentConfig
from .handlers import registered_codes
from .runtime import AgentRuntime


def _configure_logging(verbose: bool) -> None:
    logging.basicConfig(
        level=logging.DEBUG if verbose else logging.INFO,
        format="%(asctime)s %(levelname)s %(name)s %(message)s",
        stream=sys.stderr,
    )


def cmd_register(config: AgentConfig) -> int:
    """注册并打印 API Key（提示仅此一次）。"""
    runtime = AgentRuntime(config)
    result = runtime.ensure_registered()
    print(json.dumps(result, ensure_ascii=False))
    if result.get("api_key"):
        print("提示：请把 api_key 保存为 DGP_API_KEY（后端仅返回一次）", file=sys.stderr)
    return 0


def cmd_doctor(config: AgentConfig) -> int:
    """自检：配置、凭证、心跳、spool 现状。"""
    runtime = AgentRuntime(config)
    info = {
        "backend": config.machine_base(),
        "agent_name": config.agent_name,
        "has_api_key": bool(config.api_key),
        "has_enrollment_token": bool(config.enrollment_token),
        "workflow_code": config.workflow_code,
        "handlers": registered_codes(),
        "spool": runtime.spool.stats().__dict__,
        # spool 配额（11 §十二）：运维一眼看出"能用多少磁盘、已经丢了多少"。
        "spool_limits": {
            "max_batches": config.spool_max_batches,
            "max_bytes": config.spool_max_bytes,
            "max_batch_bytes": config.spool_max_batch_bytes,
            "min_free_bytes": config.spool_min_free_bytes,
            "replay_interval_seconds": config.spool_replay_interval,
            "replay_max_batches_per_round": config.spool_replay_max_batches,
        },
        "resources": runtime.heartbeat_payload(),
    }
    print(json.dumps(info, ensure_ascii=False, indent=2))
    return 0


def cmd_run(config: AgentConfig) -> int:
    """运行 Agent（once 模式只跑一轮，便于验收）。"""
    runtime = AgentRuntime(config)
    result = runtime.ensure_registered()
    if result.get("auth_type") == "mtls":
        print(f"认证方式：mTLS（客户端证书 {result.get('cert_file')}）", file=sys.stderr)
    if config.once:
        report = runtime.run_once()
        print(runtime.dump_report(report))
        return 0 if not report.error else 1
    try:
        runtime.run_forever()
    except AgentAuthError as error:
        print(f"凭证错误，请重新注册：{error}", file=sys.stderr)
        return 2
    except AgentAPIError as error:
        print(f"运行失败：{error}", file=sys.stderr)
        return 1
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(prog="dgp_agent", description="DGP Agent 运行时（M8）")
    parser.add_argument("command", choices=["run", "register", "doctor"], help="子命令")
    parser.add_argument("-v", "--verbose", action="store_true", help="调试日志")
    args = parser.parse_args(argv)

    _configure_logging(args.verbose)
    config = AgentConfig()
    if args.command == "register":
        return cmd_register(config)
    if args.command == "doctor":
        return cmd_doctor(config)
    return cmd_run(config)


if __name__ == "__main__":
    raise SystemExit(main())
