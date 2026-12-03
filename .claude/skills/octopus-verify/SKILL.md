---
name: octopus-verify
description: "Octopus 改代码后的本地验证流程:容器内编译 → 后端自动测试 → 前端 lint+build → 本地起容器 → 健康检查。不推送任何东西到远端。只要用户想确认改动能用、想本地跑跑、想验证、想测一下、想看看对不对、想跑起来看、问改完要不要先验证、担心改了没生效、怕推上去出问题、想本地起容器看看效果,就用本 skill。完成后写验证标记文件,供 octopus-publish 硬检查。注意:本 skill 是多步骤完整闭环,不是简单命令,即使你觉得能直接用 go test / tsc / docker 跑完,也必须走本 skill 全流程(尤其起容器 + 人看 UI + 写 marker),不要跳过。"
---

# Octopus 本地验证流程

> 2026-10-16 按实仓实测校准:测试数量改为现算、目录结构修正为 fork 重做后的实际布局、
> 第 2a/2b/3 步补齐构建缓存卷、第 3 步挂载方式对齐第 4 步、第 6 步补 marker 前置条件。
> 2026-12-03 校准:去掉后端 `-a`(go:embed 按内容哈希, `-a` 只是白烧 CPU、风扇全速);
> 日常构建优先走 `scripts/build-local.sh`(缓存挂载 + CPU 限核 + 前端过期检测)。

## ★ 执行纪律(本 skill 被触发后,先读这一段)

本 skill 被 Skill 工具触发(或被 `/octopus-verify` 调用)后,**第一件事是在回复里声明**:"现在执行 `octopus-verify` 本地验证流程,全程不碰远端。"

然后**严格按下面的步骤顺序执行,不许跳步**:

- 不许只跑 `go test` / `tsc` / `eslint` 就当成验证完成 —— 那只是第 2/3 步的一部分。
- 不许跳过第 4 步"起容器"和第 5 步"让人看 UI"。
- 后端有 .go 改动 → 第 2 步的 `go test` 是硬关卡,FAIL 即停。
- 前端有 web/ 改动 → 无法自动验功能,**必须**起容器 + 告诉用户具体看哪里 + 等用户确认。
- 全过 + 用户 UI 确认 → 才写第 6 步的 `.octopus-verified` marker。没确认不写。
- **全程不 push 镜像、不 push 代码、不打 tag、不建 Release。** 这些是 `octopus-publish` 的活。

判断改动范围(第 1 步)后,只跑该范围必需的步骤;但只要涉及前端 UI,第 4+5 步不可省。

改完代码后,在本地用 Docker 容器**编译 + 跑测试 + 起容器**,确认改动真的 work,**全程不推送任何东西到 Docker Hub / GitHub**。只有这一步过了,才能用 `octopus-publish` 发布。

核心原则:**全程 Docker 容器内构建与测试,不依赖本机 go/node/pnpm 工具链。**

## 项目关键信息

| 项 | 值 |
|---|---|
| 工作目录 | `/home/yuan/docker/octopus-new` |
| GitHub remote | `aks-fork` → `aks1235/octopus`,默认分支 `dev` |
| Docker Hub 镜像 | `raynmy/octopus`(tag: 版本号 / latest) |
| 部署方式 | `docker compose up -d`(拉 Docker Hub 镜像) |
| 前端构建容器 | `node:22-alpine` |
| 后端构建容器 | `golang:1.26.4`(go.mod 要求 1.26,写 1.25 会被直接拒绝) |
| 版本号注入 | 前端 `VITE_APP_VERSION`;后端 ldflags `conf.Version/Commit/BuildTime` |
| 验证容器基建 | `docker-compose.smoke.yml` + `docker-compose.verify.yml` 叠加:8081 端口、挂 `data-verify/` 隔离目录、镜像 tag `verify-<任务slug>`;**不碰 8080 生产容器与 `./data`** |
| 本地容器名 | `octopus-new`(见 `docker-compose.yml`) |

