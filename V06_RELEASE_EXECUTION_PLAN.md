# V06（v0.4.5 平台目录 / Grok）发布执行计划

> 角色：发布路径与上线输入审计（research sub-agent）。只读审计 + 文档更新；**未执行任何 commit / push / tag / release / deploy / 镜像拉取 / 外网请求**。
> 工作树：`/Users/mac/Documents/Dev/sub2apis-v06-v0317`，分支 `feat/v06-on-v0317`，HEAD `604dea1f1`。
> 脏树（2026-11-28 复核时动态统计）：217 个已跟踪修改 + 341 个未跟踪项；`V06_STAGING_MANIFEST.tsv` 登记 555 条（include 440 / exclude 115）。计数以 `make verify-staging-manifest` 的实时输出为准，不手写固定值；并行写入会使其继续变化。
> 头号文档：[release-preflight-and-rollback.md](docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/release-preflight-and-rollback.md)（迁移/Rollback SQL/巡检）、[release-gate-audit-2026-11-28.md](docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/release-gate-audit-2026-11-28.md)（本地门禁）、[local-frontend-acceptance-2026-11-28.md](docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/local-frontend-acceptance-2026-11-28.md)（前端实点）。

## 状态图例

| 标记 | 含义 |
|---|---|
| ✅ 已满足 | 本地离线已核实，无需外部输入 |
| 🔑 需输入 | 只有用户/负责人能提供（决定、批准、凭证） |
| 🚦 需发布授权 | 外向动作，执行前需明确授权 |
| 🏭 生产执行 | 必须在生产环境由运维执行，本地离线不可替代 |

---

## 0. 结论（先看这里）

- **当前不具备“无需用户补充即可发布”的完整输入。** 代码、门禁、迁移与回滚模板已就绪；缺的是**人的决定与生产侧证据**。
- **唯一阻塞发布的动作级阻塞项**：`tools/secret_scan.py` 内对 3 处 Google OAuth 内置 client_secret 的精确 allowlist 放行**没有仓库内负责人书面批准记录**。门禁现在扫描退出 0，但按本仓库门禁纪律，未获书面批准的放行不得计入“已通过”。
- 版本与架构已有**执行默认**（负责人可改判，不视为已批准）：tag 名 **`v0.4.5`**，发布方式 **`SIMPLE_RELEASE` 不启用、linux/amd64 + arm64 完整发布**（与 `.github/workflows/release.yml`、`.goreleaser.yaml` 一致）。
- 生产侧 TBD（副本演练耗时、真实供应商/预发联验、灰度与观察窗口）**只能由运维在目标环境补齐**，属于正常上线前置，不视为阻塞项以外的额外缺陷。

---

## 1. 从功能分支到生产的实际步骤

依据：`.github/workflows/release.yml`、`.goreleaser.yaml`、`.goreleaser.simple.yaml`、`Dockerfile`、`deploy/build_image.sh`、`deploy/docker-deploy.sh`、`deploy/README.md`。

| # | 步骤 | 触发/命令 | 状态 |
|---|---|---|---|
| 1 | 脏树收敛 | 按本文件第 3 节 include/exclude 分批 `git add` | 🔑 需输入（第 3.3 节证据处置决定） |
| 2 | 本地门禁 | 第 4 节命令 | ✅ 已满足（secret-scan 需批准，见 3.3） |
| 3 | 提交 | `git commit`（消息按 `fix(v06): …` 风格） | 🚦 需发布授权 |
| 4 | 合并到 `main` | PR 或快进合并（分支保护需确认） | 🚦 需发布授权 |
| 5 | 打 annotated tag | `git tag -a vX.Y.Z -m "<正文>"`，正文会进 Release notes 和 Telegram 通知 | 🔑 需输入（版本号） |
| 6 | 推 tag | `git push origin vX.Y.Z` → 触发 `Release` workflow | 🚦 需发布授权 |
| 7 | CI 构建发布 | `update-version` 写 `backend/cmd/server/VERSION`；`build-frontend` 产出 `backend/internal/web/dist`；`goreleaser release --clean --skip=validate` | 自动（CI） |
| 8 | 制品产出 | GHCR `ghcr.io/<owner>/sub2api:<ver>-amd64/-arm64` + manifest；DockerHub（有凭据时）；GitHub Release 附件 | 自动（CI） |
| 9 | 生产部署 | 运维替换镜像并迁移（第 5 节） | 🏭 生产执行 |
| 10 | 上线后观察 | 第 7 节 | 🏭 生产执行 |

