"""Agent 运行时（07 §二/§三/§四；14 §4.3~§4.6）。

两种模式：

1. **单进程单轮**（`run_once`，验收/冒烟用）：
   心跳 → 补报 spool → 领取 1 条 → 执行处理器 → 提交结果 → 上报日志。

2. **多进程 worker 池**（`run_forever`，生产形态，07 §二/§三）：
   父进程（本类）负责**心跳 + 聚合上报日志 + spool 兜底 + worker 生命周期**；
   `process_count` 个 worker 子进程各自"领取 1 条 → 执行 → 提交结果"，日志与统计经队列回传。
   收到 SIGTERM/SIGINT 时置位 stop_event：worker 跑完当前任务即退出，父进程最后一次心跳置
   `draining` 并尽力补报 spool（16 §3.3 排空语义）。

日志集中上报的原因（07 §三）：N 个 worker 各自持连接会让后端连接数随并发线性增长，
且失败重试与 spool 兜底要在多处重复；集中到父进程后只有一条上报路径。
"""

from __future__ import annotations

import json
import logging
import multiprocessing as mp
import os
import queue
import signal
import time
from dataclasses import dataclass
from types import FrameType
from typing import Any, Callable

from .client import AgentAPIError, AgentAuthError, AgentClient, ClaimedTask
from .config import AgentConfig
from .handlers import TaskOutcome, get_handler
from .spool import LogSpool
from .worker import WorkerStats, execute_task, worker_main

logger = logging.getLogger("dgp_agent")


@dataclass
class RoundReport:
    """单轮执行结果（便于单测与验收断言）。"""

    heartbeat_ok: bool = False
    replayed_batches: int = 0
    claimed: bool = False
    task_id: int = 0
    outcome: str = ""
    logs_reported: int = 0
    logs_spooled: int = 0
    error: str = ""


def collect_resources() -> dict[str, Any]:
    """采集本机资源指标（读 /proc，缺失时退化为 0；不引入 psutil 依赖）。"""
    metrics: dict[str, Any] = {}
    try:
        with open("/proc/loadavg", encoding="utf-8") as handle:
            load1 = float(handle.read().split()[0])
        cpu_count = os.cpu_count() or 1
        metrics["cpu_usage_percent"] = round(min(load1 / cpu_count * 100, 100.0), 2)
    except (OSError, ValueError, IndexError):
        metrics["cpu_usage_percent"] = 0.0

    try:
        page_size = os.sysconf("SC_PAGE_SIZE")
        with open("/proc/meminfo", encoding="utf-8") as handle:
            info = {}
            for line in handle:
                key, _, value = line.partition(":")
                info[key.strip()] = int(value.strip().split()[0]) * 1024
        total = info.get("MemTotal", 0)
        available = info.get("MemAvailable", 0)
        metrics["memory_total_mb"] = total // (1024 * 1024)
        metrics["memory_usage_mb"] = max(total - available, 0) // (1024 * 1024)
        _ = page_size
    except (OSError, ValueError, KeyError):
        metrics["memory_total_mb"] = 0
        metrics["memory_usage_mb"] = 0

    try:
        usage = os.statvfs("/")
        total = usage.f_blocks * usage.f_frsize
        free = usage.f_bavail * usage.f_frsize
        metrics["disk_usage_percent"] = round((total - free) / total * 100, 2) if total else 0.0
    except (OSError, ZeroDivisionError):
        metrics["disk_usage_percent"] = 0.0

    metrics["browser_process_count"] = 0
    return metrics


