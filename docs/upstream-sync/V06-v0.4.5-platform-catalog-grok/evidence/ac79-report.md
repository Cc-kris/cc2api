# T33 AC79 目录 freshness / 套餐轮换补证（归档摘要）

来源：`.v06-ac79/REPORT.md`（exclude temp-artifact，不入库）
原始 sha256：见 [evidence-manifest.sha256](./evidence-manifest.sha256)
日期：2026-11-27 ｜ 范围：只补 `task-evidence.md` 指出的 AC79 真实缺口。
生产共享代码与 `docs/upstream-sync/` 未改；未提交、未推送、未派 worker。

## 台账缺口

`task-evidence.md`：AC79 的缓存过期和页面证据仍待补；T33/AC77–95 为“局部”。

## 新增后端测试（`//go:build unit`，仅新增文件）

`backend/internal/service/grok_jwt_tier_ac79_rotation_test.go`

- `TestGrokTierRotationRederivesFromCurrentAccessToken` — 同一 `*Account` 原地轮换 access token：
  free → x_premium → supergrok_heavy → free，每次按当前 claim 重新求值，无首次读取的粘滞值。
- `TestGrokTierRotationWithoutClaimPreservesStoredNotPriorClaim` — 轮换到无 `tier` claim 的 token 时
  回落到存储的 `subscription_tier`，不复活上一枚 token 的 `x_premium`。
- `TestGrokTierRotationKeepsIDTokenNonAuthoritative` — access/ID 双 token 同时轮换，ID token 仍不参与权威判定。
- `TestGrokTierRotationGateAndCacheRouteStayOnStoredEvidence` — 软门禁 `isExplicitGrokFreeOAuthAccount`
  与缓存路由 `isKnownGrokFreeAccount` 只读存储/账单证据；JWT 单独翻转不改变二者，存储证据变化时二者一起翻转。

`backend/internal/service/grok_catalog_refresh_ac79_test.go`

- `TestGrokCatalogRefreshExpiredSnapshotRefetches` — 首次成功观测后把 `FetchedAt` 推到 6h TTL 之外，
  下一次刷新不再返回 `"fresh"`，真实重取并 CAS 写入更新观测时间（fetch 1→2、CAS 1→2）。
- `TestGrokCatalogRefreshExpiredSnapshotFailureStaysStale` — 过期后重取失败：`FetchedAt` 不前移、
  `LastAttempt=failed`，`grokModelDiagnosticState` 报 `stale`，不把过期目录当新证据。

## 后端执行（OS 全禁网）

```
sandbox-exec -p '(version 1)(allow default)(deny network*)' \
  go test -tags=unit ./internal/service \
  -run 'TestGrokTier|TestGrokCatalogRefresh|TestGrokObservedSnapshotFresh' \
  -count=1 -v -timeout 600s
```

结果：**29 顶层 PASS，0 FAIL**，`ok … 2.588s`（日志原路径 `.v06-ac79/artifacts/go-ac79.log`，不入库）。

同轮覆盖的既有专项（未改动用例）：`TestGrokCatalogRefreshFreshSnapshotSkipsFetch`（6h 内不取不写）、
`TestGrokCatalogRefreshLimitsConcurrentRequestsAndReleasesOnTimeout`（每账号 15s 请求期限、超时释放槽位）、
`TestGrokObservedSnapshotFreshBoundaryForBackgroundSkip`（TTL 内 1ns=true、恰好 TTL=false、未来时间戳=false、
指纹/模型/空值边界）、原有 AC79 全部 tier/软门禁用例。

## 页面证据（AC79 可见页面 + 5 分钟缓存）

脚本 `.v06-ac79/browser.mjs`；Chromium 经 `.v06-ac79/chromium-deny-net` 包裹在 `(deny network*)` 下。
无本地 HTTP 服务：导航、`/assets/*`、`/api/*` 全部由 CDP `Fetch.fulfillRequest` 进程内应答，
资源来自 Vite 生产目录 `backend/internal/web/dist`。

```
V06_CHROMIUM=.v06-ac79/chromium-deny-net node .v06-ac79/browser.mjs
```

结果 **12/12 PASS**（`artifacts/result.json`；截图 `ac79-01-accounts-before-rotation.png`、
`ac79-02-accounts-after-manual-refresh.png`，均不入库）。场景：三行 Grok OAuth 账号
（101 对照恒 free；102 free→SuperGrok；103 SuperGrok→Grok Free）。

- P1–P3 首屏徽标：`Grok Free` / `SuperGrok` 按行正确。
- P4 首屏仅一次批量用量请求，`force=false`。
- P5 轮换后的账户载荷已就绪但未操作页面：行不变、无新请求 → 5 分钟缓存不回源。
- P6 真实鼠标点击工具栏 `Refresh` 后发出 `force=true` 的批量用量请求 → 手动刷新绕过缓存。
- P7–P9 升级行变 `SuperGrok`、降级行变 `Grok Free`、对照行不动。
- P10 资源来自 dist：2 个 HTML、61 个资源、43 个 JS（入口 + 懒加载 chunk）。
- P11 断网负向对照：关闭 CDP 拦截后 `https://example.com` 与 `http://127.0.0.1:9` 均 `blocked`（OS 层拒绝）。
- P12 无脚本异常、无未捕获异常。

前端缓存键单测：`frontend/src/utils/__tests__/accountUsageRefresh.spec.ts` 7/7 通过。

## 缺陷 / 观察（未修改生产代码）

`RefreshAccountToken`（`backend/internal/service/grok_oauth_service.go`）在轮换后把
`tokenInfo.SubscriptionTier` 设为**原有** `credentials.subscription_tier`，不从新 access token 重新推导；
而管理端徽标 `getGrokAccountPlan` 优先取 `credentials.subscription_tier`，后端 `BuildUsageInfo`
则实时按新 access claim 求值。后果：若轮换只替换 access token 且存储的 `subscription_tier` 未同步更新，
用量接口/用量单元格显示新套餐而账号列表徽标仍显示旧套餐，直到凭据被其他路径重写。
AC79 的“仅 access claim 权威”在用量路径成立、在列表徽标路径不成立——需产品确认是否是有意分层，
故仅回报，未改代码。

## 仍开放项

- T33 整卡仍为 **局部**（台账未改）。
- 台账中 AC81、AC90、AC93 没有 T33 专项通过记录；AC88 仅 `execution.md` 的并发默认条目。
- AC78 多实例传播延迟未实测（本轮按指示未重复 AC78）。
- 全部证据为进程内合成传输 / 合成 API / CDP 供给资产：未接真实 provider、真实 DB、真实 Redis、
  真实登录或已发布产物。
- 页面证据只覆盖 `/admin/accounts` 列表徽标与用量批量刷新，未覆盖媒体页与诊断页。
