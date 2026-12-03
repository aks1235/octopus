# dev-v2 构建与部署契约

### 1. Scope / Trigger

dev-v2 分支上任何 `.go`、`web/`、部署资产(deploy.sh / compose / CI)改动的构建、验证与容器编排。基线 commit `e86d8d9`(upstream v0.13.2 @ 27aa40d)。

### 2. Signatures(构建命令)

前端(node:22-alpine,产物 `static/out/` 含 `.gz` 预压缩):

```bash
# 关键:挂仓库根而非 web/ 子目录,-w /src/web
docker run --rm -v "$PWD":/src -w /src/web \
  -v octopus-pnpm-store:/root/.local/share/pnpm/store \
  -v octopus-node-modules:/src/web/node_modules \
  -e VITE_APP_VERSION=<版本> \
  node:22-alpine sh -c "corepack enable && pnpm install --frozen-lockfile && pnpm run lint && pnpm run build"
```

后端(golang:1.26,对齐 go.mod 的 go 1.26.4):

```bash
docker run --rm -v "$PWD":/src -w /src \
  -v octopus-go-mod:/go/pkg/mod -v octopus-go-build-cache:/root/.cache/go-build \
  golang:1.26 sh -c "CGO_ENABLED=0 go build -tags=jsoniter -buildvcs=false \
    -ldflags='<见下五个注入点>' -o build/docker/linux/amd64/octopus ."
```

> 构建缓存必须挂载(`/root/.cache/go-build` 用命名卷或宿主目录均可)。`docker run --rm` 不挂时
> 每次都在容器里从零编译全部依赖, 产物随容器销毁, 这是"每次构建风扇狂转一两分钟"的真正原因。
> 本地日常构建用 `./scripts/build-local.sh`(已封装缓存挂载 + CPU 限核 + 前端过期检测)。

ldflags 注入点(module 路径 `github.com/bestruirui/octopus`,五个全注,缺一会导致 Info 页/更新指向/版本显示不一致):
`conf.Version` / `conf.Commit` / `conf.BuildTime` / `conf.Author=aks1235` / `conf.Repo=https://github.com/aks1235/octopus`

### 3. Contracts(环境变量)

| env | 用途 | 默认兜底 |
|---|---|---|
| `VITE_APP_VERSION` | 前端 Info 页当前版本 | `unknown`(Info.tsx) |
| `VITE_GITHUB_REPO` | Info 页仓库链接 | `https://github.com/aks1235/octopus`(Info.tsx fallback) |

后端仓库指向兜底链:`conf.Repo`(version.go 默认 aks1235)→ update.go 用 `strings.TrimSuffix(TrimPrefix(Repo,...))` 拼接更新 API 地址,**禁止**再硬编码仓库。

### 4. Validation & Error Matrix

| 条件 | 后果/要求 |
|---|---|
| 前端容器只挂 `web/` 子目录 | vite outDir 相对解析落容器根 `/static/out`,产物随容器销毁——**必须挂仓库根** |
| 后端不加 `-a` | **不需要 `-a`。旧规则"缓存误判 go:embed"是错的, 2026-12-03 实测推翻**: `//go:embed` 把 `static/out` 的**内容**纳入主包哈希, 目录一变必然重编; 验证方式是二进制里能查到当次构建的 `log-*.js` chunk 名(`python3 -c "print(b'log-xxx.js' in open('build/bin/octopus','rb').read())"`)。`-a` 会强制重编标准库与全部依赖, 是构建时风扇长时间全速的主因 —— **不要再用** |
| `go test ./...` 全输出 `[no test files]` | 上游 v0.13.2 无任何测试,**这是正常输出但不是质量证明**;回归验证只能靠 octopus-verify 冒烟闭环 |
| 上游文件出现 lint 错 | 上游 CI 不跑 lint(v0.13.2 自带 3 错已修:`ItemList.tsx` 未用变量、`chart.tsx` fast-refresh)。新出现的按最小修复原则处理并记录偏离 |
| vite build 后 `git status` 出现 `D static/out/README.md` | emptyOutDir 清掉跟踪占位,提交前 `git checkout -- static/out/README.md` 还原(已知噪音) |
| 只跑 `docker compose build` 就起容器 | **镜像里还是旧代码**。Dockerfile.alpine 仅 `COPY build/docker/${TARGETPLATFORM}/octopus` 预编译二进制(前端经 go:embed 嵌入),compose build 不编译任何东西——改代码后必须先走「前端构建 → 后端编译产出该路径二进制」,再 compose build(2026-09-10 冒烟实测踩中,服务旧 UI) |
| 验证"服务端跑的是新代码"只看 index.html 引用的 JS | 懒加载分包(如 `channel-*.js`)不在 index.html 里,且同前缀有多分包(1KB/26KB 各一)。按宿主 `static/out/assets/` 产物名逐个 curl 验证,取内容命中的那个 |

