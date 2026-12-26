"""通用外部工作流执行桥单测（配置解析、协议、安全边界、单进程/多 worker 路径）。

覆盖：
    ① 配置解析成功/失败（非法 JSON、非数组、相对路径、重复 key、非法超时/上限，均明确失败）；
    ② 外部命令成功：payload 经 stdin 正确传入，source_data/source_system/source_record_id/logs 回传；
    ③ 失败路径：非零退出、非法 JSON、字段不符协议、超时、stdout 超限、启动失败 —— 均为受控失败；
    ④ 安全边界：payload / stdout 原文 / raw stderr / argv 中的哨兵字符串不得出现在 outcome、日志或平台请求；
    ⑤ 仅外部命令声明且通过结构校验的 logs 被转发；未映射的 workflow 仍走本地 handler；
    ⑥ 单进程（AgentRuntime.run_once）与多 worker 子进程（worker_main）两条路径都生效。
"""

from __future__ import annotations

import contextlib
import json
import logging
import multiprocessing as mp
import os
import sys
import tempfile
import textwrap
import threading
import time
import unittest
from pathlib import Path
from typing import Any
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from dgp_agent.client import ClaimedTask  # noqa: E402
from dgp_agent.config import AgentConfig  # noqa: E402
from dgp_agent.external import (  # noqa: E402
    DEFAULT_EXTERNAL_MAX_OUTPUT_BYTES,
    DEFAULT_EXTERNAL_TIMEOUT_SECONDS,
    ERROR_CONFIG_INVALID,
    ERROR_INVALID_FIELD,
    ERROR_INVALID_OUTPUT,
    ERROR_OUTPUT_LIMIT,
    ERROR_PAYLOAD_NOT_SERIALIZABLE,
    ERROR_SPAWN,
    ERROR_TIMEOUT,
    ExternalWorkflowConfigError,
    parse_external_workflows,
    run_external_workflow,
)
from dgp_agent.handlers import TaskOutcome, echo_handler, register_handler  # noqa: E402
from dgp_agent.runtime import AgentRuntime  # noqa: E402
from dgp_agent.worker import execute_task, worker_main  # noqa: E402
from tests.fake_backend import FakeBackend  # noqa: E402

_EXTERNAL_ENV_KEYS = (
    "DGP_AGENT_EXTERNAL_WORKFLOWS",
    "DGP_AGENT_EXTERNAL_TIMEOUT_SECONDS",
    "DGP_AGENT_EXTERNAL_MAX_OUTPUT_BYTES",
)

PYTHON = os.path.abspath(sys.executable)


def _clean_external_env(extra: dict[str, str] | None = None) -> dict[str, str]:
    """构造一份不含外部工作流变量的环境（防止宿主环境污染测试）。"""
    env = {key: value for key, value in os.environ.items() if key not in _EXTERNAL_ENV_KEYS}
    if extra:
        env.update(extra)
    return env


def make_config(**kwargs: Any) -> AgentConfig:
    """在干净的外部工作流环境下构造 AgentConfig（其余字段用默认值/传入值）。"""
    with mock.patch.dict(os.environ, _clean_external_env(), clear=True):
        return AgentConfig(**kwargs)


def config_from_env(**extra: str) -> AgentConfig:
    """在指定外部工作流环境变量下构造 AgentConfig（用于测试环境变量解析）。"""
    with mock.patch.dict(os.environ, _clean_external_env(extra), clear=True):
        return AgentConfig()


@contextlib.contextmanager
def captured_agent_logs():
    """捕获 `dgp_agent` 本地日志消息（用于确认没有敏感哨兵被写入日志）。"""
    messages: list[str] = []

    class _Collector(logging.Handler):
        def emit(self, record: logging.LogRecord) -> None:
            messages.append(record.getMessage())

    target = logging.getLogger("dgp_agent")
    handler = _Collector()
    old_level = target.level
    target.addHandler(handler)
    target.setLevel(logging.DEBUG)
    try:
        yield messages
    finally:
        target.removeHandler(handler)
        target.setLevel(old_level)


def _write_script(directory: Path, name: str, body: str) -> Path:
    path = directory / name
    path.write_text(textwrap.dedent(body).lstrip("\n"), encoding="utf-8")
    return path


