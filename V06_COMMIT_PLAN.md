# V06 提交分层计划（v0.4.5 候选）

**基线**：`feat/v06-on-v0317` @ `604dea1f1`
**分类依据**：`V06_STAGING_MANIFEST.tsv`（443 include / 115 exclude）
**结论**：推荐 **6 个原子提交**，每层都用「干净 HEAD 快照 + 该层文件集」实测过 `go build` / `go vet`（default、unit、integration 三种 tag）。
**约束**：本文件只是计划。未执行任何 `git add/commit/tag/push/reset/clean`；未改动生产源码、manifest、task-evidence。

---

## 0. 实测矩阵（决定分层方式的事实依据）

在 `/tmp/v06lay/base`（`git archive HEAD` 的干净快照）上逐层叠加文件，结果：

| 场景 | `go build ./...` | `vet` | `vet -tags unit` | `vet -tags integration` |
|---|---|---|---|---|
| 空 HEAD 基线 | PASS | PASS | PASS | PASS |
| 全部 443 include（后端 376 文件） | PASS | PASS | PASS | PASS |
| 仅 10 个配置/设置生产文件（L2） | PASS | PASS | PASS | PASS |
| 80 个运行时生产文件，**不含**测试 | PASS | **FAIL** | **FAIL** | **FAIL** |
| 80 个运行时生产文件 + 7 个协同测试 | PASS | PASS | PASS | PASS |

由此得到三条硬事实：

1. **manifest 是完整的**：全 include 集构建与三种 vet 门禁全绿；不存在「整个 443 文件集缺文件」的情形。
2. **后端不能按业务域切成更多层**：Grok 目录刷新依赖 `upstream_models.go`、`openai_gateway_service.go`、`gateway_service.go`、`ratelimit_service.go`、`image_billing_count.go`；任何只取 「grok_*.go」 的子集都会 `undefined`。按域再切会产生 5 个以上无法单独构建的提交。
3. **中间态 `go build` 绿、`vet` 红**：`go vet` 会编译 `_test.go`，而 handler/service 的 mock 依赖被重命名的仓储方法（`ResetQuotaUsedAndClearRateLimitCooldown`）。因此 L3 必须携带 7 个协同测试文件，否则每个中间提交都过不了 vet。

**迁移不需要单独一层**：`260–268`、`279–282` 已在历史里（`cfbaee491`、`f2e89eee6`、`f932e5c67` 等），工作区对迁移文件零改动。这也解释了 `V06_CANDIDATE_INVENTORY.md` 里「Migrations: 0」的说法——指本次候选**不新增**迁移，而不是迁移不存在。

`TestDeployConfigExampleLoadsWithV06Defaults`（config）与 `TestFrontendBuiltinPlatformCatalogInSync`（service，字节比对 `frontend/src/constants/platformCatalog.builtin.json`）已在当前工作树实测通过：`ok …/internal/config 0.404s`、`ok …/internal/service 1.027s`。前者要求 L2 的 `deploy/config.example.yaml` 与 `config.go` 同提交；后者要求后端平台目录与前端生成物在任何一层都保持同步——它们都已在 HEAD 实现，本候选不改生成物，所以不构成额外耦合。

---

## 1. 分层总览

| # | 提交信息 | 文件数 | 依赖 | 可构建 |
|---|---|---|---|---|
| L1 | `chore(release): 暂存清单校验与密钥扫描门禁` | 6 | — | 不涉及 Go 构建 |
| L2 | `feat(config): 设置与配置契约（Grok 默认上游、token 刷新、额度 flusher）` | 12 | L1 | build + 3×vet 绿 |
| L3 | `feat(grok): Grok 运行时、目录刷新与网关多平台路由` | 87（80 生产 + 7 测试） | L2 | build + 3×vet 绿 |
| L4 | `test(v06): 补齐 v0.4.5 后端回归用例` | 278 | L3 | build + 3×vet 绿 |
| L5 | `feat(frontend): 平台目录、Grok 诊断、账号过滤与统一错误视图` | 37 | L3 | `vue-tsc` + vitest 绿 |
| L6 | `docs(v06): v0.4.5 发布说明、证据归档与暂存清单` | 23 | L1–L5 | 不涉及构建 |