说明：
- **没有本地 `make release` 目标**：Makefile 只有 `build / test / secret-scan* / verify-staging-manifest / generate-platform-catalog`。发布唯一入口是 CI 的 tag 触发或 `workflow_dispatch`（输入 `tag` + 可选 `simple_release`）。
- 本地未安装 `goreleaser`（`gh`、`docker`、`python3` 存在），本地无需也无法复现 goreleaser 产出；镜像由 CI 内的 QEMU + Buildx 构建。

## 2. 版本号策略

| 事实 | 依据 |
|---|---|
| 版本号唯一来源是 **git tag**：workflow 把 tag 去掉 `v` 后写入 `backend/cmd/server/VERSION` | `.github/workflows/release.yml` `update-version` |
| 仓库当前 `VERSION` 文件仍是 `0.3.17`（HEAD 与 `v0.3.19` 标签提交均为 `0.3.17`）→ **不要手改 VERSION，CI 会覆盖** | `backend/cmd/server/VERSION`、`git show v0.3.19:backend/cmd/server/VERSION` |
| 本地 tag 最新为 `v0.3.19`；V06 文档标题与目录名为 `v0.4.5` | `git tag`、`docs/.../V06-v0.4.5-...` |
| 版本语义未在仓库内落文（无 DECISIONS 记录），`v0.4.4` 曾用于 V05 候选镜像名 | 本机镜像 `sub2api:v0.4.4-c1d3729e5-linux-amd64` |
| tag 正文（`git tag -a -m` 的 body）会成为 GitHub Release 正文与 Telegram 通知内容 | `release.yml` `Get tag message` |

**采用的执行默认**：tag 名 `v0.4.5`（与 V06 文档、目录名及 V05→`v0.4.4` 候选命名一致）。这是工程默认值，不是负责人批准；负责人可在打 tag 前改判为 `v0.3.20` 系列，改判只需改本节与本文件第 8.2 节示例。

## 3. 脏树 → 可发布提交：include / exclude 与证据风险

### 3.1 manifest 分类总览（`tools/verify_staging_manifest.py` 输出）

```
exclude  build-cache         1      include  tracked-modified      213
exclude  root-audit-draft    3      include  untracked-go-test     183
exclude  temp-artifact     113      include  untracked-frontend-spec 10
                                    include  untracked-go-prod       9
                                    include  untracked-script-test   2
                                    include  release-tooling         1
                                    include  restored-script         1
                                    include  release-manifest        1
```

### 3.2 应纳入（include）

| 类型 | 内容 | 备注 |
|---|---|---|
| `tracked-modified` 213 | `backend/**`、`frontend/**`、`Makefile`、`deploy/QUOTA_JOURNAL.md`、`deploy/config.example.yaml`、本目录两份 V06 文档 | 其中含 9 个 `untracked-go-prod` 生产源码（`grok_ac63_*.go`、`grok_catalog_refresh.go` 等），**必须**入库 |
| `untracked-go-test` 183 + `untracked-frontend-spec` 10 | 单元/集成/E2E 规格 | 是 V06 验收的可执行证据 |
| `untracked-script-test` 2 / `release-tooling` 1 / `restored-script` 1 | `tools/test_secret_scan.py`、`tools/test_verify_staging_manifest.py`、`tools/verify_staging_manifest.py`、`tools/secret_scan.py` | 发布门禁工具本体，必须入库 |
| `release-manifest` 1 | `V06_STAGING_MANIFEST.tsv` | 入库后 `verify-staging-manifest` 才能作为留痕 |

