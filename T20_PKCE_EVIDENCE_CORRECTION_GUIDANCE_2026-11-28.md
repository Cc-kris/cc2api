# T20 PKCE Evidence: Correction Guidance

**Date:** 2026-11-28 · **Source:** T20_STALE_PKCE_EVIDENCE_SPOT_AUDIT_2026-11-28.md
**Scope:** Report-side wording only. No code, test, manifest, or status changes. No tests run.

## Boundary to preserve

- Local evidence: HTTP request/response shape, session consume and replay (400), and upstream call counts. All of it runs against the in-process fake client `grokOAuthBoundaryClient` (`grok_oauth_boundary_test.go:28-39`). No real socket is used.
- Not shown locally: whether xAI accepts a verifier or challenge, real redirect handling, Redis cross-instance consume, and staging or production behavior. Both reports already concede this (`T20_OAUTH_SSO_STAGING_READINESS_AUDIT.md:22-25,205-211,261-271`).

Keep this boundary in any edited sentence. Do not describe a local fake-client test as live IdP or Redis validation.

## F1: Stale line citation (low)

- Location: `T20_PKCE_FIX_REPORT.md:22`
- Current text: "(lines 470-498)"
- Issue: lines 470-489 now hold the corrected success and replay block. The cited range no longer contains the change it describes.
- Fix: Replace the line range with an anchor to assertion text, not line numbers. For example: "the exchange case whose body carries only `session_id`, `code`, and `state`, expecting 200 OK."

## F2: Cross-session claim overstated (low to medium)

- Location: `T20_PKCE_FIX_REPORT.md:32-35`
- Current text: "Verifies isolation across sessions."
- Issue: The test creates a second session (`:462-467`) but never exchanges it. Only same-session replay (`:483-488`) is exercised.
- Fix: Use one of these:
  - "Verifies same-session replay is rejected (400, `GROK_OAUTH_SESSION_NOT_FOUND`)."
  - "Verifies same-session replay rejection. Cross-session isolation is not tested."

## F3: `code_challenge` absence stated as evidence (low)

- Location: `T20_OAUTH_SSO_STAGING_READINESS_AUDIT.md:69`
- Current text: "Auth-url endpoint returns … (no `code_challenge` returned)."
- Issue: Line 459 is a comment. The only assertion is that `auth_url` is non-empty (line 458). The report presents the comment as verified.
- Fix: "Auth-url endpoint returns `session_id`, `state`, and a non-empty `auth_url`." Remove the parenthetical. If the absence is mentioned at all, label it as a code comment, not a tested assertion.

## F4: Stale test doc comment (low)

- Location: `grok_oauth_boundary_test.go:430`. The readiness audit inherits it as ✅ evidence at `T20_OAUTH_SSO_STAGING_READINESS_AUDIT.md:66` and `:298`.
- Current text: "rejects mismatched verifiers without calling upstream"
- Issue: No mismatched-verifier case exists in `:431-489`.
- Fix: Change the comment to: "Verifies server-side session+PKCE: auth-url returns session_id and state; exchange consumes the session by session_id and code, and rejects replay."
- Owner note: This is a one-line comment change in a test file. The test file's owner makes it, not the report author.

## No action needed

- Contract text in both reports matches current code. The exchange body has no `verifier` field (`T20_OAUTH_SSO_STAGING_READINESS_AUDIT.md:51,167-175`).
- Test range `:431-489` cited in the readiness audit (`:66`, `:298`) matches the file.
- `T20_PKCE_FIX_REPORT.md:9-16` (handler and service contract) is not contradicted.
- Not verified by this pass: `grok_oauth_service.go`, `grok_oauth_handler.go`, `pkg/xai/oauth.go`, `grok_oauth_t20_timeout_test.go`, and the pass claims at `T20_PKCE_FIX_REPORT.md:39-75` and `T20_OAUTH_SSO_STAGING_READINESS_AUDIT.md:74`. These are neither confirmed nor disproven.