合计 6 + 12 + 87 + 278 + 37 + 23 = **443**，与 manifest include 完全一致（脚本会做自检，未归类即报错）。

---

## 2. 精确清单（可复现生成）

把下面这段存成 `/tmp/v06plan/bucket.py` 并执行，会在 `/tmp/v06plan/` 下生成 8 个清单文件；它在末尾自检「每个 include 路径恰好落进一层」，不匹配直接 `SystemExit`。

```python
import csv, os, sys
R = '/Users/mac/Documents/Dev/sub2apis-v06-v0317'
OUT = '/tmp/v06plan'
os.makedirs(OUT, exist_ok=True)
rows = [r for r in csv.reader(open(f'{R}/V06_STAGING_MANIFEST.tsv'), delimiter='\t')][1:]
inc = [r[2] for r in rows if r and r[0] == 'include']

# L2：配置/设置契约（实测：这 10 个文件自成可构建闭包）
L2_GO = """backend/internal/config/config.go
backend/internal/handler/dto/settings.go
backend/internal/handler/admin/setting_handler.go
backend/internal/service/setting_service.go
backend/internal/service/settings_view.go
backend/internal/service/channel.go
backend/internal/service/domain_constants.go
backend/internal/service/grok_mapping_settings.go
backend/internal/service/account_grok.go
backend/internal/repository/setting_repo.go""".split()
L2 = L2_GO + ['deploy/config.example.yaml', 'backend/go.mod']

# L3 必须携带的协同测试：少了它们中间态 vet 红（mock 方法重命名）
MUST = """backend/internal/handler/ops_error_logger_test.go
backend/internal/server/api_contract_test.go
backend/internal/service/account_service_delete_test.go
backend/internal/service/account_test_service_grok_test.go
backend/internal/service/gateway_multiplatform_test.go
backend/internal/service/gemini_multiplatform_test.go
backend/internal/service/ratelimit_session_window_test.go""".split()

L1 = [p for p in inc if p.startswith('tools/') or p in ('Makefile', '.gitignore')]
L3 = [p for p in inc if p.startswith('backend/') and p.endswith('.go')
      and not p.endswith('_test.go') and p not in L2]
L4 = [p for p in inc if p.startswith('backend/') and p.endswith('_test.go') and p not in MUST]
L5 = [p for p in inc if p.startswith('frontend/')]
assigned = set(L1) | set(L2) | set(L3) | set(MUST) | set(L4) | set(L5)
L6 = [p for p in inc if p not in assigned]   # 余项：docs/、deploy/QUOTA_JOURNAL.md、根报告、清单、执行计划

layers = {'L1': L1, 'L2': L2, 'L3': L3, 'L3-must-tests': MUST,
          'L4': L4, 'L5': L5, 'L6': L6}
for k, v in layers.items():
    open(f'{OUT}/{k}.txt', 'w').write('\n'.join(sorted(v)) + '\n')
    print(k, len(v))

seen = {}
for k, v in layers.items():
    for p in v:
        seen.setdefault(p, []).append(k)
dup = {p: k for p, k in seen.items() if len(k) > 1}
missing = sorted(set(inc) - set(seen))
bogus = sorted(p for p in seen if p not in inc)
if dup or missing or bogus:
    sys.exit(f'dup={dup} missing={missing} bogus={bogus}')
print('OK', sum(len(v) for v in layers.values()), '/', len(inc))
```

预期输出：`L1 6 / L2 12 / L3 80 / L3-must-tests 7 / L4 278 / L5 37 / L6 23`，最后 `OK 443 / 443`。

> `L3` 与 `L3-must-tests` 在**同一个提交**里 add，`git add` 可一次传两个清单。

各层实际内容（摘要，逐路径以清单文件为准）：

