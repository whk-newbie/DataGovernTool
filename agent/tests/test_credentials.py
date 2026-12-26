"""运行时目标凭证（配置映射、客户端获取、外部工作流 env 注入）单测。

覆盖：
    ① 配置解析成功/失败、错误不回显配置内容、直接构造校验、doctor 摘要（不显示值）；
    ② `AgentClient.acquire_credentials`：路径/鉴权/payload/响应解析/错误分类/不做本地缓存；
    ③ 外部执行器 `extra_env`：与继承环境合并、只进子进程 env、不进 argv/日志/outcome；
    ④ `execute_task`：按绑定注入 `DGP_CRED_*`、无绑定不获取、仅外部工作流生效、
        run_id>0、从 config 运行时读取 run_id、缓存只取一次、新 run/新映射重新获取、
        失败受控且不泄露值或后端原始敏感字段；
    ⑤ 单进程（`AgentRuntime.run_once`）与多 worker 子进程（`worker_main`）两条路径；
    ⑥ 凭证值不进入平台日志/spool/outcome/错误消息。
"""

from __future__ import annotations

import contextlib
import io
import json
import logging
import multiprocessing as mp
import os
import queue
import sys
import tempfile
import textwrap
import time
import unittest
from pathlib import Path
from typing import Any
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from dgp_agent.__main__ import main  # noqa: E402
from dgp_agent.client import AgentAPIError, AgentAuthError, AgentClient, ClaimedTask  # noqa: E402
from dgp_agent.config import AgentConfig  # noqa: E402
from dgp_agent.credentials import (  # noqa: E402
    ACQUIRE_PURPOSE,
    CredentialBindingConfigError,
    clear_credential_cache,
    parse_credential_bindings,
    validate_credential_bindings,
)
from dgp_agent.external import ERROR_INVALID_ENV, run_external_workflow  # noqa: E402
from dgp_agent.handlers import TaskOutcome  # noqa: E402
from dgp_agent.runtime import AgentRuntime  # noqa: E402
from dgp_agent.worker import execute_task, worker_main  # noqa: E402
from tests.fake_backend import FakeBackend  # noqa: E402

PYTHON = os.path.abspath(sys.executable)
ACQUIRE_PATH = "/agent/v1/credentials:acquire"

# 合成哨兵值：只用于断言"未出现在日志/outcome/错误/平台请求/spool/argv"，不是真实凭据。
SECRET_A = "SENTINEL_CRED_A_7f3a9c1d"
SECRET_B = "SENTINEL_CRED_B_2e8b4a6f"
SECRET_C = "SENTINEL_CRED_C_4d1f8e2a"
BACKEND_MSG_SENTINEL = "SENSITIVE_BACKEND_MESSAGE_9a7c"

_ENV_KEYS = (
    "DGP_AGENT_CREDENTIAL_BINDINGS",
    "DGP_AGENT_EXTERNAL_WORKFLOWS",
    "DGP_AGENT_EXTERNAL_TIMEOUT_SECONDS",
    "DGP_AGENT_EXTERNAL_MAX_OUTPUT_BYTES",
)
_CRED_ENV_NAMES = ("DGP_CRED_EXAMPLE_A", "DGP_CRED_EXAMPLE_B", "DGP_CRED_EXAMPLE_C")


def _clean_env(extra: dict[str, str] | None = None) -> dict[str, str]:
    """构造一份不含凭证/外部工作流变量的环境（防止宿主环境污染测试）。"""
    env = {key: value for key, value in os.environ.items() if key not in _ENV_KEYS}
    if extra:
        env.update(extra)
    return env


def make_config(**kwargs: Any) -> AgentConfig:
    """在干净环境下直接构造 AgentConfig（未传入字段用默认值）。"""
    with mock.patch.dict(os.environ, _clean_env(), clear=True):
        return AgentConfig(**kwargs)


def config_from_env(**extra: str) -> AgentConfig:
    """只在指定环境变量下构造 AgentConfig（用于测试环境变量解析）。"""
    with mock.patch.dict(os.environ, _clean_env(extra), clear=True):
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


def _no_sentinel(value: Any, sentinels: list[str]) -> None:
    """断言任意序列化结果中都不含哨兵字符串。"""
    text = json.dumps(value, ensure_ascii=False, default=str)
    for sentinel in sentinels:
        if sentinel in text:
            raise AssertionError(f"敏感哨兵泄漏到了输出中：{sentinel}")


def _write_probe_script(directory: Path, name: str = "env_probe.py") -> str:
    """外部工作流探针：把指定环境变量与 argv 写到测试临时文件，stdout 只输出协议结果。

    脚本不把环境变量值写到 stdout/stderr，因此 outcome/日志/平台请求都不应出现哨兵值。
    """
    path = directory / name
    path.write_text(
        textwrap.dedent(
            """
            import json
            import os
            import sys

            payload = json.load(sys.stdin)
            out_path = sys.argv[1]
            env_names = sys.argv[2:]
            probe = {
                "env": {name: os.environ.get(name) for name in env_names},
                "argv": sys.argv,
            }
            with open(out_path, "w", encoding="utf-8") as handle:
                json.dump(probe, handle)
            sys.stderr.write("STDERR_SENTINEL\\n")
            print(json.dumps({
                "success": True,
                "source_data": {"record_id": payload.get("record_id"), "probed": True},
                "source_system": "external-source",
                "source_record_id": str(payload.get("record_id", "")),
                "error_message": "",
                "logs": [{
                    "level": "info",
                    "message": "external workflow ok",
                    "metadata": {"record_id": payload.get("record_id")},
                }],
            }, ensure_ascii=False))
            """
        ).lstrip("\n"),
        encoding="utf-8",
    )
    return str(path)


# ---------- ① 配置解析与校验 ----------


