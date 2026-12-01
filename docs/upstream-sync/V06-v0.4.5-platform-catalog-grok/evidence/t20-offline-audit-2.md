# T20 第二轮离线审计（AC38–40、95）

范围：endpoint/operator-header 持久化与失败路径的会话保留。
工作树：`/Users/mac/Documents/Dev/sub2apis-v06-v0317`（分支 `feat/v06-on-v0317`，基线 `604dea1f1`）。
本轮未联网、未使用真实凭据或生产数据，未 reset/clean/commit/push/tag/release/deploy，未改共享清单、总报告、任务台账（`task-evidence.md`）或其他 worker 文件。

## 审计结论：已有覆盖

| 审计点 | 既有证据 | 结果 |
| --- | --- | --- |
| OAuth endpoint 预设 | `internal/pkg/xai/oauth_ac95_issuer_test.go`：issuer/discovery/authorize/token 字面量固定、均由 `https://auth.x.ai` 派生、非法 override（相似域/HTTP）拒绝 | 通过 |
| SSO 设备流 endpoint 与 Cookie 边界 | `internal/pkg/xai/sso_device_ac39_isolation_test.go`、`sso_device_test.go`：仅 `accounts.x.ai`/`auth.x.ai` HTTPS:443、Cookie 域不可放宽、超长丢弃、只有 accounts 可写 sso | 通过 |
| 代理失败保留会话 | `internal/service/grok_oauth_ac38_order_test.go`（`PROXY_NOT_FOUND` 后同一会话仍可兑换一次）；`internal/handler/admin/grok_oauth_boundary_test.go`（`PROXY_NOT_FOUND`→400、`PROXY_LOOKUP_FAILED`→503，均不消费会话且后续有效兑换成功） | 通过 |
| nil client / 错误分类 | `grok_oauth_ac38_order_test.go` 五个入口 `GROK_OAUTH_CLIENT_UNAVAILABLE`；handler 边界测试分类 502/400/503 | 通过 |
| 无意外 DB/配额写 | `internal/service/grok_t20_reauth_persistence_test.go`：失败路径凭据、extra、临时调度、错误写、缓存失效计数均为零；成功 CAS 失效时不写不失效 | 通过 |
| 刷新令牌优先级 | `grok_oauth_service_test.go`：未轮换时保留提交的 refresh_token；轮换写回另有 `oauth_refresh_api_test.go` 覆盖 | 通过 |
| 120s 本地上限 | `internal/repository/grok_oauth_t20_timeout_test.go`：固定 120s，长调用方被截断、短调用方不被延长 | 通过 |

## 本轮新增：唯一一条窄测试

`backend/internal/service/grok_oauth_t20_sso_precedence_test.go`
`TestGrokT20SSORefreshTokenCannotReplaceMissingAccessToken`

补齐此前未固定的 SSO access/refresh 令牌优先级：

- 兑换响应只有空白 access_token、但有 refresh_token 时，`ConvertFromSSO` 必须以 `GROK_OAUTH_ACCESS_TOKEN_MISSING`（502）失败关闭，且不返回 token info —— refresh_token 不能被提升为 access_token。
- 两个令牌都存在时，access_token 为权威值，SSO refresh_token 原样进入 `BuildAccountCredentials` 供后续轮换。

仅有进程内 stub，无 transport、监听或网络。

## 运行方式与结果

统一在 OS 级禁网下运行：

```
sandbox-exec -p '(version 1)(allow default)(deny network*)' \
  env GOPROXY=off GOFLAGS=-mod=mod go test -tags unit -count=1 ...
```

| 命令（`-run` 模式） | 包 | 结果 |
| --- | --- | --- |
| `TestGrokT20SSORefreshTokenCannotReplaceMissingAccessToken\|TestAC38\|TestGrokT20` | `./internal/service/` | ok 1.231s |
| `TestGrokT20` | `./internal/repository/` | ok 0.990s |
| `TestAC95\|TestAC39\|TestConvertSSOToBuild\|TestNormalizeSSO\|TestSSOConsentToken\|TestSSODeviceCookieJar` | `./internal/pkg/xai/` | ok 0.554s |

## 观察到的既有失败（非本轮引入，未修改）

`./internal/handler/admin/` 下 `TestGrokOAuthHandlerPKCEChallengeVerifierBinding` 在 OS 禁网下单跑失败：
`grok_oauth_boundary_test.go:458: code_challenge must be generated`。

原因：该测试读取 `data.code_challenge`，而当前工作树的 `GrokOAuthHandler.GenerateAuthURL` 直接返回 `service.GrokAuthURLResult`（字段仅 `auth_url`/`session_id`/`state`），不含 `code_challenge`。该测试文件与 handler 均为工作树中未提交修改（`git status` 显示 `M`），属于其他在途改动；本轮未触碰。该失败与新增的 service 包测试无调用关系。

## 仍待外部环境验证（T20 保持局部）

- 预发环境真实 OAuth 授权与 SSO 手工检查。
- 真实身份提供方（xAI 线上设备流/授权码流）。
- 生产数据库读写与配额生效验证。
- 上述 PKCE handler 用例与在途 operator-header 改动需由对应 owner 收敛。

**结论：T20（AC38–40、95）本轮仍为局部，未闭环。**