- **L1**：`Makefile`、`.gitignore`、`tools/secret_scan.py`、`tools/verify_staging_manifest.py`、`tools/test_secret_scan.py`、`tools/test_verify_staging_manifest.py`。注意 `tools/__pycache__/` 已被 manifest 归为 `exclude build-cache`，**不要** add。
- **L2**：上面 10 个 Go 文件 + `deploy/config.example.yaml` + `backend/go.mod`（`validator/v10` 由 indirect 升为 direct）。
- **L3**：`backend/` 下 80 个非测试 `.go`（含 9 个新增文件：`grok_ac63_capacity.go`、`grok_ac63_stream_idle.go`、`grok_catalog_refresh.go`、`grok_model_quota_block.go`、`grok_spending_reauth.go`、`grok_sticky_affinity.go`、`grok_team_rate_limit.go`、`openai_gateway_grok_chat_image_tools.go`、`openai_gateway_grok_model_input.go`）+ 7 个协同测试。
- **L4**：其余 278 个 `_test.go`（183 新增 + 95 修改）。
- **L5**：27 个修改的前端源文件（含 `frontend/src/i18n/{index.ts,locales/en.ts,locales/zh.ts}`）+ 10 个新增 `.spec.ts`。
- **L6**：`deploy/QUOTA_JOURNAL.md`、`docs/upstream-sync/V06-…/` 15 个文件（含 13 个 evidence）、5 个根报告（`V06_FINAL_LOCAL_STATUS.md`、`V06_BUILD_TEST_RESULTS.md`、`V06_CANDIDATE_INVENTORY.md`、`V06_FORMAL_IMAGE_OFFLINE_REPORT.md`、`V06_FRONTEND_REFLOW_REVIEW.md`）、`V06_STAGING_MANIFEST.tsv`、`V06_RELEASE_EXECUTION_PLAN.md`。本文件（`V06_COMMIT_PLAN.md`）与 `V06_RELEASE_NOTES_v0.4.5.md` 建议一并放这里，共 25 个。

**排除项（不得进入任何提交）**：`.v06-ac100/`、`.v06-ac79/`、`.v06-t21/`、`.v06-t33-ac95/`、`.v06-verify/`（共 113 路径）、`tools/__pycache__/`、`AUDIT_V06_T16_QUOTA_REGISTRATION.md`。这些在 manifest 里是 `exclude`，`verify_staging_manifest.py` 会拦下「exclude 却出现在 git status 根层未分类」的情况。

---

## 3. 逐层执行

通用前置（离线、可重复）：

```bash
cd /Users/mac/Documents/Dev/sub2apis-v06-v0317
export GOFLAGS=-mod=mod GOPROXY=off GOCACHE=/tmp/v06lay/gocache
S=/tmp/v06plan     # 上面 bucket.py 的输出目录
```

`git --literal-pathspecs add --pathspec-from-file=` 可避免通配符被二次解释。

### L1 — `chore(release): 暂存清单校验与密钥扫描门禁`

```bash
git --literal-pathspecs add --pathspec-from-file=$S/L1.txt
git commit -F- <<'MSG'
chore(release): 暂存清单校验与密钥扫描门禁

- 新增 tools/verify_staging_manifest.py：root 层未分类路径、exclude 误用于已跟踪文件、关键 include 缺失三类校验
- 新增 tools/secret_scan.py worktree 模式与两条自测
- Makefile 增加 secret-scan-tracked / secret-scan-test / verify-staging-manifest 目标
- .gitignore 放行 docs/upstream-sync/ 与其证据目录
MSG
```

验证：

```bash
python3 -m unittest tools/test_secret_scan.py tools/test_verify_staging_manifest.py
make secret-scan
```

回滚点：`git revert <L1>` —— 纯工具链，不与业务代码耦合；注意 revert 后 `make secret-scan` 行为退回旧实现。

### L2 — `feat(config): 设置与配置契约`

