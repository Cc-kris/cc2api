# T21 AC41–44/74（+适用 AC95）收尾补证（归档摘要）

来源：`.v06-t21/REPORT.md`（exclude temp-artifact，不入库）
原始 sha256：见 [evidence-manifest.sha256](./evidence-manifest.sha256)
日期：2026-11-27 ｜ 未提交、未推送、未部署；未改台账、OAuth/T33/T20 共用生产函数与 Ops。
全程 OS 禁网，仅合成数据、进程内上游、Unix socket 私有库。

## 1. 台账缺口与本轮对应

`task-evidence.md` 中 T21 为“局部”，缺的是在真实生产 Vite 产物上的可见控件证据：Grok 四种测试模式
（文本/图片/视频/搜索）、中英 × 移动/桌面四组账号测试图片、AC31 合成视频真实播放、AC42 只读诊断、
AC44 批量用量与缓存/刷新、AC74 快照保存回读。核对发现台账引用的 4 组账号测试图片、AC31 视频播放和
AC42 诊断均无对应 run 目录可复现（旧证据只停在“首图渲染”），按“无法复现即视为缺失”重新产出。

## 2. 差异（唯一生产改动）

`frontend/src/components/admin/account/AccountTestModal.vue`，`image` SSE 分支一行：

```diff
-      if (event.image_url && (!mode || (validGrokImage && !generatedImages.value.length))) {
+      if (event.image_url && (!mode || validGrokImage)) {
         generatedImages.value.push({ url: event.image_url, mimeType: mime })
```

原因：Grok 图片模式多图返回时只渲染第一张，第二张起的 `image` 事件被静默丢弃；`boundedMediaURL`
（data URL 前缀、base64 对齐、按 4MiB 上限的编码长度上限、PNG/JPEG/WebP/GIF MIME 白名单）保持不变，
非 data URL、非位图 MIME、超限载荷仍被丢弃；视频仍是单条 `video/mp4` 首位守住、后续忽略。
同一文件另有两处可见文案改动（模式摘要与发送提示改按 `mediaNS` 显示所选模式），对应新增单测。

`frontend/src/components/admin/account/__tests__/AccountTestModal.spec.ts` 新增用例
`renders every bounded Grok image event and still drops unbounded or non-raster ones`：
两条合法 data URL（PNG/JPEG）都进入 `img[alt^=test-image-]`，`https://` 外链与 `image/svg+xml` 被丢弃，
`received-1`/`received-2` 两行都在。先红（只有 1 张）后绿。

## 3. 真实执行与结果

### 3.1 前端单测 / 构建（真实产物）

```
cd frontend && pnpm vitest run          # 227 files / 1317 tests passed, exit=0
cd frontend && pnpm build               # 输出到 backend/internal/web/dist（Go 内嵌产物）
```

日志原路径 `.v06-t21/artifacts/frontend-full.log`（不入库）。页面证据全部跑在这份重新构建的 dist 上。

### 3.2 页面证据：AC41/42/44/74（真机 Vite 产物 + 可见控件点击）

```
sandbox-exec -p '(version 1)(allow default)(deny network*)' node .v06-t21/drive.mjs
```

无 HTTP 服务：导航、hashed assets、`/api/*`、SSE `/api/v1/admin/accounts/41/test` 全部由 Playwright
`context.route` 进程内应答；浏览器进程树整体处于 `(deny network*)`。数据只有合成账号、合成 SSE、
本地生成 96×96 PNG 两张、本地 320×180/3s MP4。

结果 **4 组 × 10 项 = 40/40 PASS**（`artifacts/result.json`，`passed: true`），en/zh × 390/1280：

- 打开行内 More → `.action-menu-content` → Test Connection（真实点击，含移动端 teleport 菜单），
  输入合成 prompt 后点 Start Test，断言 POST body 的 `mode`/`prompt`，且 `video_upload_url` 从不出现。
- text：页面显示合成文本回答。
- image：两张有效 PNG 同时渲染（`src` 精确等于两张 fixture），第二张可开灯箱并关闭。
- video：`<video controls>` 原生控件可见，`videoWidth/Height=320×180`、`duration=3`、初始 `paused=true`；
  真实点击播放后 `paused=false`、`currentTime>0.25`、`error=null`。
- search：合成搜索回答 + `status` 文本都出现。
- 重开弹窗：无残留视频/图片，模式回到 `text`。
- AC42：对 disabled + rate-limited 账号点 Probe，只发一次 `GET /api/v1/admin/grok/accounts/42/quota`，
  无请求体、无写入、无 reset 请求，重置按钮禁用，页面显示“Req 3/10 / 请求 3/10”。
- AC74：`page.reload()` 后账号 42 的载荷逐字节不变、无任何账号写请求，行仍显示“Rate Limited / 限流中”。
- 无意外请求、无页面脚本异常；外部请求只出现 Stripe/Airwallex SDK 的 3 个预检域名（被 OS 层拒绝，
  作为负向对照计数）。

