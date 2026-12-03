#!/bin/bash
# 本地构建脚本: 与 CI 同一套开关, 但额外做两件让机器安静下来的事。
#
# 1) 挂载 Go 构建缓存。默认的 `docker run --rm` 每次都在容器里从零编译所有依赖,
#    产物随容器销毁, 下次再来一遍 —— 这是构建时风扇长时间全速的主因。
#    挂到宿主后, 只有改动过的包会重编, 典型增量构建在 3 秒量级。
# 2) 限制容器 CPU。编译默认吃满所有核心, 笔记本风扇转速跟着功耗走;
#    限到 4 核后峰值功耗明显下降, 代价只是首次全量编译慢一点。
#
# 用法:
#   ./scripts/build-local.sh            # 前端 + 后端
#   ./scripts/build-local.sh backend    # 只编译后端(前端产物已在 static/out 时最常用)
#   ./scripts/build-local.sh frontend   # 只构建前端
# 环境变量:
#   OCTOPUS_BUILD_CPUS   限制的核心数, 默认 4
#   OCTOPUS_GOCACHE      Go 构建缓存目录, 默认 ~/.cache/go-build
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
CPUS="${OCTOPUS_BUILD_CPUS:-4}"
GOCACHE_HOST="${OCTOPUS_GOCACHE:-$HOME/.cache/go-build}"
COREPACK_HOST="${OCTOPUS_COREPACK:-$HOME/.cache/node/corepack}"
OUTPUT="${ROOT}/build/bin/octopus-local"

mkdir -p "${GOCACHE_HOST}" "${COREPACK_HOST}"

build_backend() {
    echo "building backend (cpus=${CPUS})"
    docker run --rm --cpus="${CPUS}" -e CGO_ENABLED=0 \
        -v "${ROOT}":/src \
        -v "${HOME}/go/pkg/mod":/go/pkg/mod \
        -v "${GOCACHE_HOST}":/root/.cache/go-build \
        -w /src golang:1.26.4 \
        bash -c '/usr/local/go/bin/go build -tags=jsoniter -buildvcs=false -trimpath -o /src/build/bin/octopus-local .'
    echo "backend: ${OUTPUT}"
}

build_frontend() {
    echo "building frontend (cpus=${CPUS})"
    # corepack 缓存挂到宿主: 否则每个新容器都要重新下载 pnpm(约 8 秒, 还要联网)。
    # eslint 带 --cache: 第二次起只检查改过的文件, 项目大了差别很明显。
    docker run --rm --cpus="${CPUS}" \
        -v "${ROOT}":/app \
        -v "${COREPACK_HOST}":/root/.cache/node/corepack \
        -w /app/web node:22-alpine \
        sh -c 'corepack enable >/dev/null 2>&1; pnpm exec eslint --cache && pnpm build'
}

case "${1:-all}" in
    backend) build_backend ;;
    frontend) build_frontend ;;
    all) build_frontend; build_backend ;;
    *)
        echo "usage: $0 [all|backend|frontend]" >&2
        exit 1
        ;;
esac
