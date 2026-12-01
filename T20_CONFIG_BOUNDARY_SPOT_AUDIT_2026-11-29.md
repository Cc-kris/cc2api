# T20 Config Boundary Audit — 2026-11-29

**Task:** Verify T20_OAUTH_SSO_STAGING_READINESS_AUDIT.md claims against actual codebase.  
**Scope:** Read-only local spot-check; no network, credentials, staging, production, Docker, commits, or deploy.  
**Status:** ✓ Complete.

---

## Finding 1: Report uses wrong config names

**Claim:** Report §5 references `xai.OAuth.*` and `redis.client` config keys.  
**Fact:** Neither exists in code.

- **OAuth:** Declared as `XAI_OAUTH_*` env vars in `backend/internal/pkg/xai/oauth.go:39-43`
  - `XAI_OAUTH_AUTHORIZE_URL`, `XAI_OAUTH_TOKEN_URL`, `XAI_OAUTH_CLIENT_ID`, `XAI_OAUTH_SCOPE` (omitted from report), `XAI_OAUTH_REDIRECT_URI`
- **Redis:** Top-level `redis` struct field, not `redis.client` (`backend/internal/config/config.go:79, 1261-1281`)

**Action needed:** Replace all `xai.OAuth.*` with `XAI_OAUTH_*` env names; replace `redis.client` with top-level `redis.*` field names. Add `XAI_OAUTH_SCOPE`.

---

## Finding 2: Timeout claims lack test pins

**Claim:** Report §5 cites `grok_oauth_t20_timeout_test.go` for 60s token POST and 30m session TTL.  
**Fact:** Neither is pinned by that file. The file pins only 120s SSOConversionTimeout—which report does not mention.

- **60s token POST:** Code only (`grok_oauth_client.go:32, :130`). No test assertion.
- **30m session TTL:** Code only (`oauth.go:37` constant). No test pins literal value (self-referential in `oauth_redis_fallback_test.go:54,68,76`).
- **120s SSOConversionTimeout:** *Pinned by test* (`sso_device.go:29` → `grok_oauth_t20_timeout_test.go:18-21, :27-54, :59-78`). Missing from report entirely.

**Action needed:** Separate code-only 60s/30m from test-pinned 120s. Document the gap.

---

## Verification scope (local, not staging)

Evidence comes from static code reading only. Local check cannot verify:
- Real xAI app accepts env-var defaults/overrides
- Authorization/token endpoints, redirect behavior against live x.ai
- Device-flow SSO flow completion
- Token expiry, refresh, revocation
- Real Redis cluster persistence and TTL enforcement

These require staging/production IdP validation.

---

**Conclusion:**

Report contains three factual errors: wrong config names (xai.OAuth.*, redis.client), incomplete OAuth keys (missing XAI_OAUTH_SCOPE), and misdirected timeout citations (60s/30m unpinned; 120s pinned but absent from report). Corrections listed in `T20_CONFIG_CORRECTION_GUIDANCE_2026-11-28.md` already stand.

