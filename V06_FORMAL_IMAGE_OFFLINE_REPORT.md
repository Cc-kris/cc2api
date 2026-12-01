# V06 正式镜像离线闭合专项报告（T16）

- 工作区：`/Users/mac/Documents/Dev/sub2apis-v06-v0317`
- 分支：`release/v0.3.19`（共享工作树，存在大量未提交变更，本轮未删改）
- 角色：T16 正式镜像离线闭合专项（测试子代理）
- 环境：Docker 29.9.1 / BuildKit v0.34.0 / buildx builder `desktop-linux`（docker driver，containerd 执行器，overlayfs snapshotter），可构建 `linux/amd64`、`linux/arm64`

## 0. 结论

**正式镜像：未通过。T16 的镜像缺口没有被消除。**

本轮没有生成 amd64/arm64 任何一份正式镜像，也没有对正式镜像执行 smoke。原因不是 Dockerfile 缺陷，而是**本机离线输入不齐**：两架构基础镜像、Alpine 3.21 的 APK 索引与包归档在本机均不存在，且 BuildKit 缓存只剩下“pull 记录”元数据，没有可复用的内容层。

仍缺的最小外部输入（逐项见第 7 节）：

1. `docker.io/library/alpine:3.21`（本机 pull 记录摘要 `sha256:bc214871…`，镜像库与层内容均缺失）；
2. `docker.io/library/postgres:18-alpine`（本机 pull 记录摘要 `sha256:ff64c9e3…` 与 `sha256:0115267a…`，镜像库与层内容均缺失）；
3. Alpine v3.21 `main` + `community` 的 `APKINDEX.tar.gz` 与下列包的双架构 `.apk` 归档（含传递依赖）：`ca-certificates`、`tzdata`、`curl`、`su-exec`、`libpq`、`zstd-libs`、`lz4-libs`、`krb5-libs`、`libldap`、`libedit`。

这三类输入到齐后，不需要改生产 `Dockerfile.goreleaser`，即可在 `--pull never --network none` 下重建并 smoke；不到齐则任何“正式通过”的结论都不可审计。

## 1. 约束与执行边界

本轮严格遵守以下边界：

- **未联网、未 `docker pull`、未向任何 registry 发起请求、未真实部署。**
- 只执行了只读盘点：`docker image ls/inspect`、`docker buildx ls/inspect/du`、`docker ps -a`、`docker volume ls`，以及以 `--pull=never --network=none` 启动本机已有镜像做只读文件系统检查。
- **没有执行任何 build**（含 `--pull=false --network=none`）。原因见第 4 节：基础镜像在本机镜像库缺失时，docker driver 仍会为解析 tag 访问 registry，`--pull=false` 并不能保证断网；执行它就等于违反“绝对禁止 registry 请求”。
- 未修改 `Dockerfile`、`Dockerfile.goreleaser`、`deploy/Dockerfile`、goreleaser 配置、`task-evidence.md`、manifest、frontend、tools。
- 未 commit / push / deploy / reset / clean。

## 2. 正式镜像的精确输入

### 2.1 发布坐标与架构

按 `.goreleaser.yaml`（`version: 2`）与 `.github/workflows/release.yml`：

| 项 | 值 |
|---|---|
| 构建器 | GoReleaser → `dockers` → `use: buildx` |
| 架构 | `linux/amd64`、`linux/arm64` 各一份，随后合并 manifest |
| 镜像名 | `ghcr.io/<owner-lower>/sub2api:<version>-amd64` / `-arm64`；`DOCKERHUB_USERNAME` 非 `skip` 时另有 DockerHub 同名 |
| Dockerfile | 仓库根 `Dockerfile.goreleaser`（只打包预构建二进制，不编译） |
| 平台参数 | `--platform=linux/amd64` / `--platform=linux/arm64` |
| 标签 | `org.opencontainers.image.version=<version>`、`revision=<commit>`，GHCR 另加 `source` |
| 额外文件 | `deploy/docker-entrypoint.sh` |
| 简化发布 | `SIMPLE_RELEASE=true` 走 `.goreleaser.simple.yaml`：仅 GHCR amd64，无 manifest |

