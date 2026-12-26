"""通用外部工作流执行桥（公开、无目标特定逻辑）。

设计目标：把"真实业务工作流"以**外部私有命令**的形式接入公开 Agent，而目标系统的代码、地址、
凭据与样例数据全部留在仓外。本模块只实现通用协议与安全边界，不包含任何具体系统信息。

配置（环境变量，由 `AgentConfig` 解析）：
    - `DGP_AGENT_EXTERNAL_WORKFLOWS`：JSON object，`workflow_code -> argv 数组`。
      `argv` 直接传给 `subprocess`（**不经过 shell**），`argv[0]` 必须是绝对路径；
    - `DGP_AGENT_EXTERNAL_TIMEOUT_SECONDS`：单次执行超时（秒，默认 300）；
    - `DGP_AGENT_EXTERNAL_MAX_OUTPUT_BYTES`：stdout 字节上限（默认 8 MiB）。

执行协议：
    - stdin：任务 payload 的 JSON（UTF-8）；
    - stdout：**单个 JSON object**：
      `{"success": bool, "source_data": object, "source_system": str,
        "source_record_id": str, "error_message": str,
        "logs": [{"level": str, "message": str, "metadata": object}]}`；
    - 非零退出、超时、非法 JSON、stdout 超限 → 任务失败（受控错误描述），绝不抛出到 worker。

环境变量注入（可选，运行时目标凭证）：
    - `run_external_workflow(..., extra_env=...)` 把额外环境变量与继承环境合并后只传给子进程；
      桥自身不会把 `extra_env` 的值写入 argv、stdout、stderr、日志或错误消息，`shell=False` 保持不变。

安全边界（平台日志/错误消息中**不得**出现）：
    - 任务 payload、子进程 stdout 原文、raw stderr、命令参数（可能含凭据/地址）；
    - 注入子进程的环境变量值（凭证值）；`extra_env` 非法时只返回受控描述、不拼接/回显内容；
    - stderr 仅在本地被读取丢弃（不保存、不转发），日志只包含外部命令自己声明且通过基本结构
      校验的 `logs` 字段；
    - 任何失败路径都只返回受控错误描述，不拼接异常详情（异常详情可能带命令路径/参数）。
"""

from __future__ import annotations

import json
import logging
import math
import os
import re
import signal
import subprocess
import threading
import time
from typing import Any, Mapping, Sequence

from .handlers import TaskOutcome

logger = logging.getLogger("dgp_agent")

DEFAULT_EXTERNAL_TIMEOUT_SECONDS = 300.0
DEFAULT_EXTERNAL_MAX_OUTPUT_BYTES = 8 * 1024 * 1024

# 受控错误描述（不包含 payload / stdout / stderr / argv / 异常详情）。
ERROR_CONFIG_INVALID = "外部工作流配置非法"
ERROR_PAYLOAD_NOT_SERIALIZABLE = "任务 payload 无法序列化为 JSON"
ERROR_SPAWN = "外部工作流启动失败"
ERROR_TIMEOUT = "外部工作流执行超时"
ERROR_OUTPUT_LIMIT = "外部工作流输出超过大小上限"
ERROR_INVALID_OUTPUT = "外部工作流输出不是合法的单个 JSON 对象"
ERROR_INVALID_FIELD = "外部工作流输出字段不符合协议"
ERROR_INVALID_ENV = "外部工作流环境变量配置非法"
ERROR_UNEXPECTED = "外部工作流执行异常"

# 单次读取块大小（stdout/stderr 都按块读取，避免一次性把大输出读进内存）。
_CHUNK_SIZE = 64 * 1024
# 主循环轮询间隔（秒）：同时等待"输出超限"事件，保证超限时能及时终止子进程。
_POLL_INTERVAL = 0.05
_ENV_KEY_RE = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*$")


class ExternalWorkflowConfigError(ValueError):
    """外部工作流配置非法（必须明确失败，禁止静默降级）。"""


