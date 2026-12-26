"""Agent mTLS 入网：本机生成私钥 + CSR，提交后端内部 CA 签发客户端证书（16 §3.1/§4.1）。

依赖约定：
  - **只用标准库**；生成私钥/CSR 时调用本机 `openssl` 子进程（仅入网时需要，运行时不依赖）；
  - **私钥只在本机**：生成在 0700 的临时目录，最终保存为证书目录下的 `agent.key`（0600）；
    私钥/证书内容不写日志、不打印到终端、不作为注册请求内容上传（CSR 只含公钥）；
  - 后端只采信 CSR 的公钥，证书 CN 由服务端固定为注册码绑定的 agent_name。

产物（默认 `~/.dgp-agent/certs`，可用 `DGP_AGENT_CERT_DIR` 覆盖）：
  - `agent.key` 客户端私钥（0600）
  - `agent.crt` 客户端证书（0644）
  - `ca.crt`    签发/校验 CA 证书（0644，用于校验后端服务端证书）
"""

from __future__ import annotations

import os
import shlex
import shutil
import subprocess
import tempfile
from pathlib import Path
from typing import Any

from .client import AgentAPIError, AgentClient
from .config import AgentConfig

CERT_FILENAME = "agent.crt"
KEY_FILENAME = "agent.key"
CA_FILENAME = "ca.crt"
CSR_FILENAME = "agent.csr"


class OpenSSLUnavailable(RuntimeError):
    """本机缺少 openssl 或调用失败（mTLS 入网无法生成私钥/CSR）。"""


def openssl_path() -> str:
    """定位本机 openssl；缺失时给出可操作错误（不引入 pip 依赖）。"""
    path = shutil.which("openssl")
    if not path:
        raise OpenSSLUnavailable(
            "未找到 openssl：mTLS 入网需要本机安装 openssl（仅用于生成私钥与 CSR，Agent 运行时不依赖）；"
            "请安装 openssl 后重试，或改用 token 注册（不带 --mtls）"
        )
    return path


def safe_common_name(agent_name: str) -> str:
    """把 agent_name 转成可安全写入 openssl -subj 的 CN（服务端不采信 CSR 的 CN，仅作占位）。"""
    cleaned = "".join(
        char for char in (agent_name or "").strip() if char.isprintable() and char not in "/\\,=+"
    )
    return cleaned or "dgp-agent"


def generate_key_and_csr(agent_name: str, workdir: Path) -> tuple[Path, str]:
    """在 workdir（0700）生成 RSA 2048 私钥与 CSR，返回 (私钥路径, CSR PEM)。"""
    openssl = openssl_path()
    key_path = workdir / KEY_FILENAME
    csr_path = workdir / CSR_FILENAME
    command = [
        openssl,
        "req",
        "-new",
        "-newkey",
        "rsa:2048",
        "-nodes",
        "-keyout",
        str(key_path),
        "-out",
        str(csr_path),
        "-subj",
        f"/CN={safe_common_name(agent_name)}",
    ]
    try:
        completed = subprocess.run(  # noqa: S603（固定参数列表，无 shell 注入面）
            command,
            cwd=str(workdir),
            capture_output=True,
            text=True,
            timeout=120,
            check=False,
        )
    except (OSError, subprocess.TimeoutExpired) as error:
        raise OpenSSLUnavailable(f"调用 openssl 生成私钥/CSR 失败：{error}") from error
    if completed.returncode != 0:
        detail = (completed.stderr or completed.stdout or "").strip().splitlines()
        reason = detail[-1] if detail else f"退出码 {completed.returncode}"
        # openssl 的报错不含私钥内容；只回最后一行原因，避免刷屏/泄漏路径以外的信息。
        raise OpenSSLUnavailable(f"openssl 生成私钥/CSR 失败：{reason}")
    if not key_path.is_file() or not csr_path.is_file():
        raise OpenSSLUnavailable("openssl 未生成预期的私钥/CSR 文件")
    os.chmod(key_path, 0o600)
    csr_pem = csr_path.read_text(encoding="utf-8")
    if "CERTIFICATE REQUEST" not in csr_pem:
        raise OpenSSLUnavailable("openssl 生成的 CSR 不是 PEM 格式")
    return key_path, csr_pem