def _no_sentinel(value: Any, sentinels: list[str]) -> None:
    """断言任意序列化结果中都不含哨兵字符串。"""
    text = json.dumps(value, ensure_ascii=False, default=str)
    for sentinel in sentinels:
        if sentinel in text:
            raise AssertionError(f"敏感哨兵泄漏到了输出中：{sentinel}")


class ExternalWorkflowConfigTest(unittest.TestCase):
    """`DGP_AGENT_EXTERNAL_*` 配置解析：成功路径与显式失败路径。"""

    def test_parse_valid_mapping(self) -> None:
        raw = json.dumps({
            "demo": [PYTHON, "/opt/example/scripts/demo.py", "--flag", "value with space"],
            "other": ["/usr/bin/true", ""],
        })
        parsed = parse_external_workflows(raw)
        self.assertEqual(parsed["demo"][0], PYTHON)
        self.assertEqual(parsed["demo"][1:], ["/opt/example/scripts/demo.py", "--flag", "value with space"])
        # 非首个参数允许为空字符串（某些命令用空参数表达"空值"）；只有 argv[0] 要求绝对路径。
        self.assertEqual(parsed["other"], ["/usr/bin/true", ""])

    def test_parse_unset_or_blank_disables_bridge(self) -> None:
        self.assertEqual(parse_external_workflows(""), {})
        self.assertEqual(parse_external_workflows("   "), {})

    def test_parse_rejects_invalid_config(self) -> None:
        cases = {
            "非法 JSON": "{not-json",
            "顶层不是对象": '["/usr/bin/true"]',
            "顶层为 null": "null",
            "argv 不是数组": '{"demo": "/usr/bin/true"}',
            "argv 为空": '{"demo": []}',
            "argv 元素不是字符串": '{"demo": ["/usr/bin/true", 1]}',
            "argv[0] 非绝对路径": '{"demo": ["python3", "script.py"]}',
            "workflow_code 为空": '{"": ["/usr/bin/true"]}',
            "workflow_code 含首尾空白": '{" demo": ["/usr/bin/true"]}',
            "重复 workflow_code": '{"demo": ["/usr/bin/true"], "demo": ["/bin/false"]}',
        }
        for label, raw in cases.items():
            with self.subTest(case=label):
                with self.assertRaises(ExternalWorkflowConfigError):
                    parse_external_workflows(raw)

    def test_parse_error_does_not_echo_argv(self) -> None:
        """配置错误消息不得回显命令参数（可能含凭据/地址）。"""
        raw = json.dumps({"demo": ["relative/SECRET_ARGV_SENTINEL", "--token=SECRET_TOKEN_SENTINEL"]})
        with self.assertRaises(ExternalWorkflowConfigError) as ctx:
            parse_external_workflows(raw)
        message = str(ctx.exception)
        self.assertNotIn("SECRET_ARGV_SENTINEL", message)
        self.assertNotIn("SECRET_TOKEN_SENTINEL", message)

    def test_env_defaults_when_unset(self) -> None:
        config = config_from_env()
        self.assertEqual(config.external_workflows, {})
        self.assertEqual(config.external_timeout_seconds, DEFAULT_EXTERNAL_TIMEOUT_SECONDS)
        self.assertEqual(config.external_timeout_seconds, 300.0)
        self.assertEqual(config.external_max_output_bytes, DEFAULT_EXTERNAL_MAX_OUTPUT_BYTES)
        self.assertEqual(config.external_max_output_bytes, 8 * 1024 * 1024)

    def test_env_values_parsed(self) -> None:
        raw = json.dumps({"demo": [PYTHON, "/opt/example/scripts/demo.py"]})
        config = config_from_env(
            DGP_AGENT_EXTERNAL_WORKFLOWS=raw,
            DGP_AGENT_EXTERNAL_TIMEOUT_SECONDS="12.5",
            DGP_AGENT_EXTERNAL_MAX_OUTPUT_BYTES="2048",
        )
        self.assertEqual(config.external_workflows, {"demo": [PYTHON, "/opt/example/scripts/demo.py"]})
        self.assertEqual(config.external_timeout_seconds, 12.5)
        self.assertEqual(config.external_max_output_bytes, 2048)

    def test_env_invalid_workflows_fails_construction(self) -> None:
        with self.assertRaises(ExternalWorkflowConfigError):
            config_from_env(DGP_AGENT_EXTERNAL_WORKFLOWS="{not-json")
        with self.assertRaises(ExternalWorkflowConfigError):
            config_from_env(DGP_AGENT_EXTERNAL_WORKFLOWS='{"demo": ["relative/script.py"]}')

    def test_env_invalid_timeout_fails_construction(self) -> None:
        for raw in ("abc", "0", "-1", "nan", "inf", "1e999"):
            with self.subTest(value=raw):
                with self.assertRaises(ExternalWorkflowConfigError):
                    config_from_env(DGP_AGENT_EXTERNAL_TIMEOUT_SECONDS=raw)

    def test_env_invalid_max_output_fails_construction(self) -> None:
        for raw in ("abc", "0", "-1", "1.5"):
            with self.subTest(value=raw):
                with self.assertRaises(ExternalWorkflowConfigError):
                    config_from_env(DGP_AGENT_EXTERNAL_MAX_OUTPUT_BYTES=raw)

    def test_direct_construction_is_validated(self) -> None:
        """绕过环境变量直接构造 AgentConfig 时也不能带入非法配置。"""
        with self.assertRaises(ExternalWorkflowConfigError):
            make_config(external_workflows={"demo": ["relative/script.py"]})
        with self.assertRaises(ExternalWorkflowConfigError):
            make_config(external_workflows=["not", "a", "mapping"])
        with self.assertRaises(ExternalWorkflowConfigError):
            make_config(external_timeout_seconds=0)
        with self.assertRaises(ExternalWorkflowConfigError):
            make_config(external_max_output_bytes=0)


