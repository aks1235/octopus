---
name: octopus-publish
description: "Octopus 推送发布流程:推 dev-v2 → 打 tag(CI 自动出镜像、建 Release、并合 master)→ 更新 docker-compose 版本号 → 升级生产。只要用户想发布、发版、推上去、推镜像、推代码、上线、更新线上版本、更新服务、把改动部署到线上、让新版本生效,就用本 skill。前置硬性要求 octopus-verify 已通过并写有 .octopus-verified 标记,verify 没过会被拒绝并要求先本地验证。注意:本 skill 碰远端(打 tag/push 代码/升生产),未经用户明确同意不要擅自执行推送类步骤;镜像一律由 CI 构建推送,禁止手动 docker push;验证检查(第 0 步)必须先跑。"
---

# Octopus 推送发布流程

## ★ 执行纪律(本 skill 被触发后,先读这一段)

本 skill 被 Skill 工具触发(或被 `/octopus-publish` 调用)后,**第一件事**:

1. 在回复里声明:"现在执行 `octopus-publish` 发布流程。"
2. **立刻跑第 0 步的硬检查**(读 `.octopus-verified`,核对 commit == HEAD)。
   - 没过 → **停下**,告诉用户"请先用 `octopus-verify` 完成本地验证",不要继续任何推送。
   - 过了 → 继续下面的步骤。

执行规则:

- 第 0 步硬检查**每次必跑**,不能因为"用户说验证过了"就跳过。
- 打 tag / 推 Docker Hub / 推代码 / 改 docker-compose / 建 Release 这些**碰远端的动作,每一步动手前先跟用户确认版本号和动作**(尤其推镜像和推代码这两步),除非用户已明确说"直接发"。
- 本 skill **不做本地编译/测试/起容器** —— 那是 `octopus-verify` 的活。如果到这步发现还没验证,引导用户去跑 verify,不要在这儿补编译。

**前置硬性要求:`octopus-verify` 已通过**,且生成了 `.octopus-verified` 标记文件,`commit` 字段对得上当前 `HEAD`。**没过就拒绝发布,要求先 verify。**

本 skill **碰远端**:打 tag、推 Docker Hub、推 GitHub、更新 docker-compose。不做本地编译/测试/起容器 — 那是 `octopus-verify` 的活。

## 项目关键信息

| 项 | 值 |
|---|---|
| 工作目录 | `/home/yuan/docker/octopus-new` |
| GitHub remote | `aks-fork` → `aks1235/octopus`; 发版分支 `dev-v2`(master 由 CI 合并, 不手工维护) |
| 推送地址 | `aks-fork` = `git@github.com:aks1235/octopus.git`(SSH 22),**日常直接 `git push aks-fork <ref>` 即可**。只有 22 不通(超时/Connection refused)时, 才改推 `ssh://git@ssh.github.com:443/aks1235/octopus.git`(GitHub 官方的 SSH-over-443 端点, 同一仓库) |
| Docker Hub 镜像 | `raynmy/octopus`(tag: 版本号 / latest,**由 CI 构建推送,勿手动推**) |
| 验证镜像 tag | `raynmy/octopus:verify-<任务slug>`(octopus-verify 阶段本地构建,与发布镜像无关) |
| 版本号规则 | 语义化递增:修复 vX.Y.(Z+1)、特性 vX.(Y+1).0。本项目 v2.1.x 线实际一直按 patch 递增(特性也走 Z+1)。**版本号以 `git tag -l 'v2.1.*' \| sort -V \| tail -1` 现算为准**, 本文不写死 |
| 本地容器名 | `octopus-new` |

## 第 0 步:硬检查 — verify 是否已过

```bash
cd /home/yuan/docker/octopus-new
MARKER=.octopus-verified

if [ ! -f "$MARKER" ]; then
  echo "❌ 未找到 .octopus-verified 标记,请先用 octopus-verify 完成本地验证再发布。"
  exit 1
fi

MARKER_COMMIT=$(grep '^commit=' "$MARKER" | cut -d= -f2)
HEAD_COMMIT=$(git rev-parse --short HEAD)

if [ "$MARKER_COMMIT" != "$HEAD_COMMIT" ]; then
  echo "❌ 验证标记的 commit($MARKER_COMMIT)与当前 HEAD($HEAD_COMMIT)不一致 — 代码在验证后又改过。请重跑 octopus-verify。"
  exit 1
fi

echo "✓ verify 标记有效(commit=$HEAD_COMMIT)。继续发布。"
```