V06 对应版本号由 tag 决定；本轮**不臆造** V06 的具体镜像 tag，因为 version/commit 由 CI 环境变量注入。

### 2.2 `Dockerfile.goreleaser` 输入

```
ARG ALPINE_IMAGE=alpine:3.21          # 最终运行时阶段
ARG POSTGRES_IMAGE=postgres:18-alpine # pg-client 阶段（只取 pg_dump/psql/libpq）
FROM ${POSTGRES_IMAGE} AS pg-client
FROM ${ALPINE_IMAGE}
```

goreleaser 的 `docker` 配置**没有传 `--build-arg ALPINE_IMAGE/POSTGRES_IMAGE`**，因此正式构建实际使用上述默认值。

最终阶段依赖：

| 输入 | 用途 |
|---|---|
| `apk add --no-cache ca-certificates tzdata curl su-exec libpq zstd-libs lz4-libs krb5-libs libldap libedit` | 运行时依赖；`HEALTHCHECK` 用 `curl`，entrypoint 用 `su-exec` |
| `COPY --from=pg-client /usr/local/bin/pg_dump`、`psql`、`/usr/local/lib/libpq.so.5*` | 备份/恢复工具，避免挂载 Docker socket |
| `COPY sub2api /app/sub2api` | 对应架构的静态 ELF |
| `COPY deploy/docker-entrypoint.sh` | 以 root 修 `/app/data` 权限后 `su-exec sub2api` 降权 |
| `HEALTHCHECK` | `curl -f http://localhost:${SERVER_PORT:-8080}/health` |
| `EXPOSE 8080`、非 root 用户 uid/gid 1000 | 运行时契约 |

### 2.3 二进制输入

按 GoReleaser 参数（`-tags=embed`、`CGO_ENABLED=0`、`-s -w`、release ldflags）已冻结的双架构静态 ELF 仍在：

| 架构 | 路径 | `file` | SHA-256 |
|---|---|---|---|
| amd64 | `/private/tmp/v06-integrated-gate.0zlbi8hc/package-check/sub2api-linux-amd64` | ELF 64-bit x86-64, statically linked, stripped | `12845bd364f0221e9a66f769e4854c97a984086b5ea46bdce75db1e12a016349` |
| arm64 | `/private/tmp/v06-integrated-gate.0zlbi8hc/package-check/sub2api-linux-arm64` | ELF 64-bit ARM aarch64, statically linked, stripped | `0f8462fe5d31e9c63720d481b7c2a92e5d05e29e9e72d78d465620d1983cfa27` |

两份摘要与 `task-evidence.md` 记录的 `0zlbi8hc` 冻结值一致。上一轮 arm64 失败构建的上下文 `/private/tmp/v06-t16t17-verify.66665/formal-ctx/` 中留存的 `sub2api` 也是 arm64 静态 ELF（115,605,664 字节）。**二进制不是本轮缺口。**

`deploy/docker-entrypoint.sh` 存在于工作树（778 字节，时间戳 11-19 16:47），内容为 root 修权限 → `su-exec sub2api` 重入 → 参数兼容处理。

## 3. 本机离线输入盘点

### 3.1 Docker / BuildKit

```
Docker 29.9.1 / API 1.52
BuildKit v0.34.0
builders: default, desktop-linux*（均为 docker driver）
平台: linux/amd64, linux/amd64/v2, linux/arm64, linux/riscv64, linux/ppc64le, linux/s390x, linux/386
worker: executor=containerd, snapshotter=overlayfs, namespace=moby
```

结论：**构建器和架构仿真能力齐备**，瓶颈不在 buildx。

