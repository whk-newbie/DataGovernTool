# K8s 生产清单（24 §12.1）

> 定位：`deploy/docker-compose.prod.yml` 是**单机/演示交付**；本目录是**集群交付**形态的清单。
> 两者共用同一批镜像、同一份前端 nginx 反代配置、同一套监控配置与同一个配置注入口径（`DGP_*` 环境变量）。

## 一、目录结构

```
deploy/k8s/
├── base/                     # 应用层（backend/frontend/agent + 入口 + 网络策略 + 弹性）
│   ├── namespace.yaml        # 命名空间 + Pod Security Admission（restricted）
│   ├── configmap.yaml        # 非敏感配置（DGP_* 覆盖项）
│   ├── backend-deployment.yaml  # 副本 3、探针 /healthz+/readyz、PDB/HPA 配合
│   ├── backend-service.yaml  # 服务名刻意取 `backend`（与 compose 一致 → nginx 配置零改动）
│   ├── migrate-job.yaml      # 迁移先于应用（Argo PreSync / 手工 apply）
│   ├── frontend-deployment.yaml # nginx 托管 + 反代；探针 /nginx-health
│   ├── frontend-service.yaml
│   ├── agent-deployment.yaml # 一域一池（agent_name=resident-archive 示例）
│   ├── ingress.yaml          # 只把 / 交给 frontend；不含 /agent 与 /metrics
│   ├── networkpolicy.yaml    # 默认拒绝 + 最小放行（机器面只允许 Agent 直连）
│   ├── pdb.yaml / hpa.yaml
│   └── kustomization.yaml    # 复用 ../../../frontend/nginx/default.conf 生成 ConfigMap
├── overlays/{staging,prod}/  # 差异仅副本数与镜像 tag
├── monitoring/               # Prometheus/Alertmanager/Grafana（复用 deploy/monitoring/**）
└── external/                 # 数据层选型登记 + 必需 Secret 的登记表（不含真实口令）
```

## 二、使用

```bash
# 1) 前置：数据层与 Secret（见 external/README.md 与 external/secret.example.yaml）
kubectl -n dgp create secret generic dgp-backend-secrets --from-literal=DGP_DATABASE_DSN=... 

# 2) 应用层（首次 apply 会创建迁移 Job）
kubectl apply -k deploy/k8s/base
kubectl -n dgp wait --for=condition=complete job/dgp-migrate --timeout=15m

# 3) 监控（可选）
kubectl apply -k deploy/k8s/monitoring

# 4) 环境叠加（副本/镜像 tag）
kubectl apply -k deploy/k8s/overlays/prod

# 5) 本地静态校验（无需集群）
make k8s-check
```

## 三、与设计文档的对应

| 设计条目 | 落地位置 |
| --- | --- |
| 24 §12.1 后端 Deployment 2-3 副本 + `/metrics` | `base/backend-deployment.yaml`（replicas=3、探针、注解 `prometheus.io/scrape`）、`base/hpa.yaml` |
| 24 §12.1 Nginx Ingress（/api、/ws、/sse；/agent/v1 不暴露） | `base/ingress.yaml`（只暴露 `/`）+ 复用 `frontend/nginx/default.conf` 的 `/api`、`/ws`、`/sse` 反代与 `/agent/v1`、`/metrics` 404 |
| 24 §12.1 Agent 池（per agent_name） | `base/agent-deployment.yaml`（一域一 Deployment，`Recreate` 避免 spool 双写） |
| 16 §五 机器面不暴露 | Ingress 无 `/agent` 路径 + `NetworkPolicy` 仅放行 Agent→backend:8080 |
| 24 §五 监控栈 | `monitoring/`（Prometheus 抓 `backend:8080`、16 条告警、Grafana 10 面板，全部复用 compose 同源文件） |
| 24 §十三 发布 SOP（迁移先行） | `base/migrate-job.yaml`（Argo PreSync 注解 / 手工 `wait --for=condition=complete`） |
| 24 §十四 密钥管理 | 只经 `secretKeyRef` 注入；`external/secret.example.yaml` 全为占位值，生产由 Vault/External Secrets 同步 |
| 24 §十七 容量规划 | `hpa.yaml` 以 CPU 70% 为信号，缩容 5 分钟稳定窗口（依据 RUNBOOK「容量与性能基线」实测） |

