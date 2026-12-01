# T06/T20 Local Evidence Review (2026-11-28)

**Independent, local-only review of the T06/T20 OAuth/SSO readiness evidence.**
No network, no credentials, no real OAuth/IdP, no staging/production access, no
Docker pulls, no deploy, no commit/push/tag/reset/clean. Existing files were read
only; this report is the sole artifact produced.

- **Worktree:** `/Users/mac/Documents/Dev/sub2apis-v06-v0317`
- **Branch / HEAD:** `feat/v06-on-v0317` @ `604dea1f1`
- **Mode:** read-only static review + network-denied test execution
- **Go:** 1.27.4 darwin/arm64 (via cached toolchain), `GOPROXY=off`

---

## 1. Scope and method

Reviewed the implementation, the handler/service/store tests that the T06/T20
reports cite as evidence, and the reports themselves. Then re-ran the cited
tests under OS-level network denial and compared what each test *actually
asserts* against what the reports *claim* it asserts.

Verdicts below use three labels:

- **PROVEN** — a specific local test asserts the exact behavior, and I re-ran it.
- **CODE-ONLY** — true of the code by inspection, not asserted by any test.
- **NOT LOCAL** — requires a live IdP / real Redis / staging; out of scope here.

## 2. Network denial

Every test run was wrapped in:

```
sandbox-exec -p '(version 1)(allow default)(deny network*)' env GOPROXY=off ...
```

Control proving egress is actually blocked:

```
$ sandbox-exec -p '(version 1)(allow default)(deny network*)' \
    /usr/bin/curl -sS -m 5 https://example.com
curl: (6) Could not resolve host: example.com
exit=6
```

So a passing test could not have reached `auth.x.ai`, a Redis server, or the
module proxy.

## 3. Documents reviewed

| Document | Role |
| --- | --- |
| `T20_OAUTH_SSO_STAGING_READINESS_AUDIT.md` | Primary claim set under review |
| `T20_PKCE_FIX_REPORT.md` | PKCE test-correction record |
| `T06_OFFLINE_AUDIT_2026-11-28.md` | Earlier offline audit (Chinese) |
| `T06_FINAL_REAUDIT_REPORT_2026-11-28.md` | "All 12 tests pass" re-audit |
| `.v06-t06-analysis.md` | AC11 gap analysis |
| `docs/upstream-sync/.../evidence/t20-offline-audit-2.md` | T20 evidence note |
| `backend/internal/service/grok_oauth_service.go` | Auth URL + exchange |
| `backend/internal/pkg/xai/oauth.go` | Session store, PKCE helpers, TTL |
| `backend/internal/pkg/redissession/store.go` | Redis single-use claim |
| `backend/internal/repository/grok_oauth_client.go` | Token POST, timeouts, SSO convert |
| `backend/internal/handler/admin/grok_oauth_handler.go` | Handler contracts, SSO batch |
| `backend/internal/testutil/redisfake/fake.go` | Socketless Redis fake |
| handler/service/store test files listed in §4 | Cited evidence |

## 4. Test execution (exact commands and results)

All run from `backend/` with the sandbox wrapper above.

**xai session store** — `TestSessionStoreRedisCrossInstanceSingleUse`,
`TestSessionStoreRedisFallbackIsLimitedToFailedWrites`:

```
go test -tags unit -count=1 -v -run 'TestSessionStoreRedisCrossInstanceSingleUse|TestSessionStoreRedisFallbackIsLimitedToFailedWrites' ./internal/pkg/xai/
ok  github.com/Wei-Shaw/sub2api/internal/pkg/xai  0.830s
```

**service layer** — cross-instance validate-before-consume, AC11 concurrency,
AC38 ordering, SSO precedence:

```
go test -tags unit -count=1 -v -run 'TestGrokOAuthServiceCrossInstanceValidatesBeforeConsumingSession|TestAC11ConcurrentCrossInstanceExchangeRedeemsSessionOnce|TestAC38ExhaustedSessionErrorPrecedesUpstreamExchange|TestAC38ProxyLookupFailureDoesNotConsumeSession|TestGrokT20SSORefreshTokenCannotReplaceMissingAccessToken' ./internal/service/
ok  github.com/Wei-Shaw/sub2api/internal/service  1.258s
```