class AgentRuntime:
    """Agent 运行时。"""

    def __init__(self, config: AgentConfig, client: AgentClient | None = None,
                 worker_factory: Callable[[int, Any, Any, Any], Any] | None = None) -> None:
        self.config = config
        self.client = client or AgentClient(config)
        self.spool = LogSpool(
            config.spool_dir,
            max_batches=config.spool_max_batches,
            max_bytes=config.spool_max_bytes,
            max_batch_bytes=config.spool_max_batch_bytes,
            min_free_bytes=config.spool_min_free_bytes,
            replay_interval=config.spool_replay_interval,
        )
        self.draining = False
        self._task_log_seq = 0
        # ---------- 多进程 worker 池状态（07 §三） ----------
        # workers：子进程句柄（按槽位）；worker_stats：各 worker 最近一次上报的统计。
        self.workers: list[Any] = []
        self.worker_stats: dict[int, WorkerStats] = {}
        self.worker_restarts: dict[int, int] = {}
        self._stats_queue: Any = None
        self._log_queue: Any = None
        self._stop_event: Any = None
        # worker_factory 允许注入（单测用假句柄验证"崩溃重启/优雅停止"，无需真的 fork）。
        self._worker_factory = worker_factory or self._spawn_worker

    # ---------- 日志 ----------

    def _log_entry(self, task: ClaimedTask, entry: dict[str, Any]) -> dict[str, Any]:
        """把处理器日志补全为机器面上报结构（11 §5.3）。"""
        self._task_log_seq += 1
        return {
            "task_type": "capture_task",
            "task_id": task.task_id,
            "task_name": task.task_name,
            "run_id": self.config.run_id,
            "capture_batch_id": self.config.capture_batch_id,
            "worker_id": os.getpid() % 1000,
            "workflow_code": self.config.workflow_code,
            "level": str(entry.get("level", "info")),
            "message": str(entry.get("message", "")),
            "process_name": entry.get("process_name", "dgp-agent"),
            "seq": self._task_log_seq,
            "metadata": entry.get("metadata") or {},
            "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        }

    def _flush_logs(self, entries: list[dict[str, Any]]) -> tuple[int, int]:
        """上报日志；失败落 spool。返回 (已上报, 已缓冲)。"""
        if not entries:
            return 0, 0
        try:
            self.client.report_logs(entries)
            return len(entries), 0
        except (AgentAPIError, AgentAuthError) as error:
            logger.warning("日志上报失败，落本地 spool：%s", error)
            self.spool.append(entries)
            return 0, len(entries)

    def replay_spool(self, limit: int | None = None) -> int:
        """补报本地积压日志（成功即删除批次）。

        限速（11 §十二）：调用前先看 `should_replay()`——后端不可达时按指数退避，
        避免"每轮心跳都重试"把后端打爆、把 Agent 日志刷屏；失败时**保留**批次（磁盘是最后防线）。
        """
        if not self.spool.should_replay():
            return 0
        replayed = 0
        failed = False
        for path, entries in self.spool.drain(limit if limit is not None else self.config.spool_replay_max_batches):
            if not entries:
                self.spool.delete(path)
                continue
            try:
                self.client.report_logs(entries)
            except (AgentAPIError, AgentAuthError) as error:
                logger.warning("spool 补报失败，保留批次 %s：%s", path.name, error)
                failed = True
                break
            self.spool.delete(path)
            replayed += 1
        self.spool.note_replay_result(ok=not failed)
        return replayed

    # ---------- 单轮 ----------

    def heartbeat_payload(self, status: str = "idle", current_run_id: int | None = None) -> dict[str, Any]:
        """构造心跳体（含资源、worker 池统计与 spool 积压）。

        `workers` 数组口径（14 §4.8）：
          - 多进程模式：父进程聚合各 worker 最近一次上报的统计（含当前任务与累计条数）；
          - 单进程单轮模式：只有父进程自己一个逻辑 worker（worker_id=0）。
        设计上心跳里同时给 `process_count`，便于平台侧核对"声称的并发度"与"实际在跑的 worker 数"。
        """
        workers = self.worker_snapshot()
        if not workers:
            workers = [
                {
                    "worker_id": 0,
                    "pid": os.getpid(),
                    "status": status,
                    "tasks_executed": 0,
                    "tasks_succeeded": 0,
                    "tasks_failed": 0,
                }
            ]
        payload: dict[str, Any] = {
            "status": status,
            "process_count": max(self.config.process_count, 1) if self.workers else 1,
            "workflow_code": self.config.workflow_code,
            "workers": workers,
        }
        payload.update(collect_resources())
        if current_run_id:
            payload["current_run_id"] = current_run_id
        # 父进程本地 spool 积压（跨 worker 共享同一目录）随心跳暴露，便于平台侧发现日志积压。
        # 除批次数外还上报字节与**丢弃/截断计数**：静默丢日志是不可接受的（11 §五 可观测性），
        # 平台侧据此告警"某 Agent 的日志兜底已在丢数据"。
        spool_stats = self.spool.stats()
        payload["spool_batches"] = spool_stats.batches
        payload["spool_entries"] = spool_stats.entries
        payload["spool_bytes"] = spool_stats.bytes
        payload["spool_enabled"] = spool_stats.enabled
        if not spool_stats.enabled and spool_stats.disabled_reason:
            payload["spool_disabled_reason"] = spool_stats.disabled_reason
        if spool_stats.dropped_batches or spool_stats.trimmed_entries:
            payload["spool_dropped_batches"] = spool_stats.dropped_batches
            payload["spool_dropped_entries"] = spool_stats.dropped_entries
            payload["spool_trimmed_entries"] = spool_stats.trimmed_entries
            logger.warning("spool 已丢弃 %s 批 / %s 条、截断 %s 条（配额或磁盘余量不足）",
                           spool_stats.dropped_batches, spool_stats.dropped_entries,
                           spool_stats.trimmed_entries)
        if spool_stats.replay_failures:
            payload["spool_replay_failures"] = spool_stats.replay_failures
        return payload

    def worker_snapshot(self) -> list[dict[str, Any]]:
        """读取各 worker 最近一次状态（含子进程存活标记与聚合计数）。"""
        if not self.workers:
            return []
        snapshot: list[dict[str, Any]] = []
        for slot, worker in enumerate(self.workers):
            stats = self.worker_stats.get(slot) or WorkerStats(worker_id=slot, pid=worker.pid or 0)
            if worker.is_alive() and stats.status == "stopped":
                # 子进程还活着但状态停在 stopped（重启间隙）：按 idle 上报，避免平台误判。
                stats.status = "idle"
            payload = stats.to_payload()
            payload["worker_id"] = stats.worker_id
            payload["alive"] = bool(worker.is_alive())
            snapshot.append(payload)
        return snapshot

    def execute_task(self, task: ClaimedTask) -> TaskOutcome:
        """执行任务（处理器按 workflow_code 分派；与 worker 子进程共用同一实现）。"""
        return execute_task(self.config, self.client, task)

    def run_once(self) -> RoundReport:
        """执行一轮：心跳 → 补报 → 领取 → 执行 → 提交 → 上报日志。"""
        report = RoundReport()
        try:
            self.client.heartbeat(self.heartbeat_payload())
            report.heartbeat_ok = True
        except AgentAuthError as error:
            report.error = str(error)
            raise
        except AgentAPIError as error:
            logger.warning("心跳失败：%s", error)
            report.error = str(error)

        report.replayed_batches = self.replay_spool()

        try:
            task = self.client.claim_task(self.config.run_id, self.config.capture_batch_id, self.config.workflow_code)
        except AgentAuthError:
            raise
        except AgentAPIError as error:
            logger.warning("领取任务失败：%s", error)
            report.error = str(error)
            return report

        if task is None:
            logger.debug("队列为空（task=null）")
            return report

        report.claimed = True
        report.task_id = task.task_id

        outcome = self.execute_task(task)
        entries = [self._log_entry(task, entry) for entry in outcome.logs]
        try:
            self.client.submit_result(
                task,
                # 结果枚举以后端为准：succeeded / failed（14 §4.5；实测 success 会被 400 拒绝）。
                "succeeded" if outcome.success else "failed",
                source_data=outcome.source_data,
                source_system=outcome.source_system,
                source_record_id=outcome.source_record_id,
                error_message=outcome.error_message,
            )
            report.outcome = "succeeded" if outcome.success else "failed"
        except AgentAPIError as error:
            # 提交失败（租约过期/冲突等）：记录并让任务由租约回收接管（18 §3.3）。
            logger.warning("结果提交失败（task_id=%s）：%s", task.task_id, error)
            report.outcome = "submit_failed"
            report.error = str(error)
            entries.append(
                self._log_entry(task, {"level": "error", "message": f"结果提交失败：{error}"})
            )

        reported, spooled = self._flush_logs(entries)
        report.logs_reported = reported
        report.logs_spooled = spooled
        return report

    # ---------- 常驻循环 ----------

    def install_signal_handlers(self) -> None:
        """SIGTERM/SIGINT → 排空退出（16 §3.3）。"""

        def _handler(signum: int, _frame: FrameType | None) -> None:
            logger.info("收到信号 %s：进入排空（不再领取新任务）", signum)
            self.draining = True

        signal.signal(signal.SIGTERM, _handler)
        signal.signal(signal.SIGINT, _handler)

    # ---------- 多进程监督者（07 §二/§三） ----------

    def _spawn_worker(self, slot: int, stats_queue: Any, log_queue: Any, stop_event: Any) -> Any:
        """默认 worker 工厂：拉起真实子进程。"""
        process = mp.Process(  # noqa: S016 —— 需要显式传队列/事件，故不用 Pool
            target=worker_main,
            args=(slot, self.config, stats_queue, log_queue, stop_event, str(self.config.spool_dir)),
            name=f"dgp-worker-{slot}",
            daemon=True,
        )
        process.start()
        return process

    def _drain_worker_stats(self) -> None:
        """把 worker 上报的统计收进内存快照（队列空即返回，不阻塞）。"""
        if self._stats_queue is None:
            return
        while True:
            try:
                payload = self._stats_queue.get_nowait()
            except queue.Empty:
                return
            except (OSError, ValueError):  # 队列已关闭（退出路径）
                return
            stats = WorkerStats(**{key: value for key, value in payload.items()
                                   if key in WorkerStats.__dataclass_fields__})
            self.worker_stats[stats.worker_id] = stats

    def _flush_worker_logs(self, max_batches: int = 20) -> tuple[int, int]:
        """把 worker 队列里的日志批量上报（失败落 spool，与单进程模式同一兜底路径）。"""
        if self._log_queue is None:
            return 0, 0
        reported = spooled = batches = 0
        while batches < max_batches:
            try:
                entries = self._log_queue.get_nowait()
            except queue.Empty:
                break
            except (OSError, ValueError):
                break
            batches += 1
            ok, buffered = self._flush_logs(list(entries))
            reported += ok
            spooled += buffered
        return reported, spooled

    def ensure_workers(self) -> list[str]:
        """保证 worker 槽位就绪：拉起缺失的、重启异常退出的（受 worker_restart_limit 限制）。

        返回人类可读的事件列表（供日志与单测断言）。
        """
        events: list[str] = []
        target = max(self.config.process_count, 1)
        while len(self.workers) < target:
            slot = len(self.workers)
            self.workers.append(self._worker_factory(slot, self._stats_queue, self._log_queue, self._stop_event))
            self.worker_stats.setdefault(slot, WorkerStats(worker_id=slot))
            events.append(f"start:{slot}")

        for slot, worker in enumerate(self.workers):
            if worker.is_alive():
                continue
            restarts = self.worker_restarts.get(slot, 0)
            if restarts >= self.config.worker_restart_limit:
                # 超过重启上限：放弃该槽位（保留告警），避免无限重启风暴。
                if restarts == self.config.worker_restart_limit:
                    self.worker_restarts[slot] = restarts + 1
                    events.append(f"give_up:{slot}")
                    logger.error("worker-%s 连续异常退出 %s 次，放弃重启（请检查处理器与凭证）",
                                 slot, restarts)
                continue
            self.worker_restarts[slot] = restarts + 1
            worker.join(timeout=0.1)
            self.workers[slot] = self._worker_factory(slot, self._stats_queue, self._log_queue, self._stop_event)
            events.append(f"restart:{slot}")
            logger.warning("worker-%s 异常退出，已重启（第 %s 次）", slot, restarts + 1)
        return events

    def stop_workers(self) -> int:
        """优雅停止：置位 stop_event → 等待收尾（超时强制终止）。返回仍存活的 worker 数。"""
        if self._stop_event is not None:
            self._stop_event.set()
        deadline = time.monotonic() + self.config.worker_stop_timeout
        for worker in self.workers:
            remaining = max(deadline - time.monotonic(), 0.1)
            worker.join(timeout=remaining)
        alive = [slot for slot, worker in enumerate(self.workers) if worker.is_alive()]
        for slot in alive:
            logger.warning("worker-%s 未在 %ss 内退出，强制终止", slot, self.config.worker_stop_timeout)
            self.workers[slot].terminate()
        return len(alive)

    def run_forever(self) -> None:
        """常驻监督循环：拉起 worker 池 → 心跳/日志/守护循环 → 收到信号优雅排空退出。"""
        self.install_signal_handlers()
        context = mp.get_context()
        self._stats_queue = context.Queue(maxsize=1024)
        self._log_queue = context.Queue(maxsize=256)
        self._stop_event = context.Event()
        self.ensure_workers()
        logger.info("worker 池已启动：process_count=%s（pid=%s）", self.config.process_count, os.getpid())

        next_heartbeat = 0.0
        try:
            while not self.draining:
                now = time.monotonic()
                self._drain_worker_stats()
                reported, spooled = self._flush_worker_logs()
                if reported or spooled:
                    logger.debug("worker 日志上报 %s 条、落 spool %s 条", reported, spooled)
                if now >= next_heartbeat:
                    try:
                        self.client.heartbeat(self.heartbeat_payload(
                            status="running" if self._any_running() else "idle"))
                    except AgentAuthError:
                        raise
                    except AgentAPIError as error:
                        logger.warning("心跳失败：%s", error)
                    # 心跳成功顺便补报 spool（多进程模式下由父进程统一负责）。
                    replayed = self.replay_spool()
                    if replayed:
                        logger.info("补报 spool %s 批", replayed)
                    next_heartbeat = now + self.config.heartbeat_interval
                for event in self.ensure_workers():
                    logger.info("worker 池事件：%s", event)
                time.sleep(min(self.config.poll_interval, 1.0))
        finally:
            alive = self.stop_workers()
            # 退出前最后一次心跳 + 尽力补报（16 §3.3 排空语义）。
            try:
                self.client.heartbeat(self.heartbeat_payload(status="draining"))
                replayed = self.replay_spool(limit=self.config.spool_replay_max_batches)
                logger.info("排空完成：补报 %s 批日志（强制终止 worker %s 个）", replayed, alive)
            except (AgentAPIError, AgentAuthError) as error:
                logger.warning("排空补报失败（保留 spool 待下次启动补报）：%s", error)

    def _any_running(self) -> bool:
        """是否有 worker 正在执行任务（用于心跳状态 idle/running）。"""
        return any(stats.status == "running" for stats in self.worker_stats.values())

    def ensure_registered(self) -> dict[str, Any]:
        """确保有可用凭证（16 §S-2：mTLS 主 + per-agent token 备选）。

        三条路径：
          1. 配置了客户端证书 → **无需 API Key**（身份由证书证明，证书指纹已在平台侧绑定）；
          2. 已有 API Key → 直接复用；
          3. 只有注册码 → 走注册流程换 API Key。
        """
        if self.config.mtls_enabled():
            logger.info("使用 mTLS 客户端证书认证（agent_name=%s cert=%s）",
                        self.config.agent_name, self.config.tls_cert_file)
            return {
                "agent_name": self.config.agent_name,
                "auth_type": "mtls",
                "cert_file": self.config.tls_cert_file,
                "reused": True,
            }
        if self.client.api_key:
            logger.info("使用已配置的 API Key（agent_name=%s）", self.config.agent_name)
            return {"agent_name": self.config.agent_name, "api_key": self.client.api_key, "reused": True}
        logger.info("使用注册码注册 Agent（agent_name=%s）", self.config.agent_name)
        return self.client.register()

    def dump_report(self, report: RoundReport) -> str:
        """把单轮结果序列化为 JSON（验收脚本使用）。"""
        return json.dumps(report.__dict__, ensure_ascii=False)