```bash
git --literal-pathspecs add --pathspec-from-file=$S/L2.txt
git commit -F- <<'MSG'
feat(config): Grok 默认上游、token 刷新与额度 flusher 配置契约

- settings DTO/视图/service/repo 贯通 grok_default_base_url_mode 等新字段
- deploy/config.example.yaml 补齐 token_refresh 六项（candidate_page_size=200、provider_concurrency=4、provider_qps=2、provider_failure_threshold=3、attempt_timeout_seconds=15、cycle_timeout_seconds=240）
- go.mod：validator/v10 由 indirect 提升为 direct（platform_validation.go 直接引用）
MSG
```

验证（此层无测试文件，用既有测试证明旧行为未破）：

```bash
cd backend
go build ./...
go vet ./...
go vet -tags unit ./...
go vet -tags integration ./...
go test ./internal/config -run 'TestDeployConfigExampleLoadsWithV06Defaults' -count=1
go test ./internal/service -run 'TestFrontendBuiltinPlatformCatalogInSync' -count=1
```

回滚点：`git revert <L2>` —— 必须与 L3 一起回退，否则 L3 引用的字段消失。

### L3 — `feat(grok): Grok 运行时与网关路由`

```bash
git --literal-pathspecs add --pathspec-from-file=$S/L3.txt \
                               --pathspec-from-file=$S/L3-must-tests.txt
git commit -F- <<'MSG'
feat(grok): Grok 目录刷新、配额阻断、粘性亲和与多平台网关路由

- 9 个新增运行时文件：容量(AC63)、流空闲、目录刷新、模型额度阻断、花费重授权、粘性亲和、团队限流、chat/image 工具桥、模型输入改写
- 网关/上游/计费/限流协同改动；仓储方法重命名 ResetQuotaUsedAndClearRateLimitCooldown
- 随附 7 个协同测试：mock 接口、ops 错误日志、API 契约
MSG
```

验证（这是唯一 build 绿但 vet 可能红的层，必须跑全三种 tag）：

```bash
cd backend
go build ./...
go vet ./... && go vet -tags unit ./... && go vet -tags integration ./...
go test ./internal/service -run 'Grok|Quota|Sticky|Catalog' -count=1
```

回滚点：`git revert <L3>` 会连带 7 个测试一起撤，单独回滚安全；但若 L4 已提交，需先 revert L4。

### L4 — `test(v06): 补齐后端回归用例`

```bash
git --literal-pathspecs add --pathspec-from-file=$S/L4.txt
git commit -m "test(v06): 补齐 v0.4.5 后端回归用例（278 个文件）"
```

验证（纯测试，不加生产代码，应全绿；43/48 包为已知基线）：

```bash
cd backend
go build ./... && go vet ./... && go vet -tags unit ./...
go test ./... -count=1
```

回滚点：`git revert <L4>` 只删测试，零生产影响。

### L5 — `feat(frontend): 平台目录与 Grok 诊断`

```bash
git --literal-pathspecs add --pathspec-from-file=$S/L5.txt
git commit -F- <<'MSG'
feat(frontend): 平台目录选择、Grok 诊断面板、账号过滤与统一错误视图

- 账号创建/编辑弹窗接入 Grok 上游模式与诊断；账号表新增用量/重授权状态
- 分组编辑支持视频价格、每千次搜索价、模型清单配置
- 对话框焦点陷阱与向导步骤焦点修复；i18n 新增 28/27 条中英文案
- 新增 10 个 Vitest spec
MSG
```

验证：

```bash
cd frontend
pnpm typecheck
pnpm test:run      # 期望 229 文件 / 1336 项
pnpm build
```

回滚点：`git revert <L5>` —— 前端独立，后端接口字段在 L2 已存在，回退后旧 UI 仍可工作（新字段被忽略）。

### L6 — `docs(v06): 发布说明与证据归档`