### 3.2 镜像库：正式基础镜像均缺失

```
$ docker image inspect alpine:3.21
Error response from daemon: No such image: alpine:3.21
$ docker image inspect postgres:18-alpine
Error response from daemon: No such image: postgres:18-alpine
$ docker run --rm --pull=never --network=none alpine:3.21 true
docker: Error response from daemon: No such image: alpine:3.21
$ docker run --rm --pull=never --network=none postgres:18-alpine true
docker: Error response from daemon: No such image: postgres:18-alpine
```

本机与 Alpine/Postgres 相关的 tag 只有：

```
postgres:17-alpine
postgres:18.1-alpine3.23
redis:7-alpine          (Alpine 3.22.8)
redis:8.4-alpine
```

- `postgres:18.1-alpine3.23` 是**官方但不同 tag**的镜像（PostgreSQL 18.1 / Alpine 3.23.3），内含 `pg_dump`、`psql`、`/usr/local/lib/libpq.so.5.18`。它与正式输入 `postgres:18-alpine` 不同，按约束**不得冒充**正式输入。
- 已构建的历史 `sub2api:v0.3.17-…`、`sub2api:v0.4.4-…` 是候选/回滚镜像，不是 V06 正式制品。

### 3.3 BuildKit 缓存：只有 pull 记录，没有可复用内容

`docker buildx du` 仍列出下列记录（大小与使用时间均来自 BuildKit 记录）：

| 记录 | 大小 | 最近使用 |
|---|---|---|
| `pulled from docker.io/library/alpine:3.21@sha256:bc21487101ae47172509130ee1092cc273a831968d64b617776d1f69c81e42ab` | 12.09 MB | 9 天前 |
| 同上 | 12.77 MB | 12 小时前 |
| `pulled from docker.io/library/postgres:18-alpine@sha256:ff64c9e3bdf8e2120107d3559de8db314e8305f7e38c5105903c6295876738ff` | — | — |
| `pulled from docker.io/library/postgres:18-alpine@sha256:0115267ab5a509022df9319c77be365cef335adb71556c75f60f5360ee247e71` | — | — |

但对 Docker VM（只读挂载 `/var/lib/docker`）的实际检查显示：

- `buildkit/content/blobs/sha256` 不存在，blob 数为 **0**；
- 镜像库 `rootfs/overlayfs` 仅剩 8 个**运行中/已停止容器**的 rootfs 快照（Debian 13、Alpine 3.22/3.23/3.24 以及一个 Alpine 3.21），没有纯净的 `alpine:3.21` 镜像快照；
- `buildkit/containerd-overlayfs` 只有 88 MB 的 `metadata_v2.db`，无层内容；
- 全盘 `find` 未找到 alpine 层摘要 `26089ff12bb135aa8812e1bf486b799444fdf6cac9f60bf694ac523fbb8ad19a`（上一轮 `alpine.log` 记录该层为 3.97 MB）或 `postgres:18-alpine` 的层摘要（`fb122fe7…` 113 MB 等）。

即：**缓存记录是元数据残留，不足以离线解析/取层。** 本轮不据此声称“基础镜像已缓存”。

### 3.4 Alpine 3.21 APK 索引与包：零

检查范围：Docker VM 的 `rootfs/overlayfs`、`containers`、`volumes`、`buildkit`；宿主机 `/private/tmp`、工作区、`~/.cache`、`~/Library/Caches`。

结果：

- `*.apk` 文件：**0**
- `APKINDEX.tar.gz`/`APKINDEX`：**0**
- `var/cache/apk` 目录存在但**全为空**（多个快照）
- BuildKit `containerd-overlayfs/cachemounts`：**空**