class ExternalWorkflowRunnerTest(unittest.TestCase):
    """执行器协议与安全边界（使用真实子进程 + 本机 Python 脚本）。"""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name)

    def _script(self, name: str, body: str) -> str:
        return str(_write_script(self.dir, name, body))

    def _run(
        self,
        argv: list[str],
        payload: dict[str, Any] | None = None,
        *,
        timeout: float = 10.0,
        max_output_bytes: int = 1024 * 1024,
    ) -> TaskOutcome:
        return run_external_workflow(
            "demo",
            argv,
            payload if payload is not None else {"record_id": "R-1"},
            timeout_seconds=timeout,
            max_output_bytes=max_output_bytes,
        )

    def _emit_script(self) -> str:
        """把 argv[1] 原样写到 stdout 的通用脚本（用于构造各种非法/边界输出）。"""
        return self._script(
            "emit.py",
            """
            import sys
            sys.stderr.write("STDERR_SENTINEL\\n")
            sys.stdout.write(sys.argv[1])
            """,
        )

    def test_success_passes_payload_and_returns_fields(self) -> None:
        script = self._script(
            "success.py",
            """
            import json
            import sys

            payload = json.load(sys.stdin)
            sys.stderr.write("STDERR_SENTINEL\\n")
            print(json.dumps({
                "success": True,
                "source_data": {
                    "record_id": payload.get("record_id"),
                    "nested": {"keys": sorted(payload.keys())},
                },
                "source_system": "external-source",
                "source_record_id": str(payload.get("record_id", "")),
                "error_message": "",
                "logs": [{
                    "level": "info",
                    "message": "external done",
                    "metadata": {"record_id": payload.get("record_id")},
                }],
            }, ensure_ascii=False))
            """,
        )
        payload = {"record_id": "R-42", "secret_marker": "PAYLOAD_SENTINEL"}
        with captured_agent_logs() as logs:
            outcome = self._run([PYTHON, script], payload)

        self.assertTrue(outcome.success)
        self.assertEqual(outcome.source_data["record_id"], "R-42")
        self.assertEqual(outcome.source_data["nested"]["keys"], ["record_id", "secret_marker"])
        self.assertEqual(outcome.source_system, "external-source")
        self.assertEqual(outcome.source_record_id, "R-42")
        self.assertEqual(outcome.error_message, "")
        self.assertEqual(
            outcome.logs,
            [{"level": "info", "message": "external done", "metadata": {"record_id": "R-42"}}],
        )
        # 桥自身不得把 payload 或 raw stderr 写入日志/错误消息。
        _no_sentinel(outcome.error_message, ["PAYLOAD_SENTINEL", "STDERR_SENTINEL"])
        _no_sentinel(outcome.logs, ["PAYLOAD_SENTINEL", "STDERR_SENTINEL"])
        _no_sentinel(logs, ["PAYLOAD_SENTINEL", "STDERR_SENTINEL"])

    def test_nonzero_exit_is_failure_without_stdout_transfer(self) -> None:
        script = self._script(
            "nonzero.py",
            """
            import json
            import sys

            print(json.dumps({
                "success": True,
                "source_data": {"leak": "STDOUT_SENTINEL"},
                "logs": [{"level": "info", "message": "STDOUT_SENTINEL", "metadata": {}}],
            }))
            sys.stderr.write("STDERR_SENTINEL\\n")
            sys.exit(7)
            """,
        )
        with captured_agent_logs() as logs:
            outcome = self._run([PYTHON, script], {"record_id": "PAYLOAD_SENTINEL"})
        self.assertFalse(outcome.success)
        self.assertIn("退出码 7", outcome.error_message)
        self.assertEqual(outcome.source_data, {})
        self.assertEqual(outcome.logs, [])
        self.assertEqual(outcome.source_system, "")
        self.assertEqual(outcome.source_record_id, "")
        sentinels = ["STDOUT_SENTINEL", "STDERR_SENTINEL", "PAYLOAD_SENTINEL"]
        _no_sentinel(outcome.__dict__, sentinels)
        _no_sentinel(logs, sentinels)

    def test_invalid_json_is_failure(self) -> None:
        script = self._emit_script()
        for raw in (
            "not-json STDOUT_SENTINEL",
            "[]",
            "123",
            '"a string"',
            '{"success": true} trailing-data STDOUT_SENTINEL',
            "",
        ):
            with self.subTest(stdout=raw):
                with captured_agent_logs() as logs:
                    outcome = self._run([PYTHON, script, raw])
                self.assertFalse(outcome.success)
                self.assertEqual(outcome.error_message, ERROR_INVALID_OUTPUT)
                self.assertEqual(outcome.logs, [])
                self.assertEqual(outcome.source_data, {})
                sentinels = ["STDOUT_SENTINEL", "STDERR_SENTINEL", "PAYLOAD_SENTINEL"]
                _no_sentinel(outcome.__dict__, sentinels)
                _no_sentinel(logs, sentinels)

    def test_protocol_field_validation(self) -> None:
        script = self._emit_script()
        bad_outputs = {
            "missing success": {},
            "success not bool": {"success": "true"},
            "source_data not object": {"success": True, "source_data": []},
            "source_system not str": {"success": True, "source_system": 1},
            "source_record_id not str": {"success": True, "source_record_id": {}},
            "error_message not str": {"success": True, "error_message": 5},
            "logs not list": {"success": True, "logs": {"level": "info"}},
        }
        for label, payload in bad_outputs.items():
            with self.subTest(case=label):
                outcome = self._run([PYTHON, script, json.dumps(payload)])
                self.assertFalse(outcome.success)
                self.assertTrue(outcome.error_message.startswith(ERROR_INVALID_FIELD), outcome.error_message)
                self.assertEqual(outcome.logs, [])

    def test_minimal_output_defaults(self) -> None:
        script = self._emit_script()
        outcome = self._run([PYTHON, script, json.dumps({"success": True})])
        self.assertTrue(outcome.success)
        self.assertEqual(outcome.source_data, {})
        self.assertEqual(outcome.source_system, "")
        self.assertEqual(outcome.source_record_id, "")
        self.assertEqual(outcome.error_message, "")
        self.assertEqual(outcome.logs, [])

    def test_only_valid_declared_logs_are_forwarded(self) -> None:
        script = self._emit_script()
        output = {
            "success": True,
            "source_data": {},
            "logs": [
                {"level": "info", "message": "ok", "metadata": {"k": 1}, "extra": "EXTRA_SENTINEL"},
                {"level": 123, "message": "bad-level"},
                "not-an-object",
                {"level": "info", "message": "no-metadata"},
                {"level": "warning", "message": "bad-metadata", "metadata": []},
            ],
        }
        outcome = self._run([PYTHON, script, json.dumps(output)])
        self.assertTrue(outcome.success)
        self.assertEqual(
            outcome.logs,
            [
                {"level": "info", "message": "ok", "metadata": {"k": 1}},
                {"level": "info", "message": "no-metadata", "metadata": {}},
            ],
        )
        _no_sentinel(outcome.logs, ["EXTRA_SENTINEL"])

    def test_declared_failure_is_propagated(self) -> None:
        script = self._emit_script()
        output = {
            "success": False,
            "source_data": {"partial": True},
            "source_system": "external-source",
            "source_record_id": "R-7",
            "error_message": "外部命令报告失败（业务原因）",
            "logs": [{"level": "error", "message": "外部命令日志", "metadata": {}}],
        }
        outcome = self._run([PYTHON, script, json.dumps(output)])
        self.assertFalse(outcome.success)
        self.assertEqual(outcome.error_message, "外部命令报告失败（业务原因）")
        self.assertEqual(outcome.source_data, {"partial": True})
        self.assertEqual(outcome.source_system, "external-source")
        self.assertEqual(outcome.source_record_id, "R-7")
        self.assertEqual(len(outcome.logs), 1)

        # success=false 且未给原因：必须给出受控兜底，而不是空错误消息。
        outcome = self._run([PYTHON, script, json.dumps({"success": False})])
        self.assertFalse(outcome.success)
        self.assertTrue(outcome.error_message.strip())

    def test_timeout_kills_process_and_returns_controlled_failure(self) -> None:
        pid_file = self.dir / "timeout.pid"
        script = self._script(
            "slow.py",
            """
            import os
            import sys
            import time

            with open(sys.argv[1], "w", encoding="utf-8") as handle:
                handle.write(str(os.getpid()))
            sys.stderr.write("STDERR_SENTINEL\\n")
            time.sleep(30)
            """,
        )
        started = time.monotonic()
        with captured_agent_logs() as logs:
            outcome = self._run([PYTHON, script, str(pid_file)], {"record_id": "PAYLOAD_SENTINEL"}, timeout=0.3)
        elapsed = time.monotonic() - started
        self.assertFalse(outcome.success)
        self.assertEqual(outcome.error_message, ERROR_TIMEOUT)
        self.assertLess(elapsed, 5.0)
        self.assertEqual(outcome.logs, [])
        sentinels = ["STDERR_SENTINEL", "PAYLOAD_SENTINEL"]
        _no_sentinel(outcome.__dict__, sentinels)
        _no_sentinel(logs, sentinels)
        self._assert_pid_gone(int(pid_file.read_text(encoding="utf-8")))

    def test_stdout_limit_is_enforced_while_reading(self) -> None:
        pid_file = self.dir / "big.pid"
        script = self._script(
            "big.py",
            """
            import json
            import os
            import sys

            with open(sys.argv[1], "w", encoding="utf-8") as handle:
                handle.write(str(os.getpid()))
            sys.stderr.write("STDERR_SENTINEL\\n")
            sys.stdout.write(json.dumps({
                "success": True,
                "source_data": {"blob": "x" * 300000 + "STDOUT_SENTINEL"},
            }))
            """,
        )
        started = time.monotonic()
        with captured_agent_logs() as logs:
            outcome = self._run(
                [PYTHON, script, str(pid_file)],
                {"record_id": "PAYLOAD_SENTINEL"},
                timeout=10.0,
                max_output_bytes=1024,
            )
        elapsed = time.monotonic() - started
        self.assertFalse(outcome.success)
        self.assertEqual(outcome.error_message, ERROR_OUTPUT_LIMIT)
        self.assertLess(elapsed, 5.0)
        self.assertEqual(outcome.logs, [])
        sentinels = ["STDOUT_SENTINEL", "STDERR_SENTINEL", "PAYLOAD_SENTINEL"]
        _no_sentinel(outcome.__dict__, sentinels)
        _no_sentinel(logs, sentinels)
        self._assert_pid_gone(int(pid_file.read_text(encoding="utf-8")))

    def test_stdout_at_limit_boundary(self) -> None:
        script = self._emit_script()
        raw = json.dumps({"success": True, "source_data": {}}, ensure_ascii=False)
        at_limit = self._run([PYTHON, script, raw], max_output_bytes=len(raw.encode("utf-8")))
        self.assertTrue(at_limit.success)
        over_limit = self._run([PYTHON, script, raw], max_output_bytes=len(raw.encode("utf-8")) - 1)
        self.assertFalse(over_limit.success)
        self.assertEqual(over_limit.error_message, ERROR_OUTPUT_LIMIT)

    def test_spawn_failure_is_controlled_and_hides_argv(self) -> None:
        argv = ["/nonexistent/ABS_PATH_SENTINEL/script", "--token=ARGV_SENTINEL"]
        with captured_agent_logs() as logs:
            outcome = self._run(argv, {"record_id": "PAYLOAD_SENTINEL"})
        self.assertFalse(outcome.success)
        self.assertEqual(outcome.error_message, ERROR_SPAWN)
        sentinels = ["ABS_PATH_SENTINEL", "ARGV_SENTINEL", "PAYLOAD_SENTINEL"]
        _no_sentinel(outcome.__dict__, sentinels)
        _no_sentinel(logs, sentinels)

    def test_relative_argv_is_rejected_defensively(self) -> None:
        with captured_agent_logs() as logs:
            outcome = self._run(["relative/SECRET_SENTINEL", "--flag"])
        self.assertFalse(outcome.success)
        self.assertEqual(outcome.error_message, ERROR_CONFIG_INVALID)
        _no_sentinel(outcome.__dict__, ["SECRET_SENTINEL"])
        _no_sentinel(logs, ["SECRET_SENTINEL"])

    def test_unserializable_payload_is_controlled(self) -> None:
        script = self._emit_script()
        payload = {"record_id": "PAYLOAD_SENTINEL", "bad": {1, 2}}  # set 不可 JSON 序列化
        with captured_agent_logs() as logs:
            outcome = self._run([PYTHON, script, json.dumps({"success": True})], payload)
        self.assertFalse(outcome.success)
        self.assertEqual(outcome.error_message, ERROR_PAYLOAD_NOT_SERIALIZABLE)
        _no_sentinel(outcome.__dict__, ["PAYLOAD_SENTINEL"])
        _no_sentinel(logs, ["PAYLOAD_SENTINEL"])

    def test_no_shell_interpretation(self) -> None:
        """argv 直接 exec：shell 元字符必须按字面传入，不得被解释执行。"""
        marker = self.dir / "shell_injected.marker"
        script = self._script(
            "ignore_args.py",
            """
            print('{"success": true, "source_data": {"ok": true}}')
            """,
        )
        outcome = self._run(
            [PYTHON, script, f"; touch {marker}", f"$(touch {marker})", f"`touch {marker}`"],
        )
        self.assertTrue(outcome.success)
        self.assertFalse(marker.exists(), "argv 不得经过 shell 解释")

    def _assert_pid_gone(self, pid: int) -> None:
        """超时/超限后子进程必须已被终止并回收。"""
        deadline = time.monotonic() + 2.0
        while time.monotonic() < deadline:
            try:
                os.kill(pid, 0)
            except ProcessLookupError:
                return
            time.sleep(0.02)
        self.fail(f"子进程 {pid} 在超时/超限后仍存活")