class CredentialBindingConfigTest(unittest.TestCase):
    """`DGP_AGENT_CREDENTIAL_BINDINGS` 解析：成功路径与显式失败路径。"""

    def test_unset_or_blank_disables_bindings(self) -> None:
        self.assertEqual(parse_credential_bindings(""), {})
        self.assertEqual(parse_credential_bindings("   "), {})
        self.assertEqual(validate_credential_bindings({}), {})
        self.assertEqual(config_from_env().credential_bindings, {})

    def test_parse_valid_mapping_keeps_only_labels(self) -> None:
        raw = json.dumps({
            "example_workflow": {
                "example_credential_a": "DGP_CRED_EXAMPLE_A",
                "example_credential_b": "DGP_CRED_EXAMPLE_B",
            },
            "other_workflow": {"example_credential_a": "DGP_CRED_EXAMPLE_OTHER"},
        })
        parsed = parse_credential_bindings(raw)
        self.assertEqual(parsed, {
            "example_workflow": {
                "example_credential_a": "DGP_CRED_EXAMPLE_A",
                "example_credential_b": "DGP_CRED_EXAMPLE_B",
            },
            "other_workflow": {"example_credential_a": "DGP_CRED_EXAMPLE_OTHER"},
        })
        config = config_from_env(DGP_AGENT_CREDENTIAL_BINDINGS=raw)
        self.assertEqual(config.credential_bindings, parsed)
        # 仅保存映射标签（凭证名 / 环境变量名），不保存也不读取任何凭证值。
        self.assertNotIn(SECRET_A, repr(config.credential_bindings))
        self.assertNotIn(SECRET_B, repr(config.credential_bindings))

    def test_rejects_invalid_configurations(self) -> None:
        cases = {
            "非法 JSON": "{not-json",
            "顶层不是对象": '["example_workflow"]',
            "顶层为 null": "null",
            "顶层为字符串": '"example_workflow"',
            "workflow 映射不是对象": '{"example_workflow": ["example_credential"]}',
            "workflow 映射为空对象": '{"example_workflow": {}}',
            "workflow_code 为空": '{"": {"example_credential": "DGP_CRED_EXAMPLE"}}',
            "workflow_code 含首尾空白": '{" example_workflow": {"example_credential": "DGP_CRED_EXAMPLE"}}',
            "workflow_code 含控制字符": json.dumps(
                {"example_workflow\n": {"example_credential": "DGP_CRED_EXAMPLE"}}
            ),
            "凭证名为空": '{"example_workflow": {"": "DGP_CRED_EXAMPLE"}}',
            "凭证名含首尾空白": '{"example_workflow": {" example_credential": "DGP_CRED_EXAMPLE"}}',
            "凭证名含控制字符": json.dumps(
                {"example_workflow": {"example\ncredential": "DGP_CRED_EXAMPLE"}}
            ),
            "环境变量名缺少前缀": '{"example_workflow": {"example_credential": "EXAMPLE_VALUE"}}',
            "环境变量名小写": '{"example_workflow": {"example_credential": "DGP_CRED_example"}}',
            "环境变量名含连字符": '{"example_workflow": {"example_credential": "DGP_CRED_EXAMPLE-A"}}',
            "环境变量名只有前缀": '{"example_workflow": {"example_credential": "DGP_CRED_"}}',
            "环境变量名含空白": '{"example_workflow": {"example_credential": "DGP_CRED EX"}}',
            "环境变量名非字符串": '{"example_workflow": {"example_credential": 123}}',
            "同一 workflow 内环境变量重名": (
                '{"example_workflow": {'
                '"example_credential_a": "DGP_CRED_SAME", '
                '"example_credential_b": "DGP_CRED_SAME"}}'
            ),
            "重复 workflow_code": (
                '{"example_workflow": {"example_credential_a": "DGP_CRED_A"}, '
                '"example_workflow": {"example_credential_b": "DGP_CRED_B"}}'
            ),
            "同一 workflow 内重复凭证名": (
                '{"example_workflow": {'
                '"example_credential": "DGP_CRED_A", '
                '"example_credential": "DGP_CRED_B"}}'
            ),
        }
        for label, raw in cases.items():
            with self.subTest(case=label):
                with self.assertRaises(CredentialBindingConfigError):
                    parse_credential_bindings(raw)

    def test_env_invalid_bindings_fail_construction(self) -> None:
        with self.assertRaises(CredentialBindingConfigError):
            config_from_env(DGP_AGENT_CREDENTIAL_BINDINGS="{not-json")
        with self.assertRaises(CredentialBindingConfigError):
            config_from_env(
                DGP_AGENT_CREDENTIAL_BINDINGS='{"example_workflow": {"example_credential": "BAD_ENV"}}'
            )

    def test_direct_construction_is_validated(self) -> None:
        with self.assertRaises(CredentialBindingConfigError):
            make_config(credential_bindings=["not", "a", "mapping"])
        with self.assertRaises(CredentialBindingConfigError):
            make_config(credential_bindings={"example_workflow": {"example_credential": "BAD_ENV"}})
        with self.assertRaises(CredentialBindingConfigError):
            make_config(credential_bindings={"": {"example_credential": "DGP_CRED_EXAMPLE"}})
        with self.assertRaises(CredentialBindingConfigError):
            make_config(
                credential_bindings={
                    "example_workflow": {
                        "example_credential_a": "DGP_CRED_SAME",
                        "example_credential_b": "DGP_CRED_SAME",
                    }
                }
            )
        with self.assertRaises(CredentialBindingConfigError):
            make_config(credential_bindings={"example_workflow": {}})

    def test_config_errors_do_not_echo_config_content(self) -> None:
        """配置错误不回显任何配置内容（可能被误填敏感信息）。"""
        cases = [
            "{not-json SECRET_SENTINEL",
            json.dumps({
                "example_workflow": {"example_credential": "DGP_CRED_SECRET_SENTINEL-bad"}
            }),
            json.dumps({"example_workflow": {"SECRET_SENTINEL": "BAD_ENV"}}),
            json.dumps({"SECRET_SENTINEL": {"example_credential": "BAD_ENV"}}),
            json.dumps({"example_workflow SECRET_SENTINEL ": {"example_credential": "DGP_CRED_EXAMPLE"}}),
            json.dumps({"example_workflow": {" example_credential SECRET_SENTINEL": "DGP_CRED_EXAMPLE"}}),
            '{"example_workflow": {"example_credential_a": "DGP_CRED_SENTINEL", '
            '"example_credential_b": "DGP_CRED_SENTINEL"}}',
            '{"example_workflow": {"example_credential_a": "DGP_CRED_A"}, '
            '"example_workflow": {"example_credential_b": "DGP_CRED_SENTINEL_B"}}',
        ]
        for raw in cases:
            with self.subTest(raw=raw):
                with self.assertRaises(CredentialBindingConfigError) as context:
                    parse_credential_bindings(raw)
                self.assertNotIn("SECRET_SENTINEL", str(context.exception))
                self.assertNotIn("SENTINEL", str(context.exception))