**repository** — `-run 'TestGrokT20'` (3 tests, all pin `SSOConversionTimeout == 120s`):

```
go test -tags unit -count=1 -v -run 'TestGrokT20' ./internal/repository/
ok  github.com/Wei-Shaw/sub2api/internal/repository  0.951s
```

**handler/admin**:

```
go test -tags unit -count=1 -v -run 'TestGrokOAuthHandlerPKCEChallengeVerifierBinding|TestGrokOAuthHandlerExchangeCodeValidatesBeforeConsumingAndSetsNoStore|TestGrokOAuthHandlerSSOBatchPartialFailureSecretStrippingAndURLGuards' ./internal/handler/admin/
ok  github.com/Wei-Shaw/sub2api/internal/handler/admin  0.606s
```

`TestGrokOAuthHandlerPKCEChallengeVerifierBinding` **passes**, contrary to
`.v06-t06-analysis.md:33`, `T06_OFFLINE_AUDIT_2026-11-28.md`, and
`t20-offline-audit-2.md`. Those statements are stale — see F8.

**Race detector** (selected):

```
go test -race -tags unit -count=1 -run 'TestAC11ConcurrentCrossInstanceExchangeRedeemsSessionOnce' ./internal/service/   ok  2.847s
go test -race -tags unit -count=1 -run 'TestSessionStoreRedisCrossInstanceSingleUse' ./internal/pkg/xai/                ok  1.513s
go test -race -tags unit -count=1 -run 'TestGrokOAuthHandlerPKCEChallengeVerifierBinding' ./internal/handler/admin/     ok  1.773s
```

No data races reported.

## 5. Claim verification

### 5.1 PKCE challenge/verifier binding — **PROVEN**

- Server generates verifier + S256 challenge and never returns the verifier:
  `grok_oauth_service.go:48-97`, `GrokAuthURLResult` has only
  `auth_url`/`session_id`/`state`.
- `BuildAuthorizationURL` emits `code_challenge` + `code_challenge_method=S256`
  (`xai/oauth.go:584-604`), asserted by
  `TestBuildAuthorizationURLIncludesHermesCompatibleParameters`
  (`xai/oauth_test.go:67-92`).
- Exchange posts the server-held verifier
  (`grok_oauth_service.go:167` → `grok_oauth_client.go:62`).
- **End-to-end binding proof** is `TestAC11ConcurrentCrossInstanceExchangeRedeemsSessionOnce`:
  the callback instance reads the issuer's session from shared Redis, and the
  test asserts `S256(forwarded verifier) == auth_url.code_challenge` and that
  the forwarded redirect URI matches.
- The handler request struct has no verifier field
  (`grok_oauth_handler.go:64-70`) — **CODE-ONLY** (contract by struct shape).

The client cannot supply or override the verifier. Confirmed.

### 5.2 Session/state single-use and replay — **PROVEN**

- Constant-time state compare, and a required non-empty state, both before
  consume: `grok_oauth_service.go:143-161`.
- Losing racers get `GROK_OAUTH_SESSION_ALREADY_USED`; a consumed-then-deleted
  session gets `GROK_OAUTH_SESSION_NOT_FOUND` (`grok_oauth_service.go:162-165`).
  Both asserted across `TestGrokOAuthServiceCrossInstanceValidatesBeforeConsumingSession`,
  `TestAC38ExhaustedSessionErrorPrecedesUpstreamExchange`, and the handler
  replay step.
- Failure ordering is right: state, redirect, and proxy-lookup errors are all
  raised **before** `TryConsumeSession`, so a bad request does not burn the
  session (`TestAC38ProxyLookupFailureDoesNotConsumeSession`).
- Exactly one upstream token call per session under 16-way concurrency (AC11).