def _validate_argv(workflow_code: str, argv: Any) -> list[str]:
    """校验单个工作流的 argv：非空字符串数组，`argv[0]` 必须是绝对路径。

    错误消息不包含 argv 元素本身（参数中可能含凭据/地址等敏感信息），只给出位置与规则。
    """
    if not isinstance(argv, list) or not argv:
        raise ExternalWorkflowConfigError(
            f"DGP_AGENT_EXTERNAL_WORKFLOWS 中 workflow_code={workflow_code!r} 的 argv 必须是非空字符串数组"
        )
    for index, item in enumerate(argv):
        if not isinstance(item, str) or "\x00" in item:
            raise ExternalWorkflowConfigError(
                f"DGP_AGENT_EXTERNAL_WORKFLOWS 中 workflow_code={workflow_code!r} 的 argv[{index}] "
                "必须是字符串且不能包含 NUL"
            )
    if not os.path.isabs(argv[0]):
        raise ExternalWorkflowConfigError(
            f"DGP_AGENT_EXTERNAL_WORKFLOWS 中 workflow_code={workflow_code!r} 的 argv[0] 必须是绝对路径"
            "（直接 exec，不经过 shell 或 PATH 解析）"
        )
    return list(argv)


def validate_external_workflows(mapping: Any) -> dict[str, list[str]]:
    """校验/规范化 workflow_code -> argv 映射（供环境变量解析与直接构造配置共用）。"""
    if not isinstance(mapping, dict):
        raise ExternalWorkflowConfigError(
            "DGP_AGENT_EXTERNAL_WORKFLOWS 必须是 JSON 对象（workflow_code -> argv 数组）"
        )
    result: dict[str, list[str]] = {}
    for workflow_code, argv in mapping.items():
        if not isinstance(workflow_code, str) or not workflow_code or workflow_code != workflow_code.strip():
            raise ExternalWorkflowConfigError(
                "DGP_AGENT_EXTERNAL_WORKFLOWS 的 workflow_code 必须是非空字符串且不含首尾空白"
            )
        result[workflow_code] = _validate_argv(workflow_code, argv)
    return result