本机唯一的 Alpine 3.21 快照是 `9835f19f8aba…`（Alpine 3.21.3，402.9 MB），它属于运行中的 `caelum-ai-web:local`（nginx 应用镜像）的合并 rootfs，不是 `alpine:3.21` 基础镜像；其 apk 数据库包含 `nginx 1.27.5` 等应用包。直接拿它当基础镜像会把 nginx 应用层带进正式镜像，属于冒充，已排除。

### 3.5 已构建静态二进制：齐全

见 2.3。amd64/arm64 两份均在，架构与静态链接正确，摘要与台账一致。

### 3.6 其他可能来源

- 工作区与 `/private/tmp` 未发现 `docker save` 产物或 Alpine/Postgres 镜像 tar。
- 本机没有任何自定义 registry mirror 配置可用于离线解析。

## 4. 为什么没有执行“正式构建”

上一轮正式构建失败日志仍可复核：`/private/tmp/v06-t16t17-verify.66665/formal.log`

```
 > [stage-1  2/11] RUN apk add --no-cache ca-certificates tzdata curl su-exec libpq \
       zstd-libs lz4-libs krb5-libs libldap libedit && rm -rf /var/cache/apk/*
   ca-certificates (no such package) ... curl (no such package) ...
   libpq (no such package) ... su-exec (no such package) ... tzdata (no such package) ...
ERROR: ... exit code: 10
ERROR: failed to build: ... exit code: 10（外层 1）
```

本轮若重跑同一命令，会先卡在更前面的**基础镜像解析**：

- 镜像库中没有 `alpine:3.21` / `postgres:18-alpine`；
- docker driver 的 BuildKit 解析 tag 时先查 daemon 镜像库，缺失即向 registry 请求元数据；`--pull=false` 只表示“已有镜像时不重新检查更新”，**不阻止缺失镜像的远端解析**；
- `--network=none` 只约束 `RUN` 步骤的网络，不约束 daemon 的镜像解析与取层（这也是台账里“宿主 CLI 沙箱无法证明 daemon 断网”的记录原因）。

因此，**在本机输入不齐的前提下执行任何 build 都必然产生 registry 请求**，与“绝对禁止网络/registry”冲突。本轮选择不执行，并把这一判断写成本报告的一部分，而不是拿一次越界日志充数。

补充说明（`--network=none` 的语义后果）：即使本机有完整 `.apk` 文件并假设能通过 `--add-host` 指向本地仓库，`--network=none` 的构建步骤也无法访问任何网络仓库；离线安装只能走 `file://` 本地仓库，而 `Dockerfile.goreleaser` 的 `apk add` 没有 `--repository` 参数，也不读取外部仓库变量。也就是说：**要么基础镜像本身已含这些包，要么必须改 Dockerfile**。本轮拒绝为过门禁改生产 Dockerfile（见第 6 节）。

## 5. 离线 APK repository/context 构造尝试

按任务要求，在输入不齐时尝试“只用仓库内或本机已有缓存构造可审计的离线 APK repository/context”。尝试与结果：

### 5.1 尝试一：本机 apk 缓存/归档 → 失败

- 搜索 `*.apk`、`APKINDEX*`、`var/cache/apk`、buildkit cache mount：全部为空（见 3.4）。
- 结论：**没有可审计的包归档来源**，不能凭空生成仓库。

### 5.2 尝试二：从本机 Alpine 3.21.3 快照重打包 → 覆盖不足

快照 `9835f19f8aba…`（nginx 应用镜像）的 `/lib/apk/db/installed` 对 10 个必需包的覆盖：

| 包 | 状态 |
|---|---|
| `ca-certificates` | PRESENT（20241121-r1） |
| `tzdata` | PRESENT |
| `curl` | PRESENT（8.12.1-r1） |
| `zstd-libs` | PRESENT |
| `libedit` | PRESENT（20240808.3.1-r0） |
| `su-exec` | **MISSING** |
| `libpq` | **MISSING** |
| `lz4-libs` | **MISSING** |
| `krb5-libs` | **MISSING** |
| `libldap` | **MISSING** |

