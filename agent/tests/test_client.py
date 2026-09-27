"""Agent 客户端单测（离线，使用假后端）。"""

from __future__ import annotations

import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from dgp_agent.client import AgentAPIError, AgentAuthError, AgentClient  # noqa: E402
from dgp_agent.config import AgentConfig  # noqa: E402
from tests.fake_backend import FakeBackend  # noqa: E402


class AgentClientTest(unittest.TestCase):
    """注册、鉴权、领取、结果提交与错误分类。"""

    def setUp(self) -> None:
        self.backend = FakeBackend()
        self.base = self.backend.start()
        self.addCleanup(self.backend.stop)
        self.config = AgentConfig(backend_url=self.base, agent_name="test-agent", enrollment_token="enroll-1")

    def test_register_returns_and_stores_api_key(self) -> None:
        client = AgentClient(self.config)
        result = client.register()
        self.assertEqual(result["api_key"], self.backend.last_api_key)
        self.assertEqual(client.api_key, self.backend.last_api_key)
        sent = self.backend.last("/agent/v1/register")
        self.assertIsNotNone(sent)
        self.assertEqual(sent["payload"]["agent_name"], "test-agent")
        self.assertEqual(sent["auth"], "")  # 引导接口不带凭证

    def test_register_without_token_raises(self) -> None:
        client = AgentClient(AgentConfig(backend_url=self.base, enrollment_token=""))
        with self.assertRaises(AgentAPIError) as context:
            client.register()
        self.assertEqual(context.exception.code, "AGENT_NO_ENROLLMENT_TOKEN")

    def test_claim_without_credential_raises_auth_error(self) -> None:
        client = AgentClient(self.config)
        with self.assertRaises(AgentAuthError):
            client.claim_task(1, 1, "capture_basic")

    def test_claim_empty_queue_returns_none(self) -> None:
        client = AgentClient(self.config)
        client.register()
        self.assertIsNone(client.claim_task(1, 1, "capture_basic"))

    def test_claim_and_submit_result(self) -> None:
        client = AgentClient(self.config)
        client.register()
        self.backend.task = {
            "id": 42,
            "attempt_no": 1,
            "lease_token": "lease-abc",
            "lease_expires_at": "2026-01-01T00:00:00Z",
            "payload": {"record_id": "R-1"},
            "task_name": "采集任务",
        }
        task = client.claim_task(7, 8, "capture_basic")
        self.assertIsNotNone(task)
        assert task is not None
        self.assertEqual(task.task_id, 42)
        self.assertEqual(task.attempt_no, 1)
        self.assertEqual(task.payload["record_id"], "R-1")

        client.submit_result(task, "succeeded", source_data={"ok": True}, source_record_id="R-1")
        sent = self.backend.last("/agent/v1/capture-results")
        self.assertIsNotNone(sent)
        self.assertEqual(sent["payload"]["queue_item_id"], 42)
        self.assertEqual(sent["payload"]["attempt_no"], 1)
        self.assertEqual(sent["payload"]["lease_token"], "lease-abc")
        self.assertEqual(sent["payload"]["outcome"], "succeeded")
        # 身份以凭证为准：请求体不含 agent_id（16 §3.2 S-3）。
        self.assertNotIn("agent_id", sent["payload"])

    def test_business_error_carries_code_and_trace(self) -> None:
        client = AgentClient(self.config)
        client.register()
        self.backend.register_status = 400
        with self.assertRaises(AgentAPIError) as context:
            AgentClient(AgentConfig(backend_url=self.base, enrollment_token="bad")).register()
        self.assertEqual(context.exception.code, "AGENT_ENROLLMENT_INVALID")

    def test_unknown_path_reports_not_found(self) -> None:
        client = AgentClient(self.config)
        client.register()
        with self.assertRaises(AgentAPIError) as context:
            client._request("POST", "/nope")  # noqa: SLF001（直接验证错误分类）
        self.assertEqual(context.exception.code, "COMMON_NOT_FOUND")

    def test_network_error_is_wrapped(self) -> None:
        client = AgentClient(AgentConfig(backend_url="http://127.0.0.1:1", api_key="k"))
        with self.assertRaises(AgentAPIError) as context:
            client.heartbeat({"status": "idle"})
        self.assertEqual(context.exception.code, "AGENT_NETWORK_ERROR")


if __name__ == "__main__":
    unittest.main()