def _stage(path: Path, content: bytes, mode: int) -> str:
    """把内容写入同目录临时文件并设置权限（尚未替换目标文件）。"""
    fd, temp_name = tempfile.mkstemp(prefix=f".{path.name}.", dir=str(path.parent))
    try:
        os.fchmod(fd, mode)
        with os.fdopen(fd, "wb") as handle:
            handle.write(content)
            handle.flush()
            os.fsync(handle.fileno())
    except BaseException:
        try:
            os.unlink(temp_name)
        except OSError:
            pass
        raise
    return temp_name


def save_certificates(
    cert_dir: Path, key_source: Path, certificate_pem: str, ca_pem: str
) -> dict[str, str]:
    """把私钥/证书/CA 证书原子落盘并设置安全权限。

    目录 0700；私钥 0600；证书与 CA 证书 0644（证书是公开材料）。
    先全部写入同目录临时文件，再依次替换，缩小"新旧材料混用"的窗口。
    """
    cert_dir = Path(cert_dir)
    cert_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
    os.chmod(cert_dir, 0o700)

    cert_path = cert_dir / CERT_FILENAME
    ca_path = cert_dir / CA_FILENAME
    key_path = cert_dir / KEY_FILENAME

    key_bytes = Path(key_source).read_bytes()
    staged: list[tuple[str, Path]] = []
    try:
        staged.append((_stage(key_path, key_bytes, 0o600), key_path))
        staged.append((_stage(cert_path, certificate_pem.encode("utf-8"), 0o644), cert_path))
        staged.append((_stage(ca_path, ca_pem.encode("utf-8"), 0o644), ca_path))
        for temp_name, target in staged:
            os.replace(temp_name, target)
            os.chmod(target, 0o600 if target == key_path else 0o644)
    finally:
        for temp_name, _ in staged:
            if os.path.exists(temp_name):
                try:
                    os.unlink(temp_name)
                except OSError:
                    pass
    return {"cert_file": str(cert_path), "key_file": str(key_path), "ca_file": str(ca_path)}


def register_mtls(config: AgentConfig) -> dict[str, Any]:
    """mTLS 入网完整流程：生成私钥+CSR → 提交注册 → 保存证书材料。

    返回可直接 JSON 化的摘要（**不含私钥/证书正文**，只含路径与元数据）。
    """
    token = (config.enrollment_token or "").strip()
    if not token:
        raise AgentAPIError(
            "AGENT_NO_ENROLLMENT_TOKEN",
            "缺少注册码：请设置 DGP_ENROLLMENT_TOKEN（须为平台签发的 auth_type=mtls 注册码）",
        )
    cert_dir = Path(config.cert_dir)
    cert_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
    os.chmod(cert_dir, 0o700)
    workdir = Path(tempfile.mkdtemp(prefix=".mtls-", dir=str(cert_dir)))
    os.chmod(workdir, 0o700)
    try:
        key_source, csr_pem = generate_key_and_csr(config.agent_name, workdir)
        client = AgentClient(config)
        data = client.register_mtls(csr_pem, token)
        certificate_pem = str(data.get("certificate_pem", ""))
        ca_pem = str(data.get("ca_certificate_pem", ""))
        paths = save_certificates(cert_dir, key_source, certificate_pem, ca_pem)
        return {
            "agent_id": data.get("agent_id"),
            "tenant_id": data.get("tenant_id"),
            "agent_name": data.get("agent_name", config.agent_name),
            "auth_type": "mtls",
            "cert_serial": data.get("cert_serial", ""),
            "cert_fingerprint": data.get("cert_fingerprint", ""),
            "cert_not_after": data.get("cert_not_after", ""),
            **paths,
            "reused": False,
        }
    finally:
        # 临时目录含未落盘的私钥/CSR：无论成功失败都清理。
        shutil.rmtree(workdir, ignore_errors=True)


def mtls_env_exports(result: dict[str, Any]) -> list[str]:
    """生成后续运行所需的 DGP_AGENT_TLS_* 环境变量（打印到终端，便于复制）。"""
    return [
        f"export DGP_AGENT_TLS_CERT={shlex.quote(str(result.get('cert_file', '')))}",
        f"export DGP_AGENT_TLS_KEY={shlex.quote(str(result.get('key_file', '')))}",
        f"export DGP_AGENT_TLS_CA={shlex.quote(str(result.get('ca_file', '')))}",
    ]