仅 5/10 覆盖。即使把这 5 个重打包成 `.apk`（需自建 `.PKGINFO`、签名或 `--allow-untrusted`），也缺 5 个，且该快照不是纯净基础镜像。**不能构成正式输入。**

### 5.3 尝试三：跨版本镜像“借用”包 → 版本不符且仍缺包

| 来源镜像 | Alpine | 命中 |
|---|---|---|
| `postgres:18.1-alpine3.23` | 3.23.3 | `zstd-libs 1.5.7-r2`、`lz4-libs 1.10.0-r0`、`krb5-libs 1.22.1-r0`、`libldap 2.6.10-r0`、`libedit 20251016.3.1-r0`、`tzdata 2025c-r0`；缺 `su-exec`、`curl`、`ca-certificates`；`libpq` 仅在 `/usr/local/lib`（源码安装，不在 apk 库） |
| `redis:7-alpine` | 3.22.8 | 仅 `tzdata` |

这些是 Alpine **3.22/3.23** 构建，放到 3.21 musl/依赖组合上会产生非正式的运行时，属于“用候选输入拼装”，按约束排除。并且 `su-exec` 在本机所有镜像都不存在。

### 5.4 尝试结论

**无法用本机缓存构造出可审计、且属于 Alpine 3.21 正式包集的离线 APK 仓库。** 本轮不生成伪造仓库、不改 Dockerfile、不用 3.22/3.23 包冒充 3.21。

## 6. 生产 Dockerfile 评估

- 未发现可移植的、正式合理的缺陷：`Dockerfile.goreleaser` 的 `ARG ALPINE_IMAGE/POSTGRES_IMAGE` 已允许在不改文件的情况下替换基础镜像；包清单与 `HEALTHCHECK`/entrypoint 需要一致（`curl`、`su-exec` 均在清单内）。
- 唯一“为离线而改”的候选是把 `apk add` 改成 `--repository file://…` 或把包复制进镜像，这属于**降低可维护性/改变正式构建路径**，且本机无包可复制。按任务要求**不做**。
- 结论：**零 Dockerfile 改动**。缺口是环境输入缺口，不是代码缺陷。

## 7. 精确缺失输入清单

| # | 缺失项 | 精确名称/标识 | 本机现状 | 是否可由本机现有物替代 |
|---|---|---|---|---|
| 1 | 运行时基础镜像 | `docker.io/library/alpine:3.21`（BuildKit 记录的摘要 `sha256:bc21487101ae47172509130ee1092cc273a831968d64b617776d1f69c81e42ab`；层 `sha256:26089ff1…` 3.97 MB） | 镜像库无 tag/摘要；无 blob | 否（3.21.3 快照是 nginx 应用镜像） |
| 2 | pg-client 基础镜像 | `docker.io/library/postgres:18-alpine`（摘要 `sha256:ff64c9e3bdf8e2120107d3559de8db314e8305f7e38c5105903c6295876738ff`、`sha256:0115267ab5a509022df9319c77be365cef335adb71556c75f60f5360ee247e71`） | 镜像库无 tag/摘要；无 blob | 否（`postgres:18.1-alpine3.23` 是不同 tag/发行版；`postgres:17-alpine` 版本不符） |
| 3 | Alpine 3.21 APK 索引 | `v3.21/main/x86_64/APKINDEX.tar.gz`、`v3.21/community/x86_64/APKINDEX.tar.gz`、`v3.21/main/aarch64/APKINDEX.tar.gz`、`v3.21/community/aarch64/APKINDEX.tar.gz` | 0 份 | 否 |
| 4 | APK 包归档（双架构） | `ca-certificates`、`tzdata`、`curl`、`su-exec`、`libpq`、`zstd-libs`、`lz4-libs`、`krb5-libs`、`libldap`、`libedit` + 传递依赖（如 `musl`、`libssl3/libcrypto3`、`nghttp2-libs`、`brotli-libs`、`c-ares`、`libidn2`、`libpsl`、`libunistring`、`zlib`、krb5 相关库等） | 0 份 | 否（仅 `su-exec` 本机全无） |
| — | 静态二进制（amd64/arm64） | 见 2.3 | **已有**，摘要已核 | — |
| — | `deploy/docker-entrypoint.sh` | 778 字节 | **已有** | — |
| — | buildx 双架构构建器 | `desktop-linux`，BuildKit 0.34.0 | **已有** | — |