# ---------- doctor 摘要（不显示凭证值） ----------


class CredentialBindingDoctorTest(unittest.TestCase):
    """`doctor` 展示启用状态/workflow 列表/env 变量名，绝不展示凭证值。"""

    def setUp(self) -> None:
        self.backend = FakeBackend()
        self.base = self.backend.start()
        self.addCleanup(self.backend.stop)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name)

    def _env(self, **overrides: str) -> dict[str, str]:
        env = {
            "DGP_BACKEND_URL": self.base,
            "DGP_API_KEY": self.backend.last_api_key,
            "DGP_AGENT_NAME": "doctor-cred-agent",
            "DGP_ENROLLMENT_TOKEN": "",
            "DGP_RUN_ID": "7",
            "DGP_SPOOL_DIR": str(self.dir / "spool"),
            "DGP_AGENT_TLS_CERT": "",
            "DGP_AGENT_TLS_KEY": "",
            "DGP_AGENT_TLS_CA": "",
            "DGP_AGENT_EXTERNAL_WORKFLOWS": "",
            "DGP_AGENT_CREDENTIAL_BINDINGS": json.dumps({
                "example_workflow": {
                    "example_credential_a": "DGP_CRED_EXAMPLE_A",
                    "example_credential_b": "DGP_CRED_EXAMPLE_B",
                }
            }),
            # 即使进程环境里存在同名环境变量（可能含真实值），doctor 也不应读取/打印。
            "DGP_CRED_EXAMPLE_A": SECRET_A,
            "DGP_CRED_EXAMPLE_B": SECRET_B,
        }
        env.update(overrides)
        return env

    def _run(self, args: list[str], env: dict[str, str] | None = None) -> tuple[int, str, str]:
        stdout, stderr = io.StringIO(), io.StringIO()
        with mock.patch.dict(os.environ, env or self._env(), clear=False):
            with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                code = main(args)
        return code, stdout.getvalue(), stderr.getvalue()

    def test_doctor_shows_binding_summary_without_values(self) -> None:
        code, stdout, stderr = self._run(["doctor"])
        self.assertEqual(code, 0, stderr)
        info = json.loads(stdout)
        summary = info["credential_bindings"]
        self.assertTrue(summary["enabled"])
        self.assertEqual(summary["workflow_codes"], ["example_workflow"])
        self.assertEqual(
            summary["env_vars"],
            {"example_workflow": ["DGP_CRED_EXAMPLE_A", "DGP_CRED_EXAMPLE_B"]},
        )
        self.assertNotIn(SECRET_A, stdout + stderr)
        self.assertNotIn(SECRET_B, stdout + stderr)
        self.assertNotIn(self.backend.last_api_key, stdout + stderr)

    def test_doctor_reports_disabled_summary(self) -> None:
        env = self._env(DGP_AGENT_CREDENTIAL_BINDINGS="")
        code, stdout, stderr = self._run(["doctor"], env=env)
        self.assertEqual(code, 0, stderr)
        summary = json.loads(stdout)["credential_bindings"]
        self.assertFalse(summary["enabled"])
        self.assertEqual(summary["workflow_codes"], [])
        self.assertEqual(summary["env_vars"], {})

    def test_doctor_invalid_bindings_exits_2_without_echoing_config(self) -> None:
        raw = json.dumps({"example_workflow": {"example_credential": "BAD_CONFIG_SENTINEL"}})
        env = self._env(DGP_AGENT_CREDENTIAL_BINDINGS=raw)
        code, stdout, stderr = self._run(["doctor"], env=env)
        self.assertEqual(code, 2)
        self.assertEqual(stdout, "")
        self.assertIn("Agent 配置错误", stderr)
        self.assertNotIn("BAD_CONFIG_SENTINEL", stdout + stderr)
        self.assertNotIn("Traceback", stderr)
        self.assertEqual(self.backend.requests, [])

    def test_cli_rejects_invalid_bindings_for_run_and_register_workflow(self) -> None:
        env = self._env(DGP_AGENT_CREDENTIAL_BINDINGS="{not-json BAD_CONFIG_SENTINEL")
        for args in (["doctor"], ["run"], ["register"]):
            with self.subTest(args=args):
                code, stdout, stderr = self._run(args, env=env)
                self.assertEqual(code, 2)
                self.assertEqual(stdout, "")
                self.assertIn("Agent 配置错误", stderr)
                self.assertNotIn("BAD_CONFIG_SENTINEL", stdout + stderr)
        self.assertEqual(self.backend.requests, [])


# ---------- ② AgentClient.acquire_credentials ----------


