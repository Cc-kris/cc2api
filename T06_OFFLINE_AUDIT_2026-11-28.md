# T06 本地离线审计报告（2026-11-28）

## 范围

审计 V06-T06（AC11 跨实例 Redis OAuth 会话）的本地证据：PKCE/state/会话一次性、重放拒绝、provider/endpoint/header 持久化、Redis 会话行为、确定性失败路径。仅本地离线；未执行 reset、clean、commit、push、tag、release、deploy；未修改 shared manifest、最终报告、任务总台账或其他 worker 文件。

**工作树**: `/Users/mac/Documents/Dev/sub2apis-v06-v0317`（独立 git worktree）
**当前分支**: `feat/v06-on-v0317`
**工具链**: go1.27.4 darwin/arm64；网络由 `sandbox-exec -p '(version 1)(allow default)(deny network*)'` 在 OS 层阻断，`GOPROXY=off`。

## 结论摘要

- 既有离线证据覆盖 PKCE 保存与转发、state 常量时间比较、`SET NX` 原子消费、TTL/过期/删除可见性、远端未命中不回退本地、写失败才本地回退、消费后上游未调用等路径，本次全部复跑通过。
- 冻结双进程证据（`/private/tmp/v06-ac11-gin.laVfPg`，基线 `68vi_pot`）复跑可重现：轮次断言与记录一致，两个进程 PID 不同。
- 发现一处窄缺口并补 1 个定向离线回归：**跨实例并发兑换的服务层组合保证**——既有测试只覆盖"存储层并发消费"与"服务层顺序重放"，没有测试两个实例并发走完整 `ExchangeCode` 时上游授权码只兑换一次，也没有断言回调实例把发起实例的 PKCE verifier / redirect_uri 转发给 token 端点。
- T06 仍为 **局部**：真实预发 OAuth/SSO 手工验证、真实身份提供方、生产 Redis 未验证。

## 覆盖矩阵

| 维度 | 实现位置 | 既有/新增测试 | 本次离线结果 |
|---|---|---|---|
| PKCE 生成与持久化 | `grok_oauth_service.go:60-84`（verifier/challenge 写入 session） | `TestSessionStoreRedisCrossInstanceSingleUse`（DTO 全字段含 verifier/challenge） | PASS |
| PKCE 跨实例转发 | `grok_oauth_service.go:167`（用持久化 verifier/redirect/clientID 兑换） | **新增** `TestAC11ConcurrentCrossInstanceExchangeRedeemsSessionOnce`（S256(verifier)=auth_url.code_challenge） | PASS |
| state 校验 | `grok_oauth_service.go:143-148`（`subtle.ConstantTimeCompare`） | `TestGrokOAuthServiceCrossInstanceValidatesBeforeConsumingSession`、`TestGrokOAuthHandlerExchangeCodeValidatesBeforeConsumingAndSetsNoStore` | PASS |
| redirect_uri 校验 | `grok_oauth_service.go:157-161` | 同上；handler 用例 `mismatched redirect_uri override` | PASS |
| 会话一次性/原子消费 | `redissession/store.go:97-125`（`SETNX` + `EXISTS`）；`xai/oauth.go:199-214` | `TestSessionStoreRedisCrossInstanceSingleUse`（16 并发，仅 1 成功） | PASS |
| 重放拒绝 | 消费后 `Delete` + used-key | `TestGrokOAuthServiceCrossInstanceValidatesBeforeConsumingSession`、`TestAC38ExhaustedSessionErrorPrecedesUpstreamExchange`、`TestGrokOAuthHandlerPKCEChallengeVerifierBinding`（该用例本身见下文失败项） | PASS（服务/store 层） |
| 并发兑换只一次 | `grok_oauth_service.go:162-175`（验证→消费→兑换顺序） | **新增** 上述并发用例：16 并发、双实例、成功 1 次、上游调用 1 次 | PASS |
| 上游空 token 失败关闭 | `grok_oauth_service.go:170-173` | `TestGrokOAuthHandlerExchangeCodeValidatesBeforeConsumingAndSetsNoStore`（502） | PASS |
| 代理查询失败不烧会话 | `grok_oauth_service.go:152-156` | `TestAC38ProxyLookupFailureDoesNotConsumeSession`、handler `proxy lookup error` 用例 | PASS |
| Redis TTL/过期/删除可见 | `xai/oauth.go:145-197`；`redissession` used-key TTL | `TestSessionStoreRedisCrossInstanceSingleUse`（TTL、used-key、`Delete` 跨实例、`Advance` 过期） | PASS |
| 远端未命中不复活本地 | `xai/oauth.go:145-190` | `TestSessionStoreRedisFallbackIsLimitedToFailedWrites` | PASS |
| 写失败本地回退 | `xai/oauth.go:123-143` | 同上（`SetDown`） | PASS |
| endpoint（base_url）持久化 | `grok_oauth_service.go:311`；SSO 导入保留运营 base_url | `TestGrokOAuthServiceBuildAccountCredentialsDefaultsToSubscriptionProxy`、`TestGrokSSOImportCredentialsPreservesRequestedBaseURL`、`TestGrokSSOImportCredentialsDefaultsToOfficialBaseURL`、`TestGrokOAuthSanitizeStoredCredentialsKeepsOperationalKeys` | PASS |
| header override 持久化边界 | `grok_oauth_handler.go` SSO 导入仅保留白名单字段 | `TestGrokOAuthHandlerSSOBatchPartialFailureSecretStrippingAndURLGuards`（拒绝注入 Authorization 的 header override、拒绝带 query/fragment 的 base_url） | PASS |
| provider/type 落库 | `grok_oauth_handler.go:246-247, 409-410`（`PlatformGrok`/`AccountTypeOAuth`） | 仓储落库为 `//go:build integration`（`TestGrokCredentialOpsPGPersistsAndReadsBack`），本次未跑私有 PostgreSQL | 未复跑，沿用 T17/T19 证据 |
| Redis 额度缓存 | `billing_cache_service*.go` | `TestIncrementUserPlatformQuotaUsage_SyncCallsCache`、`TestCheckUserPlatformQuotaEligibility_*` | PASS |
| OAuth 注册额度快照 | `auth_service*.go` | `TestAuthService_OAuthSignupSnapshotsMergedAuthSourcePlatformQuotas`、`TestAuthService_OAuthExistingUserDoesNotSnapshotQuotaRows` | PASS |

