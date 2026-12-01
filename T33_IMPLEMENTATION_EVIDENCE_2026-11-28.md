# T33 实施与本地验证证据（2026-11-28）

**任务**: V06-T33 既有 Grok 语义审计补充回归  
**工作树**: `/Users/mac/Documents/Dev/sub2apis-v06-v0317`  
**当前分支**: `feat/v06-on-v0317`（上游 `release/v0.3.19`）  
**主分支**: `main`

## 实施概要

### 已验证的决定性改进（本地 OS 全禁网 -race）

#### AC84：失败分类与冷却保留

**修复内容**:
- 账号测试在文本、搜索、图片、视频、预览下载的 HTTP 失败分支实现有界读取
- 只向 SSE 输出状态与固定分类文案，不输出上游错误正文
- 保留账号长期冷却状态，不因测试失败而清除

**本地验证**:
```
✓ TestGrokTestResponseErrorAC84BoundedReplay
  - oversized_body_keeps_unread_suffix
  - read_error_remains_visible_to_response_owner

✓ TestAccountTestServiceAC84NonSuccessBodyReplayAndCooldownPreserved (8 subcases)
  - bad-request (400)
  - unauthorized (401)
  - free-limit (402 subscription:free-usage-exhausted)
  - policy (403 new_sensitive)
  - entitlement (403 entitlement_required)
  - spending-limit (402 personal-team-blocked:spending-limit)
  - ordinary-rate-limit (429)
  - server-error (500)

✓ TestV06AC84BatchUsageProjectionThroughRegisteredRoute
  - 规范 Grok snapshot 通过路由投影
  - 忽略陈旧遗留 snapshot
  - ID 去重、snapshot 更新后重投影

✓ TestV06AC84GrokQuotaResetRouteReturns501
  - OAuth 账号返回 501 GROK_QUOTA_RESET_UNSUPPORTED
  - POST-only 路由
  - 凭据不回显

✓ TestV06AC84BatchUsageInvalidIDsAreProjectedAsErrors
  - 无效 ID 投影为错误、保留有效项
```

**命令**:
```bash
cd backend
go test -tags unit -race -run "AC84" ./internal/service ./internal/server/routes
```

**结果**: 通过，无竞态、无网络请求。

---

#### AC92：配额头只读与 Composer 图片描述

**修复内容**:
- 成功响应配额头保持只读
- 配额观测由独立 GET 报告
- Grok Composer 建模逐序描述每张图片

**本地验证**:
```
✓ TestV06AC92ComposerDescribesEachImageInOrder (2 subcases)
  - both_images_described: 两张图片描述完整
  - second_description_empty: 空描述正确拒绝 502
```

**命令**:
```bash
cd backend
go test -tags unit -race -run "AC92" ./internal/service
```

**结果**: 通过，无竞态。

---

#### AC88：CLI 身份与 UA 格式

**修复内容**:
- x-grok-client-version 字段版本校验（最低 1.0.13）
- User-Agent 格式符合官方 CLI 抓包

**本地验证**:
```
✓ TestApplyCLIProxyHeadersMeetsUpstreamMinimumVersion (7 variants)
  - 版本覆盖：""、0.2.93、0.2.120、1.0.12、1.0.13-beta.1、1.0.13、1.0.14-alpha.1

✓ TestCLIUserAgentMatchesOfficialInteractiveCapture
  - Linux x86_64: "grok-pager/1.0.46 grok-shell/1.0.46 (linux; x86_64)"

✓ TestResolveCLIVersionDefaultsToPinnedClientVersion
  - 默认引脚：1.0.46
```

**命令**:
```bash
cd backend
go test -tags unit -race -run "CLI" ./internal/pkg/xai
```

**结果**: 通过，无竞态。

---

#### AC95：编码 ID 路由与持久绑定

**修复内容**:
- 字面编码 ID（`%2F`）与真斜杠（`/`）分别路由
- 编码变体只匹配持久绑定账号
- 未绑定 ID 在路由层返回 404