截图原路径 `artifacts/t21-{locale}-{width}-{image-two-previews,video-playing}.png`（不入库）。

### 3.3 AC44 批量用量 / 5 分钟缓存 / 手动刷新

结果 **4/4 场景 ok=true**（en/zh × desktop 1280 / mobile 390）：

- 桌面首屏只有 1 次 `POST /usage/batch`（`force=false`），无逐账号 GET；移动端不调批量，按行各 1 次
  `GET /accounts/{id}/usage`。
- 一个账号返回 per-item 错误、另一个成功：成功行显示用量，失败行不污染。
- 5 分钟缓存：账号载荷后台变化但未操作页面时不回源（时钟推进 6100ms 的自动刷新只触发列表刷新，
  载荷 15%→40% 被读到，批量请求仍按缓存语义计数）。
- 点工具栏 `Refresh` / `刷新`（zh 用键盘 Enter 触发）→ 发出 `force=true` 批量请求，失败账号恢复后显示 25%。

### 3.4 后端（AC42 重试/只读、AC43/44 批量、import-probe）

```
sandbox-exec -p '(version 1)(allow default)(deny network*)' \
  go test -tags=unit ./internal/service -run '<AC42/AC43/AC44 矩阵>' -count=2 -race -v
```

`go-service.log`：**80 个顶层 PASS、0 FAIL**，`ok … 5.584s`，含 `TestGetAccountUsageBatch*`
（去重、单次 GetByIDs、并发 6、per-item 错误、上限与取消）、
`TestGrokQuotaReadOnlyBypassesSchedulingWithoutWriting`、`…Returns429ObservationWithoutCooldown`、
`TestGrokQuotaServiceFetchBillingRetries502ThenSucceeds` / `…RetriesTransportErrorThenSucceeds`
（GET 单次 100ms 重试，仅 502/503/504 与传输错误）、
`TestGrokQuotaBillingDoesNotRetryCancellationOrRedirect` / `…CancellationStopsRetryWait`。

```
go test -tags=unit ./internal/handler/admin -run '<import probe 相关>' -race -v
```

`go-handler.log`：**26 个顶层 PASS、0 FAIL**，`ok … 2.018s`。

构建前需排除两个未跟踪的坏 scratch 测试（引用不存在的 `clearGrokModelQuotaBlocks` /
`isGrokModelQuotaBlocked`），用 `-overlay` 以空 stub 替换，不改文件本身：
`backend/internal/service/grok_model_free_quota_ac78_test.go`、`…_clear_ac78_test.go`。

### 3.5 AC74 真实 SQL 保存回读（私有 PostgreSQL，仅 Unix socket）

`postgresql@17.10` 私有集群：`listen_addresses=''`，`-k <private-tmp>/ac74-pg.<rand>/sock -p 55174`；
沙箱只放行该 `.s.PGSQL.55174` 的 outbound unix-socket。

```
AC74_PG_SOCKET_DIR=<private-tmp>/ac74-pg.<rand>/sock \
  sandbox-exec -f .v06-t21/pg/deny-net.sb \
  go test -overlay .v06-t21/pg/overlay.json -tags=integration ./internal/handler/admin \
  -run 'TestAC74AccountUpdatePersistsNameAndPreservesCodexSnapshots' -count=2 -race -v
```

**PASS ×2**，`ok … 2.800s`。用例：账号带 Codex `extra` 快照，`h.Update` 只改 name，再 `h.GetByID`
与原始 `SELECT name, extra::text FROM accounts` 断言 name 已改、快照原样保留。集群已 `pg_ctl stop`。

## 4. 环境边界（必须说明）

- 全部为合成数据：合成账号/JWT、合成 SSE（`test_start`/`content`/`status`/`image`/`video`/`test_complete`）、
  本地生成 PNG 与 MP4。**没有**真实 Grok/任何 provider、生产、外网、真实凭据。
- 浏览器侧无 HTTP 服务，资产来自真实构建产物由 Playwright 进程内应答；OS 层 `(deny network*)` 是硬边界。
- 数据库只到 AC74 的单表保存/回读；未接 Redis、未跑完整迁移链。
- 宏观 V06 卡片状态仍为“局部”，本报告不修改台账；AC44 的 5 分钟缓存以 `page.clock` 推进验证，
  不是真实 wall-clock 等待。

## 5. 产物索引（原目录，均不入库）

- `.v06-t21/{lib.mjs,drive.mjs,fixture.mp4,run.sh}` — 夹具与驱动
- `.v06-t21/artifacts/{result.json,ac44-*.log,go-service.log,go-handler.log,frontend-full.log,t21-*.png}`
- `.v06-t21/pg/{overlay.json,deny-net.sb,ac74_account_update_persistence_integration_test.go}`
- `.v06-t21/overlay/overlay.json` — 排除坏 scratch 测试的 Go overlay