class CredentialClientTest(unittest.TestCase):
    """客户端方法：路径/鉴权/payload/响应解析/错误分类/不缓存/不记录值。"""

    def setUp(self) -> None:
        self.backend = FakeBackend()
        self.base = self.backend.start()
        self.addCleanup(self.backend.stop)
        self.backend.credentials = {
            "example_credential_a": {
                "credential_id": 101, "target_system": "example-system", "version": 1, "value": SECRET_A,
            },
            "example_credential_b": {
                "credential_id": 102, "target_system": "example-system", "version": 3, "value": SECRET_B,
            },
        }
        self.config = make_config(backend_url=self.base, api_key=self.backend.last_api_key)
        self.client = AgentClient(self.config)

    def test_acquire_posts_expected_request_and_parses_name_to_value(self) -> None:
        with captured_agent_logs() as logs:
            result = self.client.acquire_credentials(
                7,
                "example_workflow",
                ["example_credential_a", "example_credential_b"],
                purpose="capture_task",
            )
        self.assertEqual(result, {"example_credential_a": SECRET_A, "example_credential_b": SECRET_B})
        sent = self.backend.last(ACQUIRE_PATH)
        self.assertIsNotNone(sent)
        assert sent is not None
        self.assertEqual(sent["auth"], f"Bearer {self.backend.last_api_key}")
        self.assertEqual(sent["payload"], {
            "run_id": 7,
            "workflow_code": "example_workflow",
            "purpose": "capture_task",
            "names": ["example_credential_a", "example_credential_b"],
        })
        # 身份/租户仅由 Agent 凭证解析，请求体不自报。
        self.assertNotIn("agent_id", sent["payload"])
        self.assertNotIn("tenant_id", sent["payload"])
        # 客户端不打印/不记录响应与值。
        _no_sentinel(logs, [SECRET_A, SECRET_B, self.backend.last_api_key])

    def test_default_purpose_is_empty_string(self) -> None:
        self.client.acquire_credentials(7, "example_workflow", ["example_credential_a"])
        sent = self.backend.last(ACQUIRE_PATH)
        self.assertIsNotNone(sent)
        assert sent is not None
        self.assertEqual(sent["payload"]["purpose"], "")

    def test_client_does_not_cache(self) -> None:
        """客户端方法本身不做本地缓存：每次调用都发请求。"""
        for _ in range(2):
            self.client.acquire_credentials(7, "example_workflow", ["example_credential_a"])
        self.assertEqual(self.backend.paths().count(ACQUIRE_PATH), 2)

    def test_missing_agent_credential_raises_before_request(self) -> None:
        client = AgentClient(make_config(backend_url=self.base, api_key=""))
        with self.assertRaises(AgentAuthError) as context:
            client.acquire_credentials(7, "example_workflow", ["example_credential_a"])
        self.assertEqual(context.exception.code, "AGENT_NO_CREDENTIAL")
        self.assertIsNone(self.backend.last(ACQUIRE_PATH))

    def test_auth_failure_raises_agent_auth_error(self) -> None:
        self.backend.credential_acquire_status = 403
        self.backend.credential_acquire_error = {"code": "AUTH_FORBIDDEN", "message": "无权访问"}
        with captured_agent_logs() as logs:
            with self.assertRaises(AgentAuthError) as context:
                self.client.acquire_credentials(7, "example_workflow", ["example_credential_a"])
        self.assertEqual(context.exception.code, "AUTH_FORBIDDEN")
        self.assertEqual(context.exception.status, 403)
        self.assertNotIn(SECRET_A, str(context.exception))
        self.assertNotIn(self.backend.last_api_key, str(context.exception))
        _no_sentinel(logs, [SECRET_A, SECRET_B])

    def test_service_errors_raise_agent_api_error_with_code_and_status(self) -> None:
        cases = [
            (503, {"code": "COMMON_UNAVAILABLE", "message": "凭证获取功能未启用"}),
            (404, {"code": "RUN_NOT_FOUND", "message": "run 不存在"}),
            (409, {"code": "RUN_ALREADY_TERMINATED", "message": "run 已终态"}),
            (404, {"code": "COMMON_NOT_FOUND", "message": "凭证不存在"}),
        ]
        for status, error in cases:
            with self.subTest(status=status, code=error["code"]):
                self.backend.credential_acquire_status = status
                self.backend.credential_acquire_error = error
                with captured_agent_logs() as logs:
                    with self.assertRaises(AgentAPIError) as context:
                        self.client.acquire_credentials(
                            7, "example_workflow", ["example_credential_a"]
                        )
                self.assertNotIsInstance(context.exception, AgentAuthError)
                self.assertEqual(context.exception.code, error["code"])
                self.assertEqual(context.exception.status, status)
                self.assertNotIn(SECRET_A, str(context.exception))
                self.assertNotIn(SECRET_B, str(context.exception))
                _no_sentinel(logs, [SECRET_A, SECRET_B])

    def test_malformed_response_raises_controlled_error(self) -> None:
        bad_data_cases = [
            {},
            {"credentials": "not-a-list"},
            {"credentials": ["not-an-object"]},
            {"credentials": [{"name": "example_credential_a"}]},
            {"credentials": [{"name": "example_credential_a", "value": 123}]},
            {"credentials": [{"name": "", "value": "v"}]},
            {"credentials": [{"name": "example_credential_a", "value": SECRET_A}, "bad-entry"]},
        ]
        for data in bad_data_cases:
            with self.subTest(data=data):
                self.backend.credential_acquire_override = data
                with captured_agent_logs() as logs:
                    with self.assertRaises(AgentAPIError) as context:
                        self.client.acquire_credentials(
                            7, "example_workflow", ["example_credential_a"]
                        )
                self.assertEqual(context.exception.code, "AGENT_INVALID_CREDENTIAL_RESPONSE")
                self.assertNotIn(SECRET_A, str(context.exception))
                self.assertNotIn(SECRET_B, str(context.exception))
                _no_sentinel(logs, [SECRET_A, SECRET_B, SECRET_C])
        self.backend.credential_acquire_override = None

    def test_response_values_not_logged(self) -> None:
        with captured_agent_logs() as logs:
            self.client.acquire_credentials(
                7, "example_workflow", ["example_credential_a", "example_credential_b"]
            )
        _no_sentinel(logs, [SECRET_A, SECRET_B])


# ---------- ③ 外部执行器 extra_env ----------