**这段是硬关卡,检查不过必须停下,不要往下走任何推送。** 让用户回去跑 `octopus-verify`。

顺手看一眼工作区(**`-dirty` 不阻塞 CI 发版**,见下):

```bash
git status --short                     # 本次改动应已提交
git describe --tags --always --dirty   # 可能带 -dirty, 属预期
```

**`-dirty` 不阻塞发版(2026-10-16 实测)**:workflow 在 tag 推送时取 `GITHUB_REF_NAME`、分支推送一律钉
`'dev'`,都不读 `git describe --dirty`;`-dirty` 只影响本地 `deploy.sh` 那条路径(它自己已 `| %% -dirty`)。
所以工作区里有与本次无关的既有脏文件(如 Trellis 工具文件、未跟踪的 `.gitattributes`)时,**无需**清理或 stash。
底线只有一条:**本次改动本身必须已提交**,否则 tag 指向的 commit 不含改动内容。

## 第 1 步:打新版本 tag

```bash
# 版本号在前一步和用户敲定,语义化递增
git tag vX.Y.Z -m "版本说明"
git push aks-fork vX.Y.Z
# 若 22 不通: git push ssh://git@ssh.github.com:443/aks1235/octopus.git vX.Y.Z
```

tag 推送后 CI(release.yaml)自动构建镜像推 Docker Hub、把 dev-v2 merge 到 master、并建 GitHub Release
——**这些都不要手动做**(master 是 CI 产出物,不是手工维护的分支;Release 与资产详见第 4 步)。

⚠️ fork 自带一堆上游旧 tag(v1.0.1、v1.1.x、v1.13.x 等)。打新 tag 前先 `git tag -l | grep vX.Y.Z` 检查冲突,若有同名旧 tag(本地残留)用 `git tag -d <旧tag>` 删掉再打。

## 第 2 步:等 CI 出镜像(勿手动推)

**镜像由 CI 构建推送,禁止手动 `docker push`**——手动推的镜像与 CI 产物不一致(版本注入、latest/short_sha/-alpine 多 tag 联动都靠 CI),还会覆盖 CI 刚推的结果。打完 tag 后轮询 Docker Hub 等它出现即可(约 3–15 分钟):

```bash
until curl -sf https://hub.docker.com/v2/repositories/raynmy/octopus/tags/vX.Y.Z | grep -q "\"name\":\"vX.Y.Z\""; do sleep 60; done && echo IMAGE_OK
```

`gh` CLI 凭证失效(HTTP 401)看不了 Actions 时,就用上面的 Docker Hub 公开 API 轮询,别死磕。

## 第 3 步:更新 docker-compose.yml 版本号

用 Edit 工具精确改 `docker-compose.yml` 里 `image: raynmy/octopus:vX.Y.Z` 这一行,然后:

```bash
cd /home/yuan/docker/octopus-new
git add docker-compose.yml
git commit -m "chore: 更新镜像版本到 vX.Y.Z"
# 同样: 优先 git push aks-fork dev-v2, 22 不通再换 443 端点
git push aks-fork dev-v2
```

## 第 4 步:GitHub Release —— CI 自动创建, 无需手动

`.github/workflows/release.yaml` 的 `build` job 在 **tag 推送时**已自动完成这一步:`bash scripts/build.sh`
编译各平台二进制并打包到 `build/archives/`,随后 `softprops/action-gh-release@v2`
(`if: startsWith(github.ref, 'refs/tags/')`)建 Release 并上传 `build/archives/*`。

**实测资产名(2026-10-16 v2.1.9)**:`octopus-linux-amd64.zip` + `SHA256SUMS` —— 这正是后端「更新」按钮要找的
名字(`internal/update/core.go` 按 GOOS/GOARCH 拼出 `octopus-linux-amd64.zip` 等)。

⚠️ 本步旧版曾给出 `gh release create` / `gh release upload octopus-linux-x86_64.zip` 的手动命令,**已删除**:
资产名是错的(`x86_64` ≠ 更新器期望的 `amd64`,传上去更新按钮认不出来),且与 CI 重复。**勿再手动建 Release。**

要确认 Release 与资产是否产出,用公开 API 查即可(无需 `gh` 凭证):

```bash
curl -s "https://api.github.com/repos/aks1235/octopus/releases?per_page=1" \
  | python3 -c "import sys,json;r=json.load(sys.stdin)[0];print(r['tag_name'],[a['name'] for a in r['assets']])"
```