### 5. Good/Base/Bad Cases

- Good:deploy.sh 全链(pull dev-v2 → 前端 → 后端 → compose)或 smoke compose 独立项目起容器
- Base:改单文件后走 octopus-verify 的对应子集(.go→容器编译;web/→lint+build+**必起容器人审**)
- Bad:本机有 go/pnpm 就跳过容器直接构建;`go test` 通过就当验证完成(无测试=无信号)

### 6. Tests Required

octopus-verify 全流程(容器编译 → 后端 test(当前为空跑) → 前端 lint+build → smoke 容器 8081 → 健康检查 `curl 200` + 日志无 fatal/panic → **人审 UI** → `.octopus-verified` marker,commit 字段须等于当时 HEAD)。

### 7. Wrong vs Correct(compose 项目名隔离)

#### Wrong

```yaml
# docker-compose.smoke.yml 不写 name,同目录另一个 docker-compose.yml
docker compose -f docker-compose.smoke.yml up -d
# 两文件项目名都默认取目录名 octopus-new,服务名都叫 octopus
# → compose 把对方容器当本服务旧实例 stop+rm 重建(2026-09-08 实际杀掉生产容器,中断 2-3 分钟)
```

#### Correct

```yaml
# docker-compose.smoke.yml 顶部显式固定项目名
name: octopus-v2-smoke
services:
  octopus: { container_name: octopus-v2-smoke, ports: ['8081:8080'], volumes: ['./data-v2:/app/data'] }
```

> **Warning**:主 `docker-compose.yml`(v2.0.0)头部有警示注释:数据迁移演练完成前**禁止**对它执行 up/down/build——生产库 `./data` 是 v1.0.x 结构,v2 迁移链含 `DROP TABLE relay_logs`,直接套库会删历史日志。切换统一走 v2-smoke-switch 任务。

---

## SQLite 活库快照契约(2026-09-08 迁移演练确立)

- 生产 `data/data.db` 是容器**正在写的活库**(WAL 模式);`cp` 主文件可能拿到不含 WAL 的不一致副本,也可能在 checkpoint 竞态下撞 `disk I/O error`。
- 快照一律用 **SQLite backup API**(从 `mode=ro` 连接 backup 到新库);ro 打开本身也要纳入重试窗口(smoke 容器活写 `data-v2/data.db` 时实测间歇失败,连 5 次重试解决)。
- 正式切换窗口应用已停,天然无竞态;但演练/对账脚本在应用运行期间取样必须走本契约。
- 参考实现:`scripts/migrate_v1_to_v2.py` 的 `copy_template_to_dst`(backup + 重试)与快照入口。

## 坑:compose pull 静默失败 → 回退本地构建(2026-09-16 实录)

**Symptom**:`docker compose pull && docker compose up -d` 后容器版本串不是 CI 镜像的版本(显示本地 verify 构建的版本号),`docker image inspect <tag>` 的 RepoDigests 为空(从未真正拉取)。

**Cause**:compose 文件同时声明 `image:` 与 `build:` 时,pull 失败(本例 registry CDN `EOF`,沙箱与宿主均复现)后 `up -d` 不报错而是**本地构建**并打上 `image:` 声明的 tag——错版本镜像静默顶替正货上线。

**Fix / Prevention**:
- 换镜像后必验:`docker logs <容器> | grep Version` 与预期 tag 一致;`docker image inspect raynmy/octopus:vX.Y.Z --format '{{.RepoDigests}}'` 非空(= 真从 registry 拉的)。
- 确认正货:与 Docker Hub API 的 tag digest 比对 `curl -s https://hub.docker.com/v2/repositories/raynmy/octopus/tags/vX.Y.Z`。
- 网络不通时的应急:本地按 deploy.sh 同参数重编(版本串注入正式 tag 的版本号+commit),内容与 CI 同源;网络恢复后 `docker compose pull && docker compose up -d` 换回正货。
