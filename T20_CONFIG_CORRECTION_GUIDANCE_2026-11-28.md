# T20 Config Documentation Corrections — 2026-11-28

**Purpose:** Report-only guidance for T20_OAUTH_SSO_STAGING_READINESS_AUDIT.md §5–§6.1.
No files edited. No code, tests, deploy, or external validation executed.

---

## Correction 1: Replace `xai.OAuth.*` with `XAI_OAUTH_*` env vars

**Current (incorrect):** §5 references `xai.OAuth.ClientID`, `xai.OAuth.RedirectURI`, etc.

**Actual config keys:** OAuth parameters are read from environment variables:
- `XAI_OAUTH_AUTHORIZE_URL` (backend/internal/pkg/xai/oauth.go:39)
- `XAI_OAUTH_TOKEN_URL` (backend/internal/pkg/xai/oauth.go:40)
- `XAI_OAUTH_CLIENT_ID` (backend/internal/pkg/xai/oauth.go:41)
- `XAI_OAUTH_REDIRECT_URI` (backend/internal/pkg/xai/oauth.go:43)

Validation occurs in `ValidatedAuthorizeURL()` (oauth.go:245) and `ValidatedTokenURL()` (oauth.go:253).
Default values: `DefaultClientID` (oauth.go:34) and `DefaultRedirectURI` (oauth.go:36).

**Action:** Replace all `xai.OAuth.*` dotted-key references with `XAI_OAUTH_*` env var names.

---

## Correction 2: Add `XAI_OAUTH_SCOPE` (omitted from report)

**Current (incomplete):** §5 lists four OAuth keys; scope is missing.

**Actual:** `XAI_OAUTH_SCOPE` is declared at backend/internal/pkg/xai/oauth.go:42 and
read alongside other OAuth env vars in oauth.go:519-527.

**Action:** Add `XAI_OAUTH_SCOPE` to the documented OAuth configuration set.

---

## Correction 3: Replace `redis.client` with top-level `redis` section

**Current (incorrect):** §5 references `redis.client` as a configuration key.

**Actual structure:** Redis is a top-level config section with these fields:
- host, port, username, password, db (backend/internal/config/config.go:1261-1281)
- dial_timeout_seconds, read_timeout_seconds, write_timeout_seconds
- pool_size, min_idle_conns, enable_tls

Defaults: redis.host=localhost, redis.port=6379, etc. (config.go:1816-1826).
No `client` subkey exists in RedisConfig struct.

Redis persistence is wired via `ProvideGrokOAuthService` → `xai.NewRedisSessionStore`
(wire.go:25-27), nil-safe if Redis is absent (oauth.go:115-121).

**Action:** Replace `redis.client` references with top-level `redis.*` field names.

---

## Correction 4: Separate code-only 60s/30min from pinned 120s timeout

**Current (mixed):** §5 cites grok_oauth_t20_timeout_test.go for both
"HTTP POST timeout: 60 seconds" and "Session TTL: 30 minutes".

**Actual evidence:**
- **60 s token-POST timeout:** Code only (grok_oauth_client.go:32, :130).
  No test pins this value.
- **30 min session TTL:** Code only (oauth.go:37, constant SessionTTL).
  Test oauth_redis_fallback_test.go:54,68,76 compares against SessionTTL itself
  (self-referential; cannot catch value change).
- **Pinned by test:** 120 s SSO conversion timeout (sso_device.go:29).
  Three tests in grok_oauth_t20_timeout_test.go assert this value
  (TestGrokT20SSOConversionTimeoutIs120Seconds, l.18-21; others l.27-54, l.59-78).

**Action:** State that 60s and 30min are code-only literals; call out 120s as the
only timeout with test coverage. Note gap: report omits the 120s SSOConversionTimeout.

---

## Remaining Open Items

**Not verified locally (require live IdP / Redis validation in staging):**
- xAI OAuth app accepting env-var defaults/overrides
- Authorization endpoint, token endpoint, redirect behaviour against live x.ai
- Device-flow SSO flow completion
- Token expiry, refresh, revocation
- Real Redis cluster persistence and TTL enforcement