class ExternalRunnerExtraEnvTest(unittest.TestCase):
    """`run_external_workflow(..., extra_env=...)`：合并继承环境且只进子进程 env。"""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name)
        self.script = _write_probe_script(self.dir)

    def _run(self, extra_env: Any, probe_out: Path, env_names: list[str]) -> TaskOutcome:
        return run_external_workflow(
            "example_workflow",
            [PYTHON, self.script, str(probe_out), *env_names],
            {"record_id": "R-1"},
            timeout_seconds=10.0,
            max_output_bytes=1024 * 1024,
            extra_env=extra_env,
        )

    def test_extra_env_injected_and_inherited_env_preserved(self) -> None:
        probe_out = self.dir / "probe.json"
        inherited = {"DGP_CRED_EXAMPLE_A": SECRET_A, "DGP_TEST_INHERITED": "INHERITED_SENTINEL"}
        with mock.patch.dict(os.environ, inherited, clear=False):
            with captured_agent_logs() as logs:
                outcome = self._run(
                    {
                        "DGP_CRED_EXAMPLE_A": SECRET_B,
                        "DGP_CRED_EXTRA": SECRET_C,
                    },
                    probe_out,
                    ["DGP_CRED_EXAMPLE_A", "DGP_TEST_INHERITED", "DGP_CRED_EXTRA"],
                )
        self.assertTrue(outcome.success, outcome.error_message)
        probe = json.loads(probe_out.read_text(encoding="utf-8"))
        self.assertEqual(probe["env"]["DGP_CRED_EXAMPLE_A"], SECRET_B)
        self.assertEqual(probe["env"]["DGP_CRED_EXTRA"], SECRET_C)
        self.assertEqual(probe["env"]["DGP_TEST_INHERITED"], "INHERITED_SENTINEL")
        self.assertEqual(outcome.logs[0]["message"], "external workflow ok")
        sentinels = [SECRET_A, SECRET_B, SECRET_C, "INHERITED_SENTINEL"]
        # 凭证值不进 argv / outcome / 本地日志 / 平台日志。
        _no_sentinel(probe["argv"], sentinels)
        _no_sentinel(outcome.__dict__, sentinels)
        _no_sentinel(logs, sentinels)

    def test_extra_env_does_not_mutate_parent_environ(self) -> None:
        probe_out = self.dir / "probe.json"
        before = os.environ.get("DGP_CRED_PARENT_UNCHANGED")
        outcome = self._run(
            {"DGP_CRED_PARENT_UNCHANGED": SECRET_C},
            probe_out,
            ["DGP_CRED_PARENT_UNCHANGED"],
        )
        self.assertTrue(outcome.success, outcome.error_message)
        self.assertEqual(os.environ.get("DGP_CRED_PARENT_UNCHANGED"), before)
        probe = json.loads(probe_out.read_text(encoding="utf-8"))
        self.assertEqual(probe["env"]["DGP_CRED_PARENT_UNCHANGED"], SECRET_C)

    def test_invalid_extra_env_is_controlled_without_echoing_values(self) -> None:
        cases: list[Any] = [
            ["not", "a", "mapping"],
            {"DGP_CRED_X": 123},
            {"DGP_CRED_X": f"{SECRET_A}\x00"},
            {"BAD-NAME": SECRET_B},
            {"": SECRET_B},
        ]
        for index, extra_env in enumerate(cases):
            with self.subTest(case=index):
                probe_out = self.dir / f"probe-{index}.json"
                with captured_agent_logs() as logs:
                    outcome = self._run(extra_env, probe_out, ["DGP_CRED_X"])
                self.assertFalse(outcome.success)
                self.assertEqual(outcome.error_message, ERROR_INVALID_ENV)
                self.assertFalse(probe_out.exists(), "extra_env 非法时不应启动子进程")
                _no_sentinel(outcome.__dict__, [SECRET_A, SECRET_B, SECRET_C])
                _no_sentinel(logs, [SECRET_A, SECRET_B, SECRET_C])


# ---------- ④⑤⑥ 共用跳过测试基类：假后端 + 探针脚本 ----------


class _CredentialBackendTestCase(unittest.TestCase):
    """假后端 + 临时目录 + 探针脚本的公共夹具。"""

    def setUp(self) -> None:
        clear_credential_cache()
        self.backend = FakeBackend()
        self.base = self.backend.start()
        self.addCleanup(self.backend.stop)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name)
        self.backend.credentials = {
            "example_credential_a": {
                "credential_id": 101, "target_system": "example-system", "version": 1, "value": SECRET_A,
            },
            "example_credential_b": {
                "credential_id": 102, "target_system": "example-system", "version": 3, "value": SECRET_B,
            },
        }
        self.probe = _write_probe_script(self.dir)
        self.probe_out = self.dir / "probe.json"
        self.initial_cred_env = {name: os.environ.get(name) for name in _CRED_ENV_NAMES}
        self.addCleanup(clear_credential_cache)

    def _external_argv(self, env_names: tuple[str, ...] | None = None) -> list[str]:
        names = env_names or ("DGP_CRED_EXAMPLE_A", "DGP_CRED_EXAMPLE_B", "DGP_CRED_EXAMPLE_C")
        return [PYTHON, self.probe, str(self.probe_out), *names]

    def _config(self, **kwargs: Any) -> AgentConfig:
        defaults: dict[str, Any] = {
            "backend_url": self.base,
            "agent_name": "credential-agent",
            "api_key": self.backend.last_api_key,
            "run_id": 7,
            "capture_batch_id": 8,
            "spool_dir": self.dir / "spool",
            "workflow_code": "example_workflow",
            "external_workflows": {"example_workflow": self._external_argv()},
            "credential_bindings": {
                "example_workflow": {
                    "example_credential_a": "DGP_CRED_EXAMPLE_A",
                    "example_credential_b": "DGP_CRED_EXAMPLE_B",
                }
            },
        }
        defaults.update(kwargs)
        return make_config(**defaults)

    def _task(self, payload: dict[str, Any], task_id: int = 11) -> ClaimedTask:
        return ClaimedTask(
            task_id=task_id,
            attempt_no=1,
            lease_token=f"lease-{task_id}",
            lease_expires_at="2026-01-01T00:00:00Z",
            payload=payload,
            task_name="凭证注入任务",
        )

    def _acquire_requests(self) -> list[dict[str, Any]]:
        return [item for item in self.backend.requests if item["path"] == ACQUIRE_PATH]

    def _all_request_payloads(self) -> str:
        return json.dumps([item["payload"] for item in self.backend.requests], ensure_ascii=False)

    def _read_probe(self) -> dict[str, Any]:
        return json.loads(self.probe_out.read_text(encoding="utf-8"))

    def _reset_probe(self) -> None:
        try:
            self.probe_out.unlink()
        except FileNotFoundError:
            pass


# ---------- ④ execute_task 凭证注入 ----------