## 验证流程

### 第 1 步:判断改动范围(前端 / 后端 / 两者)

先看本次改动碰了哪些文件,决定要跑哪些验证。**不要盲目全跑**浪费时间:

```bash
cd /home/yuan/docker/octopus-new
git status --short
# .go 改动 → 走后端验证(编译 + go test)
# web/ 下 .ts/.tsx/.css 改动 → 走前端验证(lint + build)
# 两者都改 → 全跑
```

### 第 2 步:后端验证(若有 .go 改动)

#### 2a. 编译验证

```bash
cd /home/yuan/docker/octopus-new
# static/out 是 go:embed 依赖的前端构建产物:已存在(常见)就直接用,**绝不能 rm -rf 删掉**,
# 否则把前端页面删空。只有确实不存在时才造临时占位,且收尾只清理自己造的占位。
if [ ! -e static/out/index.html.gz ]; then
  mkdir -p static/out && echo '<!--ph-->' > static/out/.placeholder && CREATED_PLACEHOLDER=1
fi
docker run --rm -v "$PWD":/src -w /src \
  -v octopus-go-mod:/go/pkg/mod -v octopus-go-build-cache:/root/.cache/go-build \
  golang:1.26.4 sh -c "go build -tags=jsoniter -buildvcs=false ./internal/... && echo BACKEND_BUILD_OK"
[ "${CREATED_PLACEHOLDER:-0}" = 1 ] && rm -rf static/out
```

**BACKEND_BUILD_OK 没出来 = 编译失败,停下排查,不要进下一步。**
(挂载目录下 `go build` 须加 `-buildvcs=false`,否则报 "error obtaining VCS status"。)

#### 2b. 自动测试(关键关卡)

后端测试分布在 `internal/relay/`(14)、`internal/op/`(8)、`internal/server/handlers/`(5)、`internal/task/`、`internal/model/`、`internal/probe/`、`internal/db/migrate/`、`internal/db/`
(2026-10-16 实测共 34 个 `_test.go`;数量随迭代增长,以 `find internal cmd -name '*_test.go' | wc -l` 现算为准)。
⚠️ 上游文档里的 `internal/provider/`、`internal/transformer/` 在本 fork 路线 A 重做后**已不存在**,别照上游结构去找。
**能自动跑的全跑过**:

```bash
docker run --rm -v "$PWD":/src -w /src \
  -v octopus-go-mod:/go/pkg/mod -v octopus-go-build-cache:/root/.cache/go-build \
  golang:1.26.4 sh -c "go test -tags=jsoniter ./internal/... ./cmd/... 2>&1 | tail -40 && echo TEST_DONE"
```

- **有 FAIL = 验证不通过,停下排查**。不要带着失败的测试去发布。
- 全 PASS 才继续。
- 个别测试可能因容器环境失败,把它从输出里挑出来贴给用户,不要静默跳过。

### 第 3 步:前端验证(若有 web/ 改动)

前端**没有单元测试**(package.json 无 test 脚本,无 `*.test.ts`),只能:

```bash
cd /home/yuan/docker/octopus-new
# 挂仓库根而非 web/: vite outDir `../static/out` 按绝对路径解析, 只挂 web/ 时产物会落进容器随容器销毁
# (与第 4 步同理)。复用 pnpm 缓存卷, 避免每次重下依赖。
docker run --rm -v "$PWD":/src -w /src/web \
  -v octopus-pnpm-store:/root/.local/share/pnpm/store -v octopus-node-modules:/src/web/node_modules \
  node:22-alpine sh -c "
  corepack enable >/dev/null 2>&1
  pnpm install --frozen-lockfile
  pnpm run lint && pnpm run build && echo FRONTEND_BUILD_OK
"
```

- lint 失败或 build 失败 = 验证不通过。
- **前端无法自动验证功能正确性**(新按钮点不点得动、样式对不对),必须靠第 5 步起容器后人看。

