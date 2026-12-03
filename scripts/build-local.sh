#!/bin/bash
# 本地构建脚本: 与 CI 同一套开关, 但额外做两件让机器安静下来的事。
#
# 1) 挂载 Go 构建缓存。默认的 `docker run --rm` 每次都在容器里从零编译所有依赖,
#    产物随容器销毁, 下次再来一遍 —— 这是构建时风扇长时间全速的主因。
#    挂到宿主后, 只有改动过的包会重编, 典型增量构建在 3 秒量级。
# 2) 限制容器 CPU。编译默认吃满所有核心, 笔记本风扇转速跟着功耗走。
#    默认限到 2 核: vite 那一步(babel 跑 React Compiler)是 CPU 密集的单线程活, 给 4 核也只是
#    把风扇拉得更高、并不会快多少; 2 核下前端多花几秒, 但转速明显压得住。
#    赶时间时用 OCTOPUS_BUILD_CPUS=4 临时放开。
# 3) 编后端前检查 web/src 是否比 static/out 新, 新的话先构建前端。
#    static/out 由 //go:embed 编进二进制, 前端没重新 build 就编后端, 嵌进去的仍是旧页面 ——
#    "改了前端却没生效"就是这么来的, 与 Go 缓存无关(它按内容哈希, 不会陈旧)。
#
# 用法:
#   ./scripts/build-local.sh            # 前端 + 后端
#   ./scripts/build-local.sh backend    # 只编译后端; 前端有改动时会自动先构建前端
#   ./scripts/build-local.sh frontend   # 只构建前端
# 环境变量:
#   OCTOPUS_BUILD_CPUS      限制的核心数, 默认 2(更安静); 4 更快但风扇会明显提速
#   OCTOPUS_GOCACHE         Go 构建缓存目录, 默认 ~/.cache/go-build
#   SKIP_FRONTEND_CHECK=1   跳过"前端是否过期"的检查(明知 static/out 是最新的才用)
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
CPUS="${OCTOPUS_BUILD_CPUS:-2}"
GOCACHE_HOST="${OCTOPUS_GOCACHE:-$HOME/.cache/go-build}"
COREPACK_HOST="${OCTOPUS_COREPACK:-$HOME/.cache/node/corepack}"
OUTPUT="${ROOT}/build/bin/octopus-local"

mkdir -p "${GOCACHE_HOST}" "${COREPACK_HOST}"

# needs_frontend_build 判断 web/src 是否有比 static/out 更新的文件。
#
# 存在的理由: static/out 由 //go:embed 编进二进制, 前端没有重新 build 就直接编后端, 嵌进去的
# 还是上一版页面 —— 现象正是"改了前端但没生效"。Go 的构建缓存本身不会造成这种陈旧(它按内容哈希,
# static/out 一变 main 包就会重编), 出问题的永远是"前端压根没构建"这一步。
#
# 只比时间戳, 不参与 Go 的缓存判定; 目录不存在(首次构建)也算需要构建。
needs_frontend_build() {
    [ -d "${ROOT}/static/out" ] || return 0
    local src_newest out_newest
    src_newest=$(find "${ROOT}/web/src" "${ROOT}/web/public" \
        "${ROOT}/web/index.html" "${ROOT}/web/vite.config.ts" \
        "${ROOT}/web/package.json" "${ROOT}/web/pnpm-lock.yaml" \
        -type f -printf '%T@\n' 2>/dev/null | sort -nr | head -1)
    out_newest=$(find "${ROOT}/static/out" -type f -printf '%T@\n' 2>/dev/null | sort -nr | head -1)
    [ -n "${src_newest}" ] || return 1
    [ -n "${out_newest}" ] || return 0
    awk -v src="${src_newest}" -v out="${out_newest}" 'BEGIN { exit !(src > out) }'
}

build_backend() {
    if [ "${SKIP_FRONTEND_CHECK:-0}" != "1" ] && needs_frontend_build; then
        echo "frontend sources are newer than static/out, building frontend first"
        build_frontend
    fi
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
    # --cache-strategy content 按内容而非时间戳判定: 从 Windows 侧改过的文件 mtime 可能不可靠,
    # 按 mtime 跳过检查会漏掉真正的错误; 按内容判定只多算一次哈希, 不影响"跳过解析"的收益。
    docker run --rm --cpus="${CPUS}" \
        -v "${ROOT}":/app \
        -v "${COREPACK_HOST}":/root/.cache/node/corepack \
        -w /app/web node:22-alpine \
        sh -c 'corepack enable >/dev/null 2>&1; pnpm exec eslint --cache --cache-strategy content && pnpm build'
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