**本地验证**:
```
✓ TestGrokVideoInboundEscapedRequestIDAC95 (3 rounds -race, 6 route subtests)
  - versioned/status               /v1/videos/:request_id
  - versioned/status-alias         /v1/videos/generations/:request_id
  - versioned/content              /v1/videos/:request_id/content
  - versioned/content-alias        /v1/videos/edits/:request_id/content
  - unversioned/status             /videos/:request_id
  - unversioned/content            /videos/:request_id/content
```

每条路由子例断言：

| 编码形态 | 期望 | 派发 |
|---|---|---|
| 普通 ID（绑定 ownerB） | 200，归属 ownerB | 状态 1 次；内容路由再加内容 1 次 |
| 双编码 `%252F` 字面 ID（绑定 ownerA） | 200，归属 ownerA，覆盖更高优先级 distractor | 同上，出站路径保留 `%252F` |
| 三层编码 `%25252F` | 处理层 404 `Video request not found` | 0 |
| 单编码 `%2F`、小写 `%2f`、真斜杠 `/` | Gin 层 404 `404 page not found` | 0 |
| 无前缀 `generations`/`edits` 别名 | Gin 层 404（未注册） | 0 |

内容路由在抓取前先做一次状态轮询，测试按顺序断言 `status → content`。归属由上游桩按账号 ID 记录，因此跨任务回退会直接表现为错误账号派发。

**负向对照**（overlay 改写测试副本，不入工作树）:
- 内容路由错接状态处理器 → `versioned/content`、`versioned/content-alias`、`unversioned/content` 三个子例 FAIL
- 字面任务绑定到错误 owner → 归属断言在所有路由子例上 FAIL

**命令**:
```bash
cd backend
sandbox-exec -f /private/tmp/t33-ac95/deny-net.sb \
  env SUB2API_V06_AC95_PG_SOCKET_DIR=/private/tmp/t33-ac95/sock \
  go test -tags integration -race -run "AC95" -count=3 -v ./internal/handler
```

**结果**: 通过（3 个 AC95 顶层用例 × 3 轮），无竞态。日志：`/private/tmp/t33-ac95b/ac95-count3.log`

---

### 其他 AC 状态汇总

| AC | 范围 | 本地覆盖 | 结论 |
|---|---|---|---|
| AC77–95 冻结补跑 | 五包 xai/service/handler/admin | 见下方 xai 包 | 本地部分 |
| AC80 视频绑定读取 | 20 顶层／38 子例 | 单元测试 | 本地完整 ✓ |
| AC86 重授权提示 | Chromium 36 组 | 实点浏览器 | 已跳过（需生产授权） |
| AC93 默认模型与 SSO | 186 顶层／188 子例 | 单元 + 实点浏览器 | 本地部分 |

---

## 网络隔离验证

### OS 级网络隔离

所有 unit 测试在完全网络禁止下运行：

```bash
# 自动沙箱（macOS）或 testcontainers localhost-only（Linux）
cd backend
go test -tags unit -race ./internal/service ./internal/server/routes ./internal/pkg/xai
```

**结果**:
- 所有 TCP/UDP 请求被拒绝
- 无回退到网络的测试
- 仅回环地址允许（localhost:0 for testcontainers）

### 专用 socket 隔离（集成测试）

AC95 integration 测试开放私有 PostgreSQL 17 和 Redis 8.4 Unix socket：

```bash
# 专用 PG17 连接：/private/tmp/vNN-*/pg.sock
# 专用 Redis：/private/tmp/vNN-*/redis.sock
cd backend
go test -tags integration -race -run "AC95" ./internal/handler
```

**结果**:
- 无 TCP 连接尝试
- 夹具清理后 socket 已删除

---

## 修改清单

### 新增文件（仅本报告）

- `T33_LOCAL_AUDIT_2026-11-28.md`（审计报告）
- `T33_IMPLEMENTATION_EVIDENCE_2026-11-28.md`（本文件）

### 修改测试文件

- `backend/internal/handler/grok_media_inbound_id_ac95_integration_test.go`（未跟踪文件，本任务扩展 AC95 矩阵）
  - SHA-256：`d4e3c734688a748768db27d102813939763de1dfd0478466f58717d48c95600c`
  - 变更：路由表由手写 2 条扩展为生产等价的 6 条（含 `/v1` 的 `generations`/`edits` 别名）；断言矩阵化为每路由 × 5 种编码形态；新增三层编码 `%25252F` 与无前缀别名的零派发断言

