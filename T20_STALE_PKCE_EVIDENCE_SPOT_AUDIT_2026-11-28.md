# T20 Stale PKCE Evidence — Narrow Spot Audit

**Date:** 2026-11-28 · **Mode:** report-only, no edits/test runs/network
**Checkout:** `/Users/mac/Documents/Dev/sub2apis-v06-v0317`
**Scope read (only):** `T20_PKCE_FIX_REPORT.md`, `T20_OAUTH_SSO_STAGING_READINESS_AUDIT.md`,
`backend/internal/handler/admin/grok_oauth_boundary_test.go:428-489`
**Question:** do either report still assert the old top-level `code_challenge`/`verifier`
request contract, or a failing PKCE test that no longer matches current DTO/service?

## Verdict

**No live stale *contract* claim.** Both reports describe the current contract — verifier
generated/stored/used server-side, exchange body carries only `session_id`/`code`/`state`.
Confirmed against the current test body. Two **residual stale/overstated items** remain:
one line-number citation that now points at the corrected code, and one behavioral claim
the test does not actually exercise.

## 1. Current production contract (as evidenced by the focused test)

- `grok_oauth_boundary_test.go:472-481` — exchange POST body has only `session_id`, `code`,
  `state`; no `verifier`/`code_verifier`; expects `200 OK` and one upstream call.
- `grok_oauth_boundary_test.go:451-459` — auth-url returns `session_id`, `state`, `auth_url`;
  `code_challenge` is asserted only via `auth_url` non-emptiness (line 458), absence is a
  comment (line 459), **not** an assertion.
- `grok_oauth_boundary_test.go:483-488` — replay of the same body → `400` +
  `GROK_OAUTH_SESSION_NOT_FOUND`, upstream still called once.
- No test line sends a client-supplied verifier. Contract matches both reports.

## 2. Findings

**F1 (stale line citation, low).** `T20_PKCE_FIX_REPORT.md:22` says the invalid
client-verifier exchange was removed at "(lines 470-498)". In the current file, lines
470-489 are the *corrected* success+replay block and the function ends at 489; the cited
range no longer contains what it describes. Historical narrative, but unverifiable as
written and misleading to a line-following reader.

**F2 (overstated behavior, low-med).** `T20_PKCE_FIX_REPORT.md:32-35` claims the replay
test also "Verifies isolation across sessions." The body generates session 2 (`:462-467`)
but never exchanges it, so cross-session isolation of consumption is not exercised. Only
same-session replay (`:483-488`) is covered.

**F3 (overstated evidence, low).** `T20_OAUTH_SSO_STAGING_READINESS_AUDIT.md:69` lists as
tested: "Auth-url endpoint returns … (no `code_challenge` returned)." The test never asserts
absence; it is a comment at `:459`. The report upgrades an intent into verified evidence.

**F4 (adjacent, in-file not in-report).** Test doc comment `grok_oauth_boundary_test.go:430`
still says the test "rejects mismatched verifiers without calling upstream." No mismatched-
verifier case exists in `:431-489` any more. The readiness audit inherits this test as its
PKCE evidence (`:66`, `:298`), so the stale comment sits under a ✅ in the manifest.

**Not stale:** `T20_OAUTH_SSO_STAGING_READINESS_AUDIT.md:51,167-175` (no `verifier` field
in `GrokExchangeCodeRequest`), `:66` and `:298` (test range `431–489`, matches exactly),
`:69-72` items 1-4 minus the parenthetical in F3, and `T20_PKCE_FIX_REPORT.md:9-16`
(handler/service contract). None of these contradicts current code.

## 3. Local vs live-IdP boundary

- **Locally demonstrated:** HTTP-level request/response shape of this handler, session
  consume/replay at `400`, upstream-call counting — all against an in-process fake client
  (`grokOAuthBoundaryClient`, `:28-39`). No real socket.
- **Not demonstrated here:** that xAI rejects or accepts any particular verifier/challenge;
  real redirect handling; Redis cross-instance consume; staging/production behavior.
  Both reports already concede this (`READINESS:22-25,205-211,261-271`).
- **Unverified by this audit:** every other file those reports cite
  (`grok_oauth_service.go`, `grok_oauth_handler.go`, `pkg/xai/oauth.go`,
  `grok_oauth_t20_timeout_test.go`) was out of scope and not read. Their line ranges and
  ✅ status stand unconfirmed, not disproven.
- **Test pass claims** (`PKCE_FIX_REPORT:39-75`, `READINESS:74`) were not re-run; no test
  evidence was produced or contradicted by this pass.

## 4. Recommended (report-side only)

1. Replace the `"lines 470-498"` reference with a stable anchor (test name + assertion text).
2. Drop or qualify "isolates across sessions" and "no `code_challenge` returned" until
   asserted.
3. Align the `:430` doc comment with what `:431-489` actually checks.
