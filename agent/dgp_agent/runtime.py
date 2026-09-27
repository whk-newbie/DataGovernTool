"""Agent 运行时主循环（07 §三/§四；14 §4.3~§4.6）。

单轮流程（`run_once`）：
    心跳（含资源与 spool 积压）→ 补报 spool → 领取任务 → 执行处理器 → 提交结果 → 上报日志。

常驻模式（`run_forever`）按心跳/轮询间隔循环，收到 SIGTERM/SIGINT 时置 `draining` 并退出，
对应 16 §3.3 的排空语义（不再领取新任务，退出前把 spool 尽力补报一次）。
"""

from __future__ import annotations

import json
import logging
import os
import signal
import time
from dataclasses import dataclass
from types import FrameType
from typing import Any

from .client import AgentAPIError, AgentAuthError, AgentClient, ClaimedTask
from .config import AgentConfig
from .handlers import TaskOutcome, get_handler
from .spool import LogSpool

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

    def __init__(self, config: AgentConfig, client: AgentClient | None = None) -> None:
        self.config = config
        self.client = client or AgentClient(config)
        self.spool = LogSpool(config.spool_dir, config.spool_max_batches)
        self.draining = False
        self._task_log_seq = 0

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

    def replay_spool(self, limit: int = 10) -> int:
        """补报本地积压日志（成功即删除批次）。"""
        replayed = 0
        for path, entries in self.spool.drain(limit):
            if not entries:
                self.spool.delete(path)
                continue
            try:
                self.client.report_logs(entries)
            except (AgentAPIError, AgentAuthError) as error:
                logger.warning("spool 补报失败，保留批次 %s：%s", path.name, error)
                break
            self.spool.delete(path)
            replayed += 1
        return replayed

    # ---------- 单轮 ----------

    def heartbeat_payload(self, status: str = "idle", current_run_id: int | None = None) -> dict[str, Any]:
        """构造心跳体（含资源与 spool 积压，便于平台侧发现日志积压）。"""
        payload: dict[str, Any] = {
            "status": status,
            "process_count": 1,
            "workflow_code": self.config.workflow_code,
            "workers": [
                {
                    "worker_id": os.getpid() % 1000,
                    "status": status,
                    "tasks_executed": 0,
                    "tasks_succeeded": 0,
                    "tasks_failed": 0,
                }
            ],
        }
        payload.update(collect_resources())
        if current_run_id:
            payload["current_run_id"] = current_run_id
        stats = self.spool.stats()
        payload["workers"][0]["tasks_executed"] = stats.batches
        return payload

    def execute_task(self, task: ClaimedTask) -> TaskOutcome:
        """执行任务（处理器按 workflow_code 分派）。"""
        handler = get_handler(str(task.payload.get("workflow_code") or self.config.workflow_code))
        started = time.time()
        try:
            outcome = handler(task.payload)
        except Exception as error:  # 处理器异常：转为失败结果并上报，不让进程崩掉
            outcome = TaskOutcome(success=False, error_message=f"处理器异常：{error}")
            logger.exception("任务处理器异常（task_id=%s）", task.task_id)
        outcome.source_data = outcome.source_data or {}
        outcome.source_data.setdefault("execution_seconds", round(time.time() - started, 3))
        return outcome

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

    def run_forever(self) -> None:
        """常驻运行直到收到退出信号。"""
        self.install_signal_handlers()
        next_heartbeat = 0.0
        while not self.draining:
            now = time.monotonic()
            if now >= next_heartbeat:
                try:
                    self.client.heartbeat(self.heartbeat_payload())
                except AgentAuthError:
                    raise
                except AgentAPIError as error:
                    logger.warning("心跳失败：%s", error)
                next_heartbeat = now + self.config.heartbeat_interval
            try:
                report = self.run_once()
                if report.claimed:
                    logger.info(
                        "任务完成 task_id=%s outcome=%s logs=%s spooled=%s",
                        report.task_id, report.outcome, report.logs_reported, report.logs_spooled,
                    )
            except AgentAuthError:
                raise
            except AgentAPIError as error:
                logger.warning("单轮执行异常：%s", error)
            time.sleep(self.config.poll_interval)

        # 退出前尽力补报 spool（排空语义）。
        try:
            self.client.heartbeat(self.heartbeat_payload(status="draining"))
            replayed = self.replay_spool(limit=50)
            logger.info("排空完成：补报 %s 批日志", replayed)
        except (AgentAPIError, AgentAuthError) as error:
            logger.warning("排空补报失败（保留 spool 待下次启动补报）：%s", error)

    def ensure_registered(self) -> dict[str, Any]:
        """确保有可用凭证：已有 API Key 直接返回；否则用注册码注册。"""
        if self.client.api_key:
            logger.info("使用已配置的 API Key（agent_name=%s）", self.config.agent_name)
            return {"agent_name": self.config.agent_name, "api_key": self.client.api_key, "reused": True}
        logger.info("使用注册码注册 Agent（agent_name=%s）", self.config.agent_name)
        return self.client.register()

    def dump_report(self, report: RoundReport) -> str:
        """把单轮结果序列化为 JSON（验收脚本使用）。"""
        return json.dumps(report.__dict__, ensure_ascii=False)
