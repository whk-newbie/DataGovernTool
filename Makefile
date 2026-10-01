# RPA 数据治理平台 —— 仓库根 Makefile
# 规范见 30-development-plan.md；后端优先，命令默认作用于 backend/
SHELL := /usr/bin/env bash

BACKEND_DIR := backend
MIGRATIONS_DIR := $(BACKEND_DIR)/migrations

# 工作区内 Go 缓存（沙箱/离线友好；可被外部环境变量覆盖）
GO            ?= go
GOMODCACHE    ?= $(CURDIR)/.cache/gomod
GOCACHE       ?= $(CURDIR)/.cache/gobuild
export GOMODCACHE GOCACHE

.DEFAULT_GOAL := help

.PHONY: help
help: ## 显示可用命令
	@grep -E '^[a-zA-Z0-9_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'

# ---------- 依赖环境 ----------
.PHONY: dev-up
dev-up: ## 启动开发依赖（PG15/Redis/Mongo 核心三件套）
	docker compose -f deploy/docker-compose.dev.yml up -d
	@echo "依赖已启动；健康检查：docker compose -f deploy/docker-compose.dev.yml ps"

.PHONY: dev-up-full
dev-up-full: ## 启动全部开发依赖（含 RabbitMQ/MinIO/Vault，需可拉取镜像）
	docker compose -f deploy/docker-compose.dev.yml --profile full up -d
	@echo "完整依赖已启动（MQ/MinIO/Vault 见 15672/9001/8200 端口）"

.PHONY: dev-down
dev-down: ## 停止开发依赖（保留数据卷）
	docker compose -f deploy/docker-compose.dev.yml --profile full down

.PHONY: dev-reset
dev-reset: ## 停止依赖并清空数据卷（危险：仅本地）
	docker compose -f deploy/docker-compose.dev.yml down -v

# ---------- 构建与运行 ----------
.PHONY: build
build: ## 编译后端二进制到 backend/bin/server
	cd $(BACKEND_DIR) && $(GO) build -trimpath -o bin/server ./cmd/server

# 本地开发用 JWT 密钥（仅 debug 模式兜底；生产由 .env / Vault 注入）
DEV_JWT_SECRET ?= dev-only-jwt-secret-please-override-in-production

.PHONY: run
run: ## 本地运行后端（读取 configs/config.yaml）
	cd $(BACKEND_DIR) && DGP_JWT_SECRET="$${DGP_JWT_SECRET:-$(DEV_JWT_SECRET)}" $(GO) run ./cmd/server -config configs/config.yaml

.PHONY: tidy
tidy: ## 整理 go.mod/go.sum
	cd $(BACKEND_DIR) && $(GO) mod tidy

# ---------- 数据库迁移（forward-only，见 29-table-inventory-migrations.md） ----------
.PHONY: migrate-up
migrate-up: ## 执行全部迁移
	cd $(BACKEND_DIR) && $(GO) run ./cmd/migrate -config configs/config.yaml up

.PHONY: migrate-down
migrate-down: ## 回滚一步（仅本地开发；生产用补偿迁移）
	cd $(BACKEND_DIR) && $(GO) run ./cmd/migrate -config configs/config.yaml down 1

.PHONY: migrate-version
migrate-version: ## 查看当前迁移版本
	cd $(BACKEND_DIR) && $(GO) run ./cmd/migrate -config configs/config.yaml version

# ---------- 质量门禁 ----------
.PHONY: fmt
fmt: ## 格式化 Go 代码
	cd $(BACKEND_DIR) && gofmt -l -w . && goimports -l -w .

.PHONY: lint
lint: ## 静态检查（go vet + golangci-lint；未安装 golangci-lint 时降级为 vet）
	cd $(BACKEND_DIR) && $(GO) vet ./...
	@if command -v golangci-lint >/dev/null 2>&1; then \
		cd $(BACKEND_DIR) && golangci-lint run ./...; \
	else \
		echo "提示: 未安装 golangci-lint，已跳过（安装：make tools）"; \
	fi

.PHONY: tools
tools: ## 安装开发工具（golangci-lint、goimports）
	$(GO) install github.com/golangci/golangci-lint/cmd/golangci-lint@v1.61.0
	$(GO) install golang.org/x/tools/cmd/goimports@latest