说明：`bc2148…` 与两个 `postgres:18-alpine` 摘要取自本机 pull 记录；离线无法确认每个摘要具体对应哪个平台 manifest（记录中 `alpine:3.21` 只出现一个摘要，而正式发布需要 amd64 与 arm64 两份）。提供输入时应同时给出**双架构**的 manifest 摘要。

## 8. 解除缺口的最小路径（供外部执行）

任选其一，均不需要改生产 Dockerfile：

1. **CI 正常路径**：在可联网的 CI 上执行 GoReleaser（`release.yml`），由 CI 完成两架构构建、manifest 合并与 smoke —— T16 的“正式镜像”证据应以 CI 产物为准。
2. **本地预置镜像**：在有网环境执行 `docker pull alpine:3.21` 与 `docker pull postgres:18-alpine`，并用 `docker save` 归档带双架构摘要；随后在断网机器 `docker load`，再以 `--pull never --network none` 构建。
3. **完全离线构建**：除 1、2 外，还必须提供第 7 节第 3、4 项（3.21 双架构 APK 索引与包），并以 `file://` 本地仓库形式注入；由于现有 `apk add` 不读取外部仓库，这一条需要运维在基础镜像预置阶段完成（例如预置一个“已装好依赖的 alpine:3.21 衍生基座”并作为 `ALPINE_IMAGE` 传入），属于环境方案而非生产 Dockerfile 修改。

到齐后，建议的验证序列（本轮因输入缺失未执行）：

```
docker buildx build --platform linux/amd64 --pull=false --network=none \
  --build-arg ALPINE_IMAGE=… --build-arg POSTGRES_IMAGE=… \
  -f Dockerfile.goreleaser -t <tag>-amd64 <ctx>
# 同 arm64
docker run --pull never --network none … ; curl /health
```

## 9. 证据索引

| 内容 | 位置 |
|---|---|
| 上一轮正式构建失败（apk exit 10 / 外层 1） | `/private/tmp/v06-t16t17-verify.66665/formal.log` |
| 上一轮 Alpine 探针（层 `26089ff1…` 3.97 MB） | `/private/tmp/v06-t16t17-verify.66665/alpine.log` |
| 上一轮 PostgreSQL 探针（层 `fb122fe7…` 113 MB 等） | `/private/tmp/v06-t16t17-verify.66665/pg.log` |
| 上一轮 arm64 上下文 | `/private/tmp/v06-t16t17-verify.66665/formal-ctx/` |
| 双架构冻结二进制 | `/private/tmp/v06-integrated-gate.0zlbi8hc/package-check/` |
| 台账 T16 状态与镜像失败记录 | `docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/task-evidence.md`（T16 行、2026-11-28 “T16、T17 正式镜像构建失败及网络越界”） |
| 发布计划中的基础镜像缺失结论 | `V06_RELEASE_EXECUTION_PLAN.md` 第 5 节 |

## 10. 声明

- 本轮唯一新增文件为根目录本报告；未修改任何代码、配置、台账、manifest、frontend 或 tools。
- 未 commit / push / deploy / reset / clean。
- 未发生任何网络访问、镜像 pull 或 registry 请求；所有容器运行均为 `--pull never --network none` 且只读挂载。
- **T16 镜像缺口仍在**；“正式通过”需要第 7 节第 1–4 项输入到齐后重跑构建与 smoke。
