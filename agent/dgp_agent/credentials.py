"""运行时目标凭证：绑定映射解析、按 run 获取与进程内缓存、外部工作流 env 构建。

公开 Agent 只持有**映射标签**（workflow_code -> {凭证名 -> 环境变量名}），不读取、不保存、
不打印凭证值；值仅在任务执行时通过机器面 `POST /agent/v1/credentials:acquire` 获取，
并只注入外部工作流子进程的环境变量（见 `external.py` 的 `extra_env`）。

配置（环境变量，由 `AgentConfig` 解析）：
    - `DGP_AGENT_CREDENTIAL_BINDINGS`：JSON object，
      `workflow_code -> {credential_name: ENV_VAR_NAME}`；
      `ENV_VAR_NAME` 必须匹配 `^DGP_CRED_[A-Z0-9_]+$`，同一 workflow 内不能重名。
      非法配置在构造 `AgentConfig` 时即明确失败，错误消息不回显配置内容。

安全边界：
    - 缓存只存在内存（按 进程 + 后端 + run + workflow + 映射 分区），不落盘、不跨 run 复用；
    - 获取失败转换为受控的 `CredentialAcquisitionError`：消息只含凭证名（映射标签）与受控
      错误码，绝不包含凭证值、后端原始 message 或 run 名称；
    - 凭证值只出现在返回给外部执行器的 env 字典中，不进入任务 payload/argv/日志/结果。
"""

from __future__ import annotations

import json
import os
import re
import threading
from typing import Any, Mapping

from .external import ExternalWorkflowConfigError

ENV_NAME_PATTERN = r"^DGP_CRED_[A-Z0-9_]+$"
_ENV_NAME_RE = re.compile(r"^DGP_CRED_[A-Z0-9_]+$")
# 受控错误码允许的字符集（后端 code 只用于错误描述，避免把任意文本带进 outcome/日志）。
_ERROR_CODE_RE = re.compile(r"^[A-Za-z0-9_.:-]{1,64}$")

# 受控错误码（任务失败时仅这些码与凭证名会进入 error_message）。
ERROR_RUN_ID_INVALID = "AGENT_RUN_ID_INVALID"
ERROR_NO_CLIENT = "AGENT_CREDENTIAL_NO_CLIENT"
ERROR_ACQUIRE_FAILED = "AGENT_CREDENTIAL_ACQUIRE_FAILED"
ERROR_RESPONSE_INCOMPLETE = "AGENT_CREDENTIAL_RESPONSE_INCOMPLETE"
# 受控的取用用途（写入后端 credential.use 审计的 purpose；不含任何值/查询数据）。
ACQUIRE_PURPOSE = "external_workflow"


class CredentialBindingConfigError(ExternalWorkflowConfigError):
    """`DGP_AGENT_CREDENTIAL_BINDINGS` 配置非法（必须明确失败，禁止静默降级）。

    继承 `ExternalWorkflowConfigError`（同为配置类错误）：CLI/调用方按 `Agent 配置错误`
    统一处理，且仍属于 `ValueError`。
    """


class CredentialAcquisitionError(RuntimeError):
    """凭证获取/注入准备失败（消息为受控描述，不含凭证值）。

    `code` 为受控错误码（便于任务 error_message 与日志只记录错误码/凭证名）。
    """

    def __init__(self, code: str, message: str) -> None:
        super().__init__(message)
        self.code = code


# ---------- 配置解析与校验 ----------


def _is_valid_label(value: Any) -> bool:
    """映射标签（workflow_code / 凭证名）：非空、无首尾空白、无控制字符。"""
    if not isinstance(value, str) or not value or value != value.strip():
        return False
    return not any(ord(ch) < 32 or ord(ch) == 127 for ch in value)


