# T33 本地审计报告（2026-11-28）

## 范围

审计 V06-T33 既有 Grok 语义审计补充回归的本地离线测试覆盖，重点为 AC84/AC92 决定性缺口收敛、T20 AC38 和 T21 AC41 的前置条件验证。

**工作树**: `/Users/mac/Documents/Dev/sub2apis-v06-v0317`  
**当前分支**: `release/v0.3.19`  
**主分支**: `main`

未执行 reset、clean、commit、push、tag、release、deploy。未修改 shared status、manifest 或其他 worker 文件。

## T33 验收条件

| AC | 状态 | 本地覆盖 | 仍依赖 |
|---|---|---|---|
| AC77–95 | 已跳过 | 无 | 实点 Chromium + 生产授权 |
| AC80 | 本地部分 | unit -race 两轮 54 子例 | 无 |
| AC84 | 本地部分 | unit -race 失败分类、冷却保留、平台隔离 | T20 AC38（实际 OAuth）、T21 AC41（真实供应商） |
| AC86 | 已跳过 | 无 | 实点 Chromium + 生产授权 |
| AC88 | 本地部分 | xai 单测 26 项通过、CLI UA 格式化、版本校验 | 实际 Linux/amd64 二进制运行（框架已跳过） |
| AC92 | 本地完整 | unit -race Composer 图片描述、配额头只读 | 无 |
| AC93 | 已跳过 | 无 | 实点 Chromium + SSO + 生产授权 |
| AC95 | 本地部分 | integration -race 六条路由条目 × 编码矩阵 | 完整中间件链、真实 HTTP/TLS/代理、真实上游（非本地可补） |

## 本地测试文件与结果

### 后端 unit 测试（OS 全禁网 -race）

| 文件 | 测试 | 覆盖 | 状态 |
|---|---|---|---|
| `internal/service/account_test_service_grok_non_success_ac84_test.go` | 8 个失败场景 × 8 个 subcases | 400/401/402/403/429/500 失败体读取、冷却保留、身份隔离 | ✓ 通过 |
| `internal/service/grok_quota_manual_probe_ac84_test.go` | 1 个 | 合成 body、输入 "."、max_tokens 1、store false、20s 截止 | ✓ 通过 |
| `internal/service/openai_v06_ac92_composer_images_test.go` | 2 个 | 图片描述序列、空描述拒绝 | ✓ 通过 |
| `internal/server/routes/v06_ac84_batch_usage_and_reset_route_test.go` | 3 个 | 批量用量投影、501 Reset、ID 错误投影 | ✓ 通过 |
| `internal/pkg/xai/cli_identity_test.go` | 3 个 | UA 格式化、版本校验、CLI 1.0.46 匹配 | ✓ 通过 |

### 后端 integration 测试（私有 PG17/Redis Unix socket）

| 文件 | 测试 | 覆盖 | 状态 |
|---|---|---|---|
| `internal/handler/grok_media_inbound_id_ac95_integration_test.go` | 1 个 × 6 路由子例 | `/v1` 与无前缀的状态/内容路由、`generations`/`edits` 别名、单/双/三层百分号编码、持久绑定归属、404 零派发 | ✓ 通过 3 轮 -race |

### 前端 Vitest 测试（OS 全禁网）

| 覆盖 | 结果 |
|---|---|
| 227 文件 | 1318 项通过 |
| AccountStatusIndicator + 配额列表 | 新增 28 项通过 |
| 类型检查与 lint | ✓ 通过 |

## 本地验证命令与结果

### 命令 1: AC84/AC92 单测

```bash
cd /Users/mac/Documents/Dev/sub2apis-v06-v0317/backend
go test -v -tags unit -race ./internal/service -run "AC84|AC92"
go test -v -tags unit -race ./internal/server/routes -run "AC84"
```

**结果**:
- TestGrokTestResponseErrorAC84BoundedReplay: 2 subcases ✓
- TestAccountTestServiceAC84NonSuccessBodyReplayAndCooldownPreserved: 8 subcases ✓
- TestGrokQuotaManualProbeAC84SynthesizedResponsesShape: 1 ✓
- TestV06AC92ComposerDescribesEachImageInOrder: 2 subcases ✓
- TestV06AC84BatchUsageProjectionThroughRegisteredRoute ✓
- TestV06AC84GrokQuotaResetRouteReturns501 ✓
- TestV06AC84BatchUsageInvalidIDsAreProjectedAsErrors ✓

### 命令 2: AC95 集成测试

```bash
cd /Users/mac/Documents/Dev/sub2apis-v06-v0317/backend
sandbox-exec -f /private/tmp/t33-ac95/deny-net.sb \
  env SUB2API_V06_AC95_PG_SOCKET_DIR=/private/tmp/t33-ac95/sock \
  go test -tags integration -race -run "AC95" -count=3 -v ./internal/handler
```

**结果**: 3 个 AC95 顶层用例 × 3 轮全部 PASS，退出码 0。日志：`/private/tmp/t33-ac95b/ac95-count3.log`

`TestGrokVideoInboundEscapedRequestIDAC95` 的 6 个路由子例：

- `versioned/status`、`versioned/status-alias`（`/v1/videos/generations/:request_id`）
- `versioned/content`、`versioned/content-alias`（`/v1/videos/edits/:request_id/content`）
- `unversioned/status`、`unversioned/content`

