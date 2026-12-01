# AC100 实链路验收（归档摘要）

来源：`.v06-ac100/live/REPORT-LIVE.md`（exclude temp-artifact，不入库）
原始 sha256：见 [evidence-manifest.sha256](./evidence-manifest.sha256)
结构化摘要：[ac100-live-result-summary.json](./ac100-live-result-summary.json)（源自 `result.json`）

## 结论

生产 Vite 产物（`backend/internal/web/dist`）在 **OS 全禁网**的 Chromium 中渲染 →
`Input.dispatchMouseEvent` 真实点击可见控件 → 页面发出的
`GET/PUT /api/v1/admin/accounts/:id/grok-media-eligibility` 经 stdin/stdout 管道转发 →
**真实 Gin 路由**（`admin.NewAccountHandler`，代码未改）→ **真实 `AdminService.UpdateGrokMediaEligibility`**
→ 私有 **PostgreSQL 17**（仅 Unix socket）→ 另起 psql 会话 **SQL 直读**回证。

结果：**31/31 检查通过**（`verdict.json`：`{"passed":true,"checks":31}`），浏览器与 Go fixture 均 `exit=0`，
整轮约 34 秒。英文桌面 3 态、中文桌面 3 态、中文窄屏（390×844）2 态，全部含“保存 → 刷新 → 重开”和独立 DB 读回。
能在结果摘要中核对的字段：`servedHtml=22`、`servedAssets=678`、`unknownAPIs=[]`、`consoleErrors=[]`、
`clickLog=47` 次真实点击、`blockedRequests=33`（全部为第三方支付 SDK 域名，见下）。

复现（原目录）：`cd .v06-ac100/live && python3 -I run.py`；产物 `result.json`、`verdict.json`、
`browser.log`、`handler-finish.log`、`shots/`（均不入库）。

## 真实链路 vs 合成接口（必须列明）

真实经过 Gin + AdminService + PG 的只有两条：

| 方法 | 路径 |
| --- | --- |
| GET | `/api/v1/admin/accounts/1/grok-media-eligibility` |
| PUT | `/api/v1/admin/accounts/1/grok-media-eligibility` |

其余 18 条页面所需 API 由浏览器侧合成（不做后端断言）：`/auth/me`、`/settings/public`、`/admin/accounts`、
`/admin/accounts/1`、`/admin/accounts/1/usage`、`/admin/accounts/2`、`/announcements`、`/subscriptions/active`、
`PUT /admin/accounts/1`（主表单）、`/admin/settings`、`/admin/payment/config`、`/admin/proxies/all`、
`/admin/groups/all`、`/admin/system/check-updates`、`/admin/tls-fingerprint-profiles`、
`/admin/settings/web-search-emulation`、`POST /admin/accounts/usage/batch`、`POST /admin/accounts/today-stats/batch`。

主表单 PUT 是合成的且**不写 `extra`**：模拟真实前端“先存主表单、再存资格”的两段式提交，
资格值只可能来自真实 PUT。每次保存断言主表单 PUT 恰好 1 次、资格 PUT 恰好 1 次。

## 覆盖矩阵（全部真实鼠标点击）

“实点”指 `Input.dispatchMouseEvent` 的 move/press/release 落在可见控件上，共 47 次。单选项点的是
`<label>`（真实可点击区域），点击后断言 `input.checked` 真的改变，否则直接失败——无 DOM `.click()` 兜底。

| 场景 | 状态 | 保存 | 刷新重开 | DB 读回 |
| --- | --- | --- | --- | --- |
| 英文桌面 1440 | auto → enabled → disabled → auto | ✅ | ✅ 文案 + 选中态 | ✅ |
| 中文桌面 1440 | enabled → disabled → auto | ✅ | ✅ 文案 + 选中态 | ✅ |
| 中文窄屏 390×844 | enabled → auto | ✅ | ✅ 文案 + 选中态 | ✅ |

文案断言用生产语言包原文，例如 `Current: Eligible · Manually enabled` / `当前： 具备资格 · 手动启用`；
`enabled` 时断言琥珀色警示出现，`auto`/`disabled` 时断言不出现。窄屏下 `DataTable` 在 <768px 换成卡片列表
（无 `tr[data-row-id]`），先断言 `rows=0, cards=1, width=390`，再在卡片内定位“编辑”按钮点击；移动端用量
单元格懒加载导致布局重排，因此定位 → 校验点击点命中 → 点击 → 未开弹窗则重测重试，每次都是真实鼠标事件。
另有一条反向用例：Key 类型账号（`ac100-live-apikey`）不渲染资格卡片，且打开编辑弹窗期间对该账号
**零**资格类真实请求。

## 数据库独立读回

每次保存后独立 psql 会话直接读 `accounts` 行，断言四件事同时成立：

1. `extra.grok_media_eligibility` 按模式变化：`enabled` → 存在且 `true`；`disabled` → 存在且 `false`；
   `auto` → 键不存在。
2. `extra` 其余内容（`unrelated_marker`、`nested_observation`、`codex_5h_used_percent`、
   `passive_usage_2026_1128`）的规范化 JSON 逐字节不变。
3. 整行 fingerprint 不变（除 `extra` 外没有任何列被改写）。
4. `scheduler_outbox` 每次真实写入 +1（1→2→3→…→9），说明资格变更确实走了调度事件。

结果摘要中的 `finalDb` 即最终行（`eligibility_present=false`，即最后一步 auto 已清除键；其他键保留）。

## 环境边界

- 合成账号/JWT，私有 PG17 仅 Unix socket；`browserSandbox` =
  `sandbox-exec -p '(version 1)(allow default)(deny network*)'`（node + 子进程继承）。
- 被拒外部请求 33 条，域名全部为 `js.stripe.com` / `static.airwallex.com` / `checkout.airwallex.com`
  （支付 SDK 惰性加载），属系统层断网证据；应用自身与 `/api/*` 无一被拒。
- 未覆盖：真实供应商、生产环境、真实 OAuth/SSO 回环、真机与读屏、暗色/空态视觉细分。