```bash
git --literal-pathspecs add --pathspec-from-file=$S/L6.txt
git --literal-pathspecs add V06_COMMIT_PLAN.md V06_RELEASE_NOTES_v0.4.5.md
git commit -F- <<'MSG'
docs(v06): v0.4.5 发布说明、迁移台账与验收证据归档

- 迁入 docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/（preflight/回滚、逐卡台账、13 份证据）
- QUOTA_JOURNAL.md：补备份/恢复流程与回滚前受控直写校验
- 根报告 5 份 + 暂存清单 V06_STAGING_MANIFEST.tsv
MSG
```

验证：

```bash
make verify-staging-manifest   # 提交后 root 层只剩已分类文件
make secret-scan
git diff --check
```

回滚点：`git revert <L6>` 只删文档与清单。

---

## 4. 提交间依赖与不可拆理由

```
L1 ──► L2 ──► L3 ──► L4
              └────► L5
L1..L5 ──────► L6
```

- **L2 → L3 单向强依赖**：L3 引用的 `GrokDefaultBaseURLModeCLI` 定义在 `grok_mapping_settings.go`（L2），`account.GetGrokBaseURLOr` 在 `account_grok.go`（L2）。L2 缺 `grok_mapping_settings.go` 时实测报 `setting_service.go:3152: undefined: GrokDefaultBaseURLModeCLI`；缺 `account_grok.go` 时报 `undefined: account.GetGrokBaseURLOr`。**这两个文件一度被漏掉**，是本层唯一踩过的坑。
- **L3 → L4**：L4 的 278 个测试引用 L3 的重命名方法与新类型。反向不成立，所以 L4 可以在 L3 之后任意时刻提交。
- **L5 对 L3 无编译依赖**，但 `frontend/src/api/admin/settings.ts` 读 L2 新增的字段名；先 L2 再 L5 可保证契约一致。
- **为什么后端不能切成「迁移 / Grok / 额度 / 网关」四层**：迁移已全在历史中（无改动可提交）；Grok 运行时是跨文件符号闭包，抽掉任何一块都会 undefined。实测把 80 文件切成两半时，第二半单独 `go build` 必红。硬拆只会得到若干不可构建的中间提交。
- **为什么 L3 必须带 7 个测试**：`go vet` 编译测试文件，handler 的 `ops_error_logger_test.go` 依赖 `writer.buf` 结构，service 的 mock 实现被重命名的仓储接口。只提生产代码的中间态 `go build` 通过、`vet` 三种模式全红。

---

## 5. 提交后的收尾检查

```bash
git status --porcelain            # 期望只剩 .v06-* / __pycache__ / AUDIT 草稿等 exclude 项
make secret-scan verify-staging-manifest
cd backend && GOFLAGS=-mod=mod GOPROXY=off go build ./... && go vet ./...
cd ../frontend && pnpm typecheck && pnpm test:run
```

`backend/cmd/server/VERSION` 保持 `0.3.17` 不动——发布版本的唯一来源是 tag，CI 在构建时写入。手改会与 CI 冲突。

---

## 6. 正式发布前仍缺的签核

以下不属于提交分层能解决的范围，列出以免把「本地全绿」误读成「可发布」：

1. **密钥扫描放行审批**：3 条 Google OAuth `client_secret` 的 allowlist 条目需要书面批准（`tools/secret_scan.py` 的 `ALLOWED_FINDINGS`）。
2. **生产副本迁移演练**：260/264/266 涉及数据清理，需在副本上记录耗时、空间与回滚路径；T17/T19 台账明确此项未做。
3. **真实环境联验**：真实供应商四模式（AC41）、真实 OAuth/SSO（AC38）、视频代理与 WS、多实例 flusher 故障切换。
4. **CI 机密与镜像**：`release.yml` 的 amd64+arm64 构建机密；arm64 曾因 Alpine APK 索引缺失失败，需在 CI 环境复验。
5. **观察窗口**：迁移后额度与计费的双写/回放观察期。
6. **发布授权与 tag 名确认**：默认 `v0.4.5`，需人工确认后打 tag。
7. **无障碍真机复核**：390×844 / 200% 缩放在 jsdom 中无法证伪，需真机。
