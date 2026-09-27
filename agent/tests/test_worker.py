"""Worker 子进程与监督者单测（07 §二/§三）。

覆盖：
    ① worker 子进程真实跑通"领取 → 执行 → 提交 → 日志回传"（打假后端，离线）；
    ② 父进程聚合 worker 统计与日志上报（心跳 workers 数组口径，14 §4.8）；
    ③ 优雅停止：置位 stop_event 后 worker 收尾退出；
    ④ 崩溃重启与重启上限（注入假 worker 工厂，不依赖真实 fork 时序）；
    ⑤ 日志队列满时 worker 自己落 spool（11 §十二 不丢日志）。
"""

from __future__ import annotations

import multiprocessing as mp
import queue
import tempfile
import threading
import unittest
from pathlib import Path
from typing import Any

from dgp_agent.client import AgentClient
from dgp_agent.config import AgentConfig
from dgp_agent.runtime import AgentRuntime
from dgp_agent.spool import LogSpool
from dgp_agent.worker import WORKER_STOPPED, WorkerStats, worker_main

from fake_backend import FakeBackend


class FakeProcess:
    """假子进程句柄：用于确定性地验证监督者的拉起/重启/停止逻辑。"""

    def __init__(self, slot: int, *, alive: bool = True) -> None:
        self.slot = slot
        self.pid = 1000 + slot
        self._alive = alive
        self.terminated = False
        self.joined = False

    def is_alive(self) -> bool:
        return self._alive and not self.terminated

    def join(self, timeout: float | None = None) -> None:
        self.joined = True
        self._alive = False

    def terminate(self) -> None:
        self.terminated = True
        self._alive = False


class WorkerProcessTest(unittest.TestCase):
    """worker 子进程本体（真实子进程 + 假后端）。"""

    def setUp(self) -> None:
        self.backend = FakeBackend()
        self.base = self.backend.start()
        self.addCleanup(self.backend.stop)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.config = AgentConfig(
            backend_url=self.base,
            agent_name="worker-agent",
            api_key="agentak_test_key",
            run_id=5,
            capture_batch_id=6,
            spool_dir=Path(self.tmp.name) / "spool",
            poll_interval=0.05,
        )

    def _run_worker_until(self, stop_after: float = 1.5) -> tuple[list[dict[str, Any]], list[list[dict[str, Any]]]]:
        """在子进程里跑一个 worker，收集统计与日志后优雅停止。"""
        context = mp.get_context()
        stats_queue: Any = context.Queue()
        log_queue: Any = context.Queue()
        stop_event = context.Event()
        process = context.Process(
            target=worker_main,
            args=(3, self.config, stats_queue, log_queue, stop_event, str(self.config.spool_dir)),
            daemon=True,
        )
        process.start()
        try:
            deadline = threading.Event()
            deadline.wait(stop_after)
        finally:
            stop_event.set()
            process.join(timeout=5)

        stats: list[dict[str, Any]] = []
        while True:
            try:
                stats.append(stats_queue.get_nowait())
            except queue.Empty:
                break
        logs: list[list[dict[str, Any]]] = []
        while True:
            try:
                logs.append(log_queue.get_nowait())
            except queue.Empty:
                break
        return stats, logs

    def test_worker_claims_executes_and_reports(self) -> None:
        self.backend.tasks = [
            {"id": 21, "attempt_no": 1, "lease_token": "l1", "lease_expires_at": "2026-01-01T00:00:00Z",
             "payload": {"record_id": "R-1", "source_system": "his"}, "task_name": "采集1"},
            {"id": 22, "attempt_no": 1, "lease_token": "l2", "lease_expires_at": "2026-01-01T00:00:00Z",
             "payload": {"record_id": "R-2", "source_system": "his"}, "task_name": "采集2"},
        ]
        stats, logs = self._run_worker_until()

        # 统计：至少执行 2 条（FakeBackend 队列取尽后返回空队列）。
        executed = max((item.get("tasks_executed", 0) for item in stats), default=0)
        self.assertGreaterEqual(executed, 2)
        self.assertTrue(any(item.get("status") == WORKER_STOPPED for item in stats))

        # 日志：worker 只回传、不直接上报（由父进程统一上报）。
        flat = [entry for batch in logs for entry in batch]
        self.assertTrue(flat, "worker 应回传日志供父进程上报")
        self.assertTrue(all(entry["worker_id"] == 3 for entry in flat))
        self.assertTrue(all(entry["process_name"] == "dgp-agent-w3" for entry in flat))

        # 结果提交走机器面（父进程未参与）。
        paths = self.backend.paths()
        self.assertIn("/agent/v1/tasks:claim", paths)
        self.assertIn("/agent/v1/capture-results", paths)
        # worker 不自己上报日志（避免 N 连接放大，07 §三）。
        self.assertNotIn("/agent/v1/logs", paths)

    def test_worker_stays_idle_on_run_terminated(self) -> None:
        """run 已终态属于正常生命周期：worker 应待命轮询而不是退出（否则父进程反复重启，07 §三）。"""
        from dgp_agent.client import AgentAPIError

        original = AgentClient.claim_task

        def fake_claim(self: Any, *_args: Any, **_kwargs: Any) -> Any:
            raise AgentAPIError("RUN_ALREADY_TERMINATED", "run 已终态，不能继续领取任务")

        AgentClient.claim_task = fake_claim  # type: ignore[method-assign]
        self.addCleanup(lambda: setattr(AgentClient, "claim_task", original))
        stats, _ = self._run_worker_until(stop_after=0.3)
        # 只要没有出现 error 状态，就说明待命分支生效（否则 5 次错误后 worker 会以 error 退出）。
        self.assertFalse(any(item.get("status") == "error" for item in stats))

    def test_worker_exits_on_auth_failure(self) -> None:
        self.backend.require_auth = True
        self.config.api_key = ""  # 无凭证 → 鉴权失败 → worker 应自行退出
        self.backend.tasks = []
        stats, _ = self._run_worker_until(stop_after=0.2)
        self.assertTrue(any(item.get("status") == "error" for item in stats))


