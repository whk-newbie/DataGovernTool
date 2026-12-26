"""工作流注册客户端与 CLI 单测（离线，使用假后端）。"""

from __future__ import annotations

import contextlib
import io
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from typing import Any
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from dgp_agent.__main__ import main  # noqa: E402
from dgp_agent.client import AgentAPIError, AgentAuthError, AgentClient  # noqa: E402
from dgp_agent.config import AgentConfig  # noqa: E402
from tests.fake_backend import FakeBackend  # noqa: E402

REGISTER_PATH = "/agent/v1/workflows/register"


def _manifest() -> dict[str, Any]:
    """占位 manifest（通用示例字段，不含任何具体目标系统信息）。"""
    return {
        "workflow_code": "example_workflow",
        "workflow_version": "1.0.0",
        "execution_mode": "browser",
        "browser_engine": "playwright",
        "output_schema": {
            "asset_code": "example_asset",
            "asset_name": "示例资产",
            "fields": [
                {"field_code": "field_a", "field_type": "string", "max_length": 64, "is_nullable": False},
                {"field_code": "field_b", "field_type": "string", "max_length": 32, "is_nullable": True},
            ],
        },
    }


class WorkflowRegisterClientTest(unittest.TestCase):
    """AgentClient.register_workflow 的请求路径/方法/鉴权/payload/响应与错误语义。"""

    def setUp(self) -> None:
        self.backend = FakeBackend()
        self.base = self.backend.start()
        self.addCleanup(self.backend.stop)
        self.config = AgentConfig(backend_url=self.base, api_key=self.backend.last_api_key)
        self.client = AgentClient(self.config)

    def test_posts_manifest_to_register_path_with_bearer_auth(self) -> None:
        payload = _manifest()
        result = self.client.register_workflow(payload)

        sent = self.backend.last(REGISTER_PATH)
        self.assertIsNotNone(sent)
        assert sent is not None
        self.assertEqual(sent["auth"], f"Bearer {self.backend.last_api_key}")
        # 请求体原样上报：不补字段、不改写、不携带自报 agent_id。
        self.assertEqual(sent["payload"], payload)
        self.assertNotIn("agent_id", sent["payload"])
        # 响应 data 原样返回给调用方。
        self.assertEqual(result, self.backend.workflow_register_data)
        self.assertEqual(result["workflow_version_status"], "published")
        self.assertEqual(self.backend.paths().count(REGISTER_PATH), 1)

    def test_requires_agent_credential_before_sending(self) -> None:
        client = AgentClient(AgentConfig(backend_url=self.base, api_key=""))
        with self.assertRaises(AgentAuthError) as context:
            client.register_workflow(_manifest())
        self.assertEqual(context.exception.code, "AGENT_NO_CREDENTIAL")
        self.assertIsNone(self.backend.last(REGISTER_PATH))

    def test_rejects_non_object_payload(self) -> None:
        with self.assertRaises(AgentAPIError) as context:
            self.client.register_workflow(["not", "an", "object"])  # type: ignore[arg-type]
        self.assertEqual(context.exception.code, "AGENT_INVALID_PAYLOAD")
        self.assertIsNone(self.backend.last(REGISTER_PATH))

    def test_conflict_raises_api_error_with_code_and_status(self) -> None:
        self.backend.workflow_register_status = 409
        self.backend.workflow_register_error = {
            "code": "WORKFLOW_VERSION_IMMUTABLE",
            "message": "已发布工作流版本不可修改 schema",
        }
        with self.assertRaises(AgentAPIError) as context:
            self.client.register_workflow(_manifest())
        self.assertEqual(context.exception.code, "WORKFLOW_VERSION_IMMUTABLE")
        self.assertEqual(context.exception.status, 409)
        self.assertIn("已发布工作流版本不可修改 schema", str(context.exception))

    def test_auth_failure_raises_auth_error_without_leaking_key(self) -> None:
        secret = "agentak_wrong_secret_key"
        client = AgentClient(AgentConfig(backend_url=self.base, api_key=secret))
        with self.assertRaises(AgentAuthError) as context:
            client.register_workflow(_manifest())
        self.assertNotIn(secret, str(context.exception))


