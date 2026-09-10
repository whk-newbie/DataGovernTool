# 后端镜像构建（24-backend-engineering-ops.md §十一 容器化）
#
# 构建：docker build -t dgp-backend:dev ./backend
# 说明：
#   1. 运行阶段使用 scratch，镜像只含静态二进制与证书，无 shell/包管理器，攻击面最小；
#   2. 因 scratch 无 shell，容器健康检查复用 server 二进制的 -health-check 参数；
#   3. 构建期依赖走 GOPROXY 参数，离线环境可传入内网代理或挂载模块缓存。

FROM golang:1.24 AS builder

ARG GOPROXY=https://goproxy.cn,direct
# 校验数据库使用镜像地址，GOTOOLCHAIN=auto 时可正常拉取 go1.25 工具链。
ARG GOSUMDB=sum.golang.org https://goproxy.cn/sumdb/sum.golang.org
ARG GOTOOLCHAIN=auto
ARG VERSION=dev
# TARGETOS/TARGETARCH 由 BuildKit 自动注入，缺省时回落到构建机平台。
ARG TARGETOS=linux
ARG TARGETARCH=

ENV CGO_ENABLED=0 \
    GOOS=${TARGETOS} \
    GOARCH=${TARGETARCH} \
    GOFLAGS=-mod=mod \
    GOPROXY=${GOPROXY} \
    GOSUMDB=${GOSUMDB} \
    GOTOOLCHAIN=${GOTOOLCHAIN}

WORKDIR /src

# 先复制依赖清单，命中缓存时无需重复下载模块。
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .

# 静态编译 server 与 migrate，并注入版本号。
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/bin/server ./cmd/server && \
    go build -trimpath -ldflags "-s -w" -o /out/bin/migrate ./cmd/migrate

# 运行期需要的目录与配置：统一在构建阶段整理好属主与权限。
# 说明：仓库内文件权限可能为 0600，直接 COPY 会导致非 root 用户读不到配置。
RUN mkdir -p /out/data/logs /out/data/spool /out/configs && \
    cp configs/config.yaml /out/configs/config.yaml && \
    chmod 0644 /out/configs/config.yaml && \
    chown -R 65532:65532 /out/data /out/configs


FROM scratch AS runtime

# 证书与时钟数据取自构建镜像（Debian 系已内置）。
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /usr/share/zoneinfo /usr/share/zoneinfo

COPY --from=builder /out/bin/server /app/bin/server
COPY --from=builder /out/bin/migrate /app/bin/migrate
COPY --from=builder /out/data /app/data
COPY --from=builder /out/configs /app/configs
# 迁移文件已 go:embed 进 migrate 二进制（migrations/embed.go），无需随镜像分发目录。

WORKDIR /app
# 非 root 运行（65532 对应 distroless 的 nonroot 约定）。
USER 65532:65532

# 容器内默认指向 compose 服务名，可用 DGP_* 覆盖（见 internal/config/env.go）。
ENV TZ=Asia/Shanghai \
    DGP_SERVER_HOST=0.0.0.0 \
    DGP_SERVER_PORT=8080 \
    DGP_SERVER_MODE=release \
    DGP_LOGGER_FORMAT=json

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/app/bin/server", "-health-check", "http://127.0.0.1:8080/healthz"]

ENTRYPOINT ["/app/bin/server"]
CMD ["-config", "/app/configs/config.yaml"]
