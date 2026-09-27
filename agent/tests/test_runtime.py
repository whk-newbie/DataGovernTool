"""运行时时序单测：心跳 → 补报 → 领取 → 执行 → 提交 → 日志（含失败路径）。"""

from __future__ import annotations

import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from dgp_agent.config import AgentConfig  # noqa: E402
from dgp_agent.handlers import TaskOutcome, echo_handler, get_handler, register_handler  # noqa: E402
from dgp_agent.runtime import AgentRuntime, collect_resources  # noqa: E402
from tests.fake_backend import FakeBackend  # noqa: E402


class RuntimeTest(unittest.TestCase):
    """单轮执行与容错。"""

    def setUp(self) -> None:
        self.backend = FakeBackend()
        self.base = self.backend.start()
        self.addCleanup(self.backend.stop)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.config = AgentConfig(
            backend_url=self.base,
            agent_name="runtime-agent",
            enrollment_token="enroll-1",
            run_id=7,
            capture_batch_id=8,
            spool_dir=Path(self.tmp.name) / "spool",
        )
        self.runtime = AgentRuntime(self.config)

    def test_once_with_empty_queue(self) -> None:
        self.runtime.ensure_registered()
        report = self.runtime.run_once()
        self.assertTrue(report.heartbeat_ok)
        self.assertFalse(report.claimed)
        self.assertEqual(report.error, "")
        self.assertIn("/agent/v1/heartbeat", self.backend.paths())
        self.assertIn("/agent/v1/tasks:claim", self.backend.paths())

    def test_once_executes_and_submits(self) -> None:
        self.runtime.ensure_registered()
        self.backend.task = {
            "id": 11,
            "attempt_no": 1,
            "lease_token": "lease-1",
            "lease_expires_at": "2026-01-01T00:00:00Z",
            "payload": {"record_id": "R-9", "source_system": "his"},
            "task_name": "采集",
        }
        report = self.runtime.run_once()
        self.assertTrue(report.claimed)
        self.assertEqual(report.task_id, 11)
        self.assertEqual(report.outcome, "succeeded")
        self.assertEqual(report.logs_reported, 1)
        self.assertEqual(report.logs_spooled, 0)

        submitted = self.backend.last("/agent/v1/capture-results")
        self.assertIsNotNone(submitted)
        self.assertEqual(submitted["payload"]["outcome"], "succeeded")
        self.assertEqual(submitted["payload"]["source_record_id"], "R-9")

        logs = self.backend.last("/agent/v1/logs")
        self.assertIsNotNone(logs)
        entry = logs["payload"]["entries"][0]
        self.assertEqual(entry["task_type"], "capture_task")
        self.assertEqual(entry["task_id"], 11)
        self.assertEqual(entry["run_id"], 7)
        self.assertEqual(entry["capture_batch_id"], 8)

    def test_logs_failure_spools_and_then_replays(self) -> None:
        self.runtime.ensure_registered()
        self.backend.task = {
            "id": 12,
            "attempt_no": 1,
            "lease_token": "lease-2",
            "lease_expires_at": "2026-01-01T00:00:00Z",
            "payload": {},
        }
        self.backend.logs_fail = True
        report = self.runtime.run_once()
        self.assertEqual(report.logs_reported, 0)
        self.assertEqual(report.logs_spooled, 1)
        self.assertEqual(self.runtime.spool.stats().batches, 1)

        # 后端恢复后：下一轮先补报积压。
        self.backend.logs_fail = False
        self.backend.task = None
        report = self.runtime.run_once()
        self.assertEqual(report.replayed_batches, 1)
        self.assertEqual(self.runtime.spool.stats().batches, 0)

    def test_handler_failure_submits_failed_outcome(self) -> None:
        self.runtime.ensure_registered()
        self.backend.task = {
            "id": 13,
            "attempt_no": 2,
            "lease_token": "lease-3",
            "lease_expires_at": "2026-01-01T00:00:00Z",
            "payload": {"workflow_code": "boom"},
        }

        def boom_handler(_payload: dict) -> TaskOutcome:
            raise RuntimeError("模拟处理器异常")

        register_handler("boom", boom_handler)
        self.addCleanup(lambda: register_handler("boom", echo_handler))
        report = self.runtime.run_once()
        self.assertEqual(report.outcome, "failed")
        submitted = self.backend.last("/agent/v1/capture-results")
        self.assertIsNotNone(submitted)
        self.assertEqual(submitted["payload"]["outcome"], "failed")
        self.assertIn("处理器异常", submitted["payload"]["error_message"])

    def test_unknown_workflow_falls_back_to_echo(self) -> None:
        handler = get_handler("never-registered")
        outcome = handler({"record_id": "X"})
        self.assertTrue(outcome.success)
        self.assertEqual(outcome.source_record_id, "X")

    def test_heartbeat_payload_includes_resources(self) -> None:
        payload = self.runtime.heartbeat_payload(status="running", current_run_id=99)
        self.assertEqual(payload["status"], "running")
        self.assertEqual(payload["current_run_id"], 99)
        self.assertIn("cpu_usage_percent", payload)
        self.assertIn("memory_usage_mb", payload)
        self.assertEqual(collect_resources()["browser_process_count"], 0)


if __name__ == "__main__":
    unittest.main()