### 5.3 Redis cross-instance behavior — **PROVEN locally, against a fake**

- `redissession.TryConsume` is `SET NX used-key` → `EXISTS data-key`, with a
  used-key TTL derived from the data key (`store.go:96-125`).
- `TestSessionStoreRedisCrossInstanceSingleUse`: full DTO (verifier +
  challenge + client id + redirect) crosses two store instances, 16 concurrent
  claimers → exactly 1 winner, used-key TTL checked, cross-instance `Delete`
  visible, expiry advanced.
- `TestSessionStoreRedisFallbackIsLimitedToFailedWrites`: a remote miss does
  **not** resurrect a local session; only a failed Redis write falls back to
  process-local.

**Boundary:** `redisfake` is in-process miniredis with a dial-refusing hook and a
serialized command queue. It proves the two-step logic is correct and
single-winner under concurrency; it does **not** prove behavior under real Redis
eviction, failover, or split-brain. Real key shapes are
`oauth:session:xai:<id>` and `oauth:session:xai:used:<id>` (prefix built at
`xai/oauth.go:118` + `redissession/store.go:31-38`).

### 5.4 OAuth forwarding — **PROVEN with two small unasserted fields**

`ExchangeCode` forwards `session.CodeVerifier`, `session.RedirectURI`,
`session.ClientID`, and the resolved proxy. AC11 asserts verifier and redirect;
`TestSessionStoreRedisCrossInstanceSingleUse` asserts `ClientID` survives the
Redis round-trip. What no test asserts: that `ClientID` and `session.ProxyURL`
are actually *passed to* `oauthClient.ExchangeCode` (the AC11 stub discards
those parameters). Low risk — a one-line positional omission would compile — but
it is code-only, not test-proven. See G1.

### 5.5 SSO import and token precedence — **PROVEN**

- 3-worker pool, per-token panic recovery, separate created/failed arrays:
  `grok_oauth_handler.go:305-437`; partial-failure and secret-stripping /
  URL-guard behavior asserted by
  `TestGrokOAuthHandlerSSOBatchPartialFailureSecretStrippingAndURLGuards`.
- Whitespace/empty access token with a refresh token present still fails 502
  `GROK_OAUTH_ACCESS_TOKEN_MISSING`; when both are present the access token is
  authoritative and the refresh token is persisted:
  `TestGrokT20SSORefreshTokenCannotReplaceMissingAccessToken`.
- Credential whitelist and base-URL override rules hold
  (`TestGrokSSOImportCredentialsPreservesRequestedBaseURL`,
  `...DefaultsToOfficialBaseURL`).

### 5.6 Offline test boundary — **PROVEN**

Every cited test runs with no network (control in §2), no credentials, no live
IdP, no real Redis. Nothing in the suite dials out: `redisfake` refuses dials,
and token/SSO calls go to httptest or stubs.

## 6. Inaccurate statements in the existing reports

Each is a documentation defect, not a code defect.

**F1 — T20 §Executive Summary (line 18), §5 (lines 189-191, 223), §9 (line 300):
"60-second HTTP + 30-minute TTL" cited to `grok_oauth_t20_timeout_test.go`.**
That file tests only `xai.SSOConversionTimeout` (120s) and caller-deadline
capping. It asserts neither the 60s exchange timeout
(`grok_oauth_client.go:32,130`) nor the 30-minute `SessionTTL`
(`xai/oauth.go:37`). Both values are real, but they are **CODE-ONLY**; the file
cited as evidence says nothing about them.

**F2 — T20 §6.1 (lines 199-203) and §7.2 (line 230): invented config names.**
There is no `xai.OAuth.AuthorizeURL` / `.TokenURL` / `.ClientID` /
`.RedirectURI` field and no `redis.client` key. Actual knobs are env vars
`XAI_OAUTH_AUTHORIZE_URL`, `XAI_OAUTH_TOKEN_URL`, `XAI_OAUTH_CLIENT_ID`,
`XAI_OAUTH_SCOPE`, `XAI_OAUTH_REDIRECT_URI` (`xai/oauth.go:39-43`), and a
top-level `redis:` block (`config.go:79`, `mapstructure:"redis"`). A staging
operator following §6.1/§7.2 would set keys that are silently ignored.

