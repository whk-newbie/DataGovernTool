#!/usr/bin/env bash
# 生成机器面 mTLS 所需的开发/联调证书（16 §4.1）。
#
# 产物（默认 deploy/certs/agent-mtls，已 gitignore）：
#   ca.crt / ca.key                  测试 CA（生产应由 Vault/cert-manager 签发，绝不入库）
#   server.crt / server.key          后端机器面 TLS 监听的服务端证书（SAN: 127.0.0.1, localhost, backend）
#   agent-<name>.crt / .key          Agent 客户端证书（CN=<name>，双向认证用）
#
# 用法：
#   scripts/gen-agent-mtls-certs.sh [输出目录] [agent 名称...]
#   scripts/gen-agent-mtls-certs.sh deploy/certs/agent-mtls agent-a agent-b
#
# 生成后：
#   1) 后端：configs/config.yaml 的 auth.agent.{ca_cert_path,server_cert_path,server_key_path}
#      与 server.agent_tls_addr（如 ":8443"）；
#      若要让后端内部 CA 按 CSR 签发 Agent 客户端证书（register --mtls，16 §3.1），
#      再把同一套 ca.crt/ca.key 配为 auth.agent.{ca_cert_path,ca_key_path}（私钥只挂载，勿入仓库）。
#   2) Agent：DGP_AGENT_TLS_CERT/KEY/CA（见 agent/README.md「多进程 worker 池」与 mTLS 小节）；
#   3) 登记指纹：把 agent 证书的 SHA-256 指纹写入 agents.cert_fingerprint
#      （`openssl x509 -noout -fingerprint -sha256 -in agent-<name>.crt`，去冒号小写）。
set -euo pipefail

OUT_DIR="${1:-deploy/certs/agent-mtls}"
shift || true
AGENT_NAMES=("$@")
if [ ${#AGENT_NAMES[@]} -eq 0 ]; then
  AGENT_NAMES=(agent-dev)
fi

command -v openssl >/dev/null 2>&1 || { echo "需要 openssl（未安装）" >&2; exit 1; }
mkdir -p "$OUT_DIR"
cd "$OUT_DIR"

DAYS=825  # 客户端证书有效期上限（浏览器/现代 TLS 策略惯例，Agent 侧无此限制但保持同口径）

echo "== 1/3 生成 CA =="
openssl genrsa -out ca.key 4096 2>/dev/null
# 必须带 basicConstraints/keyUsage（RFC 5280）：Go 的 crypto/x509 对此宽容，
# 但 OpenSSL 3.x / Python ssl 在严格校验下会直接拒绝"CA 证书不含 key usage extension"
# （实测：Agent 端报 CERTIFICATE_VERIFY_FAILED，而 Go 客户端却握手成功——极易误判为 Agent 侧问题）。
cat > ca.ext <<'EXT'
basicConstraints = critical, CA:TRUE
keyUsage = critical, keyCertSign, cRLSign
subjectKeyIdentifier = hash
EXT
openssl req -x509 -new -nodes -key ca.key -sha256 -days 3650 -subj "/CN=DGP-Agent-Test-CA/O=DataGovernance" \
  -addext "basicConstraints=critical,CA:TRUE" \
  -addext "keyUsage=critical,keyCertSign,cRLSign" \
  -addext "subjectKeyIdentifier=hash" \
  -out ca.crt

echo "== 2/3 生成服务端证书（SAN: 127.0.0.1/localhost/backend）=="
openssl genrsa -out server.key 2048 2>/dev/null
openssl req -new -key server.key -subj "/CN=dgp-agent-plane/O=DataGovernance" -out server.csr
cat > server.ext <<'EXT'
basicConstraints = CA:FALSE
keyUsage = digitalSignature, keyEncipherment
extendedKeyUsage = serverAuth
subjectKeyIdentifier = hash
# AKI 必填（RFC 5280）：OpenSSL 4.x / Python ssl 严格校验会以
# "Missing Authority Key Identifier" 拒绝缺少 AKI 的服务端证书。
authorityKeyIdentifier = keyid,issuer
subjectAltName = @alt
[alt]
DNS.1 = localhost
DNS.2 = backend
IP.1 = 127.0.0.1
EXT
openssl x509 -req -in server.csr -CA ca.crt -CAkey ca.key -CAcreateserial -out server.crt \
  -days "$DAYS" -sha256 -extfile server.ext

echo "== 3/3 生成 Agent 客户端证书 =="
for name in "${AGENT_NAMES[@]}"; do
  openssl genrsa -out "agent-${name}.key" 2048 2>/dev/null
  openssl req -new -key "agent-${name}.key" -subj "/CN=${name}/O=DataGovernance" -out "agent-${name}.csr"
cat > "agent-${name}.ext" <<EXT
basicConstraints = CA:FALSE
keyUsage = digitalSignature, keyEncipherment
extendedKeyUsage = clientAuth
subjectKeyIdentifier = hash
authorityKeyIdentifier = keyid,issuer
EXT
  openssl x509 -req -in "agent-${name}.csr" -CA ca.crt -CAkey ca.key -CAcreateserial \
    -out "agent-${name}.crt" -days "$DAYS" -sha256 -extfile "agent-${name}.ext"
  fingerprint=$(openssl x509 -noout -fingerprint -sha256 -in "agent-${name}.crt" | cut -d= -f2 | tr -d ':' | tr 'A-Z' 'a-z')
  echo "   agent ${name} 指纹（写入 agents.cert_fingerprint）：${fingerprint}"
done

rm -f ./*.csr ./*.ext
chmod 600 ./*.key
echo "完成：$OUT_DIR"
