"""任务处理器注册表（07 §四 worker 模型的最小实现）。

默认提供 `echo` 处理器：把 payload 原样回显为 `source_data`，用于链路自检（不产生真实采集副作用）。
后续接入真实采集/回填逻辑时，按 `workflow_code` 注册处理器即可，运行时无需改动。
"""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import Any, Callable


@dataclass
class TaskOutcome:
    """处理器执行结果。"""

    success: bool
    source_data: dict[str, Any] = field(default_factory=dict)
    source_system: str = ""
    source_record_id: str = ""
    error_message: str = ""
    # logs 为本次执行产生的日志条目（运行时负责上报或落 spool）。
    logs: list[dict[str, Any]] = field(default_factory=list)


TaskHandler = Callable[[dict[str, Any]], TaskOutcome]

_HANDLERS: dict[str, TaskHandler] = {}


def register_handler(workflow_code: str, handler: TaskHandler) -> None:
    """注册（或覆盖）某工作流的处理器。"""
    _HANDLERS[workflow_code] = handler


def get_handler(workflow_code: str) -> TaskHandler:
    """取处理器；未注册时回退到 echo（保证新工作流上线不会因缺处理器而静默失败）。"""
    return _HANDLERS.get(workflow_code, echo_handler)


def registered_codes() -> list[str]:
    """已注册的工作流编码（排障/自检用）。"""
    return sorted(_HANDLERS)


def echo_handler(payload: dict[str, Any]) -> TaskOutcome:
    """回显处理器：验证"领取 → 执行 → 提交结果"链路。"""
    record_id = str(payload.get("record_id") or payload.get("id") or "")
    return TaskOutcome(
        success=True,
        source_data={"echo": payload},
        source_system=str(payload.get("source_system", "agent-echo")),
        source_record_id=record_id,
        logs=[
            {
                "level": "info",
                "message": f"echo 处理器执行完成（record_id={record_id or '-'}）",
                "metadata": {"payload_keys": sorted(payload.keys())},
            }
        ],
    )