def _reject_duplicate_keys(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
    """JSON 解析钩子：同一对象内出现重复键（workflow_code 或凭证名）时明确失败。

    消息不回显键名（配置内容可能被误填敏感信息）。
    """
    result: dict[str, Any] = {}
    for key, value in pairs:
        if key in result:
            raise CredentialBindingConfigError(
                "DGP_AGENT_CREDENTIAL_BINDINGS 中同一对象内存在重复键（workflow_code 或凭证名重复）"
            )
        result[key] = value
    return result


def validate_credential_bindings(mapping: Any) -> dict[str, dict[str, str]]:
    """校验/规范化 workflow_code -> {凭证名 -> 环境变量名}（环境变量解析与直接构造共用）。"""
    if not isinstance(mapping, dict):
        raise CredentialBindingConfigError(
            "DGP_AGENT_CREDENTIAL_BINDINGS 必须是 JSON 对象"
            "（workflow_code -> {凭证名 -> 环境变量名}）"
        )
    result: dict[str, dict[str, str]] = {}
    for wf_index, (workflow_code, bindings) in enumerate(mapping.items(), start=1):
        if not _is_valid_label(workflow_code):
            raise CredentialBindingConfigError(
                f"DGP_AGENT_CREDENTIAL_BINDINGS 第 {wf_index} 个 workflow_code "
                "必须是非空字符串且不含首尾空白/控制字符"
            )
        if not isinstance(bindings, dict):
            raise CredentialBindingConfigError(
                f"DGP_AGENT_CREDENTIAL_BINDINGS 第 {wf_index} 个 workflow 的凭证绑定"
                "必须是对象（凭证名 -> 环境变量名）"
            )
        if not bindings:
            raise CredentialBindingConfigError(
                f"DGP_AGENT_CREDENTIAL_BINDINGS 第 {wf_index} 个 workflow 的凭证绑定不能为空对象"
                "（不需要注入时请移除该 workflow）"
            )
        normalized: dict[str, str] = {}
        seen_env: dict[str, int] = {}
        for cred_index, (credential_name, env_name) in enumerate(bindings.items(), start=1):
            if not _is_valid_label(credential_name):
                raise CredentialBindingConfigError(
                    f"DGP_AGENT_CREDENTIAL_BINDINGS 第 {wf_index} 个 workflow 的第 {cred_index} 个凭证名"
                    "必须是非空字符串且不含首尾空白/控制字符"
                )
            if not isinstance(env_name, str) or not _ENV_NAME_RE.fullmatch(env_name):
                raise CredentialBindingConfigError(
                    f"DGP_AGENT_CREDENTIAL_BINDINGS 第 {wf_index} 个 workflow 的第 {cred_index} 个"
                    f"环境变量名必须匹配 {ENV_NAME_PATTERN}"
                )
            if env_name in seen_env:
                raise CredentialBindingConfigError(
                    f"DGP_AGENT_CREDENTIAL_BINDINGS 第 {wf_index} 个 workflow 的第 {cred_index} 个"
                    f"环境变量名与第 {seen_env[env_name]} 个重复"
                )
            seen_env[env_name] = cred_index
            normalized[credential_name] = env_name
        result[workflow_code] = normalized
    return result


def parse_credential_bindings(raw: str) -> dict[str, dict[str, str]]:
    """解析 `DGP_AGENT_CREDENTIAL_BINDINGS`（未设置/空白表示未启用，返回空映射）。

    非法配置一律抛出 `CredentialBindingConfigError`，不静默忽略、不降级为"不注入"。
    """
    text = (raw or "").strip()
    if not text:
        return {}
    try:
        data = json.loads(text, object_pairs_hook=_reject_duplicate_keys)
    except CredentialBindingConfigError:
        raise
    except json.JSONDecodeError as error:
        # 只给出位置（行/列），不回显原始配置内容。
        raise CredentialBindingConfigError(
            f"DGP_AGENT_CREDENTIAL_BINDINGS 不是合法 JSON（第 {error.lineno} 行第 {error.colno} 列）"
        ) from None
    except (ValueError, RecursionError):
        raise CredentialBindingConfigError("DGP_AGENT_CREDENTIAL_BINDINGS 不是合法 JSON") from None
    return validate_credential_bindings(data)


# ---------- 进程内缓存（不落盘、不跨 run 复用） ----------

# key: (pid, 机器面基址, run_id, workflow_code, 映射快照)
# value: (env 成功字典, 错误码, 错误消息)；失败也缓存，保证同一分区"最多获取一次"。
_CACHE_LOCK = threading.Lock()
_CACHE: dict[tuple[Any, ...], tuple[dict[str, str] | None, str, str]] = {}


def clear_credential_cache() -> None:
    """清空进程内凭证缓存（测试/显式重置用；不落盘、不影响子进程之外的任何状态）。"""
    with _CACHE_LOCK:
        _CACHE.clear()


def _safe_error_code(code: Any) -> str:
    text = str(code or "").strip()
    return text if _ERROR_CODE_RE.fullmatch(text) else "UNKNOWN"


def _names_label(bindings: Mapping[str, str]) -> str:
    """失败消息中的凭证名列表（仅映射标签，不含值；过长时截断）。"""
    joined = ", ".join(sorted(bindings))
    if len(joined) > 200:
        joined = joined[:197] + "..."
    return joined or "-"


def _failure_message(bindings: Mapping[str, str], code: str) -> str:
    return f"凭证获取失败（凭证：{_names_label(bindings)}；错误码：{_safe_error_code(code)}）"


def _current_run_id(config: Any) -> int:
    """从当前 config 读取 run_id（不缓存：直接执行路径可能在 dispatch 后才设置 run_id）。"""
    raw = getattr(config, "run_id", 0)
    if isinstance(raw, bool):
        return 0
    try:
        return int(raw)
    except (TypeError, ValueError):
        return 0


def _machine_base(config: Any) -> str:
    try:
        return str(config.machine_base())
    except Exception:  # noqa: BLE001 —— 缓存分区辅助，异常时退化为空串
        return ""


def _acquire_env(
    client: Any,
    run_id: int,
    workflow_code: str,
    bindings: Mapping[str, str],
) -> dict[str, str]:
    """调用客户端获取凭证并构造 `环境变量名 -> 值` 字典（失败抛受控异常）。"""
    label = _names_label(bindings)
    if client is None:
        raise CredentialAcquisitionError(
            ERROR_NO_CLIENT,
            f"凭证获取失败（凭证：{label}；错误码：{ERROR_NO_CLIENT}）",
        )
    # 延迟导入：config -> credentials 是模块级依赖，避免与 client -> config 形成循环导入。
    from .client import AgentAPIError

    names = list(bindings.keys())
    try:
        values = client.acquire_credentials(run_id, workflow_code, names, purpose=ACQUIRE_PURPOSE)
    except AgentAPIError as error:
        code = _safe_error_code(getattr(error, "code", ""))
        raise CredentialAcquisitionError(code, _failure_message(bindings, code)) from None
    except Exception:  # noqa: BLE001 —— 任何异常都不能让凭证值/后端详情外泄
        raise CredentialAcquisitionError(
            ERROR_ACQUIRE_FAILED, _failure_message(bindings, ERROR_ACQUIRE_FAILED)
        ) from None

    if not isinstance(values, dict):
        raise CredentialAcquisitionError(
            ERROR_RESPONSE_INCOMPLETE, _failure_message(bindings, ERROR_RESPONSE_INCOMPLETE)
        )
    env: dict[str, str] = {}
    for credential_name, env_name in bindings.items():
        value = values.get(credential_name)
        if not isinstance(value, str):
            raise CredentialAcquisitionError(
                ERROR_RESPONSE_INCOMPLETE, _failure_message(bindings, ERROR_RESPONSE_INCOMPLETE)
            )
        env[env_name] = value
    return env


def resolve_credential_env(config: Any, client: Any, workflow_code: str) -> dict[str, str] | None:
    """按当前 config 的 run/workflow/映射解析凭证 env（无绑定返回 `None`）。

    - 无绑定：返回 `None`，调用方保持旧行为（不发起获取、不注入）；
    - `config.run_id <= 0`：受控失败（不缓存，因为之后可能被 dispatch 设置）；
    - 同一进程内同一 `(进程, 后端, run_id, workflow_code, 映射)` 最多获取一次；
      成功与失败都缓存，不落盘；新 run / 新映射会重新获取（可拿到轮换后的新版本）。
    """
    bindings = getattr(config, "credential_bindings", None)
    if not isinstance(bindings, Mapping):
        return None
    binding = bindings.get(workflow_code)
    if not binding:
        return None

    run_id = _current_run_id(config)
    if run_id <= 0:
        raise CredentialAcquisitionError(
            ERROR_RUN_ID_INVALID,
            f"凭证获取失败：未配置有效 run_id（错误码：{ERROR_RUN_ID_INVALID}）",
        )

    mapping_snapshot = tuple(sorted(binding.items()))
    key = (os.getpid(), _machine_base(config), run_id, workflow_code, mapping_snapshot)
    with _CACHE_LOCK:
        cached = _CACHE.get(key)
        if cached is not None:
            env, code, message = cached
            if env is not None:
                return dict(env)
            raise CredentialAcquisitionError(code or ERROR_ACQUIRE_FAILED, message)
        try:
            env = _acquire_env(client, run_id, workflow_code, binding)
        except CredentialAcquisitionError as error:
            _CACHE[key] = (None, error.code, str(error))
            raise
        _CACHE[key] = (env, "", "")
        return dict(env)
