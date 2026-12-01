# AC100 离线验收（归档摘要）

来源：`.v06-ac100/REPORT.md`（exclude temp-artifact，不入库）
原始 sha256：见 [evidence-manifest.sha256](./evidence-manifest.sha256)
代码基线：`feat/v06-on-v0317`，HEAD `604dea1f1`，基线 v0.3.17。

## 结论

| 验收项 | 结论 | 层级 |
| --- | --- | --- |
| AC100 资格实点、保存后重开、partial save、旧响应不串号、跨账号 in-flight | **通过 32/32**（16 检查 × en/zh） | Vite 生产资源 + OS 全禁网 Chromium |
| AC12 软门禁 | **通过**（既有单测 + 新增 2 条缺口单测） | Go `-tags unit`，OS 禁网 |
| AC100 后端读写 / CAS / 部分保存 | **通过**（既有 handler/service/单测） | Go `-tags unit`，OS 禁网 |
| 前端单测与类型检查 | **通过**（3 tests；vue-tsc exit 0） | Vitest / vue-tsc，OS 禁网 |

## 方法（摘要）

- 资源：当前工作树现构建的 Vite 生产产物 `backend/internal/web/dist`（OS 禁网下 `npm run build` exit 0）。
  无 HTTP 服务器：导航、JS/CSS、图片、`/api/*` 全部由 CDP `Fetch.fulfillRequest` 在进程内满足。
- 浏览器：`chromium-deny-net` 包装 `sandbox-exec -p '(version 1)(allow default)(deny network*)'`。
- 合成数据：Grok OAuth 账号 id 201/202/203/204/205（付费证据、override 禁用、自动 inconclusive、
  未观测、API Key），后端全为状态化假实现；资格 PUT/GET 可按需挂起后显式返回。
- 用例实点均为真实鼠标事件（`Input.dispatchMouseEvent`）；单选钮 13px 命中失败时回退 DOM click，
  仅保证选择态，保存链路仍为真实点击。

## AC100 结果（en/zh 各 16 项，全绿）

结构化结果（原路径，不入库）：`.v06-ac100/artifacts/result-en.json`、`result-zh.json`；
截图：`.v06-ac100/artifacts/ac100-{en,zh}-0{0..5}-*.png`。

| # | 检查 | 实测 |
| --- | --- | --- |
| A1 | 打开编辑器读取资格判定与原因 | en `Current: Eligible · Paid allowance observed`；zh `当前： 具备资格 · 已观测到付费额度` |
| A2 | auto 默认选中、无强开警告 | `auto=true`，无 amber 警告 |
| A3 | 打开仅一次资格读取 | GET=1 |
| A4 | 选 enabled 立刻显示强开警告且未写入 | 警告文案命中，PUT=0 |
| A5 | 保存：主表单 PUT 1 次 + 资格 PUT 1 次 `mode=enabled` | `main=1 media=[{"mode":"enabled"}]` |
| A6 | 保存后重开回读 `override_enabled` 与选中态 | `Manually enabled / 手动启用`，enabled radio 选中 |
| A7 | API Key 账号无资格控件且零资格请求 | `card=false requests=0` |
| A8 | 未观测账号 `billing_unobserved` 且不具资格 | `Not eligible · No usable billing observation` / `不具备资格 · 没有可用的计费观测` |
| A9 | 主表单成功但资格 PUT 500：明确 partialSave 并重读 | 卡内 `[role=alert]` 命中 `could not be confirmed / 未能确认`；GET 1→2 |
| A10 | 部分保存不伪报成功、编辑器保持打开 | 无新增成功 toast，表单仍在 |
| A11 | 202 的迟到 GET 不串到 203 | 释放 `billing_forbidden` 后仍 `billing_inconclusive` |
| A12 | 切换账号后 in-flight PUT 失败：按原账号提示 | toast 指明原账号且“结果未能确认”，203 卡内无旧失败回声 |
| A13 | 新账号保持自身资格视图 | 203 仍 `Billing data does not confirm eligibility` |
| A14 | 生产 Vite 产物由 dist 提供，应用/API 零外逃 | html=2、assets≈61；被拒请求全部为第三方支付 SDK |
| A15 | 无未知管理 API、无脚本异常 | `unknown=[] errors=[]` |
| A16 | OS 层断网主动探测 | `external/loopback/origin` 全部 `blocked` |

被 OS 拒绝的第三方请求（`js.stripe.com`、`static.airwallex.com`、`checkout.airwallex.com`）是支付 SDK
的惰性加载，构成系统层断网证据，不是缺陷；应用自身与 `/api/*` 无一被拒。

## AC12 结果

既有覆盖（全部通过，OS 禁网）：显式 free 才有门禁；500k/95%=475k 边界（475000 挡、474999 放）；
24h 窗口起点；TTL=0 已知不过期、负缓存 60s；查询失败即写 `known=false` 并 fail-open；并发 miss
合并为一次加载；档位切换；sweep `max(20×TTL,5m)`/TTL≤0 不扫/溢出；实际调度跳过与窗口回落重新放行。

本轮新增 `backend/internal/service/grok_free_quota_gate_ac12_test.go`（2 条）：

- `TestAC12HistoricalSnapshotDoesNotRaiseThreshold`：历史快照 1M/2M 不抬阈值，仍 475k。
- `TestAC12PrewarmOfflineAndRecovery`：TTL=0 预热继续挡；到期且查询失败 fail-open 并写负缓存；
  负缓存过期且查询恢复后只重查一次并放行；账号 status/extra 不被改动。

运行：`go test -tags unit ./internal/service -run 'TestAC12|TestGrokFreeQuota|TestAC82' -count=1`
→ `ok 0.903s`。

## 后端与前端单测

- `go test -tags unit ./internal/handler/admin -run GrokMedia` → `ok 0.601s`
- `go test -tags unit ./internal/service -run 'GrokMedia|GrokFreeQuota|AC12|AC82'` → `ok 1.162s`
- `npx vitest run …EditAccountModal.grokMediaEligibility.spec.ts` → 3 passed
- `npx vue-tsc --noEmit` → exit 0

以上均在 `sandbox-exec … (deny network*)` 下执行。

## 未覆盖层（原报告）

1. 真实后端进程 / 真实 DB —— 已由 [ac100-pg-report.md](./ac100-pg-report.md) 与
   [ac100-live-report.md](./ac100-live-report.md) 补齐。
2. 真实供应商：未调用任何上游计费/资格接口，判定来自夹具。
3. 视觉细分：仅 1440×1000 浅色；空态/暗色/窄屏、toast 动画时序未截图覆盖。
4. AC12 门禁与真实调度队列联调：未在真实 Gateway 进程中对并发流量做压力验证。