class ExternalTaskDispatchTest(unittest.TestCase):
    """`execute_task` / `AgentRuntime.run_once` 分派与平台侧上报。"""

    def setUp(self) -> None:
        self.backend = FakeBackend()
        self.base = self.backend.start()
        self.addCleanup(self.backend.stop)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name)
        self.success_script = str(_write_script(
            self.dir,
            "success.py",
            """
            import json
            import sys

            payload = json.load(sys.stdin)
            sys.stderr.write("STDERR_SENTINEL\\n")
            print(json.dumps({
                "success": True,
                "source_data": {"record_id": payload.get("record_id"), "keys": sorted(payload.keys())},
                "source_system": "external-source",
                "source_record_id": str(payload.get("record_id", "")),
                "error_message": "",
                "logs": [{
                    "level": "info",
                    "message": "external workflow ok",
                    "metadata": {"record_id": payload.get("record_id")},
                }],
            }, ensure_ascii=False))
            """,
        ))
        self.fail_script = str(_write_script(
            self.dir,
            "fail.py",
            """
            import sys

            sys.stderr.write("STDERR_SENTINEL\\n")
            print('{"success": true, "source_data": {"leak": "STDOUT_SENTINEL"}}')
            sys.exit(5)
            """,
        ))

    def _config(self, **kwargs: Any) -> AgentConfig:
        defaults: dict[str, Any] = {
            "backend_url": self.base,
            "agent_name": "external-agent",
            "api_key": "agentak_test_key",
            "run_id": 7,
            "capture_batch_id": 8,
            "spool_dir": self.dir / "spool",
            "workflow_code": "demo",
            "external_workflows": {"demo": [PYTHON, self.success_script]},
        }
        defaults.update(kwargs)
        return make_config(**defaults)

    def _task(self, payload: dict[str, Any], task_id: int = 11) -> ClaimedTask:
        return ClaimedTask(
            task_id=task_id,
            attempt_no=1,
            lease_token="lease-1",
            lease_expires_at="2026-01-01T00:00:00Z",
            payload=payload,
            task_name="外部工作流任务",
        )

    def _all_request_payloads(self) -> str:
        return json.dumps([item["payload"] for item in self.backend.requests], ensure_ascii=False)

    def test_execute_task_uses_external_command(self) -> None:
        config = self._config()
        task = self._task({"workflow_code": "demo", "record_id": "R-9"})
        outcome = execute_task(config, None, task)  # type: ignore[arg-type]
        self.assertTrue(outcome.success)
        self.assertEqual(outcome.source_data["record_id"], "R-9")
        self.assertIn("execution_seconds", outcome.source_data)
        self.assertEqual(outcome.source_system, "external-source")
        self.assertEqual(outcome.source_record_id, "R-9")
        self.assertEqual([entry["message"] for entry in outcome.logs], ["external workflow ok"])

    def test_payload_workflow_code_takes_priority_over_config(self) -> None:
        config = self._config(workflow_code="config-only")
        task = self._task({"workflow_code": "demo", "record_id": "R-1"})
        outcome = execute_task(config, None, task)  # type: ignore[arg-type]
        self.assertTrue(outcome.success)
        self.assertEqual(outcome.source_system, "external-source")

    def test_config_workflow_code_is_fallback(self) -> None:
        config = self._config(workflow_code="demo")
        task = self._task({"record_id": "R-2"})
        outcome = execute_task(config, None, task)  # type: ignore[arg-type]
        self.assertTrue(outcome.success)
        self.assertEqual(outcome.source_record_id, "R-2")

    def test_unmapped_workflow_still_uses_local_handler(self) -> None:
        def local_handler(payload: dict[str, Any]) -> TaskOutcome:
            return TaskOutcome(
                success=True,
                source_data={"handled_locally": True, "record_id": payload.get("record_id")},
                source_system="local-handler",
                source_record_id=str(payload.get("record_id", "")),
                logs=[{"level": "info", "message": "local handler ran", "metadata": {}}],
            )

        register_handler("local-only", local_handler)
        self.addCleanup(lambda: register_handler("local-only", echo_handler))
        config = self._config()
        task = self._task({"workflow_code": "local-only", "record_id": "R-3"})
        outcome = execute_task(config, None, task)  # type: ignore[arg-type]
        self.assertTrue(outcome.success)
        self.assertEqual(outcome.source_data["handled_locally"], True)
        self.assertEqual(outcome.source_system, "local-handler")
        self.assertEqual([entry["message"] for entry in outcome.logs], ["local handler ran"])

    def test_run_once_reports_external_success_to_platform(self) -> None:
        config = self._config()
        runtime = AgentRuntime(config)
        self.backend.task = {
            "id": 21,
            "attempt_no": 1,
            "lease_token": "l1",
            "lease_expires_at": "2026-01-01T00:00:00Z",
            "payload": {"workflow_code": "demo", "record_id": "R-9", "secret_marker": "PAYLOAD_SENTINEL"},
            "task_name": "外部工作流采集",
        }
        report = runtime.run_once()
        self.assertTrue(report.claimed)
        self.assertEqual(report.outcome, "succeeded")
        self.assertEqual(report.logs_reported, 1)
        submitted = self.backend.last("/agent/v1/capture-results")
        self.assertIsNotNone(submitted)
        self.assertEqual(submitted["payload"]["outcome"], "succeeded")
        self.assertEqual(submitted["payload"]["source_record_id"], "R-9")
        self.assertEqual(submitted["payload"]["source_system"], "external-source")
        self.assertEqual(submitted["payload"]["source_data"]["record_id"], "R-9")
        logs = self.backend.last("/agent/v1/logs")
        self.assertIsNotNone(logs)
        entries = logs["payload"]["entries"]
        self.assertEqual(len(entries), 1)
        self.assertEqual(entries[0]["message"], "external workflow ok")
        # 平台侧收到的任何请求都不得包含 raw stderr / payload 哨兵。
        requests_text = self._all_request_payloads()
        self.assertNotIn("STDERR_SENTINEL", requests_text)
        self.assertNotIn("PAYLOAD_SENTINEL", requests_text)

    def test_run_once_submits_controlled_failure_for_external_error(self) -> None:
        config = self._config(external_workflows={"demo": [PYTHON, self.fail_script]})
        runtime = AgentRuntime(config)
        self.backend.task = {
            "id": 22,
            "attempt_no": 1,
            "lease_token": "l2",
            "lease_expires_at": "2026-01-01T00:00:00Z",
            "payload": {"workflow_code": "demo", "secret_marker": "PAYLOAD_SENTINEL"},
        }
        report = runtime.run_once()
        self.assertEqual(report.outcome, "failed")
        self.assertEqual(report.logs_reported, 0)
        submitted = self.backend.last("/agent/v1/capture-results")
        self.assertIsNotNone(submitted)
        self.assertEqual(submitted["payload"]["outcome"], "failed")
        error_message = submitted["payload"]["error_message"]
        self.assertIn("退出码 5", error_message)
        requests_text = self._all_request_payloads()
        for sentinel in ("STDOUT_SENTINEL", "STDERR_SENTINEL", "PAYLOAD_SENTINEL"):
            self.assertNotIn(sentinel, requests_text)
            self.assertNotIn(sentinel, error_message)


