"""Worker 子进程（07 §三：动态 spawn + 每次领取 1 条）。

模型与职责划分：
    父进程（AgentRuntime 监督者）：心跳、聚合上报日志、spool 兜底、worker 生命周期（拉起/重启/优雅停止）；
    Worker 子进程：独立循环"领取 1 条 → 执行处理器 → 提交结果"，把日志与自身统计**经队列**交给父进程。

为什么日志要经父进程上报（07 §三）：
    N 个 worker 各自持连接上报会让后端连接数随 process_count 线性增长，且失败重试与 spool 兜底
    要在多处重复实现；集中到父进程后只有一条上报路径，spool 语义与单进程模式完全一致。

与设计的一处实现取舍（诚实说明）：
    07 §二/§三 描述的是"按下发事件动态 spawn、空队列退避后退出"。当前机器面是**拉取式**
    （worker 主动 claim，没有下发长连接），因此本实现采用**常驻 worker 池 + 空队列退避**：
    效果等价（并发度 = process_count、每次领取 1 条），代价是空闲时保留进程；
    后续接入下发长连接后可平滑切换为按需 spawn（接口已按 worker_id 维度设计，无需改动协议）。
"""

from __future__ import annotations

import logging
import multiprocessing as mp
import os
import queue
import time
from dataclasses import asdict, dataclass, field
from typing import Any

from .client import AgentAPIError, AgentAuthError, AgentClient, ClaimedTask
from .config import AgentConfig
from .credentials import CredentialAcquisitionError, resolve_credential_env
from .external import run_external_workflow
from .handlers import TaskOutcome, get_handler
from .spool import LogSpool

logger = logging.getLogger("dgp_agent")

# 状态常量（与 14 §4.8 的 worker 状态口径一致）。
WORKER_IDLE = "idle"
WORKER_RUNNING = "running"
WORKER_STOPPED = "stopped"
WORKER_ERROR = "error"

# "待命"类业务错误：run 终态/不存在/不属于本 Agent 等属于**正常生命周期**
# （一次下发跑完后 worker 继续轮询即可），不应计入失败退避、更不应让 worker 退出——
# 否则父进程会不断重启又立刻退出的 worker（实测踩到：跑完一轮后出现反复"退出→重启"churn）。
IDLE_CLAIM_ERROR_CODES = frozenset({
    "RUN_ALREADY_TERMINATED",
    "RUN_NOT_FOUND",
    "RUN_NOT_OWNED",
    "COMMON_NOT_FOUND",
})


@dataclass
class WorkerStats:
    """单个 worker 的运行统计（父进程据此聚合心跳的 workers 数组）。"""

    worker_id: int = 0
    pid: int = 0
    status: str = WORKER_IDLE
    tasks_executed: int = 0
    tasks_succeeded: int = 0
    tasks_failed: int = 0
    current_task_id: int | None = None
    last_error: str = ""
    updated_at: float = field(default_factory=time.time)

    def to_payload(self) -> dict[str, Any]:
        """转成心跳 workers 元素（14 §4.8；不含时间戳等内部字段）。"""
        payload = asdict(self)
        payload.pop("updated_at", None)
        if payload.get("current_task_id") is None:
            payload.pop("current_task_id", None)
        if not payload.get("last_error"):
            payload.pop("last_error", None)
        return payload


