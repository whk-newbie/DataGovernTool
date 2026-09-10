# 前端镜像构建（技术栈与架构拓扑 §3.2、24 §十二）
#
# 构建：docker build -t dgp-frontend:dev ./frontend
# 说明：构建阶段执行类型检查 + Vite 打包，运行阶段仅保留 Nginx 与静态产物。

FROM node:22-alpine AS builder

WORKDIR /src

# 可用内网 npm 源覆盖，便于离线/加速构建。
ARG NPM_REGISTRY=https://registry.npmjs.org/
ENV npm_config_registry=${NPM_REGISTRY} \
    npm_config_audit=false \
    npm_config_fund=false

# 先装依赖以复用缓存；锁文件存在时走 npm ci 保证可复现。
COPY package.json package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci

COPY . .
RUN npm run build


FROM nginx:alpine AS runtime

# 站点配置：SPA 兜底 + /api 反代 + SSE/WS 升级 + 屏蔽 /agent/v1（16 §五）。
RUN rm -f /etc/nginx/conf.d/default.conf
COPY nginx/default.conf /etc/nginx/conf.d/default.conf

COPY --from=builder /src/dist /usr/share/nginx/html

EXPOSE 80

# 仅探测 Nginx 自身，避免后端抖动导致前端容器被判定不健康。
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1/nginx-health || exit 1

CMD ["nginx", "-g", "daemon off;"]