class WorkflowRegisterCliTest(unittest.TestCase):
    """CLI `register-workflow --file/-f`：退出码、安全摘要与错误处理。"""

    def setUp(self) -> None:
        self.backend = FakeBackend()
        self.base = self.backend.start()
        self.addCleanup(self.backend.stop)
        self.tempdir = tempfile.TemporaryDirectory()
        self.addCleanup(self.tempdir.cleanup)
        self.api_key = self.backend.last_api_key
        self.manifest_path = Path(self.tempdir.name) / "manifest.json"
        self._write_manifest(_manifest())

    def _env(self, **overrides: str) -> dict[str, str]:
        env = {
            "DGP_BACKEND_URL": self.base,
            "DGP_API_KEY": self.api_key,
            "DGP_AGENT_NAME": "cli-workflow-agent",
            "DGP_ENROLLMENT_TOKEN": "",
            "DGP_AGENT_TLS_CERT": "",
            "DGP_AGENT_TLS_KEY": "",
            "DGP_AGENT_TLS_CA": "",
            "DGP_AGENT_EXTERNAL_WORKFLOWS": "",
        }
        env.update(overrides)
        return env

    def _write_manifest(self, payload: dict[str, Any] | str) -> None:
        if isinstance(payload, str):
            self.manifest_path.write_text(payload, encoding="utf-8")
        else:
            self.manifest_path.write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")

    def _run(self, args: list[str], env: dict[str, str] | None = None) -> tuple[int, str, str]:
        stdout, stderr = io.StringIO(), io.StringIO()
        with mock.patch.dict(os.environ, env or self._env(), clear=False):
            with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                code = main(args)
        return code, stdout.getvalue(), stderr.getvalue()

    def test_success_prints_safe_summary_and_exits_zero(self) -> None:
        code, stdout, stderr = self._run(["register-workflow", "--file", str(self.manifest_path)])
        self.assertEqual(code, 0, stderr)
        summary = json.loads(stdout)
        # 白名单摘要包含工作流/契约状态字段。
        self.assertEqual(summary["workflow_code"], "example_workflow")
        self.assertEqual(summary["workflow_version_id"], 21)
        self.assertEqual(summary["workflow_version"], "1.0.0")
        self.assertEqual(summary["workflow_version_status"], "published")
        self.assertEqual(summary["contract_status"], "published")
        self.assertIs(summary["requires_review"], False)
        self.assertEqual(summary["contract_version_id"], 41)
        # 摘要不包含 manifest 正文（如 output_schema / 字段定义）或凭据。
        self.assertNotIn("output_schema", summary)
        self.assertNotIn("field_a", stdout)
        self.assertNotIn(self.api_key, stdout + stderr)
        self.assertEqual(stderr, "")

        sent = self.backend.last(REGISTER_PATH)
        self.assertIsNotNone(sent)
        assert sent is not None
        self.assertEqual(sent["payload"], _manifest())
        self.assertEqual(sent["auth"], f"Bearer {self.api_key}")

    def test_short_file_flag_is_supported(self) -> None:
        code, stdout, stderr = self._run(["register-workflow", "-f", str(self.manifest_path)])
        self.assertEqual(code, 0, stderr)
        self.assertEqual(json.loads(stdout)["workflow_version_id"], 21)
        self.assertEqual(self.backend.paths().count(REGISTER_PATH), 1)

    def test_draft_is_accepted_with_exit_zero_and_rerun_promotes(self) -> None:
        self.backend.workflow_register_data.update(
            {
                "workflow_version_status": "draft",
                "contract_status": "draft",
                "requires_review": True,
                "auto_published": False,
            }
        )
        code, stdout, stderr = self._run(["register-workflow", "--file", str(self.manifest_path)])
        self.assertEqual(code, 0, stderr)
        summary = json.loads(stdout)
        self.assertEqual(summary["workflow_version_status"], "draft")
        self.assertEqual(summary["contract_status"], "draft")
        self.assertIs(summary["requires_review"], True)
        self.assertIn("draft", stderr)
        self.assertIn("重跑同一命令", stderr)
        self.assertNotIn(self.api_key, stdout + stderr)

        # 契约审批通过后重跑同一命令：draft → published，仍退出码 0。
        self.backend.workflow_register_data.update(
            {
                "workflow_version_status": "published",
                "contract_status": "published",
                "requires_review": False,
                "auto_published": True,
            }
        )
        code, stdout, stderr = self._run(["register-workflow", "--file", str(self.manifest_path)])
        self.assertEqual(code, 0, stderr)
        summary = json.loads(stdout)
        self.assertEqual(summary["workflow_version_status"], "published")
        self.assertIs(summary["requires_review"], False)
        self.assertEqual(stderr, "")
        self.assertEqual(self.backend.paths().count(REGISTER_PATH), 2)

    def test_missing_file_exits_2_without_touching_backend(self) -> None:
        missing = Path(self.tempdir.name) / "does-not-exist.json"
        code, stdout, stderr = self._run(["register-workflow", "--file", str(missing)])
        self.assertEqual(code, 2)
        self.assertEqual(stdout, "")
        self.assertIn("工作流注册失败", stderr)
        self.assertIn("文件不存在", stderr)
        self.assertNotIn("Traceback", stderr)
        self.assertNotIn(self.api_key, stdout + stderr)
        self.assertEqual(self.backend.requests, [])

    def test_invalid_json_exits_2_and_does_not_echo_content(self) -> None:
        self._write_manifest('{"api_key": "SENTINEL-SECRET-VALUE", broken')
        code, stdout, stderr = self._run(["register-workflow", "--file", str(self.manifest_path)])
        self.assertEqual(code, 2)
        self.assertEqual(stdout, "")
        self.assertIn("不是合法 JSON", stderr)
        self.assertNotIn("Traceback", stderr)
        # 解析失败不回显文件内容（避免把 manifest 里的敏感值打进日志）。
        self.assertNotIn("SENTINEL-SECRET-VALUE", stdout + stderr)
        self.assertEqual(self.backend.requests, [])

    def test_non_object_json_exits_2(self) -> None:
        self._write_manifest("[]")
        code, stdout, stderr = self._run(["register-workflow", "--file", str(self.manifest_path)])
        self.assertEqual(code, 2)
        self.assertEqual(stdout, "")
        self.assertIn("JSON object", stderr)
        self.assertEqual(self.backend.requests, [])

    def test_api_error_exits_1_without_leaking_key(self) -> None:
        self.backend.workflow_register_status = 409
        self.backend.workflow_register_error = {
            "code": "WORKFLOW_VERSION_IMMUTABLE",
            "message": "已发布工作流版本不可修改 schema",
        }
        code, stdout, stderr = self._run(["register-workflow", "--file", str(self.manifest_path)])
        self.assertEqual(code, 1)
        self.assertEqual(stdout, "")
        self.assertIn("工作流注册失败", stderr)
        self.assertIn("WORKFLOW_VERSION_IMMUTABLE", stderr)
        self.assertIn("已发布工作流版本不可修改 schema", stderr)
        self.assertNotIn("Traceback", stderr)
        self.assertNotIn(self.api_key, stdout + stderr)

    def test_auth_error_exits_2_without_leaking_key(self) -> None:
        wrong_key = "agentak_wrong_secret_key"
        code, stdout, stderr = self._run(
            ["register-workflow", "--file", str(self.manifest_path)],
            env=self._env(DGP_API_KEY=wrong_key),
        )
        self.assertEqual(code, 2)
        self.assertEqual(stdout, "")
        self.assertIn("凭证错误", stderr)
        self.assertIn("AUTH_UNAUTHORIZED", stderr)
        self.assertNotIn("Traceback", stderr)
        self.assertNotIn(wrong_key, stdout + stderr)
        self.assertNotIn(self.api_key, stdout + stderr)

    def test_invalid_config_exits_2_without_calling_backend(self) -> None:
        code, stdout, stderr = self._run(
            ["register-workflow", "--file", str(self.manifest_path)],
            env=self._env(DGP_AGENT_EXTERNAL_WORKFLOWS="not-json"),
        )
        self.assertEqual(code, 2)
        self.assertEqual(stdout, "")
        self.assertIn("Agent 配置错误", stderr)
        self.assertEqual(self.backend.requests, [])

    def test_verbose_logging_does_not_leak_credential(self) -> None:
        code, stdout, stderr = self._run(
            ["register-workflow", "--file", str(self.manifest_path), "-v"]
        )
        self.assertEqual(code, 0, stderr)
        self.assertNotIn(self.api_key, stdout + stderr)

    def test_missing_file_option_is_usage_error(self) -> None:
        stderr = io.StringIO()
        with mock.patch.dict(os.environ, self._env(), clear=False):
            with contextlib.redirect_stderr(stderr):
                with self.assertRaises(SystemExit) as context:
                    main(["register-workflow"])
        self.assertEqual(context.exception.code, 2)
        self.assertIn("需要 --file/-f", stderr.getvalue())
        self.assertEqual(self.backend.requests, [])

    def test_file_option_rejected_for_other_commands(self) -> None:
        stderr = io.StringIO()
        with mock.patch.dict(os.environ, self._env(), clear=False):
            with contextlib.redirect_stderr(stderr):
                with self.assertRaises(SystemExit) as context:
                    main(["doctor", "--file", str(self.manifest_path)])
        self.assertEqual(context.exception.code, 2)
        self.assertIn("--file/-f 仅用于 register-workflow 子命令", stderr.getvalue())
        self.assertEqual(self.backend.requests, [])


if __name__ == "__main__":
    unittest.main()