.PHONY: test
test: ## 单元测试（含竞态）
	cd $(BACKEND_DIR) && $(GO) test -race -count=1 ./...

.PHONY: test-integration
test-integration: ## 集成测试（需 dev-up 提供依赖）
	cd $(BACKEND_DIR) && $(GO) test -tags=integration -count=1 ./tests/integration/...

.PHONY: check
check: fmt lint test ## 提交前完整检查

# ---------- 容器化交付（24 §十一~§十九；数据库同样容器化） ----------
COMPOSE_PROD := docker compose -f deploy/docker-compose.prod.yml
IMAGE_TAG    ?= dev
# 离线/沙箱环境下 buildx 需要可写的配置目录
DOCKER_CONFIG ?= $(CURDIR)/.cache/docker
export DOCKER_CONFIG

# ---------- 容量与性能基线（24 §五 SLO、§十七 容量规划） ----------
.PHONY: capacity-snapshot
capacity-snapshot: ## 容量基线快照（PG/Redis/Mongo 容量与容器资源，24 §十七）
	scripts/capacity-snapshot.sh

.PHONY: capacity-test
capacity-test: ## 性能基线压测（默认 8 并发 20s，打 CAPACITY_BASE 的读接口）
	python3 scripts/capacity-test.py --base $${CAPACITY_BASE:-http://127.0.0.1:8080} \
		--concurrency $${CAPACITY_CONCURRENCY:-8} --duration $${CAPACITY_DURATION:-20}

# ---------- 监控栈（24 §五/§十六） ----------
.PHONY: monitoring-config
monitoring-config: ## 校验监控配置并用代码/线上指标交叉校验（无需镜像）
	scripts/check-monitoring.sh

.PHONY: docker-up-monitoring
docker-up-monitoring: ## 随容器栈启动 prometheus/alertmanager/grafana（需可拉取镜像）
	$(COMPOSE_PROD) --profile monitoring up -d
	@echo "Prometheus: http://127.0.0.1:$${PROMETHEUS_PORT:-9090}  Alertmanager: http://127.0.0.1:$${ALERTMANAGER_PORT:-9093}  Grafana: http://127.0.0.1:$${GRAFANA_PORT:-3000}"

# ---------- M8：Python Agent 运行时（标准库，无外部依赖） ----------
AGENT_IMAGE ?= dgp-agent:dev
# 离线环境改成已缓存且含 python3 的基础镜像（如内网 Harbor 的 python:3.12-slim）。
AGENT_BASE_IMAGE ?= python:3.13-slim
AGENT_DIR := agent
K8S_DIR ?= deploy/k8s

.PHONY: agent-image
agent-image: ## 构建 Agent 运行镜像（离线可用 AGENT_BASE_IMAGE 指定本地基础镜像）
	docker build -f agent/Dockerfile \
		--build-arg AGENT_BASE_IMAGE=$(AGENT_BASE_IMAGE) \
		-t $(AGENT_IMAGE) agent/
	@echo "镜像：$(AGENT_IMAGE)（探针：docker run --rm $(AGENT_IMAGE) doctor）"

.PHONY: agent-test
agent-test: ## Agent 运行时离线单测（假后端，38 用例：多进程 worker 池、spool 配额与限速）
	cd $(AGENT_DIR) && python3 -m unittest discover -s tests

.PHONY: agent-doctor
agent-doctor: ## Agent 自检（配置/凭证/心跳体/处理器/spool）
	cd $(AGENT_DIR) && python3 -m dgp_agent doctor

.PHONY: agent-smoke
agent-smoke: ## Agent 冒烟验收（打真实后端；AGENT_BASE 可指定，默认本机 8080）
	cd $(AGENT_DIR) && python3 scripts/e2e_smoke.py $${AGENT_BASE:-http://127.0.0.1:8080}

# ---------- 运维 SOP（24 §十五 备份恢复、§七 降级演练） ----------
.PHONY: backup
backup: ## PostgreSQL 逻辑全量备份（24 §十五）
	scripts/backup-pg.sh

.PHONY: k8s-check
k8s-check: ## 校验 deploy/k8s 清单（环境变量/探针/Service/Ingress/镜像/kustomization 交叉核对）
	scripts/check-k8s.sh $(K8S_DIR)

.PHONY: k8s-build
k8s-build: ## 生成 K8s 清单（需要 kustomize 或 kubectl；本机未安装时给出提示）
	@command -v kustomize >/dev/null 2>&1 && kustomize build deploy/k8s/overlays/prod \
		|| (command -v kubectl >/dev/null 2>&1 && kubectl kustomize deploy/k8s/overlays/prod) \
		|| echo "· 本机未安装 kustomize/kubectl：清单已通过 make k8s-check 静态交叉核对，渲染请在有工具的环境执行"

.PHONY: backup-basebackup
backup-basebackup: ## PostgreSQL 基础备份（物理，PITR 起点；24 §十五）
	scripts/backup-pg-basebackup.sh

.PHONY: pitr-drill
pitr-drill: ## 时间点恢复演练（独立一次性容器：归档 → 基础备份 → 恢复到指定时间点）
	scripts/pitr-drill.sh

.PHONY: restore-drill
restore-drill: ## 恢复演练：最近一次备份恢复到演练库并计量 RTO（24 §十五/§十九）
	@dump="$$(ls -t .cache/backups/*.dump 2>/dev/null | head -n 1)"; \
	test -n "$$dump" || { echo "✖ 未找到备份，请先 make backup"; exit 1; }; \
	scripts/restore-pg.sh "$$dump"

.PHONY: drill-degradation
drill-degradation: ## 依赖故障降级演练（24 §七；需后端在跑，默认 BASE_URL=http://127.0.0.1:8080）
	scripts/degradation-drill.sh

.PHONY: docker-build
docker-build: ## 构建后端/前端镜像（tag 取 IMAGE_TAG）
	docker build --build-arg VERSION=$(IMAGE_TAG) -t dgp-backend:$(IMAGE_TAG) ./backend
	docker build -t dgp-frontend:$(IMAGE_TAG) ./frontend
	@docker images --format '{{.Repository}}:{{.Tag}}\t{{.Size}}' | grep '^dgp-'

.PHONY: docker-up
docker-up: ## 启动完整容器栈（PG/Redis/Mongo + 迁移 + 后端 + 前端）
	$(COMPOSE_PROD) up -d --build
	@echo "前端入口: http://127.0.0.1:$${HTTP_PORT:-8080}  就绪检查: curl -fsS http://127.0.0.1:$${HTTP_PORT:-8080}/readyz"

.PHONY: docker-up-full
docker-up-full: ## 启动含 RabbitMQ/MinIO 的完整栈
	$(COMPOSE_PROD) --profile full up -d --build

.PHONY: docker-down
docker-down: ## 停止容器栈（保留数据卷）
	$(COMPOSE_PROD) --profile full down

.PHONY: docker-reset
docker-reset: ## 停止容器栈并删除数据卷（危险：数据丢失）
	$(COMPOSE_PROD) --profile full down -v

.PHONY: docker-ps
docker-ps: ## 查看容器栈状态与健康
	$(COMPOSE_PROD) ps

.PHONY: docker-logs
docker-logs: ## 跟踪容器栈日志（SERVICE=backend 可指定单个服务）
	$(COMPOSE_PROD) logs -f $(SERVICE)

.PHONY: docker-migrate
docker-migrate: ## 在容器栈内执行迁移（一次性任务）
	$(COMPOSE_PROD) run --rm migrate -config /app/configs/config.yaml up

.PHONY: docker-push
docker-push: ## 推送镜像到仓库（需先 docker login 并设置 REGISTRY）
	@test -n "$(REGISTRY)" || { echo "用法: make docker-push REGISTRY=registry.example.com/dgp IMAGE_TAG=<sha>"; exit 1; }
	docker tag dgp-backend:$(IMAGE_TAG) $(REGISTRY)/dgp-backend:$(IMAGE_TAG)
	docker tag dgp-frontend:$(IMAGE_TAG) $(REGISTRY)/dgp-frontend:$(IMAGE_TAG)
	docker push $(REGISTRY)/dgp-backend:$(IMAGE_TAG)
	docker push $(REGISTRY)/dgp-frontend:$(IMAGE_TAG)

.PHONY: compose-config
compose-config: ## 校验生产编排文件语法与变量插值
	$(COMPOSE_PROD) config --quiet && echo "docker-compose.prod.yml 校验通过"