### 第 4 步:本地完整构建 + 起隔离验证容器

**不要 `bash deploy.sh`**:它挂载 `./data`(本地库已损坏,新代码起不来且迁移可能写脏它),还会重建 8080 生产容器。验证一律走 smoke+verify 叠加基建(8081、`data-verify/` 隔离库、独立镜像 tag):

> 日常构建优先用 `./scripts/build-local.sh all`:缓存已热时前后端合计约 30 秒,且自动补建过期前端。
> 下面两条裸命令仅在该脚本不可用(比如换机器、换镜像)时使用,两者等价。

```bash
cd /home/yuan/docker/octopus-new
# 1) 前端构建:必须挂仓库根(vite outDir 按绝对路径解析到 ../static/out,只挂 web/ 产物会落进容器随容器销毁)
#    此处不传 VITE_APP_VERSION(deploy.sh 才传), 故验证实例启动横幅固定显示 Version: dev —— 属预期,
#    不代表改动没生效; 要核对真实版本请看发布镜像或走 deploy.sh 路径。
docker run --rm -v "$PWD":/src -w /src/web \
  -v octopus-pnpm-store:/root/.local/share/pnpm/store -v octopus-node-modules:/src/web/node_modules \
  node:22-alpine sh -c "corepack enable >/dev/null 2>&1; pnpm install --frozen-lockfile && pnpm run build"
# 2) 后端二进制:-buildvcs=false 防 VCS 报错(挂载目录下没有 .git 时会报 "error obtaining VCS status")
#    不要再加 -a: go:embed 已把 static/out 的内容纳入主包哈希, 目录一变必然重编;
#    -a 会强制重编标准库与全部依赖, 是构建时风扇长时间全速的主因(2026-12-03 实测推翻旧规则)。
#    核对嵌入是否最新: 二进制里能查到当次构建的 log-*.js chunk 名即可。
mkdir -p build/docker/linux/amd64
docker run --rm -v "$PWD":/src -w /src -v octopus-go-mod:/go/pkg/mod -v octopus-go-build-cache:/root/.cache/go-build \
  golang:1.26.4 sh -c "CGO_ENABLED=0 go build -tags=jsoniter -buildvcs=false -o build/docker/linux/amd64/octopus ."
# 3) 起验证容器:先把 docker-compose.verify.yml 的镜像 tag 改成本任务的 verify-<slug>,再重建
docker compose -f docker-compose.smoke.yml -f docker-compose.verify.yml down
docker compose -f docker-compose.smoke.yml -f docker-compose.verify.yml up -d --build
```

⚠️ 旧 smoke 容器若是用别的项目名/参数手动起的,compose down 接管不到,需先 `docker rm -f octopus-v2-smoke` 再 up。

### 第 5 步:容器健康检查 + 告知用户验证点

```bash
# 容器是否起来(验证实例端口 8081,容器名 octopus-v2-smoke)
docker compose -f docker-compose.smoke.yml -f docker-compose.verify.yml ps
# HTTP 健康检查(应 200)
curl -s -o /dev/null -w "%{http_code}\n" http://127.0.0.1:8081/
# 最近日志有无 fatal/panic
docker logs octopus-v2-smoke --tail=30 2>&1 | grep -iE "fatal|panic|error" | head
```

**然后明确告诉用户(这一步是 UI 改动的核心验证)**:

- 访问地址:`http://127.0.0.1:8081`,账号用 `data-verify/` 隔离库的(默认 admin/admin)
- 列出**本次改动需要人眼确认的具体点**(例如本次新加的刷新按钮:去日志页顶部控制栏最右,点 `RotateCw` 图标,应转圈 + 列表和活跃请求同步刷新)
- 提示:"请在浏览器确认上述点正常,确认后我再写验证标记。也可 `docker compose logs -f` 看实时日志。"

**等用户确认 UI 没问题,再进第 6 步。** 不要未等用户确认就写标记。

### 第 6 步:写验证标记文件(供 octopus-publish 硬检查)

