"""Agent CLI：`python -m dgp_agent <run|register|register-workflow|doctor>`。"""

from __future__ import annotations

import argparse
import json
import logging
import shutil
import sys
from pathlib import Path
from typing import Any

from .client import AgentAPIError, AgentAuthError, AgentClient
from .config import AgentConfig
from .credentials import CredentialBindingConfigError
from .external import ExternalWorkflowConfigError
from .handlers import registered_codes
from .mtls import OpenSSLUnavailable, mtls_env_exports, register_mtls
from .runtime import AgentRuntime

# 工作流注册响应中允许回显到 stdout 的字段（白名单）：
# 仅包含工作流/契约标识与状态类标量；`output_schema` 等字段值、凭据与未知字段一律不打印。
_WORKFLOW_REGISTER_SUMMARY_FIELDS = (
    "workflow_code",
    "workflow_name",
    "workflow_definition_id",
    "workflow_version_id",
    "workflow_version",
    "workflow_version_status",
    "execution_mode",
    "browser_engine",
    "asset_id",
    "asset_code",
    "contract_version_id",
    "contract_version",
    "contract_status",
    "auto_published",
    "requires_review",
    "binding_id",
    "binding_type",
    "is_required",
)


class WorkflowManifestError(ValueError):
    """工作流注册 manifest 本地读取/解析错误（不包含 manifest 正文，避免回显敏感内容）。"""


def _configure_logging(verbose: bool) -> None:
    logging.basicConfig(
        level=logging.DEBUG if verbose else logging.INFO,
        format="%(asctime)s %(levelname)s %(name)s %(message)s",
        stream=sys.stderr,
    )


def _load_workflow_manifest(path: str) -> dict[str, Any]:
    """读取 UTF-8 JSON object manifest；任何本地错误给出明确原因且不回显文件内容。"""
    try:
        raw = Path(path).read_text(encoding="utf-8")
    except FileNotFoundError:
        raise WorkflowManifestError(f"文件不存在：{path}") from None
    except IsADirectoryError:
        raise WorkflowManifestError(f"路径是目录而不是文件：{path}") from None
    except UnicodeDecodeError:
        raise WorkflowManifestError(f"文件不是合法的 UTF-8 文本：{path}") from None
    except OSError as error:
        reason = error.strerror or error.__class__.__name__
        raise WorkflowManifestError(f"无法读取文件：{path}（{reason}）") from None
    try:
        manifest = json.loads(raw)
    except json.JSONDecodeError as error:
        raise WorkflowManifestError(
            f"不是合法 JSON：{path}（第 {error.lineno} 行第 {error.colno} 列）"
        ) from None
    if not isinstance(manifest, dict):
        raise WorkflowManifestError("manifest 顶层必须是 JSON object")
    return manifest


def _workflow_registration_summary(data: dict[str, Any]) -> dict[str, Any]:
    """从注册响应 data 中抽取安全摘要（白名单 + 仅标量值）。"""
    summary: dict[str, Any] = {}
    for field in _WORKFLOW_REGISTER_SUMMARY_FIELDS:
        if field not in data:
            continue
        value = data[field]
        if value is None or isinstance(value, (str, int, float, bool)):
            summary[field] = value
    return summary


def cmd_register_workflow(config: AgentConfig, manifest_path: str) -> int:
    """注册工作流（POST /agent/v1/workflows/register）。

    - 本地错误（文件缺失、非法 JSON、非 object、配置非法）与凭证错误 → 退出码 2；
    - 后端业务错误（含 409 不可变冲突、网络不可达）→ 退出码 1；
    - 后端受理（HTTP 200）一律退出码 0，包括 workflow 版本为 draft / requires_review=true；
      stdout 只输出安全摘要 JSON（白名单字段），凭据/Authorization/manifest 正文不打印。
    """
    try:
        manifest = _load_workflow_manifest(manifest_path)
    except WorkflowManifestError as error:
        print(f"工作流注册失败：{error}", file=sys.stderr)
        return 2

    client = AgentClient(config)
    try:
        data = client.register_workflow(manifest)
    except AgentAuthError as error:
        print(
            f"工作流注册失败（凭证错误，请检查 DGP_API_KEY 或 mTLS 证书配置）：{error}",
            file=sys.stderr,
        )
        return 2
    except AgentAPIError as error:
        print(f"工作流注册失败：{error}", file=sys.stderr)
        return 1

    summary = _workflow_registration_summary(data)
    print(json.dumps(summary, ensure_ascii=False))
    if summary.get("workflow_version_status") == "draft" or summary.get("requires_review") is True:
        print(
            "提示：工作流版本当前为 draft（契约待审）；待契约发布后请重跑同一命令完成升版。",
            file=sys.stderr,
        )
    return 0