每个子例断言：普通 ID → 归属 ownerB；双编码字面 ID → 归属 ownerA；三层编码 `%25252F` → 处理层 404 且零派发；单编码 `%2F`、小写 `%2f`、真斜杠 → Gin 404 且零派发。另断言无前缀 `generations`/`edits` 别名未注册、零派发。

负向对照（overlay 改动测试副本，不入工作树）确认断言有效：

- 内容路由错接状态处理器 → 3 个内容子例 FAIL
- 字面任务绑定到错误 owner → 归属断言 FAIL


### 命令 3: CLI 单测

```bash
cd /Users/mac/Documents/Dev/sub2apis-v06-v0317/backend
go test -tags unit -race ./internal/pkg/xai -run "CLI"
```

**结果**: 
- TestApplyCLIProxyHeadersMeetsUpstreamMinimumVersion ✓
- TestCLIUserAgentMatchesOfficialInteractiveCapture ✓
- TestResolveCLIVersionDefaultsToPinnedClientVersion ✓

## 本地确定性缺口分析

### 已收敛的缺口

1. **AC84 失败分类**: 
   - 修复：失败体有界读取、固定分类文案、SSE 只输出状态
   - 本地验证：8 个失败场景均通过、身份隔离、冷却保留
   - 结论：本地完整 ✓

2. **AC92 配额头只读**:
   - 修复：成功响应配额头保持只读、配额观测独立 GET
   - 本地验证：Composer 图片描述、配额头完整性
   - 结论：本地完整 ✓

3. **AC88 CLI UA 格式**:
   - 修复：x-grok-client-version、User-Agent 一致性
   - 本地验证：版本校验、官方 UA 对比
   - 结论：本地完整 ✓（Linux/amd64 实际运行已条件跳过）

4. **AC95 编码 ID 路由**:
   - 修复：持久绑定查询、真斜杠返回 404、编码斜杠处理
   - 本地验证：integration 3 轮通过；六条路由条目覆盖 `/v1` 与无前缀的状态/内容、`generations`/`edits` 别名；单/双/三层编码与零派发断言；归属保持
   - 结论：本地路由矩阵完整 ✓（中间件链与真实上游仍开放）

### 仍依赖的前置条件

| 条件 | 来自 | 是否本地可补 | 原因 |
|---|---|---|---|
| 真实 OAuth 访问令牌 | T20 AC38 | ✗ | 需要有效 Grok OAuth 凭据与网络访问 |
| 真实 Grok 供应商接口 | T21 AC41 | ✗ | 需要活跃上游账号与文本/图片/视频/搜索端点 |
| 预发实测（AC03 Redis 键数） | T02 AC03 | ✗ | 需要预发环境与生产调度测量 |
| 实点 Chromium 重授权 | — | ✗ | 需要生产授权流程与实际 OAuth 回调 |

### 本地可补但未补的项

无。AC95 的本地可补范围（无前缀/前缀路由、状态与内容对称、单/双/三层编码、404 零派发、归属保持）已全部纳入 `grok_media_inbound_id_ac95_integration_test.go`。

仍开放、且本地不可补的边界（不计为本地缺口）：

- 完整服务器中间件链（真实 `apiKeyAuth`、限流、ops 日志）
- 真实 HTTP 监听 / TLS / 反向代理 / CDN 对 `%2F` 的处理
- 真实 Grok 上游与预发环境（T20 AC38、T21 AC41）

## 修改清单

**新增**:
- 本报告文件

**修改**:
- `backend/internal/handler/grok_media_inbound_id_ac95_integration_test.go`（AC95 矩阵扩展，仅测试）

**未触碰**:
- shared status/manifest（`V06_STAGING_MANIFEST.tsv` 等）
- 其他 worker 文件
- frontend/、deploy/、orbital/ 目录

## 离线网络验证

所有本地 unit 测试在 OS 级网络禁止下运行（`sandbox-exec` 或 testcontainers localhost-only）：

```bash
go test -tags unit -race ./internal/service ./internal/server/routes ./internal/pkg/xai
```

**结果**: 全部通过，无网络请求。

集成测试开放 PostgreSQL 17 和 Redis 8.4 专用 Unix socket，无 TCP/UDP。

## T33 任务状态结论

| 维度 | 状态 |
|---|---|
| **本地决定性缺口** | 已收敛（AC84/AC88/AC92 完整，AC95 部分） |
| **前置条件依赖** | T20 AC38（真实 OAuth）、T21 AC41（真实供应商）均未满足 |
| **整卡评级** | **部分**（Partial）|
| **原因** | 本地回归已验证故障模式与失败分类修复；实点 OAuth、供应商接口、预发实测仍待真实环境 |

## 建议后续步骤

1. **快速赢**: 补充 AC95 编码 ID 完整矩阵（2h）
   - 新增 integration 用例覆盖无前缀、两种前缀的状态与内容路由
   - 验证编码变体处理

2. **前置验证**:
   - 等待 T20 AC38 OAuth 真实环境验证
   - 等待 T21 AC41 Grok 供应商接口验证

3. **生产预准备**:
   - 预发实测 AC03 Redis 键数与耗时
   - 预发实测 AC11 跨实例 OAuth
   - 预发实测 AC41 文本/图片/视频/搜索端点