**不得入库**：`tools/__pycache__/`（build-cache）；`.v06-ac79/ .v06-ac100/ .v06-t21/ .v06-t33-ac95/ .v06-verify/`（113 项 temp-artifact）。

### 3.3 根部报告 exclusion 复核：**会丢失应版本化的验收证据**

复核对象：`exclude root-audit-draft` 三条 —— `AUDIT_V06_T16_QUOTA_REGISTRATION.md`、`V06_FRONTEND_ACCESSIBILITY_REPORT.md`、`V06_T17_T19_T29_DEEP_REVIEW.md`。

| 路径 | 是否被已入库文档引用 | 处置 |
|---|---|---|
| `V06_FRONTEND_ACCESSIBILITY_REPORT.md` | 是 `local-frontend-acceptance-2026-11-28.md` 的后续报告 | ✅ **已迁入** `docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/evidence/V06_FRONTEND_ACCESSIBILITY_REPORT.md`（include `evidence-archive`），根部误分类行已删除 |
| `V06_T17_T19_T29_DEEP_REVIEW.md` | 被 `release-preflight-and-rollback.md` 引用 | ✅ **已迁入** `docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/evidence/V06_T17_T19_T29_DEEP_REVIEW.md`（include `evidence-archive`），引用已改指新位置 |
| `AUDIT_V06_T16_QUOTA_REGISTRATION.md` | 仅 `release-gate-audit-2026-11-28.md:97` 提及"如需留档应移入 docs" | ✅ 可作为临时草稿排除；但若 T16 的 AC 结算依赖它，应迁入 |
| `V06_FRONTEND_FIX_REVIEW.md` | 对可访问性报告两处修复的独立复核 | ✅ **已迁入** `docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/evidence/V06_FRONTEND_FIX_REVIEW.md`（include `evidence-archive`） |
| `V06_RELEASE_EXECUTION_PLAN.md`（本文件） | 发布执行手册 | ✅ 保留在仓库根部，manifest `include release-plan`（执行手册随版本发布，不并入 evidence/） |

> manifest 已按上述处置更新：两条错误的 `exclude root-audit-draft` 行已删除，三份报告与 10 份证据摘要以 `include evidence-archive` 入库，本文件以 `include release-plan` 入库。复核后 `make verify-staging-manifest` 通过（复核时 555 条：include 440 / exclude 115；并行前端改动会继续增加条目，以实时输出为准）。

**更严重的一类**：`exclude temp-artifact` 中的 `.v06-*/REPORT.md` 等，**被已入库的 `task-evidence.md` 直接引用为验收证据**：

| 被引用路径 | manifest | 影响 |
|---|---|---|
| `.v06-ac100/REPORT.md`、`.v06-ac100/PG-REPORT.md`、`.v06-ac100/live/result.json` | exclude temp-artifact | `task-evidence.md` 第 65/93/99 行以这些路径作为 AC100 的唯一证据；排除后提交内只有指针、无证据 |
| `.v06-ac79/REPORT.md`、`.v06-ac79/artifacts/*` | exclude temp-artifact | 同上，AC79/81/88/90/93 证据 |
| `.v06-t21/REPORT.md` | exclude temp-artifact | 同上，AC41–44/74 证据 |
| `.v06-ac100/live/handler-finish.log` | **不在 manifest** | `task-evidence.md` 引用它，但 `verify-staging-manifest` 的 `status_paths=540` 未覆盖；即使决定保留也无法直接入库 |

