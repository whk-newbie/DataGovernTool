# 外部依赖（数据层与平台组件）

应用层清单（`deploy/k8s/base`）**不声明**数据层对象：这些组件有成熟 Operator/Chart，
由 Operator 托管才能获得真正的 HA（选主、故障切换、备份）。本目录只登记"需要什么、怎么装、
以及应用层清单对它们的接口约定"。

| 组件 | 设计口径（24 §12.1） | 建议承载方式 | 应用层约定 |
| --- | --- | --- | --- |
| PostgreSQL 15 | Patroni 3 节点 + WAL 归档到 S3 | CloudNativePG / Patroni Helm（或托管 RDS） | Service `dgp-postgres:5432`；命名空间打 `dgp.io/data-tier: "true"`；`archive_mode=on` + 归档到对象存储（`deploy/RUNBOOK.md` §三之二） |
| Redis 7 | Cluster（3 主 3 从）或哨兵 | Bitnami redis-cluster / 托管实例 | Service `dgp-redis:6379` + 口令（Secret） |
| MongoDB 7 | 副本集 3 节点 | MongoDB Community Operator | Service `dgp-mongo:27017` + 认证（Secret）；冷层日志集合按 23 号建索引 |
| RabbitMQ | 镜像队列 3 节点 + DLQ | RabbitMQ Cluster Operator | Service `dgp-rabbitmq:5672`；队列 `agent.{agent_name}` 与 DLQ（24 §八）；未部署时下发退回 outbox 补发 |
| MinIO/S3 | 对象存储（artifacts/截图/导出） | MinIO Operator / 云对象存储 | Endpoint 经 `DGP_STORAGE_ENDPOINT`；凭据走 `storage.access_key_ref`（Vault 路径，20 §加密要求） |
| Vault | HA 2 节点 | Vault Helm | 提供 `secret/dgp/{env}/*` 供 External Secrets 同步；配置文件只写 `*_ref` |
| cert-manager | Agent mTLS CA 签发（16） | cert-manager Helm | 签发 `dgp-agent-tls`（客户端证书）；Agent 侧 mTLS 接入后挂载 |
| ingress-nginx | Web 入口（/api、/ws、/sse） | ingress-nginx Helm | 与 `base/ingress.yaml` 的 `ingressClassName: nginx` 对应 |
| 监控栈 | Prometheus/Grafana/Alertmanager | 本仓库 `deploy/k8s/monitoring`（不依赖 Operator） | 与后端同命名空间，抓取目标 `backend:8080` |

## 必需的前置 Secret

清单引用的 Secret **不随 `kubectl apply -k` 创建**（避免把假口令带进集群），请先按
`secret.example.yaml` 的口径创建；`make k8s-check` 会核对"清单引用的 Secret 是否都已登记"。

| Secret | 用途 | 键 |
| --- | --- | --- |
| `dgp-backend-secrets` | 后端/迁移任务凭据 | `DGP_DATABASE_DSN` `DGP_REDIS_PASSWORD` `DGP_MONGO_URI` `DGP_JWT_SECRET` `DGP_RABBIT_MQ_URL`(可选) |
| `dgp-agent-credentials` | Agent 鉴权 | `DGP_API_KEY` |
| `dgp-alertmanager-secrets` | 告警通知通道 | `ALERTMANAGER_*`（与 `deploy/monitoring/alertmanager.yml` 占位符同名） |
| `dgp-grafana-secrets` | Grafana 管理员口令 | `GF_SECURITY_ADMIN_PASSWORD` |
| `dgp-agent-tls` | Agent mTLS（待接入后启用） | `tls.crt` `tls.key` `ca.crt` |

## 部署顺序

```bash
# 1) 数据层（按上表选型安装，或复用托管实例）——确认 Service/标签就绪
kubectl get svc -A | grep -E 'dgp-postgres|dgp-redis|dgp-mongo'

# 2) 前置 Secret（口令来自密钥管理系统）
kubectl -n dgp create secret generic dgp-backend-secrets --from-literal=... (见 secret.example.yaml 注释)

# 3) 迁移（先于应用滚动；Job 已声明 Argo PreSync 注解）
kubectl apply -k deploy/k8s/base       # 首次 apply 会创建 dgp-migrate Job
kubectl -n dgp wait --for=condition=complete job/dgp-migrate --timeout=15m

# 4) 校验部署结果
kubectl -n dgp get deploy,po,svc,ingress
curl -fsS https://dgp.example.com/readyz    # 经 Ingress
curl -s -o /dev/null -w '%{http_code}\n' https://dgp.example.com/agent/v1/health   # 期望 404（机器面不暴露）

# 5) 监控（可选，独立 kustomization）
kubectl apply -k deploy/k8s/monitoring
```