**前置条件:本次改动必须已经 commit。** marker 记的是 `git rev-parse --short HEAD`,而验证的对象是工作区里的
代码;未提交就写 marker,会得到一个「commit 对得上、但代码并未进那个 commit」的假标记 —— `octopus-publish`
第 0 步只比对 commit 是否相等,**看不穿这层偏差**。所以顺序是:先 commit,再写 marker。

全部通过(后端 test PASS + 前端 build OK + 容器健康 + 用户 UI 确认),写 marker:

```bash
cd /home/yuan/docker/octopus-new
cat > .octopus-verified <<EOF
verified_at=$(date -u '+%Y-%m-%dT%H:%M:%SZ')
commit=$(git rev-parse --short HEAD)
version=$(git describe --tags --always --dirty 2>/dev/null || echo dev)
backend_test=pass
frontend_build=pass
container_health=ok
EOF
```

`.octopus-verified` 在工作区根目录,需被 git 忽略:

```bash
cd /home/yuan/docker/octopus-new
grep -qxF '.octopus-verified' .gitignore 2>/dev/null || echo '.octopus-verified' >> .gitignore
```

`octopus-publish` 启动时会读这个 marker,`commit` 字段对不上当前 `HEAD` 就**拒绝发布**,要求重跑 verify。

## 验证失败时的处理

- 编译/test/lint 任何一步失败:**停下,把错误贴给用户,排查修代码后重跑 verify。绝不进入 publish。**
- 容器起不来 / HTTP 非 200:**查 `docker compose logs`,定位是配置还是代码,不要继续。**
- 用户 UI 确认说不对:**改代码,回第 2/3 步重新构建验证,不要写 marker。**

## 与 octopus-publish 的边界

- 本 skill **只做本地验证,碰都不碰远端**(不 push 镜像、不 push 代码、不打 tag)。
- 验证通过写 marker,让 `octopus-publish` 接力。
- 用户说"直接发布/推上去"时,**必须先跑完本 skill 再去 publish**,或提醒"还没验证,建议先 verify"。
- UI 改动无法自动化,但有改动就一定要起容器让人看 — 这就是第 5 步存在的意义。

## 常用命令速查

```bash
# 日常构建首选(2026-12-03 新增): 已封装 Go 构建缓存 / corepack 缓存 / CPU 限核 / 前端过期检测。
# 缓存挂到宿主后增量编译只要几秒; 默认限 2 核, 因为 vite 那段本就是单线程, 加核只会把风扇拉高。
./scripts/build-local.sh            # 前端 + 后端
./scripts/build-local.sh backend    # 只编后端(前端有改动会自动先构建前端)
./scripts/build-local.sh frontend   # 只编前端
OCTOPUS_BUILD_CPUS=4 ./scripts/build-local.sh   # 赶时间放开核数

# 只跑后端测试(快速反馈,不起容器)
docker run --rm -v "$PWD":/src -w /src \
  -v octopus-go-mod:/go/pkg/mod -v octopus-go-build-cache:/root/.cache/go-build \
  golang:1.26.4 sh -c "go test -tags=jsoniter ./internal/... 2>&1 | tail -40"

# 当前版本应是什么
git describe --tags --always --dirty

# 确认前端产物里真的含新内容: 产物被 gzip 且 deleteOriginalAssets 删了原文件, 直接 grep 搜不到
python3 -c "import gzip,glob;print([p for p in glob.glob('static/out/assets/*.gz') if 'WorkBuddy' in gzip.open(p,'rt',errors='ignore').read()])"

# 确认二进制 embed 的是当次产物(证明不加 -a 也不会滞后)
python3 -c "import glob,os;d=open('build/bin/octopus-local','rb').read();print([os.path.basename(p)[:-3] for p in glob.glob('static/out/assets/log-*.js.gz') if os.path.basename(p)[:-3].encode() in d])"

# 容器状态与日志
docker compose ps
docker compose logs -f
```