class CredentialInjectionExecuteTaskTest(_CredentialBackendTestCase):
    """`execute_task` 的绑定、缓存、run_id 与失败安全语义。"""

    def test_injects_bound_credentials_only_into_external_env(self) -> None:
        config = self._config()
        client = AgentClient(config)
        task = self._task({
            "workflow_code": "example_workflow",
            "record_id": "R-1",
            "secret_marker": "PAYLOAD_SENTINEL",
        })
        with captured_agent_logs() as logs:
            outcome = execute_task(config, client, task)
        self.assertTrue(outcome.success, outcome.error_message)
        self.assertEqual(outcome.source_data["record_id"], "R-1")
        self.assertTrue(outcome.source_data["probed"])
        self.assertEqual([entry["message"] for entry in outcome.logs], ["external workflow ok"])

        probe = self._read_probe()
        self.assertEqual(probe["env"]["DGP_CRED_EXAMPLE_A"], SECRET_A)
        self.assertEqual(probe["env"]["DGP_CRED_EXAMPLE_B"], SECRET_B)
        self.assertEqual(probe["env"]["DGP_CRED_EXAMPLE_C"], self.initial_cred_env["DGP_CRED_EXAMPLE_C"])

        acquires = self._acquire_requests()
        self.assertEqual(len(acquires), 1)
        payload = acquires[0]["payload"]
        self.assertEqual(payload["run_id"], 7)
        self.assertEqual(payload["workflow_code"], "example_workflow")
        self.assertEqual(payload["purpose"], ACQUIRE_PURPOSE)
        self.assertEqual(payload["names"], ["example_credential_a", "example_credential_b"])
        self.assertNotIn("agent_id", payload)
        self.assertNotIn("tenant_id", payload)
        self.assertEqual(acquires[0]["auth"], f"Bearer {self.backend.last_api_key}")

        sentinels = [SECRET_A, SECRET_B, "PAYLOAD_SENTINEL"]
        _no_sentinel(outcome.__dict__, sentinels)
        _no_sentinel(logs, sentinels)
        _no_sentinel(self._all_request_payloads(), sentinels)
        _no_sentinel(probe["argv"], sentinels)
        # 凭证只注入子进程 env，不修改父进程环境。
        for name in _CRED_ENV_NAMES:
            self.assertEqual(os.environ.get(name), self.initial_cred_env[name])

    def test_workflow_without_binding_does_not_acquire_or_inject(self) -> None:
        config = self._config(credential_bindings={})
        client = AgentClient(config)
        task = self._task({"workflow_code": "example_workflow", "record_id": "R-2"})
        outcome = execute_task(config, client, task)
        self.assertTrue(outcome.success, outcome.error_message)
        self.assertEqual(self._acquire_requests(), [])
        probe = self._read_probe()
        for name in _CRED_ENV_NAMES:
            self.assertEqual(probe["env"][name], self.initial_cred_env[name])

    def test_binding_for_other_workflow_does_not_acquire(self) -> None:
        config = self._config(credential_bindings={
            "other_workflow": {"example_credential_a": "DGP_CRED_EXAMPLE_A"}
        })
        client = AgentClient(config)
        outcome = execute_task(
            config, client, self._task({"workflow_code": "example_workflow", "record_id": "R-3"})
        )
        self.assertTrue(outcome.success, outcome.error_message)
        self.assertEqual(self._acquire_requests(), [])

    def test_binding_without_external_argv_uses_local_handler_and_does_not_acquire(self) -> None:
        """凭证注入只对配置了外部 argv 的 workflow 生效；本地 handler 不获取、不注入。"""
        config = self._config(
            external_workflows={},
            credential_bindings={"local_only": {"example_credential_a": "DGP_CRED_EXAMPLE_A"}},
        )
        client = AgentClient(config)
        outcome = execute_task(
            config, client, self._task({"workflow_code": "local_only", "record_id": "R-4"})
        )
        self.assertTrue(outcome.success, outcome.error_message)
        self.assertEqual(outcome.source_data["echo"]["record_id"], "R-4")
        self.assertEqual(self._acquire_requests(), [])

    def test_run_id_must_be_positive_and_is_read_from_config_at_runtime(self) -> None:
        config = self._config(run_id=0)
        client = AgentClient(config)
        task = self._task({"workflow_code": "example_workflow", "record_id": "R-5"})
        with captured_agent_logs() as logs:
            outcome = execute_task(config, client, task)
        self.assertFalse(outcome.success)
        self.assertIn("run_id", outcome.error_message)
        self.assertIn("AGENT_RUN_ID_INVALID", outcome.error_message)
        self.assertEqual(self._acquire_requests(), [])
        self.assertFalse(self.probe_out.exists(), "run_id=0 时不应启动外部命令")
        _no_sentinel(outcome.__dict__, [SECRET_A, SECRET_B])
        _no_sentinel(logs, [SECRET_A, SECRET_B])

        # 直接执行路径可能在构造后/分发后才设置 run_id：必须运行时读取并成功获取。
        config.run_id = 9
        outcome = execute_task(config, client, task)
        self.assertTrue(outcome.success, outcome.error_message)
        acquires = self._acquire_requests()
        self.assertEqual(len(acquires), 1)
        self.assertEqual(acquires[0]["payload"]["run_id"], 9)
        self.assertEqual(self._read_probe()["env"]["DGP_CRED_EXAMPLE_A"], SECRET_A)

    def test_cache_fetches_once_per_run_and_refetches_for_new_run_or_mapping(self) -> None:
        config = self._config()
        client = AgentClient(config)

        def run(task_id: int) -> TaskOutcome:
            return execute_task(
                config, client,
                self._task({"workflow_code": "example_workflow", "record_id": f"R-{task_id}"}, task_id=task_id),
            )

        self.assertTrue(run(11).success)
        self.assertEqual(len(self._acquire_requests()), 1)
        self.assertEqual(self._read_probe()["env"]["DGP_CRED_EXAMPLE_A"], SECRET_A)

        # 同一 run + workflow + 映射：第二次任务直接用缓存，不再获取。
        self.assertTrue(run(12).success)
        self.assertEqual(len(self._acquire_requests()), 1)

        # 后端凭证轮换后，同一 run 仍使用本 run 已获取的缓存版本（不重复获取）。
        self.backend.credentials["example_credential_a"]["value"] = SECRET_C
        self.assertTrue(run(13).success)
        self.assertEqual(len(self._acquire_requests()), 1)
        self.assertEqual(self._read_probe()["env"]["DGP_CRED_EXAMPLE_A"], SECRET_A)

        # 新 run：重新获取，拿到轮换后的新版本。
        config.run_id = 8
        self.assertTrue(run(14).success)
        acquires = self._acquire_requests()
        self.assertEqual(len(acquires), 2)
        self.assertEqual(acquires[-1]["payload"]["run_id"], 8)
        self.assertEqual(self._read_probe()["env"]["DGP_CRED_EXAMPLE_A"], SECRET_C)

        # 映射变化（同一 run 下改了环境变量名）：属于新的缓存分区，重新获取。
        config.credential_bindings = {
            "example_workflow": {"example_credential_a": "DGP_CRED_EXAMPLE_C"}
        }
        self.assertTrue(run(15).success)
        acquires = self._acquire_requests()
        self.assertEqual(len(acquires), 3)
        self.assertEqual(acquires[-1]["payload"]["names"], ["example_credential_a"])
        self.assertEqual(acquires[-1]["payload"]["run_id"], 8)
        self.assertEqual(self._read_probe()["env"]["DGP_CRED_EXAMPLE_C"], SECRET_C)

    def test_no_binding_does_not_change_existing_behavior(self) -> None:
        """无绑定时不发起任何凭证请求，原有外部执行路径与日志保持不变。"""
        config = self._config(credential_bindings={})
        client = AgentClient(config)
        task = self._task({"workflow_code": "example_workflow", "record_id": "R-6"})
        outcome = execute_task(config, client, task)
        self.assertTrue(outcome.success, outcome.error_message)
        self.assertNotIn(ACQUIRE_PATH, self.backend.paths())
        self.assertEqual(outcome.source_record_id, "R-6")

    def test_backend_failures_are_controlled_and_safe(self) -> None:
        cases = [
            (503, {"code": "COMMON_UNAVAILABLE", "message": BACKEND_MSG_SENTINEL}),
            (403, {"code": "AUTH_FORBIDDEN", "message": BACKEND_MSG_SENTINEL}),
            (404, {"code": "COMMON_NOT_FOUND", "message": BACKEND_MSG_SENTINEL}),
            (409, {"code": "RUN_ALREADY_TERMINATED", "message": BACKEND_MSG_SENTINEL}),
        ]
        for status, error in cases:
            with self.subTest(status=status, code=error["code"]):
                clear_credential_cache()
                self._reset_probe()
                self.backend.credential_acquire_status = status
                self.backend.credential_acquire_error = error
                config = self._config()
                client = AgentClient(config)
                task = self._task({"workflow_code": "example_workflow", "record_id": "R-7"})
                with captured_agent_logs() as logs:
                    outcome = execute_task(config, client, task)
                self.assertFalse(outcome.success)
                # 受控信息：凭证名 + 错误码；不含值、不含后端原始 message。
                self.assertIn(error["code"], outcome.error_message)
                self.assertIn("example_credential_a", outcome.error_message)
                self.assertNotIn(BACKEND_MSG_SENTINEL, outcome.error_message)
                self.assertFalse(self.probe_out.exists(), "凭证获取失败时不应启动外部命令")
                sentinels = [SECRET_A, SECRET_B, BACKEND_MSG_SENTINEL]
                _no_sentinel(outcome.__dict__, sentinels)
                _no_sentinel(logs, sentinels)

    def test_failure_is_cached_once_per_partition(self) -> None:
        self.backend.credential_acquire_status = 503
        self.backend.credential_acquire_error = {"code": "COMMON_UNAVAILABLE", "message": "未启用"}
        config = self._config()
        client = AgentClient(config)
        first = execute_task(
            config, client, self._task({"workflow_code": "example_workflow", "record_id": "R-8"}, task_id=21)
        )
        second = execute_task(
            config, client, self._task({"workflow_code": "example_workflow", "record_id": "R-8"}, task_id=22)
        )
        self.assertFalse(first.success)
        self.assertFalse(second.success)
        self.assertEqual(first.error_message, second.error_message)
        self.assertEqual(len(self._acquire_requests()), 1)

    def test_incomplete_response_fails_controlled_and_cached(self) -> None:
        self.backend.credential_acquire_override = {
            "credentials": [{"name": "example_credential_a", "value": SECRET_A}]
        }
        config = self._config()
        client = AgentClient(config)
        task = self._task({"workflow_code": "example_workflow", "record_id": "R-9"})
        with captured_agent_logs() as logs:
            first = execute_task(config, client, task)
            second = execute_task(config, client, task)
        for outcome in (first, second):
            self.assertFalse(outcome.success)
            self.assertIn("AGENT_CREDENTIAL_RESPONSE_INCOMPLETE", outcome.error_message)
            self.assertIn("example_credential_b", outcome.error_message)
        self.assertFalse(self.probe_out.exists())
        self.assertEqual(len(self._acquire_requests()), 1)
        _no_sentinel(first.__dict__, [SECRET_A, SECRET_B])
        _no_sentinel(logs, [SECRET_A, SECRET_B])

    def test_unexpected_client_error_is_controlled_and_safe(self) -> None:
        class BoomClient:
            def acquire_credentials(self, *_args: Any, **_kwargs: Any) -> dict[str, str]:
                raise RuntimeError(f"boom {SECRET_A}")

        config = self._config()
        with captured_agent_logs() as logs:
            outcome = execute_task(
                config,
                BoomClient(),  # type: ignore[arg-type]
                self._task({"workflow_code": "example_workflow", "record_id": "R-10"}),
            )
        self.assertFalse(outcome.success)
        self.assertIn("AGENT_CREDENTIAL_ACQUIRE_FAILED", outcome.error_message)
        self.assertFalse(self.probe_out.exists())
        _no_sentinel(outcome.__dict__, [SECRET_A, SECRET_B])
        _no_sentinel(logs, [SECRET_A, SECRET_B])

    def test_missing_client_fails_controlled(self) -> None:
        config = self._config()
        outcome = execute_task(
            config,
            None,  # type: ignore[arg-type]
            self._task({"workflow_code": "example_workflow", "record_id": "R-11"}),
        )
        self.assertFalse(outcome.success)
        self.assertIn("AGENT_CREDENTIAL_NO_CLIENT", outcome.error_message)
        self.assertFalse(self.probe_out.exists())


