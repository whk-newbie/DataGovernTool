# RPA 数据治理平台（前后端分离 · 后端优先）

本仓库是 RPA 数据治理平台的实现代码，设计文档位于上一级目录（`../00-*.md` ~ `../30-development-plan.md`）。

- **后端**：Go 1.24+ / Gin / PostgreSQL 15 / Redis / MongoDB / RabbitMQ（`backend/`）
- **前端**：Vue 3 + Vite + Element Plus（`frontend/`，M7 启动）
- **Agent**：Python 多进程运行时（`agent/`，M8 启动）
- **部署**：Docker Compose / K8s（`deploy/`）

## 开发规约

| 主题 | 位置 |
| --- | --- |
| 开发计划与里程碑（M0-M8） | `../30-development-plan.md` |
| Git 分支 / 提交 / 回滚规范 | `../30-development-plan.md` §3 |
| 命名与注释规范 | `../30-development-plan.md` §4 |
| 命令与 API 契约（唯一源） | `../14-command-api-contracts.md` |
| 表清单与迁移登记 | `../29-table-inventory-migrations.md` |
| 测试策略与验收标准 | `../27-testing-acceptance.md` |

**提交信息格式**：`<type>(<scope>): <中文简述>`，例如
`feat(backend/task): 实现 claim 单任务领取与 attempt 自增`。

## 快速开始

```bash
# 1) 启动依赖（PG15/Redis/Mongo/RabbitMQ/MinIO/Vault）
make dev-up

# 2) 执行数据库迁移
make migrate-up

# 3) 运行后端（默认 :8080）
make run

# 4) 健康检查
curl -s localhost:8080/healthz   # 存活
curl -s localhost:8080/readyz    # 就绪（检查 PG/Redis/Mongo）
curl -s localhost:8080/metrics   # Prometheus 指标
```

## 常用命令

`make help` 查看全部；核心命令：

| 命令 | 说明 |
| --- | --- |
| `make dev-up` / `dev-down` / `dev-reset` | 启停开发依赖 |
| `make migrate-up` / `migrate-down` / `migrate-version` | 迁移（forward-only） |
| `make build` / `run` | 构建 / 运行后端 |
| `make fmt` / `lint` / `test` / `check` | 格式化 / 静态检查 / 测试 / 全量检查 |

## 离线/受限网络构建说明

本环境无法访问 `proxy.golang.org`，因此：

- Makefile 默认把 Go 模块缓存与构建缓存放在仓库内 `.cache/`（已 gitignore）；
- 首次拉取依赖时设置：`export GOPROXY=https://goproxy.cn,direct GOSUMDB=off`（`go.sum` 仍会记录校验和）；
- 正常联网环境无需上述设置，可直接 `make tidy`。

## 目录结构（后端）

```
backend/
├── cmd/{server,migrate}/        # 入口：HTTP 服务 / 迁移工具
├── configs/                     # config.yaml（结构见 24 §三）
├── internal/
│   ├── api/{router,middleware,handler,dto}/
│   ├── service/                 # 业务服务（M1 起逐步实现）
│   ├── repository/              # 数据访问（pgx）
│   ├── executor/                # 后台作业与周期任务（M3/M6）
│   ├── domain/entity/           # 领域实体
│   ├── config/                  # 配置加载
│   └── pkg/{apperr,logger,database,migrate}/
├── migrations/                  # 0000NN_*.up.sql / .down.sql（编号见 29 号登记）
└── tests/{contract,integration}/ # 契约一致性 / 集成测试
```