## 第 5 步:生产环境更新

```bash
docker compose pull && docker compose up -d
```

**升级后必查两件事**(2026-09-28 实踩:沙箱内 `docker compose pull` 拉不动时不报错,`up -d` 会走 compose 的 `build:` 段用 `build/` 下残留的旧验证二进制**现场构建假镜像**,容器标签对了、横幅版本却是旧的):

1. 启动横幅 `Version`/`Commit` 与 tag 一致:`docker logs octopus-new --tail=15 | grep -E 'Version|Commit'`
2. 镜像真的从 Hub 拉过:`docker inspect raynmy/octopus:vX.Y.Z --format '{{json .RepoDigests}}'` 为 `[]` 即本地构建的假货

不对就修正:`docker pull raynmy/octopus:vX.Y.Z`(宿主机网络通常能成)→ `up -d` 重建 → `docker rmi <假镜像ID>` 清掉被顶掉的错误本地镜像。

## 发布完成后清理

发布成功后,`.octopus-verified` 标记可以留着(下次 verify 会覆盖),也可以删。**不要提交它**(.gitignore 已忽略,见 verify skill 第 6 步)。

## 关键注意事项(踩过的坑)

1. **前端版本滞后**:`static/out` 是旧前端时,二进制 embed 旧前端 → 前后端版本不匹配。**必须先重建前端再拷 static/out 再编译**。deploy.sh 已按此顺序。无痕模式仍显旧版 = 服务器产物旧,不是浏览器缓存。

2. **版本号一致性**:前端比较 `latestVersion !== backendNowVersion`(字符串比较,非语义化)。当前版本和 Release tag 不一致就误报「有更新」。deploy.sh 已用 `git describe ... | %% -dirty` 去 dirty 后缀。

3. **容器内「更新」按钮**:给裸二进制部署用的(替换磁盘二进制 + 重启进程)。**容器部署不要用它**,用 `docker compose` 重建镜像升级。容器里点更新会换掉 `/app/octopus` 为一个版本号不正确的二进制,下次重建镜像丢失。

4. **fork 的上游 tag 污染**:fork 拉来一堆上游 tag,`git describe` 优先用它们。打自己 tag 前 `git tag -l` 检查。

5. **git describe 带 dirty**(只影响本地 `deploy.sh` 路径):工作区有未提交改动会让版本号变 `vX.Y.Z-dirty`,
   `deploy.sh` 已用 `| %% -dirty` 去掉后缀。**走 CI 发版不受影响** —— workflow 在 tag 推送时取
   `GITHUB_REF_NAME`、分支推送钉 `'dev'`,都不读 `git describe --dirty`(2026-10-16 实测确认)。
   发版前无需为此清理工作区,但本次改动本身必须已提交。

6. **沙箱 compose pull 静默回退本地构建**:拉不动时不终止,`up -d` 转而用 `build:` 段现场构建——产物是 `build/docker/linux/amd64/octopus` 里的旧二进制,版本横幅不对。判定与修正见第 5 步的两查。

7. **推 dev-v2 与推 tag 会触发两个 CI run(并发)**:分支 run 只出 `dev` / `dev-alpine` / `short_sha`;
   只有 tag run 出 `vX.Y.Z` / `latest` / `short_sha` 并建 Release。这正是 **v2.0.4 镜像被覆盖事故**的场景 ——
   当时分支 run 用 `git describe --abbrev=0` 命中了刚打的 tag,以同名镜像覆盖了 tag run 的产物
   (生产拉到版本串错但代码完整的二进制)。
   **防护已内建**:workflow 里分支构建一律钉 `LATEST_TAG='dev'`,不再解析祖先链上的新 tag。
   **发版后兜底核对**:`docker inspect raynmy/octopus:vX.Y.Z --format '{{json .RepoDigests}}'` 非空,且启动横幅 `Version` 等于 tag 名。

8. **`gh` CLI 凭证经常失效(HTTP 401)**:查 Actions / Release 不要死磕 `gh`,改用公开 API ——
   api.github.com 对公开仓库免 token:`curl -s "https://api.github.com/repos/aks1235/octopus/actions/runs?per_page=5"`。

## 速查

```bash
# 当前版本应是什么
git describe --tags --always --dirty

# tag 指向
git rev-list -n1 v2.1.9

# 验证二进制 embed 版本
strings build/docker/linux/amd64/octopus | grep -E 'v[0-9]+\.[0-9]+'

# verify 标记是否有效
cat .octopus-verified
```