def _reject_duplicate_keys(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
    """JSON 解析钩子：同一对象内出现重复 workflow_code 时明确失败（避免后者静默覆盖前者）。"""
    result: dict[str, Any] = {}
    for key, value in pairs:
        if key in result:
            raise ExternalWorkflowConfigError(
                f"DGP_AGENT_EXTERNAL_WORKFLOWS 中 workflow_code={key!r} 重复出现"
            )
        result[key] = value
    return result


def parse_external_workflows(raw: str) -> dict[str, list[str]]:
    """解析 `DGP_AGENT_EXTERNAL_WORKFLOWS`（未设置/空白表示未启用，返回空映射）。

    非法配置一律抛出 `ExternalWorkflowConfigError`，不静默忽略、不降级为"全部走本地 handler"。
    """
    text = (raw or "").strip()
    if not text:
        return {}
    try:
        data = json.loads(text, object_pairs_hook=_reject_duplicate_keys)
    except ExternalWorkflowConfigError:
        raise
    except json.JSONDecodeError as error:
        # 只给出位置（行/列），不回显原始配置内容（可能含敏感命令参数）。
        raise ExternalWorkflowConfigError(
            f"DGP_AGENT_EXTERNAL_WORKFLOWS 不是合法 JSON（第 {error.lineno} 行第 {error.colno} 列）"
        ) from None
    except (ValueError, RecursionError):
        raise ExternalWorkflowConfigError("DGP_AGENT_EXTERNAL_WORKFLOWS 不是合法 JSON") from None
    return validate_external_workflows(data)


def validate_external_timeout(value: Any) -> float:
    """校验超时秒数：必须是有限正数。"""
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise ExternalWorkflowConfigError("DGP_AGENT_EXTERNAL_TIMEOUT_SECONDS 必须是正数（秒）")
    seconds = float(value)
    if not math.isfinite(seconds) or seconds <= 0:
        raise ExternalWorkflowConfigError("DGP_AGENT_EXTERNAL_TIMEOUT_SECONDS 必须是正数（秒）")
    return seconds


def validate_external_max_output_bytes(value: Any) -> int:
    """校验 stdout 字节上限：必须是正整数。"""
    if isinstance(value, bool) or not isinstance(value, int) or value <= 0:
        raise ExternalWorkflowConfigError("DGP_AGENT_EXTERNAL_MAX_OUTPUT_BYTES 必须是正整数（字节）")
    return value


def _build_child_env(extra_env: Any) -> dict[str, str] | None:
    """把 `extra_env` 与当前进程环境合并为子进程环境（`None` 表示沿用继承环境）。

    只接受合法环境变量名与字符串值（不含 NUL）；非法配置抛 `ExternalWorkflowConfigError`，
    错误消息不包含任何键/值（可能含凭证）。
    """
    if extra_env is None:
        return None
    if not isinstance(extra_env, Mapping):
        raise ExternalWorkflowConfigError("外部工作流 extra_env 必须是字符串映射")
    merged = dict(os.environ)
    for key, value in extra_env.items():
        if not isinstance(key, str) or not _ENV_KEY_RE.fullmatch(key):
            raise ExternalWorkflowConfigError("外部工作流 extra_env 的环境变量名不合法")
        if not isinstance(value, str) or "\x00" in value:
            raise ExternalWorkflowConfigError("外部工作流 extra_env 的环境变量值不合法")
        merged[key] = value
    return merged


# ---------- 子进程 I/O（有界读取；不转发原文） ----------


def _pump_stdout(
    stream: Any,
    max_bytes: int,
    limit_exceeded: threading.Event,
    chunks: list[bytes],
) -> None:
    """读取 stdout 直到 EOF 或超过上限；超限时置位事件并停止读取（由主线程终止子进程）。"""
    total = 0
    try:
        while True:
            chunk = stream.read(_CHUNK_SIZE)
            if not chunk:
                break
            total += len(chunk)
            if total > max_bytes:
                limit_exceeded.set()
                break
            chunks.append(chunk)
    except (OSError, ValueError):
        # 管道被关闭/进程被终止：按已读取的部分处理（失败路径会由超时/退出码/协议校验决定）。
        pass
    finally:
        try:
            stream.close()
        except OSError:
            pass


def _drain_stderr(stream: Any) -> None:
    """持续排空 stderr 后丢弃：防止子进程写满管道阻塞，同时不把 raw stderr 带到任何输出。"""
    try:
        while True:
            chunk = stream.read(_CHUNK_SIZE)
            if not chunk:
                break
    except (OSError, ValueError):
        pass
    finally:
        try:
            stream.close()
        except OSError:
            pass


def _feed_stdin(stream: Any, data: bytes) -> None:
    """把 payload JSON 写入子进程 stdin；子进程提前退出时忽略写失败。"""
    try:
        stream.write(data)
        stream.flush()
    except (BrokenPipeError, OSError, ValueError):
        pass
    finally:
        try:
            stream.close()
        except OSError:
            pass


def _kill_process_group(process: subprocess.Popen) -> None:
    """终止子进程及其进程组（POSIX 上 `start_new_session=True` 使其成为组长），并回收。"""
    if os.name == "posix":
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except (ProcessLookupError, PermissionError, OSError):
            pass
    if process.poll() is None:
        try:
            process.kill()
        except OSError:
            pass
    try:
        process.wait(timeout=5)
    except subprocess.TimeoutExpired:
        pass


# ---------- 输出协议解析 ----------


def _failure(message: str) -> TaskOutcome:
    return TaskOutcome(success=False, error_message=message)


def _validate_log_entry(item: Any) -> dict[str, Any] | None:
    """基本结构校验单条 log；通过则只保留协议字段，否则丢弃（不转发未校验内容）。"""
    if not isinstance(item, dict):
        return None
    level = item.get("level")
    message = item.get("message")
    metadata = item.get("metadata", {})
    if not isinstance(level, str) or not isinstance(message, str) or not isinstance(metadata, dict):
        return None
    return {"level": level, "message": message, "metadata": metadata}


def _invalid_field(detail: str) -> str:
    return f"{ERROR_INVALID_FIELD}：{detail}"


def parse_external_output(raw: bytes) -> TaskOutcome:
    """解析并校验外部命令的 stdout（单个 JSON object），返回受控的 `TaskOutcome`。

    非法 JSON / 字段类型不符 → 失败结果（错误消息为受控描述，不回显任何原文）。
    """
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError:
        return _failure(ERROR_INVALID_OUTPUT)
    try:
        data = json.loads(text)
    except (ValueError, RecursionError):
        return _failure(ERROR_INVALID_OUTPUT)
    if not isinstance(data, dict):
        return _failure(ERROR_INVALID_OUTPUT)

    success = data.get("success")
    if not isinstance(success, bool):
        return _failure(_invalid_field("success 必须为布尔值"))

    source_data = data.get("source_data", {})
    if not isinstance(source_data, dict):
        return _failure(_invalid_field("source_data 必须为对象"))

    source_system = data.get("source_system", "")
    if not isinstance(source_system, str):
        return _failure(_invalid_field("source_system 必须为字符串"))

    source_record_id = data.get("source_record_id", "")
    if not isinstance(source_record_id, str):
        return _failure(_invalid_field("source_record_id 必须为字符串"))

    error_message = data.get("error_message", "")
    if not isinstance(error_message, str):
        return _failure(_invalid_field("error_message 必须为字符串"))

    logs_raw = data.get("logs", [])
    if not isinstance(logs_raw, list):
        return _failure(_invalid_field("logs 必须为数组"))

    logs: list[dict[str, Any]] = []
    dropped = 0
    for item in logs_raw:
        entry = _validate_log_entry(item)
        if entry is None:
            dropped += 1
        else:
            logs.append(entry)
    if dropped:
        # 只记录受控计数（不记录被丢弃内容），便于本地排障。
        logger.warning("外部工作流有 %s 条 log 未通过结构校验，已丢弃（不转发）", dropped)

    if not success and not error_message.strip():
        # 外部命令只给了 success=false 没给原因：用受控描述兜底，避免空错误消息。
        error_message = "外部工作流报告执行失败"

    return TaskOutcome(
        success=success,
        source_data=source_data,
        source_system=source_system,
        source_record_id=source_record_id,
        error_message=error_message,
        logs=logs,
    )


# ---------- 执行入口 ----------


def run_external_workflow(
    workflow_code: str,
    argv: Sequence[str],
    payload: dict[str, Any],
    *,
    timeout_seconds: float,
    max_output_bytes: int,
    extra_env: Mapping[str, str] | None = None,
) -> TaskOutcome:
    """执行一个外部工作流命令并返回 `TaskOutcome`；任何异常都转成受控失败结果，绝不外抛。

    `extra_env`（可选）与继承环境合并后**只注入子进程**，不写入 argv/stdout/logs/错误消息。
    """
    try:
        return _execute_external_workflow(
            workflow_code,
            argv,
            payload,
            timeout_seconds=timeout_seconds,
            max_output_bytes=max_output_bytes,
            extra_env=extra_env,
        )
    except Exception:  # noqa: BLE001 —— 外部路径绝不能让 worker 崩溃，也不能泄漏异常详情
        logger.error("外部工作流执行异常（workflow_code=%s）", workflow_code)
        return _failure(ERROR_UNEXPECTED)


def _execute_external_workflow(
    workflow_code: str,
    argv: Sequence[str],
    payload: dict[str, Any],
    *,
    timeout_seconds: float,
    max_output_bytes: int,
    extra_env: Mapping[str, str] | None = None,
) -> TaskOutcome:
    # 防御性复核：即使配置被直接构造/篡改，也不以非绝对路径或非法参数启动子进程。
    argv_list = list(argv or [])
    if (
        not argv_list
        or not all(isinstance(item, str) and "\x00" not in item for item in argv_list)
        or not os.path.isabs(argv_list[0])
    ):
        return _failure(ERROR_CONFIG_INVALID)
    try:
        timeout = validate_external_timeout(timeout_seconds)
        output_limit = validate_external_max_output_bytes(max_output_bytes)
    except ExternalWorkflowConfigError:
        return _failure(ERROR_CONFIG_INVALID)

    try:
        child_env = _build_child_env(extra_env)
    except ExternalWorkflowConfigError:
        # 不回显 extra_env 的键值（可能含凭证）。
        logger.error("外部工作流环境变量配置非法（workflow_code=%s）", workflow_code)
        return _failure(ERROR_INVALID_ENV)

    try:
        payload_bytes = json.dumps(payload, ensure_ascii=False).encode("utf-8")
    except (TypeError, ValueError):
        # 序列化失败详情可能包含 payload 内容，禁止回显。
        return _failure(ERROR_PAYLOAD_NOT_SERIALIZABLE)

    try:
        process = subprocess.Popen(
            argv_list,
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            shell=False,
            close_fds=True,
            start_new_session=(os.name == "posix"),
            env=child_env,
        )
    except (OSError, ValueError):
        # 异常文本可能包含命令路径/参数，禁止回显。
        logger.error("外部工作流启动失败（workflow_code=%s）", workflow_code)
        return _failure(ERROR_SPAWN)

    limit_exceeded = threading.Event()
    stdout_chunks: list[bytes] = []
    stdout_thread = threading.Thread(
        target=_pump_stdout,
        args=(process.stdout, output_limit, limit_exceeded, stdout_chunks),
        name="dgp-external-stdout",
        daemon=True,
    )
    stderr_thread = threading.Thread(
        target=_drain_stderr,
        args=(process.stderr,),
        name="dgp-external-stderr",
        daemon=True,
    )
    stdin_thread = threading.Thread(
        target=_feed_stdin,
        args=(process.stdin, payload_bytes),
        name="dgp-external-stdin",
        daemon=True,
    )
    for thread in (stdout_thread, stderr_thread, stdin_thread):
        thread.start()

    deadline = time.monotonic() + timeout
    timed_out = False
    exited = False
    while True:
        if limit_exceeded.is_set():
            break
        if process.poll() is not None:
            exited = True
            break
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            timed_out = True
            break
        limit_exceeded.wait(timeout=min(remaining, _POLL_INTERVAL))

    if timed_out or limit_exceeded.is_set():
        _kill_process_group(process)
    elif exited:
        # 子进程已退出：等 stdout 读完（最多等到截止时间）。若后代进程仍持有 stdout 导致
        # 无法读到 EOF，按超时处理并清理整个进程组，避免 worker 被卡死。
        remaining = deadline - time.monotonic()
        if remaining > 0:
            stdout_thread.join(timeout=remaining)
        if stdout_thread.is_alive():
            timed_out = True
            _kill_process_group(process)

    # 收尾：清理子进程（正常退出时已回收），并给 I/O 线程有限的退出时间（均为 daemon）。
    if process.poll() is None:
        _kill_process_group(process)
    for thread in (stdout_thread, stderr_thread, stdin_thread):
        thread.join(timeout=1.0)

    if limit_exceeded.is_set():
        logger.warning(
            "外部工作流输出超过上限（workflow_code=%s, max_output_bytes=%s）",
            workflow_code, output_limit,
        )
        return _failure(ERROR_OUTPUT_LIMIT)
    if timed_out:
        logger.warning(
            "外部工作流执行超时（workflow_code=%s, timeout_seconds=%s）", workflow_code, timeout
        )
        return _failure(ERROR_TIMEOUT)

    exit_code = process.returncode
    if exit_code != 0:
        logger.warning("外部工作流非零退出（workflow_code=%s, exit_code=%s）", workflow_code, exit_code)
        return _failure(f"外部工作流执行失败（退出码 {exit_code}）")

    raw_output = b"".join(stdout_chunks)
    outcome = parse_external_output(raw_output)
    if not outcome.success and (
        outcome.error_message == ERROR_INVALID_OUTPUT
        or outcome.error_message.startswith(ERROR_INVALID_FIELD)
    ):
        # 协议类失败：只记录受控错误类别，不记录 stdout 原文或外部命令自定义错误文本。
        logger.warning("外部工作流输出不符合协议（workflow_code=%s）", workflow_code)
    return outcome