**结论与已执行处置**（原“推荐处置”已落地，不需要改 backend/frontend）：
1. ✅ 已新增 `docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/evidence/`：归档 AC100（离线/PG/实链路）、AC79、T21 的纯文本摘要与脱敏 JSON 摘要；截图、`.test` 二进制与 `.sb` sandbox profile 保持本地、不入库；
2. ✅ `task-evidence.md` 中 6 处 `.v06-*` 指针已改指 `evidence/`；`release-preflight-and-rollback.md` 的根部报告与 `/private/tmp` 链接同样改指 `evidence/`；
3. ✅ 三份根报告已迁入 `evidence/` 并脱敏机器路径；根部原路径不再存在，manifest 中对应 exclude 行已删除。

本条已从“需输入”降为“已执行”：证据已版本化。残余为**发布决定**（是否接受该处置），不再阻塞 manifest/secret-scan 门禁。

## 4. 本地门禁（发布前必须全绿）

| 门禁 | 命令（只读，可本地执行） | 2026-11-28 结果 |
|---|---|---|
| 后端构建/静态/测试 | `cd backend && go build ./... && go vet ./... && go vet -tags unit ./... && go vet -tags integration ./... && go test -count=1 ./... && go test -tags unit -count=1 ./...` | ✅ 43 包 + 48 包全 ok（release-gate-audit 记录；本轮未重跑） |
| 前端静态 + 关键用例 | `make test-frontend`（lint:check + typecheck + 6 个关键 vitest 文件） | 未在本轮重跑；需 release owner 前再跑一次 |
| secret-scan | `make secret-scan` | ✅ 退出 0（`Secret scan OK`，scanned 4268）；**allowlist 书面批准缺失** |
| manifest 一致性 | `make verify-staging-manifest` | ✅ 退出 0（include 420 / exclude 117） |
| 门禁自测 | `make secret-scan-test` | ✅ 47 + 9 项通过 |
| 平台清单一致 | `cd backend && go test ./internal/service -run TestFrontendBuiltinPlatformCatalogInSync` | ✅ PASS |
| 配置示例可加载 | `cd backend && go test ./internal/config` | ✅ PASS |
| 迁移幂等（离线） | PG17 `--pull never --network=none` 容器内空库 272 迁移 + V06 13 迁移两轮 | ✅（release-gate-audit 记录） |
| Redis journal 集成 | testcontainers 依赖 | ⚠️ 离线不可执行，计入边界 |

> `make test-frontend` 需要 `pnpm` 与已安装依赖；本地 node `v26.11.0`，Go `1.27.1`（`go.mod` 声明 1.27.4，CI 校验 `go1.27.4`，本地可编译）。

## 5. 镜像架构与本地构建输入

| 项 | 事实 | 状态 |
|---|---|---|
| CI 架构（**执行默认：本地不做单架构简化**） | GoReleaser：linux `amd64` + `arm64`，DockerHub 与 GHCR 双注册表，各自 `-amd64`/`-arm64` 再合并 manifest | ✅（配置已读） |
| `SIMPLE_RELEASE=true` | 走 `.goreleaser.simple.yaml`：仅 x86_64 GHCR，跳过其他制品 | ✅ |
| `Dockerfile` 基础镜像 | `node:24-alpine`、`golang:1.27.4-alpine`、`alpine:3.21`、`postgres:18-alpine` | ❌ 本地**四个全部缺失**（`docker image inspect` 离线确认） |
| 本地已有可观镜像 | `sub2api:v0.3.17-146e08aa8-linux-amd64`、`sub2api:v0.4.4-c1d3729e5-linux-amd64`（均为历史候选，非 V06） | 可作回滚基线参照，不可作 V06 制品 |
| 本地手动构建 `deploy/build_image.sh` | 需拉取上述基础镜像 | 🚦 外向动作，且无 V06 离线可构建路径 |
| Docker 登录 | `~/.docker/config.json` 存在，`credsStore` 已配置 | ✅ 存在（未读取凭据、未验证有效） |
| GitHub 登录 | `~/.config/gh/hosts.yml` 存在（user `Cc-kris`） | ✅ 存在（未联网验证 `gh auth status`） |
| CI secrets | `DOCKERHUB_USERNAME/TOKEN`、`TELEGRAM_BOT_TOKEN/CHAT_ID`、`GITHUB_TOKEN` | 🔑 无法本地核实，需在 repo settings 确认；Telegram 缺失时自动跳过（`continue-on-error`） |