class SupervisorTest(unittest.TestCase):
    """父进程监督者逻辑（注入假 worker 工厂，验证生命周期与聚合）。"""

    def setUp(self) -> None:
        self.backend = FakeBackend()
        self.base = self.backend.start()
        self.addCleanup(self.backend.stop)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.config = AgentConfig(
            backend_url=self.base,
            agent_name="sup-agent",
            api_key="agentak_test_key",
            spool_dir=Path(self.tmp.name) / "spool",
            process_count=2,
            worker_restart_limit=1,
        )
        self.spawned: list[FakeProcess] = []

        def factory(slot: int, stats_queue: Any, log_queue: Any, stop_event: Any) -> FakeProcess:
            process = FakeProcess(slot)
            self.spawned.append(process)
            return process

        self.runtime = AgentRuntime(self.config, worker_factory=factory)
        context = mp.get_context()
        self.runtime._stats_queue = context.Queue()  # noqa: SLF001 —— 单测直接注入队列
        self.runtime._log_queue = context.Queue()  # noqa: SLF001
        self.runtime._stop_event = context.Event()  # noqa: SLF001

    def test_ensure_workers_spawns_to_process_count(self) -> None:
        events = self.runtime.ensure_workers()
        self.assertEqual(events, ["start:0", "start:1"])
        self.assertEqual(len(self.runtime.workers), 2)
        # 已就绪时再次调用不重复拉起。
        self.assertEqual(self.runtime.ensure_workers(), [])

    def test_restart_dead_worker_and_give_up_after_limit(self) -> None:
        self.runtime.ensure_workers()
        first = self.runtime.workers[0]
        first._alive = False  # noqa: SLF001 —— 模拟 worker 异常退出

        events = self.runtime.ensure_workers()
        self.assertEqual(events, ["restart:0"])
        self.assertIsNot(self.runtime.workers[0], first)

        # 再次异常退出：达到 worker_restart_limit=1 后放弃重启并告警（不再无限循环）。
        self.runtime.workers[0]._alive = False  # noqa: SLF001
        events = self.runtime.ensure_workers()
        self.assertEqual(events, ["give_up:0"])
        self.assertEqual(self.runtime.ensure_workers(), [])

    def test_stop_workers_sets_event_and_joins(self) -> None:
        self.runtime.ensure_workers()
        pending = self.runtime.workers[1]
        alive = self.runtime.stop_workers()
        self.assertTrue(self.runtime._stop_event.is_set())  # noqa: SLF001
        self.assertTrue(all(worker.joined for worker in self.runtime.workers))
        self.assertEqual(alive, 0)
        _ = pending

    def test_heartbeat_payload_aggregates_workers(self) -> None:
        self.runtime.ensure_workers()
        self.runtime.worker_stats[0] = WorkerStats(
            worker_id=0, pid=1000, status="running", tasks_executed=3, tasks_succeeded=3,
            current_task_id=99,
        )
        payload = self.runtime.heartbeat_payload()
        self.assertEqual(payload["process_count"], 2)
        workers = payload["workers"]
        self.assertEqual(len(workers), 2)
        self.assertEqual(workers[0]["tasks_executed"], 3)
        self.assertEqual(workers[0]["current_task_id"], 99)
        self.assertTrue(workers[0]["alive"])
        # idle worker 不携带 current_task_id（保持心跳体精简）。
        self.assertNotIn("current_task_id", workers[1])

    def test_log_queue_full_falls_back_to_spool(self) -> None:
        """日志队列满时 worker 自己落 spool（此处直接验证 spool 兜底路径可用）。"""
        spool = LogSpool(self.config.spool_dir, 10)
        entries = [{"task_id": 1, "message": "队列满时的兜底"}]
        spool.append(entries)
        self.assertEqual(spool.stats().batches, 1)
        drained = spool.drain(limit=5)
        self.assertEqual(len(drained), 1)
        self.assertEqual(drained[0][1], entries)


if __name__ == "__main__":
    unittest.main()
