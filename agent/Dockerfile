# Agent 运行镜像（24 §12.1：按域 Agent 池；16 机器面安全）
#
# 设计要点：
#   - **只用标准库**：Agent 无第三方依赖，故无需 pip install，镜像可离线构建（24 §四）；
#   - 非 root 运行（uid 65532，与 K8s securityContext runAsUser 一致），HOME 指向可写目录
#     （spool 默认落在 $HOME/.dgp-agent/spool，11 §十二 本地兜底）；
#   - 不暴露端口：Agent 只**出站**调用 /agent/v1/*（16 §五），探针用命令式 doctor；
#   - 证书目录 /etc/dgp/certs 由 K8s Secret/cert-manager 挂载（mTLS 客户端证书），
#     镜像内不含任何凭证（16 §4.1：磁盘不落明文凭证）。
#
# 构建：docker build -f agent/Dockerfile -t dgp-agent:dev agent/
# 运行：docker run --rm -e DGP_BACKEND_URL=https://backend:8443 -e DGP_AGENT_NAME=resident-archive \
#         -v /path/certs:/etc/dgp/certs:ro dgp-agent:dev
# 基础镜像：默认官方 slim（联网环境）。
# 离线/内网环境可通过 `--build-arg AGENT_BASE_IMAGE=<本地可用镜像>` 指定已缓存且带 python3 的基础镜像，
# 例如内网 Harbor 里的 python:3.12-slim 镜像；构建命令见 `make agent-image`。
ARG AGENT_BASE_IMAGE=python:3.13-slim
FROM ${AGENT_BASE_IMAGE}

# 时区与 locale 保持与后端一致（日志时间戳可对齐，11 §四）。
ENV PYTHONUNBUFFERED=1 \
    PYTHONDONTWRITEBYTECODE=1 \
    TZ=Asia/Shanghai \
    HOME=/home/dgp

WORKDIR /app

# 仅拷贝运行时需要的包与脚本；tests/ 与 scripts/ 不进镜像。
COPY dgp_agent/ /app/dgp_agent/

# 非 root 用户（uid/gid 与 K8s securityContext 对齐；65532 常见于 distroless 约定）。
RUN groupadd --gid 65532 dgp \
    && useradd --uid 65532 --gid 65532 --create-home --home-dir /home/dgp --shell /usr/sbin/nologin dgp \
    && mkdir -p /etc/dgp/certs /home/dgp/.dgp-agent/spool \
    && chown -R 65532:65532 /home/dgp /app \
    && chmod 700 /etc/dgp/certs

USER 65532:65532

# 健康检查：doctor 校验配置/凭证/mTLS 证书/spool 可写（无 HTTP 端口，见 24 号探针取舍）。
HEALTHCHECK --interval=60s --timeout=20s --start-period=15s --retries=3 \
    CMD ["python3", "-m", "dgp_agent", "doctor"]

ENTRYPOINT ["python3", "-m", "dgp_agent"]
CMD ["run"]