def cmd_register(config: AgentConfig, mtls: bool = False) -> int:
    """注册 Agent。

    - 默认（token 模式）：用注册码换取 per-agent API Key（提示仅此一次）；
    - `--mtls`：本地生成私钥+CSR（需要 openssl 子进程）→ 后端内部 CA 签发客户端证书 →
      保存 agent.key（0600）/agent.crt/ca.crt，并打印后续运行所需的 DGP_AGENT_TLS_* 环境变量。
      私钥/证书正文不打印、不写日志。
    """
    if mtls:
        return _cmd_register_mtls(config)
    runtime = AgentRuntime(config)
    result = runtime.ensure_registered()
    print(json.dumps(result, ensure_ascii=False))
    if result.get("api_key"):
        print("提示：请把 api_key 保存为 DGP_API_KEY（后端仅返回一次）", file=sys.stderr)
    return 0


def _cmd_register_mtls(config: AgentConfig) -> int:
    """mTLS 入网：错误分类型给出可读提示（openssl 缺失 / 后端业务错误）。"""
    try:
        result = register_mtls(config)
    except OpenSSLUnavailable as error:
        print(f"mTLS 入网失败：{error}", file=sys.stderr)
        return 2
    except AgentAPIError as error:
        print(f"mTLS 入网失败：{error}", file=sys.stderr)
        return 1
    # stdout 只输出摘要 JSON（无证书/私钥正文），便于脚本解析。
    print(json.dumps(result, ensure_ascii=False))
    print("提示：客户端私钥仅保存在本机（文件权限 0600），请勿提交到仓库或暴露给不可信环境。", file=sys.stderr)
    for line in mtls_env_exports(result):
        print(line, file=sys.stderr)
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
        # mTLS 现状（只打印路径/开关，不读取或输出私钥/证书内容）。
        "mtls": {
            "enabled": config.mtls_enabled(),
            "cert_file": config.tls_cert_file,
            "key_file": config.tls_key_file,
            "ca_file": config.tls_ca_file,
            "cert_dir": str(config.cert_dir),
            "openssl_available": bool(shutil.which("openssl")),
        },
        "handlers": registered_codes(),
        # 外部工作流只打印受控摘要（workflow_code 与限额），**不打印 argv**（参数可能含凭据/地址）。
        "external_workflows": {
            "enabled": bool(config.external_workflows),
            "workflow_codes": sorted(config.external_workflows),
            "timeout_seconds": config.external_timeout_seconds,
            "max_output_bytes": config.external_max_output_bytes,
        },
        # 运行时凭证绑定只展示映射标签（启用状态 / workflow 列表 / 环境变量名），**不展示凭证值**。
        "credential_bindings": {
            "enabled": bool(config.credential_bindings),
            "workflow_codes": sorted(config.credential_bindings),
            "env_vars": {
                workflow_code: sorted(bindings.values())
                for workflow_code, bindings in config.credential_bindings.items()
            },
        },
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
    parser.add_argument(
        "command",
        choices=["run", "register", "register-workflow", "doctor"],
        help="子命令",
    )
    parser.add_argument(
        "--mtls",
        action="store_true",
        help="mTLS 入网（仅 register）：生成私钥与 CSR，由后端内部 CA 签发客户端证书",
    )
    parser.add_argument(
        "-f",
        "--file",
        dest="manifest",
        help="工作流注册 manifest JSON 文件路径（仅 register-workflow）",
    )
    parser.add_argument("-v", "--verbose", action="store_true", help="调试日志")
    args = parser.parse_args(argv)
    if args.mtls and args.command != "register":
        parser.error("--mtls 仅用于 register 子命令")
    if args.manifest is not None and args.command != "register-workflow":
        parser.error("--file/-f 仅用于 register-workflow 子命令")
    if args.command == "register-workflow" and not args.manifest:
        parser.error("register-workflow 需要 --file/-f 指定 manifest 文件")

    _configure_logging(args.verbose)
    try:
        config = AgentConfig()
    except (ExternalWorkflowConfigError, CredentialBindingConfigError) as error:
        # 外部工作流/凭证绑定配置非法必须明确失败，不静默降级（错误消息不回显配置内容）。
        print(f"Agent 配置错误：{error}", file=sys.stderr)
        return 2
    if args.command == "register":
        return cmd_register(config, mtls=args.mtls)
    if args.command == "register-workflow":
        return cmd_register_workflow(config, args.manifest)
    if args.command == "doctor":
        return cmd_doctor(config)
    return cmd_run(config)


if __name__ == "__main__":
    raise SystemExit(main())