## 四、校验方式与覆盖边界（诚实说明）

`make k8s-check`（`scripts/check-k8s.sh` → `backend/tools/k8scheck`）做的是**静态交叉核对**，共 9 项：

1. 全部 YAML 可解析（多文档）；对象形态完整（apiVersion/kind/metadata.name，无重名）；
2. **清单中每个 `DGP_*` 变量都存在于代码侧**（后端 `config.EnvNames()` 82 项、Agent `config.py` 16 项、
   以及 `configs/config.yaml` 里 `env:DGP_*` 间接引用）——这条最容易出事：变量名拼错不会报错，只会静默用默认值；
3. 工作负载：探针齐备且**探针路径与代码一致**（后端路径必须在 router 中注册、前端路径必须在 nginx location 中定义）、
   `resources.requests/limits` 齐备、`runAsNonRoot` 与 `allowPrivilegeEscalation=false`；
4. Service：selector 能命中 Pod 标签、`targetPort` 名称在容器 ports 中存在；
5. Ingress：未暴露 `/agent`（16 §五）与 `/metrics`（24 §五）、引用的 Service 存在；
6. 镜像：命名与 compose 一致（`dgp-backend`/`dgp-frontend`/`dgp-agent`）且无 `latest`（可回滚）；
7. kustomization：引用的资源与 `configMapGenerator` 文件都存在；
8. Secret：清单引用的每个 Secret 都在 `external/secret.example.yaml` 登记，且示例值全为占位；
9. 校验器自身有单测（`go test ./tools/k8scheck/`），含"故意写错必须失败"的反例，避免校验形同虚设。

**边界（未验证的部分）**：

- 本机无 kubectl/kustomize，因此**未做集群内 apply 与渲染验证**（`make k8s-build` 会在工具可用时渲染，
  当前环境给出提示）；清单渲染正确性依赖 kustomize 语义，建议首次在有集群的环境 `kubectl apply -k --dry-run=server`；
- NetworkPolicy 需要支持它的 CNI（Calico/Cilium）；kind/minikube 默认 CNI 不生效，此时第一道拦阻是前端 nginx 的 `/agent/v1` 404（始终生效）；
- 监控栈三个镜像（prometheus/alertmanager/grafana）在受限环境拉不到，配置已交叉校验但**未实机抓取过**（与 compose 侧同一缺口）。

## 五、已知缺口（待补，诚实登记）

| 项 | 现状 | 补法 |
| --- | --- | --- |
| Agent 镜像 | 仓库内无 `agent/` 的 Dockerfile（Agent 以宿主二进制运行并通过 M8 验收） | 增加 `agent/Dockerfile`（python:3-slim + `dgp_agent` 包），推送 `dgp-agent:<tag>` 后 `agent-deployment.yaml` 才可调度 |
| Agent mTLS（16 §4.x） | Agent 当前用 API Key 鉴权；mTLS 未接入 | 接入后挂载 cert-manager 签发的 `dgp-agent-tls` 并启用 `DGP_AGENT_MTLS_*` |
| Agent spool 容量 | `emptyDir`（Pod 重建丢本地缓冲），且 11 §十二 的配额/限速未实现 | 改 PVC + 落地 spool 配额与限速 |
| 数据层 HA | 本目录只登记选型（Patroni/Redis Cluster/Mongo 副本集/RabbitMQ 镜像队列），未附 Operator values | 按 `external/README.md` 表安装并用同一份基线核对 |
| 集群实测 | 未在真实集群 apply 过（本机无 kubectl/kustomize） | 首次部署时跑 `kubectl apply -k --dry-run=server` + 上面「使用」章节的验收命令 |
