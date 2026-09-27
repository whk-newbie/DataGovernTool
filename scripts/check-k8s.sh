#!/usr/bin/env bash
# ============================================================================
# check-k8s.sh —— 校验 K8s 清单与代码事实的一致性（24 §12.1）
#
# 为什么需要：K8s 清单里的错误**大多不会报错，只会静默失效**——
#   环境变量名拼错（用默认值跑生产）、探针路径写错（副本永远 NotReady）、
#   Service selector 与 Pod 标签不一致（流量打不到 Pod）、引用未创建的 Secret
#   （Pod 卡在 ContainerCreating）、kustomization 引用不存在的文件（apply 直接失败）。
#
# 本脚本用**代码侧事实**反向核对清单：config.EnvNames()（82 个配置项）、
# Agent 侧 config.py 的 16 个变量、后端路由表、前端 nginx location、compose 镜像命名。
#
# 用法：scripts/check-k8s.sh [清单目录，默认 deploy/k8s]
# ============================================================================
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
MANIFEST_DIR="${1:-${REPO_ROOT}/deploy/k8s}"

# 离线构建环境（与本仓库其它 Go 调用一致）
export GOMODCACHE="${GOMODCACHE:-${REPO_ROOT}/../.cache/gomod}"
export GOCACHE="${GOCACHE:-${REPO_ROOT}/../.cache/gobuild}"
export GOSUMDB="${GOSUMDB:-off}"
export GOPROXY="${GOPROXY:-file:///home/iambaby/go/pkg/mod/cache/download,https://goproxy.cn,direct}"

cd "${REPO_ROOT}/backend"
exec go run ./tools/k8scheck -dir "${MANIFEST_DIR}" -backend .