**F3 — T20 §4.2 (line 181): "503 … Redis failure".** Wrong. A Redis write
failure falls back to process-local memory (`xai/oauth.go:123-143`); a Redis
consume error returns false and surfaces as 400 `GROK_OAUTH_SESSION_ALREADY_USED`.
503 is used only for `GROK_OAUTH_CLIENT_UNAVAILABLE` (nil client,
`grok_oauth_service.go:41-46`) and `GROK_OAUTH_PROXY_LOOKUP_FAILED`
(`grok_oauth_service.go:375`).

**F4 — T20 §7.3 (line 257): "xAI rate limit → gracefully retries or returns
502".** There is no retry logic in `grok_oauth_client.go` or anywhere in the
OAuth path. Any non-2xx (except the 403 entitlement case) maps straight to 502.

**F5 — T20 §1.4 (lines 68-72): overstates the handler PKCE test.** The test
does not assert "no `code_challenge` returned" (the response simply has no such
field) and does not verify challenge/verifier binding — its exchange stub's
`exchangeFn` is nil, so the forwarded verifier is never captured. Real binding
proof is AC11 + `xai/oauth_test.go`, not this test.

**F6 — T20 §8 (line 269): "Redis cross-instance atomicity NOT tested (would
need live Redis)".** Contradicts its own §2.3 and §7.1, and understates the
local evidence: store-level and service-level cross-instance single-use are both
tested against `redisfake`. The true gap is *real* Redis topology, not
cross-instance logic per se.