# ---------- ⑤ 单进程运行时路径 ----------


class CredentialInjectionRuntimeTest(_CredentialBackendTestCase):
    """`AgentRuntime.run_once`（单进程）路径：注入、上报与失败受控。"""

    def _backend_task(self, task_id: int = 21) -> dict[str, Any]:
        return {
            "id": task_id,
            "attempt_no": 1,
            "lease_token": f"l{task_id}",
            "lease_expires_at": "2026-01-01T00:00:00Z",
            "payload": {
                "workflow_code": "example_workflow",
                "record_id": "R-9",
                "secret_marker": "PAYLOAD_SENTINEL",
            },
            "task_name": "外部工作流采集",
        }

    def test_run_once_injects_and_reports_without_leaking_values(self) -> None:
        config = self._config()
        runtime = AgentRuntime(config)
        self.backend.task = self._backend_task(21)
        with captured_agent_logs() as logs:
            report = runtime.run_once()
        self.assertTrue(report.claimed)
        self.assertEqual(report.outcome, "succeeded")
        self.assertEqual(report.logs_reported, 1)

        probe = self._read_probe()
        self.assertEqual(probe["env"]["DGP_CRED_EXAMPLE_A"], SECRET_A)
        self.assertEqual(probe["env"]["DGP_CRED_EXAMPLE_B"], SECRET_B)

        acquires = self._acquire_requests()
        self.assertEqual(len(acquires), 1)
        self.assertEqual(acquires[0]["payload"]["purpose"], ACQUIRE_PURPOSE)
        self.assertEqual(acquires[0]["payload"]["run_id"], 7)

        submitted = self.backend.last("/agent/v1/capture-results")
        self.assertIsNotNone(submitted)
        assert submitted is not None
        self.assertEqual(submitted["payload"]["outcome"], "succeeded")
        self.assertEqual(submitted["payload"]["source_record_id"], "R-9")
        self.assertEqual(submitted["payload"]["source_system"], "external-source")

        log_request = self.backend.last("/agent/v1/logs")
        self.assertIsNotNone(log_request)
        assert log_request is not None
        entries = log_request["payload"]["entries"]
        self.assertEqual(len(entries), 1)
        self.assertEqual(entries[0]["message"], "external workflow ok")

        sentinels = [SECRET_A, SECRET_B, "PAYLOAD_SENTINEL"]
        _no_sentinel(self._all_request_payloads(), sentinels)
        _no_sentinel(logs, sentinels)

    def test_spool_never_contains_credential_values(self) -> None:
        """后端日志上报失败时落 spool：spool 中同样不得出现凭证值。"""
        config = self._config()
        runtime = AgentRuntime(config)
        self.backend.task = self._backend_task(22)
        self.backend.logs_fail = True
        with captured_agent_logs() as logs:
            report = runtime.run_once()
        self.assertEqual(report.outcome, "succeeded")
        self.assertEqual(report.logs_spooled, 1)
        self.assertEqual(self._read_probe()["env"]["DGP_CRED_EXAMPLE_A"], SECRET_A)

        spool_files = sorted((self.dir / "spool").glob("*.jsonl"))
        self.assertTrue(spool_files, "日志上报失败应落本地 spool")
        spool_text = "\n".join(path.read_text(encoding="utf-8") for path in spool_files)
        sentinels = [SECRET_A, SECRET_B, "PAYLOAD_SENTINEL"]
        _no_sentinel(spool_text, sentinels)
        _no_sentinel(self._all_request_payloads(), sentinels)
        _no_sentinel(logs, sentinels)

    def test_run_once_credential_failure_submits_controlled_failure(self) -> None:
        self.backend.credential_acquire_status = 503
        self.backend.credential_acquire_error = {"code": "COMMON_UNAVAILABLE", "message": BACKEND_MSG_SENTINEL}
        config = self._config()
        runtime = AgentRuntime(config)
        self.backend.task = self._backend_task(23)
        with captured_agent_logs() as logs:
            report = runtime.run_once()
        self.assertEqual(report.outcome, "failed")
        self.assertEqual(report.logs_reported, 0)
        self.assertFalse(self.probe_out.exists())

        submitted = self.backend.last("/agent/v1/capture-results")
        self.assertIsNotNone(submitted)
        assert submitted is not None
        self.assertEqual(submitted["payload"]["outcome"], "failed")
        error_message = submitted["payload"]["error_message"]
        self.assertIn("COMMON_UNAVAILABLE", error_message)
        self.assertIn("example_credential_a", error_message)
        self.assertNotIn(BACKEND_MSG_SENTINEL, error_message)

        sentinels = [SECRET_A, SECRET_B, BACKEND_MSG_SENTINEL]
        _no_sentinel(error_message, sentinels)
        _no_sentinel(self._all_request_payloads(), sentinels)
        _no_sentinel(logs, sentinels)