class ExternalWorkflowWorkerTest(unittest.TestCase):
    """多 worker 子进程路径：配置随 AgentConfig 进入 worker，外部命令同样生效。"""

    def setUp(self) -> None:
        self.backend = FakeBackend()
        self.base = self.backend.start()
        self.addCleanup(self.backend.stop)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name)

    def test_worker_subprocess_executes_external_workflow(self) -> None:
        script = str(_write_script(
            self.dir,
            "worker_ext.py",
            """
            import json
            import sys

            payload = json.load(sys.stdin)
            print(json.dumps({
                "success": True,
                "source_data": {"record_id": payload.get("record_id")},
                "source_system": "external-source",
                "source_record_id": str(payload.get("record_id", "")),
                "error_message": "",
                "logs": [{
                    "level": "info",
                    "message": "worker external ok",
                    "metadata": {"record_id": payload.get("record_id")},
                }],
            }, ensure_ascii=False))
            """,
        ))
        config = make_config(
            backend_url=self.base,
            agent_name="worker-ext-agent",
            api_key="agentak_test_key",
            run_id=5,
            capture_batch_id=6,
            workflow_code="demo",
            spool_dir=self.dir / "spool",
            poll_interval=0.05,
            external_workflows={"demo": [PYTHON, script]},
        )
        self.backend.tasks = [{
            "id": 31,
            "attempt_no": 1,
            "lease_token": "l31",
            "lease_expires_at": "2026-01-01T00:00:00Z",
            "payload": {"workflow_code": "demo", "record_id": "R-31"},
            "task_name": "worker 外部工作流",
        }]

        context = mp.get_context()
        stats_queue: Any = context.Queue()
        log_queue: Any = context.Queue()
        stop_event = context.Event()
        process = context.Process(
            target=worker_main,
            args=(2, config, stats_queue, log_queue, stop_event, str(config.spool_dir)),
            daemon=True,
        )
        process.start()
        try:
            deadline = time.monotonic() + 15.0
            while time.monotonic() < deadline:
                if self.backend.last("/agent/v1/capture-results") is not None:
                    break
                if not process.is_alive():
                    break
                time.sleep(0.05)
        finally:
            stop_event.set()
            process.join(timeout=5)
            if process.is_alive():  # pragma: no cover —— 兜底清理，避免测试挂起
                process.terminate()
                process.join(timeout=2)

        submitted = self.backend.last("/agent/v1/capture-results")
        self.assertIsNotNone(submitted, "worker 子进程应提交外部工作流结果")
        self.assertEqual(submitted["payload"]["outcome"], "succeeded")
        self.assertEqual(submitted["payload"]["source_data"]["record_id"], "R-31")
        self.assertEqual(submitted["payload"]["source_system"], "external-source")

        batches: list[list[dict[str, Any]]] = []
        while True:
            try:
                batches.append(log_queue.get_nowait())
            except Exception:  # noqa: BLE001 —— queue.Empty 的跨进程实现差异
                break
        entries = [entry for batch in batches for entry in batch]
        self.assertTrue(any(entry["message"] == "worker external ok" for entry in entries))
        self.assertTrue(all(entry["worker_id"] == 2 for entry in entries))


if __name__ == "__main__":
    unittest.main()