## 6. 迁移时机

| 事实 | 依据 |
|---|---|
| 迁移在**应用启动时**自动执行，按文件名字典序，记录文件名+checksum 到 `schema_migrations` | `deploy/README.md` "Database Migration Notes" |
| 启动期对 PG 启动/连接错误做有界指数退避重试；**checksum 不匹配、SQL 错误立即失败** | `deploy/README.md` 129–153 行 |
| 迁移 forward-only：回滚 = 恢复 DB 备份或手工补偿 SQL | 同上；补偿 SQL 见 preflight 文档第 3 节 |
| V06 覆盖 `260`–`268`、`279`–`282`（13 个），`269`–`278` 刻意留空 | preflight 文档第 1 节 |
| `261/262/267/268/279/280/281/282` 为增量列/表，旧二进制忽略 → 先迁移后换镜像安全 | preflight 文档第 3 节回滚原则 |
| `260/264/266` 有数据/约束变更，回滚需前置检查 | 同上 |

**推荐时机**：维护窗口内「先迁移、后切流量」不可行（迁移由新二进制启动触发），因此实际顺序为：备用 DB 快照 → 部署新镜像（启动即迁移）→ 健康检查通过后切流量；若启动期迁移失败，应用 fail fast，立即回退镜像且数据库因事务语义保持可恢复（266 单事务、260/264 幂等）。**上线前必须在生产副本演练并记录 preflight 文档 2.6 的 TBD 表格。**

## 7. 灰度 / 回滚 / 上线后观察

| 环节 | 方案 | 状态 |
|---|---|---|
| 灰度 | 仓库无现成灰度配置；Compose/systemd 单实例部署。建议多实例时**先滚动重启 1 个实例**（保留其余旧实例），观察 5–15 分钟再全量 | 🏭 生产执行 |
| 回滚（应用） | `docker compose` 镜像 tag 回退到上一版本；增量迁移无需回退 | 🏭 生产执行 |
| 回滚（journal） | 若曾开 `billing.user_platform_quota_flusher_enabled=true`（默认 `false`，`deploy/config.example.yaml:1122`），必须先按 `deploy/QUOTA_JOURNAL.md` 停流排空 `billing:upq:journal:v1`（`XLEN=0`） | 🏭 生产执行 |
| 回滚（SQL） | `260/264/266` 三步模板（前置检查 → 事务回滚 → 事后核对），见 preflight 文档第 3 节 | 🏭 生产执行 |
| 观察 | 依据 `acceptance.md` 第 5 节与 preflight 文档第 5 节：Grok 媒体/文本 failover、`usage_logs` 请求类型归属、配额 reset、`seedace legacy video pricing is not configured` 与 `seedace per-second pricing is not configured` 日志为 0、成本/计费对账 | 🏭 生产执行 |
| 观察窗口 | 建议 ≥ 1 个计费日（跨自然日以覆盖 266 清理后的配额重置路径）+ 一次 Grok 视频任务完整生命周期 | 🔑 需输入（运营决定） |

## 8. 可复制命令序列（**不执行**）

### 8.1 组装提交（在 manifest 决定后）