# ---------- ⑤ 多 worker 子进程路径 ----------


class CredentialInjectionWorkerTest(_CredentialBackendTestCase):
    """多 worker 子进程路径：配置随 AgentConfig 进入 worker，凭证同样只注入外部子进程。"""

    def test_worker_subprocess_injects_credentials(self) -> None:
        config = self._config(
            agent_name="cred-worker-agent",
            run_id=5,
            capture_batch_id=6,
            poll_interval=0.05,
        )
        self.backend.tasks = [{
            "id": 31,
            "attempt_no": 1,
            "lease_token": "l31",
            "lease_expires_at": "2026-01-01T00:00:00Z",
            "payload": {
                "workflow_code": "example_workflow",
                "record_id": "R-31",
                "secret_marker": "PAYLOAD_SENTINEL",
            },
            "task_name": "worker 凭证注入",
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
        assert submitted is not None
        self.assertEqual(submitted["payload"]["outcome"], "succeeded")
        self.assertEqual(submitted["payload"]["source_data"]["record_id"], "R-31")
        self.assertEqual(submitted["payload"]["source_system"], "external-source")

        probe = self._read_probe()
        self.assertEqual(probe["env"]["DGP_CRED_EXAMPLE_A"], SECRET_A)
        self.assertEqual(probe["env"]["DGP_CRED_EXAMPLE_B"], SECRET_B)
        acquires = self._acquire_requests()
        self.assertEqual(len(acquires), 1)
        self.assertEqual(acquires[0]["payload"]["run_id"], 5)
        self.assertEqual(acquires[0]["payload"]["purpose"], ACQUIRE_PURPOSE)
        self.assertEqual(acquires[0]["payload"]["names"], ["example_credential_a", "example_credential_b"])

        batches: list[list[dict[str, Any]]] = []
        while True:
            try:
                batches.append(log_queue.get_nowait())
            except queue.Empty:
                break
        entries = [entry for batch in batches for entry in batch]
        self.assertTrue(any(entry["message"] == "external workflow ok" for entry in entries))

        sentinels = [SECRET_A, SECRET_B, "PAYLOAD_SENTINEL"]
        _no_sentinel(entries, sentinels)
        _no_sentinel(self._all_request_payloads(), sentinels)


if __name__ == "__main__":
    unittest.main()