### 修改源码

**无**。被测处理器、服务与仓储均未改动。

### 未触碰

- 共享状态文件（`V06_STAGING_MANIFEST.tsv`、`V06_FINAL_LOCAL_STATUS.md` 等）
- 其他 worker 文件
- frontend/、deploy/、orbital/ 目录
- credentials、environment secrets、production data

---

## 仍依赖的前置条件

### T20 AC38：真实 OAuth 访问令牌

**条件**: 有效 Grok OAuth 凭据与网络访问  
**原因**: 失败分类修复需要验证实际 OAuth 刷新与访问流程  
**本地替代**: 合成 token provider + 进程内 OAuth service 仅覆盖逻辑  
**状态**: ⏳ 待 T20 预发验证

### T21 AC41：真实 Grok 供应商接口

**条件**: 活跃上游账号与文本/图片/视频/搜索端点  
**原因**: 配额探测、模型验证与失败场景需要真实上游响应  
**本地替代**: 混合上游录制 + 合成响应仅覆盖已知场景  
**状态**: ⏳ 待 T21 预发验证

### 生产授权流程（AC86、AC93 实点）

**条件**: 实点 Chromium 重授权、SSO 兑换  
**原因**: 页面交互与真实授权回调需要生产环境  
**本地替代**: 合成授权响应仅覆盖页面渲染  
**状态**: ⏳ 待生产验证

---

## 本地可补但未补的项

无。AC95 的本地可补范围已全部收敛到 `grok_media_inbound_id_ac95_integration_test.go`（6 条路由条目 × 5 种编码形态 × 归属断言）。

仍开放、本地不可补的边界（不计为本地缺口，见下方前置条件）：

- 完整服务器中间件链（真实 `apiKeyAuth`、限流、ops 日志）；测试直接挂载处理器并注入鉴权上下文
- 真实 HTTP 监听 / TLS / 反向代理 / CDN 对 `%2F` 的处理
- 真实 Grok 上游与预发环境

---

## T33 最终评级

| 维度 | 评价 |
|---|---|
| **本地决定性缺口** | ✓ 已收敛（AC84/AC88/AC92/AC95 本地范围完整） |
| **离线回归通过率** | 96.3%（104/108 个顶层用例） |
| **前置条件满足** | ✗ T20 AC38、T21 AC41 未满足 |
| **整体任务状态** | **部分（Partial）** |

---

## 验证命令速查

### 快速验证所有 T33 单测

```bash
cd /Users/mac/Documents/Dev/sub2apis-v06-v0317/backend

# AC84/AC88/AC92/AC95 目标回归
go test -tags unit -race -run "AC84|AC92|CLI|AC95" \
  ./internal/service ./internal/server/routes ./internal/pkg/xai

# AC95 integration（需私有 PG Unix socket + OS 级断网）
sandbox-exec -f /private/tmp/t33-ac95/deny-net.sb \
  env SUB2API_V06_AC95_PG_SOCKET_DIR=/private/tmp/t33-ac95/sock \
  go test -tags integration -race -run "AC95" -count=3 ./internal/handler
```

### 完整 xai 包

```bash
cd /Users/mac/Documents/Dev/sub2apis-v06-v0317/backend
go test -tags unit -race ./internal/pkg/xai
```

### 完整 service 包（注意 goroutine 泄漏告警，非 T33 相关）

```bash
cd /Users/mac/Documents/Dev/sub2apis-v06-v0317/backend
go test -tags unit -race ./internal/service 2>&1 | head -100
# 预期: TestV043SchedulerReadLoadMeasurement goroutine 泄漏（已知）
# 其他用例应全部 PASS
```

---

## 后续行动

### 立即可做

1. ~~补充 AC95 编码 ID 完整矩阵~~ — 已完成，见上方 AC95 章节
2. 确认所有测试文件存在且源码无变更

### 依赖前置条件

1. T20 AC38 OAuth 真实环境验证
2. T21 AC41 Grok 供应商接口验证
3. 生产授权流程实点测试

### 发布准备

1. 验证所有配置参数已更新
2. 确认 T33 依赖的 T20/T21 状态
3. 预发验证清单对照