**F7 — T06_FINAL_REAUDIT: "All 12 representative tests pass" (line 12, 295).**
Row 12 of its own table is a placeholder ("Redis cache quota tests not in list;
deferred to integration"), and line 286 marks
`TestIncrementUserPlatformQuotaUsage_SyncCallsCache` "✓ PASS (deferred)" while
line 186 says it was "not re-run here". A test that was not run is not a pass;
the table is 11 executed tests plus 1 deferred, not 12 passing.

**F8 — Stale PKCE-failure claims.** `.v06-t06-analysis.md:33`,
`T06_OFFLINE_AUDIT_2026-11-28.md`, and
`t20-offline-audit-2.md` all say
`TestGrokOAuthHandlerPKCEChallengeVerifierBinding` fails on
`data.code_challenge`. The current test reads `auth_url`, not
`data.code_challenge`, and passes (§4). These statements are out of date and
should be superseded, not cited as current evidence.

**F9 — T06_FINAL_REAUDIT (lines 71-74) and T20 §1.4: "Race detector clean"
listed as a test assertion.** Race-cleanliness is a property of an invocation
(`-race` run), not something a test asserts. True in fact (§4) but mis-attributed.

**F10 — T20 §2.1 (line 86): key prefix `oauth:session:xai`.** The actual keys
carry a trailing separator: `oauth:session:xai:<id>` and
`oauth:session:xai:used:<id>` (`redissession/store.go:31-38`). Minor, but a
`SCAN oauth:session:xai*` sanity check based on the report's literal string is
fine; a `KEYS oauth:session:xai` check is not.

## 7. Local coverage gaps

Ranked by whether they matter for the local claim.

**G1 — `ClientID` / `session.ProxyURL` forwarding is unasserted.** AC11 discards
those stub parameters, so a positional swap in
`ExchangeCode(ctx, code, verifier, redirectURI, proxyURL, clientID)` would go
uncaught. **Owned/covered elsewhere?** No test asserts it. **Action:** not added
— AC11 is another worker's uncommitted file and the task forbids taking it
over; recommended as a one-line assertion on the existing stub. Low severity.

**G2 — No test pins the 60s exchange timeout or the 30-minute `SessionTTL`.**
F1 above. **Action:** not added — it would duplicate `grok_oauth_t20_timeout_test.go`'s
scope; recommendation is to extend that file, which is another worker's.

**G3 — Real-Redis semantics are unproven.** Cross-instance *logic* is proven;
eviction, failover, and cluster-slot routing are not. **NOT LOCAL** — cannot be
covered offline.

**G4 — PostgreSQL round-trip of provider/base_url/headers is unproven.**
`T06_FINAL_REAUDIT` correctly marks this SKIPPED (needs a DB). **NOT LOCAL.**

No test was added: the only genuinely unowned gaps (G1, G2) are small and live
inside files another worker is actively editing, and the task says to add a test
only when the gap is concrete *and* unowned.

## 8. Evidence durability caveat

At the time of review, the tests carrying the strongest T06/T20 claims are **not
committed**:

```
 M  backend/internal/handler/admin/grok_oauth_boundary_test.go
??  backend/internal/service/grok_oauth_ac11_concurrency_test.go
??  backend/internal/service/grok_oauth_ac38_order_test.go
??  backend/internal/service/grok_oauth_t20_sso_precedence_test.go
??  backend/internal/repository/grok_oauth_t20_timeout_test.go
```

So AC11 (the PKCE-binding + concurrent-redemption proof) and the SSO
precedence/timeout tests exist only in this working tree — CI will not run them,
and a `git clean` would erase them. The reports describe them as durable
evidence; they are not yet. Flagging, not fixing, per scope.

## 9. Local proof vs staging / live IdP requirements

| Property | Local status | Where proven |
| --- | --- | --- |
| S256 challenge derivation & URL params | PROVEN | `xai/oauth_test.go:67-92` |
| Verifier never leaves the server | PROVEN | AC11 (`S256(fwd verifier) == code_challenge`) |
| Cross-instance verifier forwarding | PROVEN | AC11 |
| State required + constant-time compare | PROVEN | service test |
| Validate-before-consume ordering | PROVEN | AC38 proxy test, handler subtests |
| Single-use / replay rejection | PROVEN | store, service, handler tests |
| Redis single-winner (fake) | PROVEN | `TestSessionStoreRedisCrossInstanceSingleUse` |
| Redis write-failure fallback | PROVEN | `...FallbackIsLimitedToFailedWrites` |
| SSO token precedence / partial failure | PROVEN | service + handler tests |
| 60s exchange timeout, 30min TTL | CODE-ONLY | `grok_oauth_client.go`, `xai/oauth.go:37` |
| `ClientID`/proxy forwarding | CODE-ONLY | AC11 stub gap (G1) |
| Real xAI authorization-code flow | **NOT LOCAL** | needs live IdP |
| Real device-flow SSO | **NOT LOCAL** | needs live IdP |
| Real PKCE rejection by the IdP | **NOT LOCAL** | needs live IdP |
| Real Redis eviction/failover/split-brain | **NOT LOCAL** | needs real Redis |
| PostgreSQL provider/base_url round-trip | **NOT LOCAL** | needs DB |

## 10. Verdict

The **security-relevant OAuth/SSO behavior is locally sound**: PKCE is
server-custodied and challenge-bound (AC11 proves the chain end to end), state is
constant-time and required, sessions are single-use across instances with correct
validate-before-consume ordering, replay fails closed, and SSO batch import is
isolated. I found **no production defect** in the audited paths.

What I could not accept as-is is the **reporting**. Ten specific statements in
`T20_OAUTH_SSO_STAGING_READINESS_AUDIT.md`, `T06_FINAL_REAUDIT_REPORT_2026-11-28.md`,
and the two older notes overstate, mis-cite, or contradict the code and tests
(F1–F10). Two of them (F2 config names, F3 the 503-on-Redis claim) would actively
mislead a staging operator. The strongest evidence is also uncommitted (§8).

**Locally verified; not staging-ready as documented.** Before treating T06/T20
as evidence of readiness, correct F1–F7 and F10, retire F8's stale failure
claims, and commit the untracked tests. Everything in §9's "NOT LOCAL" rows
requires a live IdP / real Redis / staging and remains open.