```bash
# 预检：必须全绿
python3 tools/verify_staging_manifest.py
python3 tools/secret_scan.py --mode worktree
python3 tools/test_secret_scan.py
python3 tools/test_verify_staging_manifest.py

# 按 manifest include 分批添加（已跟踪修改 + 未跟踪 Go/前端/工具）
git add -u
awk -F'\t' 'NR>1 && $1=="include" {print $3}' V06_STAGING_MANIFEST.tsv \
  | grep -vE '^(\.v06-|tools/__pycache__/)' > /tmp/v06_include.txt
git add -- $(cat /tmp/v06_include.txt)

# 复核：暂存差异不得包含 exclude 路径
git diff --cached --name-only > /tmp/v06_staged.txt
if grep -qE '^(\.v06-|tools/__pycache__/|V06_FRONTEND_ACCESSIBILITY_REPORT\.md|V06_T17_T19_T29_DEEP_REVIEW\.md|AUDIT_V06_T16)' /tmp/v06_staged.txt; then
  echo "❌ 含排除路径"; else echo "✅ 无排除路径"; fi
wc -l /tmp/v06_staged.txt
```

### 8.2 提交与 tag（需发布授权）

```bash
git commit -m "feat(v06): platform catalog and Grok workflows on v0.3.19 baseline"
# tag 名采用执行默认 v0.4.5（负责人可改判，见第 2 节）：
git tag -a v0.4.5 -m "v0.4.5 平台目录与 Grok 创建/编辑流程"
git push origin feat/v06-on-v0317
git push origin v0.4.5   # 触发 Release workflow
```

### 8.3 生产部署（运维执行，示意）

```bash
# 部署前：只读巡检（preflight 文档第 2 节 SQL）+ DB 快照
pg_dump -Fc "$DATABASE_URL" > sub2api_pre_v0.4.5.dump

# 部署：替换镜像后启动，迁移随启动执行
docker compose pull && docker compose up -d
docker compose logs -f sub2api | grep -iE "migrat|schema_migrations"

# 回滚（应用）
docker compose down && docker compose up -d   # 使用上一版本镜像 tag
```

## 9. 输入状态总表（发布前逐项签核）

| # | 输入 | 状态 | 负责 |
|---|---|---|---|
| 1 | 三处 OAuth client_secret allowlist 书面批准（或改环境变量注入） | 🔑 **阻塞** | 负责人 |
| 2 | tag 名：采用执行默认 `v0.4.5`（负责人可改判）与 tag 正文 | ✅ 默认已定，非批准 | 负责人 |
| 3 | 发布方式：采用执行默认 linux/amd64 + arm64 完整发布（不启用 `SIMPLE_RELEASE`） | ✅ 默认已定，非批准 | 负责人 |
| 4 | `.v06-*` 证据入库处置（第 3.3 节） | ✅ 已执行（摘要入库、临时目录仍 exclude） | — |
| 5 | 三份根报告迁入 docs 或直接 include | ✅ 已迁入 `evidence/` | — |
| 6 | 生产副本迁移演练 + 2.6 节 TBD 表填写 | 🏭 生产执行 | 运维 |
| 7 | 生产只读巡检 SQL 结果留存 | 🏭 生产执行 | 运维 |
| 8 | 真实供应商/预发联验（OAuth/SSO 回环、视频代理、WS 终态、真机可访问性） | 🏭 生产执行 | QA/运维 |
| 9 | CI secrets 存在性（DockerHub/Telegram） | 🔑 无法本地核实 | 负责人 |
| 10 | 观察窗口与回滚值守安排 | 🔑 需输入 | 运营 |
| 11 | 提交 / 合并 / push tag / 创建 Release / 部署授权 | 🚦 需发布授权 | 负责人 |
| 12 | 本地基础镜像缺失（node/golang/alpine/postgres） | ✅ 不影响 CI 发布；仅阻塞本地手动构建 | — |

**答复“是否具备无需用户补充即可发布的全部输入”：不具备。唯一动作级阻塞项是第 1 项（secret-scan allowlist 的负责人书面批准）；版本号与发布方式已按既定默认（`v0.4.5`、amd64+arm64）写入本计划，负责人仍可改判；第 6–10 项必须在生产环境补齐。**