def execute_task(config: AgentConfig, client: AgentClient, task: ClaimedTask) -> TaskOutcome:
    """执行任务（按 workflow_code 分派：外部映射优先，否则走本地 handler）。

    外部工作流映射来自 `config.external_workflows`（随 `AgentConfig` 传入 worker 子进程），
    因此单进程与多 worker 两条路径共用本函数即可同时生效。
    若该 workflow 同时配置了凭证绑定（`config.credential_bindings`），执行外部命令前按当前
    `config.run_id` 获取一次目标凭证（进程内缓存），并只把 `DGP_CRED_*` 注入外部子进程——
    凭证值不进 payload/argv/日志/结果；获取失败转为受控失败结果（只含凭证名/错误码）。
    异常转失败结果，不让 worker 进程崩掉；外部路径的异常详情不外泄（可能含命令参数/路径）。
    """
    workflow_code = str(task.payload.get("workflow_code") or config.workflow_code)
    external_argv = config.external_workflows.get(workflow_code)
    credential_bindings = getattr(config, "credential_bindings", None) or {}
    bindings = credential_bindings.get(workflow_code) if external_argv is not None else None
    started = time.time()
    try:
        if external_argv is not None:
            extra_env: dict[str, str] | None = None
            credential_error: CredentialAcquisitionError | None = None
            if bindings:
                try:
                    extra_env = resolve_credential_env(config, client, workflow_code)
                except CredentialAcquisitionError as error:
                    credential_error = error
            if credential_error is not None:
                # 受控失败：error_message 只含凭证名（映射标签）与错误码，不含值/run 名称/后端原文。
                outcome = TaskOutcome(success=False, error_message=str(credential_error))
                logger.error(
                    "外部工作流凭证获取失败（workflow_code=%s, task_id=%s, error_code=%s）",
                    workflow_code, task.task_id, credential_error.code,
                )
            else:
                outcome = run_external_workflow(
                    workflow_code,
                    external_argv,
                    task.payload,
                    timeout_seconds=config.external_timeout_seconds,
                    max_output_bytes=config.external_max_output_bytes,
                    extra_env=extra_env,
                )
        else:
            outcome = get_handler(workflow_code)(task.payload)
    except Exception as error:  # noqa: BLE001 —— 处理器异常必须转成失败结果并上报
        if external_argv is not None:
            # 外部命令路径：异常详情可能包含 argv/路径/输出，只给受控描述。
            outcome = TaskOutcome(success=False, error_message="外部工作流执行异常")
            logger.error("外部工作流执行异常（workflow_code=%s, task_id=%s）", workflow_code, task.task_id)
        else:
            outcome = TaskOutcome(success=False, error_message=f"处理器异常：{error}")
            logger.exception("任务处理器异常（task_id=%s）", task.task_id)
    outcome.source_data = outcome.source_data or {}
    outcome.source_data.setdefault("execution_seconds", round(time.time() - started, 3))
    return outcome


