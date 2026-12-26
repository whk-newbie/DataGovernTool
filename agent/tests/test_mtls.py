"""Agent mTLS 入网单测（离线；真实 openssl 子进程 + 假后端）。

覆盖：
  - 私钥/CSR 生成与安全落盘（目录 0700、私钥 0600、证书 0644）；
  - 注册响应分支（token 注册码 ↔ mTLS 注册码、缺证书、缺注册码）；
  - CLI `register --mtls` 打印 DGP_AGENT_TLS_* 且不泄漏私钥/证书正文；
  - 本机无 openssl 时给出清晰错误且不落盘任何凭证。
"""

from __future__ import annotations

import contextlib
import io
import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from dgp_agent.__main__ import cmd_doctor, main  # noqa: E402
from dgp_agent.client import AgentAPIError, AgentClient  # noqa: E402
from dgp_agent.config import AgentConfig  # noqa: E402
from dgp_agent.mtls import (  # noqa: E402
    OpenSSLUnavailable,
    openssl_path,
    register_mtls,
    safe_common_name,
)
from tests.fake_backend import FakeBackend  # noqa: E402

HAS_OPENSSL = shutil.which("openssl") is not None


class MTLSEnrollmentTest(unittest.TestCase):
    """mTLS 入网主链路（需要本机 openssl 的用例自动跳过）。"""

    def setUp(self) -> None:
        self.backend = FakeBackend()
        self.base = self.backend.start()
        self.addCleanup(self.backend.stop)
        self.backend.register_auth_type = "mtls"
        self.tempdir = tempfile.TemporaryDirectory()
        self.addCleanup(self.tempdir.cleanup)
        self.cert_dir = Path(self.tempdir.name) / "certs"
        self.config = AgentConfig(
            backend_url=self.base,
            agent_name="mtls-agent-01",
            enrollment_token="enroll_mtls_abc",
            cert_dir=self.cert_dir,
        )

    @unittest.skipUnless(HAS_OPENSSL, "本机未安装 openssl")
    def test_register_mtls_saves_materials_with_secure_permissions(self) -> None:
        result = register_mtls(self.config)

        self.assertEqual(result["auth_type"], "mtls")
        self.assertEqual(result["agent_name"], "mtls-agent-01")
        self.assertEqual(result["cert_serial"], "ABCDEF0123456789")
        self.assertEqual(result["cert_fingerprint"], "a" * 64)
        self.assertEqual(result["cert_not_after"], "2027-12-26T00:00:00Z")
        self.assertFalse(result["reused"])

        key_path = Path(result["key_file"])
        cert_path = Path(result["cert_file"])
        ca_path = Path(result["ca_file"])
        self.assertEqual(key_path, self.cert_dir / "agent.key")
        self.assertEqual(cert_path, self.cert_dir / "agent.crt")
        self.assertEqual(ca_path, self.cert_dir / "ca.crt")
        for path in (key_path, cert_path, ca_path):
            self.assertTrue(path.is_file(), f"缺少落盘文件 {path}")

        # 证书/CA 内容与后端响应一致；私钥是本机生成的真实 PEM 私钥。
        self.assertEqual(cert_path.read_text(encoding="utf-8"), self.backend.mtls_certificate_pem)
        self.assertEqual(ca_path.read_text(encoding="utf-8"), self.backend.mtls_ca_pem)
        key_text = key_path.read_text(encoding="utf-8")
        self.assertIn("PRIVATE KEY-----", key_text)

        # 权限：目录 0700、私钥 0600、证书/CA 0644。
        self.assertEqual(stat.S_IMODE(self.cert_dir.stat().st_mode), 0o700)
        self.assertEqual(stat.S_IMODE(key_path.stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(cert_path.stat().st_mode), 0o644)
        self.assertEqual(stat.S_IMODE(ca_path.stat().st_mode), 0o644)

        # 临时工作目录已清理（目录里只剩三件产物）。
        self.assertEqual(
            sorted(item.name for item in self.cert_dir.iterdir()),
            ["agent.crt", "agent.key", "ca.crt"],
        )

        # 请求内容：携带 CSR，无 Authorization，绝不含私钥正文。
        sent = self.backend.last("/agent/v1/register")
        self.assertIsNotNone(sent)
        assert sent is not None
        self.assertEqual(sent["auth"], "")
        payload = sent["payload"]
        self.assertEqual(payload["enrollment_token"], "enroll_mtls_abc")
        self.assertEqual(payload["agent_name"], "mtls-agent-01")
        self.assertIn("CERTIFICATE REQUEST", payload["csr_pem"])
        self.assertNotIn("PRIVATE KEY", json.dumps(payload))
        self.assertNotIn(key_text.strip(), json.dumps(payload))

        # CSR 由 openssl 生成且可自校验（临时写到证书目录外，仅供本断言使用）。
        csr_path = Path(self.tempdir.name) / "request.csr"
        csr_path.write_text(payload["csr_pem"], encoding="utf-8")
        verify = subprocess.run(  # noqa: S603（固定参数）
            [openssl_path(), "req", "-noout", "-verify", "-in", str(csr_path)],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(verify.returncode, 0, verify.stderr)
        subject = subprocess.run(  # noqa: S603（固定参数）
            [openssl_path(), "req", "-noout", "-subject", "-in", str(csr_path)],
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertIn("CN=mtls-agent-01", subject.stdout)

        # 摘要里不出现私钥/证书正文。
        dumped = json.dumps(result, ensure_ascii=False)
        self.assertNotIn("PRIVATE KEY", dumped)
        self.assertNotIn("BEGIN CERTIFICATE", dumped)

    @unittest.skipUnless(HAS_OPENSSL, "本机未安装 openssl")
    def test_cli_register_mtls_prints_env_without_secrets(self) -> None:
        env = {
            "DGP_BACKEND_URL": self.base,
            "DGP_AGENT_NAME": "cli-mtls-agent",
            "DGP_ENROLLMENT_TOKEN": "enroll_cli_mtls",
            "DGP_AGENT_CERT_DIR": str(self.cert_dir),
        }
        stdout, stderr = io.StringIO(), io.StringIO()
        with mock.patch.dict(os.environ, env, clear=False):
            with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                code = main(["register", "--mtls"])
        self.assertEqual(code, 0, stderr.getvalue())

        summary = json.loads(stdout.getvalue())
        self.assertEqual(summary["auth_type"], "mtls")
        self.assertEqual(summary["agent_name"], "cli-mtls-agent")
        key_path = Path(summary["key_file"])
        self.assertTrue(key_path.is_file())
        key_text = key_path.read_text(encoding="utf-8")

        combined = stdout.getvalue() + stderr.getvalue()
        self.assertIn("DGP_AGENT_TLS_CERT=", stderr.getvalue())
        self.assertIn("DGP_AGENT_TLS_KEY=", stderr.getvalue())
        self.assertIn("DGP_AGENT_TLS_CA=", stderr.getvalue())
        self.assertIn(str(self.cert_dir / "agent.crt"), stderr.getvalue())
        # 私钥/证书正文绝不打印。
        self.assertNotIn("PRIVATE KEY", combined)
        self.assertNotIn("BEGIN CERTIFICATE", combined)
        self.assertNotIn(key_text.strip(), combined)

        # 后续运行可直接用打印出的环境变量指向证书材料。
        self.assertEqual(Path(summary["cert_file"]).read_text(encoding="utf-8"), self.backend.mtls_certificate_pem)

    def test_missing_openssl_reports_clear_error_and_writes_nothing(self) -> None:
        with mock.patch("dgp_agent.mtls.shutil.which", return_value=None):
            with self.assertRaises(OpenSSLUnavailable) as context:
                register_mtls(self.config)
        self.assertIn("openssl", str(context.exception))
        self.assertNotIn("PRIVATE KEY", str(context.exception))
        # 失败时不得留下任何私钥/证书（临时目录已清理）。
        if self.cert_dir.exists():
            self.assertEqual(list(self.cert_dir.iterdir()), [])

    def test_cli_missing_openssl_returns_2_without_traceback(self) -> None:
        env = {
            "DGP_BACKEND_URL": self.base,
            "DGP_AGENT_NAME": "no-openssl-agent",
            "DGP_ENROLLMENT_TOKEN": "enroll_cli_mtls",
            "DGP_AGENT_CERT_DIR": str(self.cert_dir),
        }
        stdout, stderr = io.StringIO(), io.StringIO()
        with mock.patch("dgp_agent.mtls.shutil.which", return_value=None), mock.patch.dict(
            os.environ, env, clear=False
        ):
            with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                code = main(["register", "--mtls"])
        self.assertEqual(code, 2)
        self.assertIn("openssl", stderr.getvalue())
        self.assertNotIn("Traceback", stderr.getvalue())
        self.assertEqual(stdout.getvalue(), "")

    @unittest.skipUnless(HAS_OPENSSL, "本机未安装 openssl")
    def test_response_without_certificate_material_fails_and_saves_nothing(self) -> None:
        self.backend.mtls_missing_cert = True
        with self.assertRaises(AgentAPIError) as context:
            register_mtls(self.config)
        self.assertEqual(context.exception.code, "AGENT_REGISTER_NO_CERT")
        self.assertEqual(list(self.cert_dir.iterdir()), [])

    def test_requires_enrollment_token_without_touching_openssl(self) -> None:
        config = AgentConfig(backend_url=self.base, agent_name="agent-x", enrollment_token="", cert_dir=self.cert_dir)
        with mock.patch("dgp_agent.mtls.shutil.which") as which:
            with self.assertRaises(AgentAPIError) as context:
                register_mtls(config)
        self.assertEqual(context.exception.code, "AGENT_NO_ENROLLMENT_TOKEN")
        which.assert_not_called()

    @unittest.skipUnless(HAS_OPENSSL, "本机未安装 openssl")
    def test_re_register_overwrites_materials(self) -> None:
        first = register_mtls(self.config)
        first_key = Path(first["key_file"]).read_text(encoding="utf-8")
        # 后端下一轮返回不同的证书/CA（模拟续期/重签）。
        self.backend.mtls_certificate_pem = (
            "-----BEGIN CERTIFICATE-----\nMIIBsecondClientCertificate\n-----END CERTIFICATE-----\n"
        )
        self.backend.mtls_ca_pem = "-----BEGIN CERTIFICATE-----\nMIIBsecondCA\n-----END CERTIFICATE-----\n"
        second = register_mtls(self.config)
        self.assertNotEqual(Path(second["key_file"]).read_text(encoding="utf-8"), first_key)
        self.assertEqual(Path(second["cert_file"]).read_text(encoding="utf-8"), self.backend.mtls_certificate_pem)
        self.assertEqual(Path(second["ca_file"]).read_text(encoding="utf-8"), self.backend.mtls_ca_pem)
        self.assertEqual(
            sorted(item.name for item in self.cert_dir.iterdir()),
            ["agent.crt", "agent.key", "ca.crt"],
        )


class MTLSResponseBranchTest(unittest.TestCase):
    """注册响应分支：token 注册码 / mTLS 注册码不能混用，错误要可操作。"""

    def setUp(self) -> None:
        self.backend = FakeBackend()
        self.base = self.backend.start()
        self.addCleanup(self.backend.stop)

    def test_token_register_on_mtls_enrollment_guides_to_mtls(self) -> None:
        self.backend.register_auth_type = "mtls"
        client = AgentClient(
            AgentConfig(backend_url=self.base, agent_name="agent-mtls", enrollment_token="enroll_x")
        )
        with self.assertRaises(AgentAPIError) as context:
            client.register()
        self.assertEqual(context.exception.code, "AGENT_REGISTER_MTLS_REQUIRED")
        self.assertIn("--mtls", context.exception.message)
        self.assertEqual(client.api_key, "")

    def test_mtls_register_on_token_enrollment_is_rejected_by_backend(self) -> None:
        self.backend.register_auth_type = "token"
        client = AgentClient(
            AgentConfig(backend_url=self.base, agent_name="agent-token", enrollment_token="enroll_x")
        )
        with self.assertRaises(AgentAPIError) as context:
            client.register_mtls("-----BEGIN CERTIFICATE REQUEST-----\nAAAA\n-----END CERTIFICATE REQUEST-----\n")
        self.assertEqual(context.exception.code, "COMMON_INVALID_ARGUMENT")

    def test_register_mtls_requires_csr_and_token(self) -> None:
        client = AgentClient(
            AgentConfig(backend_url=self.base, agent_name="agent-x", enrollment_token="enroll_x")
        )
        with self.assertRaises(AgentAPIError) as context:
            client.register_mtls("")
        self.assertEqual(context.exception.code, "AGENT_NO_CSR")
        no_token = AgentClient(AgentConfig(backend_url=self.base, agent_name="agent-x", enrollment_token=""))
        with self.assertRaises(AgentAPIError) as context:
            no_token.register_mtls("csr")
        self.assertEqual(context.exception.code, "AGENT_NO_ENROLLMENT_TOKEN")

    def test_tenant_id_only_sent_when_configured(self) -> None:
        client = AgentClient(
            AgentConfig(backend_url=self.base, agent_name="agent-x", enrollment_token="enroll_x")
        )
        client.register()
        sent = self.backend.last("/agent/v1/register")
        assert sent is not None
        self.assertNotIn("tenant_id", sent["payload"])

        self.backend.register_auth_type = "mtls"
        client = AgentClient(
            AgentConfig(
                backend_url=self.base,
                agent_name="agent-mtls",
                enrollment_token="enroll_y",
                tenant_id=7,
            )
        )
        with self.assertRaises(AgentAPIError):
            # fake 的 token 响应不带 api_key；这里只断言请求体带上了 tenant_id。
            client.register()
        sent = self.backend.last("/agent/v1/register")
        assert sent is not None
        self.assertEqual(sent["payload"]["tenant_id"], 7)


class MTLSAuxiliaryTest(unittest.TestCase):
    """辅助逻辑：CN 清洗、doctor 展示 mTLS 路径、参数校验。"""

    def test_safe_common_name_strips_subject_special_chars(self) -> None:
        self.assertEqual(safe_common_name("agent/01"), "agent01")
        self.assertEqual(safe_common_name("a,b=c+d\\e"), "abcde")
        self.assertEqual(safe_common_name("   "), "dgp-agent")
        self.assertEqual(safe_common_name("采集-agent"), "采集-agent")

    def test_mtls_flag_only_valid_for_register(self) -> None:
        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr):
            with self.assertRaises(SystemExit) as context:
                main(["run", "--mtls"])
        self.assertEqual(context.exception.code, 2)
        self.assertIn("--mtls 仅用于 register 子命令", stderr.getvalue())

    def test_doctor_reports_mtls_paths_without_reading_materials(self) -> None:
        tempdir = tempfile.TemporaryDirectory()
        self.addCleanup(tempdir.cleanup)
        cert_dir = Path(tempdir.name) / "certs"
        cert_dir.mkdir()
        (cert_dir / "agent.key").write_text("SECRET-PRIVATE-KEY-CONTENT", encoding="utf-8")
        config = AgentConfig(
            backend_url="http://127.0.0.1:1",
            agent_name="doctor-agent",
            cert_dir=cert_dir,
            tls_cert_file=str(cert_dir / "agent.crt"),
            tls_key_file=str(cert_dir / "agent.key"),
            tls_ca_file=str(cert_dir / "ca.crt"),
        )
        stdout = io.StringIO()
        with contextlib.redirect_stdout(stdout):
            self.assertEqual(cmd_doctor(config), 0)
        info = json.loads(stdout.getvalue())
        self.assertEqual(info["mtls"]["cert_file"], str(cert_dir / "agent.crt"))
        self.assertEqual(info["mtls"]["key_file"], str(cert_dir / "agent.key"))
        self.assertEqual(info["mtls"]["cert_dir"], str(cert_dir))
        self.assertIn("openssl_available", info["mtls"])
        # doctor 只打印路径，不读取/输出私钥内容。
        self.assertNotIn("SECRET-PRIVATE-KEY-CONTENT", stdout.getvalue())

    def test_opener_verifies_https_with_ca_only_for_bootstrap(self) -> None:
        """mTLS 入网引导阶段只有 CA、还没有客户端证书：仍应启用 HTTPS 校验证书。"""
        tempdir = tempfile.TemporaryDirectory()
        self.addCleanup(tempdir.cleanup)
        ca_path = Path(tempdir.name) / "ca.crt"
        ca_path.write_text("-----BEGIN CERTIFICATE-----\nfake\n-----END CERTIFICATE-----\n", encoding="utf-8")
        config = AgentConfig(backend_url="https://backend:8443", tls_ca_file=str(ca_path))
        client = AgentClient(config)
        fake_context = mock.MagicMock()
        with mock.patch("dgp_agent.client.ssl.create_default_context", return_value=fake_context):
            opener = client._opener()
        self.assertIsNotNone(opener)
        fake_context.load_verify_locations.assert_called_once_with(cafile=str(ca_path))
        fake_context.load_cert_chain.assert_not_called()

    def test_opener_uses_default_for_plain_http(self) -> None:
        client = AgentClient(AgentConfig(backend_url="http://127.0.0.1:1"))
        with mock.patch("dgp_agent.client.ssl.create_default_context") as create_context:
            opener = client._opener()
        self.assertIsNotNone(opener)
        create_context.assert_not_called()


if __name__ == "__main__":
    unittest.main()