## 新增离线回归（唯一缺口）

`backend/internal/service/grok_oauth_ac11_concurrency_test.go`（`//go:build unit`）

`TestAC11ConcurrentCrossInstanceExchangeRedeemsSessionOnce`：
1. 两个 `ProvideGrokOAuthService` 实例各用独立 Redis 客户端、共享同一 `redisfake`（无套接字）。
2. 实例 A 生成 auth URL；先断言实例 B **能**从 Redis 读到该会话（确定性证明跨实例共享，而非本进程内存）。
3. 16 个 goroutine 同时发起兑换（A/B 交替），断言：成功恰好 1 次、token 端点调用恰好 1 次、其余尝试以 `GROK_OAUTH_SESSION_ALREADY_USED` 或 `GROK_OAUTH_SESSION_NOT_FOUND` 失败关闭。
4. 断言实际送达 token 端点的 verifier 满足 `S256(verifier) == auth_url.code_challenge`，且 redirect_uri 与发起实例持久化值一致。

该用例只新增 T06 证据，不修改生产代码与其他 worker 文件。并发计数用 `atomic`，上游桩加锁，`-race` 下稳定。

## 冻结双进程证据复跑

- 夹具：`/private/tmp/v06-ac11-gin.laVfPg/`（`run.py` 以 `-overlay` 注入 `ac11_test.go` 到冻结树 `/private/tmp/v06-final-gate.68vi_pot/source/backend`，`-race -tags unit -c` 编译）。
- Redis：私有 `redis-server`，仅 Unix socket，`sandbox-exec` 除该 socket 外拒绝网络。
- 结果（本次复跑，exit 0）：

```
{"round": 1, "issuer": {"consumed": true, "exchange_calls": 0, "pid": 29344}, "callback": {"exchange_calls": 1, "pid": 29373, "rejected_before_exchange": 2}}
{"round": 2, "issuer": {"consumed": true, "exchange_calls": 0, "pid": 29429}, "callback": {"exchange_calls": 1, "pid": 29430, "rejected_before_exchange": 2}}
Private Redis stopped and socket removed.
```

- 与 2026-11-28 07:03 的原始记录一致：issuer 复核时已消费且上游 0 次，callback 上游 1 次、兑换前拒绝 2 次（错误 state、错误 redirect），两侧 PID 不同。

## 发现：另一 worker 的未完成用例（未修改）

`TestGrokOAuthHandlerPKCEChallengeVerifierBinding` 在**本工作树**失败：

```
grok_oauth_boundary_test.go:458: code_challenge must be generated
```

- 该函数在 `HEAD` 不存在（`git show HEAD:...grok_oauth_boundary_test.go` 计数 0），是工作树中尚未提交的新增。
- 失败原因：handler 的 auth-url 响应类型 `service.GrokAuthURLResult` 只含 `AuthURL/SessionID/State`，不含 `code_challenge`；而测试读取 `data.code_challenge`。
- 与本任务改动无关（`internal/service` 新增测试不进入 `internal/handler/admin` 包编译），按"不修改其他 worker 文件"的要求保持原样，仅记录。

## 未闭合边界（保持 open）

1. 真实预发跨实例 OAuth 手工验证（AC11 验收条件本体）。
2. 真实身份提供方（xAI 授权端点、token 端点、PKCE 强制、SSO cookie 兑换）。
3. 生产 Redis（真实多实例拓扑、驱逐/故障转移/延迟对 `SETNX` 语义的影响）。
4. PostgreSQL 中的 provider/endpoint/header 实际落库往返（本次未跑私有集成库）。

## 变更文件

- `backend/internal/service/grok_oauth_ac11_concurrency_test.go`（新增，untracked）
- `T06_OFFLINE_AUDIT_2026-11-28.md`（本文件）
- `.v06-t06-analysis.md`（更新为指向本报告，撤回"无需新增测试"的旧结论）

## 状态

**T06 仍为「局部」**。本地离线证据已补齐服务层并发组合保证；卡片唯一剩余真实环境边界不变。