def build_log_entries(config: AgentConfig, task: ClaimedTask, worker_id: int,
                      entries: list[dict[str, Any]], seq_start: int) -> list[dict[str, Any]]:
    """把处理器日志补全为机器面上报结构（11 §5.3）。

    `worker_id` 使用**逻辑 worker 编号**（而非 PID 取模），保证同一 worker 重启后
    在平台侧仍是同一编号，便于按 worker 维度看日志与统计。
    """
    payload: list[dict[str, Any]] = []
    for offset, entry in enumerate(entries, start=1):
        payload.append({
            "task_type": "capture_task",
            "task_id": task.task_id,
            "task_name": task.task_name,
            "run_id": config.run_id,
            "capture_batch_id": config.capture_batch_id,
            "worker_id": worker_id,
            "workflow_code": config.workflow_code,
            "level": str(entry.get("level", "info")),
            "message": str(entry.get("message", "")),
            "process_name": entry.get("process_name", f"dgp-agent-w{worker_id}"),
            "seq": seq_start + offset,
            "metadata": entry.get("metadata") or {},
            "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        })
    return payload


def worker_main(worker_id: int, config: AgentConfig, stats_queue: "mp.Queue[dict[str, Any]]",
                log_queue: "mp.Queue[list[dict[str, Any]]]", stop_event: Any,
                spool_dir: str | None = None) -> None:
    """Worker 子进程入口：循环"领取 → 执行 → 提交"，日志与统计经队列交给父进程。

    退出条件（三者之一）：父进程置位 stop_event（优雅停止）、鉴权失败（凭证被吊销）、
    连续领取异常超过 `config.max_claim_errors`（避免无凭证空转打爆后端）。
    """
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s %(message)s")
    client = AgentClient(config)
    stats = WorkerStats(worker_id=worker_id, pid=os.getpid(), status=WORKER_IDLE)
    # 子进程各自的 spool 兜底：父进程不可达时至少把日志落到同一 spool 目录（与父进程一致）。
    spool = LogSpool(
        spool_dir or config.spool_dir,
        max_batches=config.spool_max_batches,
        max_bytes=config.spool_max_bytes,
        max_batch_bytes=config.spool_max_batch_bytes,
        min_free_bytes=config.spool_min_free_bytes,
        replay_interval=config.spool_replay_interval,
    )
    seq = 0
    claim_errors = 0
    backoff = config.poll_interval

    def publish(status: str | None = None) -> None:
        if status:
            stats.status = status
        stats.updated_at = time.time()
        try:
            stats_queue.put_nowait(stats.to_payload())
        except queue.Full:  # 父进程积压时丢弃中间态，最后一次状态仍会被后续循环推送
            pass

    publish(WORKER_IDLE)
    logger.info("[worker-%s] 子进程启动（pid=%s）", worker_id, os.getpid())
    try:
        while not stop_event.is_set():
            try:
                task = client.claim_task(config.run_id, config.capture_batch_id, config.workflow_code)
                claim_errors = 0
                backoff = config.poll_interval
            except AgentAuthError as error:
                logger.error("[worker-%s] 鉴权失败，退出：%s", worker_id, error)
                stats.last_error = str(error)
                publish(WORKER_ERROR)
                return
            except AgentAPIError as error:
                code = getattr(error, "code", "") or ""
                if code in IDLE_CLAIM_ERROR_CODES:
                    # 正常生命周期（如 run 已终态）：待命即可，不清零也不累计失败次数。
                    stats.last_error = ""
                    publish(WORKER_IDLE)
                    stop_event.wait(config.poll_interval)
                    continue
                claim_errors += 1
                stats.last_error = str(error)
                logger.warning("[worker-%s] 领取失败（%s/%s）：%s", worker_id, claim_errors,
                               config.max_claim_errors, error)
                if claim_errors >= config.max_claim_errors:
                    publish(WORKER_ERROR)
                    return
                stop_event.wait(backoff)
                backoff = min(backoff * 2, config.idle_backoff_max)
                continue

            if task is None:
                publish(WORKER_IDLE)
                stop_event.wait(config.poll_interval)
                continue

            stats.current_task_id = task.task_id
            publish(WORKER_RUNNING)
            outcome = execute_task(config, client, task)
            seq += len(outcome.logs)
            entries = build_log_entries(config, task, worker_id, list(outcome.logs), seq - len(outcome.logs))
            ok = outcome.success
            try:
                client.submit_result(
                    task,
                    "succeeded" if ok else "failed",
                    source_data=outcome.source_data,
                    source_system=outcome.source_system,
                    source_record_id=outcome.source_record_id,
                    error_message=outcome.error_message,
                )
            except AgentAPIError as error:
                # 提交失败：任务由租约回收接管（18 §3.3），这里只记日志并继续领下一条。
                ok = False
                stats.last_error = str(error)
                logger.warning("[worker-%s] 结果提交失败（task_id=%s）：%s", worker_id, task.task_id, error)
                entries.append(
                    build_log_entries(config, task, worker_id,
                                      [{"level": "error", "message": f"结果提交失败：{error}"}], seq)[0]
                )
                seq += 1

            stats.tasks_executed += 1
            if ok:
                stats.tasks_succeeded += 1
            else:
                stats.tasks_failed += 1
            stats.current_task_id = None
            publish(WORKER_IDLE)

            if entries:
                try:
                    log_queue.put_nowait(entries)
                except queue.Full:
                    # 父进程积压：worker 自己落 spool，保证不丢日志（11 §十二）。
                    logger.warning("[worker-%s] 日志队列已满，落本地 spool（%s 条）", worker_id, len(entries))
                    spool.append(entries)
    finally:
        stats.status = WORKER_STOPPED
        stats.current_task_id = None
        publish(WORKER_STOPPED)
        logger.info("[worker-%s] 子进程退出（执行 %s 条）", worker_id, stats.tasks_executed)
