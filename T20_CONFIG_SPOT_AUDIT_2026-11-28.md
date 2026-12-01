# T20 Config-Key Spot Audit — 2026-11-28

**Scope:** read-only local check in `/Users/mac/Documents/Dev/sub2apis-v06-v0317`
(branch `release/v0.3.19`). No network, credentials, IdP, staging, production,
Docker, deploy, commit, push, tag, reset, or clean. No existing file was edited.
**Report under test:** `T20_OAUTH_SSO_STAGING_READINESS_AUDIT.md` §5 (lines 185-191)
and §6.1 (lines 197-203).

## Q1 — Do the report's `xai.OAuth.*` / `redis.client` keys match actual config?

**No.** Three findings:

1. There is no `xai.OAuth` namespace. `backend/internal/config/config.go` has zero
   `xai` matches (case-insensitive rg). The real knobs are env vars declared at
   `backend/internal/pkg/xai/oauth.go:39-43`:
   - `XAI_OAUTH_AUTHORIZE_URL` (l.39)
   - `XAI_OAUTH_TOKEN_URL` (l.40)
   - `XAI_OAUTH_CLIENT_ID` (l.41)
   - `XAI_OAUTH_SCOPE` (l.42) — not documented in the report at all
   - `XAI_OAUTH_REDIRECT_URI` (l.43)
   They are read through `envOrDefault`/`os.Getenv` (`oauth.go:519-527`) and
   validated by `ValidatedAuthorizeURL()` (`oauth.go:245`) /
   `ValidatedTokenURL()` (`oauth.go:253`). The report's dotted CamelCase form
   (`xai.OAuth.ClientID`) matches no config key, env var, or struct field.
   The *default values* do match: `DefaultClientID` (`oauth.go:34`) and
   `DefaultRedirectURI` (`oauth.go:36`).

2. `redis.client` is not a key. Redis is the `redis` section:
   - `Redis RedisConfig \`mapstructure:"redis"\`` — `config.go:79`
   - struct fields `host/port/username/password/db/dial_timeout_seconds/`
     `read_timeout_seconds/write_timeout_seconds/pool_size/min_idle_conns/`
     `enable_tls` — `config.go:1261-1281`
   - defaults (`redis.host=localhost`, `redis.port=6379`, …) — `config.go:1816-1826`
   No `client` subkey exists in `RedisConfig`.

3. The report's intent (Redis ⇒ cross-instance persistence) is real but wired
   differently: `ProvideGrokOAuthService` passes `redisClient` into
   `xai.NewRedisSessionStore` (`backend/internal/service/wire.go:25-27`), which
   is nil-safe (`oauth.go:115-121`). It is gated by the presence of a Redis
   client / `redis.host`, not by a `redis.client` key.

## Q2 — Are the stated OAuth timeout/TTL values pinned by a test, or code only?

**Code/config only.** Both reported values are unpinned; the value that *is*
pinned is not in the report.

- Report §5 cites `backend/internal/repository/grok_oauth_t20_timeout_test.go`
  for "HTTP POST timeout: 60 seconds" and "Session TTL: 30 minutes". That file
  pins neither. Its three tests all cover the **120 s SSO conversion** bound:
  - `TestGrokT20SSOConversionTimeoutIs120Seconds` (l.18-21) asserts
    `xai.SSOConversionTimeout == 120*time.Second`
  - `TestGrokT20ConvertSSOCapsLongerCallerDeadline` (l.27-54)
  - `TestGrokT20ConvertSSOHonoursShorterCallerDeadline` (l.59-78)
- 60 s token-POST timeout exists only as code literals:
  `backend/internal/repository/grok_oauth_client.go:32`
  (`SetTimeout(60 * time.Second)` in `newReqClient`) and `:130`
  (`Timeout: 60 * time.Second` in `createGrokReqClient`). No test asserts 60 s;
  test-file hits for `60 * time.Second` are unrelated e2e harness clients
  (e.g. `backend/internal/integration/e2e_gateway_test.go:210`).
- 30 min session TTL exists only as the constant
  `SessionTTL = 30 * time.Minute` at `backend/internal/pkg/xai/oauth.go:37`,
  used at `oauth.go:118,156,176,232`. No test pins the literal 30 minutes for
  the xai package: `backend/internal/pkg/xai/oauth_redis_fallback_test.go:54,68,76`
  compares `srv.TTL(...)` against `SessionTTL` itself (self-referential, so it
  cannot catch a value change); `backend/internal/pkg/antigravity/oauth_test.go:699`
  pins a different package's constant.
- Related gap: the report never mentions the 120 s `SSOConversionTimeout`
  (`backend/internal/pkg/xai/sso_device.go:29`), the one timeout that is
  actually test-pinned.

## Local-vs-staging boundary

Findings come from static reading of source plus existing unit-test sources;
nothing was executed and no external endpoint was touched. They show only that
the report's *names* are wrong and its *timing claims* lack test pins. They say
nothing about whether a real xAI app accepts these defaults/overrides in
staging — authorize/token/redirect behaviour against live x.ai, device-flow SSO,
token expiry/refresh, and a real Redis cluster remain unverified locally.
