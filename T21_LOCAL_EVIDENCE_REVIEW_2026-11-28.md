# T21 Local Evidence Review (2026-11-28)

Independent, local-only review of the V06-T21 Grok supplier integration evidence.
Written by a research sub-agent. No network, no credentials, no real supplier
calls, no staging/production access, no Docker, no deploy/commit/push/tag/reset/clean.

**Worktree:** `/Users/mac/Documents/Dev/sub2apis-v06-v0317` (branch `feat/v06-on-v0317`)
**Scope:** four account-test modes (text / image / video / search), input
boundaries, error classification, rate-limit and quota paths, media
concurrency, token redaction, and the accuracy of the two existing T21 reports.
**Documents reviewed:**

- `T21_SUPPLIER_INTEGRATION_AUDIT_2026-11-28.md` (referred to below as **AUDIT**)
- `T21_REAL_STAGING_READINESS_CHECKLIST_2026-11-28.md` (**CHECKLIST**)
- `.v06-t21/REPORT.md` (UI/AC41–44 evidence, **UI-REPORT**)

---

## 1. What was executed, and what it returned

All runs used OS-level network denial. The control below proves the sandbox really
blocks egress (DNS fails, so no connection is attempted).

```bash
# control
sandbox-exec -p '(version 1)(allow default)(deny network*)' /usr/bin/curl -sS -m 5 https://example.com
#   curl: (6) Could not resolve host: example.com      exit=6

# T21 test set (see §4 for why -overlay is required in today's tree)
cd backend
GOPROXY=off sandbox-exec -p '(version 1)(allow default)(deny network*)' \
  go test -overlay=/tmp/t21-audit/overlay.json -tags=unit -count=1 \
  -run 'TestAccountTestServiceGrokModes|TestGrokTestResponseErrorAC84|TestAccountTestServiceAC84|TestT21GrokMediaSlot' \
  ./internal/service
#   ok github.com/Wei-Shaw/sub2api/internal/service 1.016s

# the same -run filter against the second package named in AUDIT §5.1
GOPROXY=off sandbox-exec -p '(version 1)(allow default)(deny network*)' \
  go test -overlay=/tmp/t21-audit/overlay.json -tags=unit -count=1 \
  -run 'TestAccountTestServiceGrokModes|TestGrokTestResponseErrorAC84|TestAccountTestServiceAC84' \
  ./internal/handler/admin
#   ok .../internal/handler/admin 0.576s [no tests to run]
```

Executed inventory (all PASS under denial):

| Test | Subtests | What it actually proves |
|---|---|---|
| `TestAccountTestServiceGrokModesTextImageSearch` | 4 | Per-mode upstream path, one payload field each, `Authorization`, redirect-disable context, deadline present, body replay-free success, token redaction in text |
| `TestAccountTestServiceGrokModesRejectsUnsupportedInputsBeforeTransport` | 0 (10 inline cases) | Unsupported mode / voice / upload URL / non-data-URL image / SVG / undersized / MIME-signature mismatch / oversized base64 never reach transport |
| `TestAccountTestServiceGrokModesVideoApprovedPreview` | 2 | Signed CDN locator and relay locator both fetch MP4; signed fetch sends no `Authorization`; signed URL never echoed |
| `TestAccountTestServiceGrokModesVideoPollLimitAndUnsafeResult` | 4 | 30-poll bound, wrong origin, ambiguous locator, missing locator |
| `TestGrokTestResponseErrorAC84BoundedReplay` | 2 | Bounded prefix read + full body replay, read-error passthrough |
| `TestAccountTestServiceAC84NonSuccessBodyReplayAndCooldownPreserved` | 8 | 400/401/402-free/403-policy/403-entitlement/402-spending/429/500; no repo writes; cooldown preserved; body secret not leaked |
| `TestT21GrokMediaSlotGateRejectsThirdMediaTestWithoutTransport` | 0 | **New** — media gate saturates at 2, text mode not gated |
| `TestT21GrokMediaSlotReleasesAfterFailedMediaTest` | 0 | **New** — slot released after a failed media test |

Totals: 6 pre-existing top-level tests / 20 subtests, plus 2 new top-level tests.
`gofmt -l` on the new file: clean.

---

## 2. Evidence accuracy: claims that do not match the code or tests

These are documentation or evidence defects, not necessarily code defects. Each
was checked against the file and line cited.

| # | Where | Claim | Actual |
|---|---|---|---|
| 1 | AUDIT §5.1 line 231, CHECKLIST line 392 | AC84 non-success matrix has **9** subcases / 9 HTTP codes | **8** cases (`400,401,402-free,403-policy,403-entitlement,402-spending,429,500`). The claim's own enumeration lists 8. |
| 2 | AUDIT §5.1 line 227, CHECKLIST line 388 | Unsupported-input test has **11** subcases, list "…undersized, oversized" | **10** table entries. The list omits the MIME-signature-mismatch case (`data:image/jpeg` header over PNG bytes, `account_test_service_grok_modes_test.go:117`) and miscounts the oversized case as "oversized" when it is an oversized *base64 payload*. |
| 3 | AUDIT §5.1 line 233 ("22 test functions across 2 packages"), conclusion line 281 ("32 unit tests") | Two packages, 22 (or 32) tests | **6** top-level tests / **20** subtests, all in `internal/service`. `internal/handler/admin` compiles but reports `[no tests to run]` for the documented filter. The "22" and "32" numbers also contradict each other. |
| 4 | AUDIT §2.3 table lines 103–107 | 403/402/429 rows say **"body unread"** | False. `grokTestResponseError` reads a `grokTestTextLimit+1` prefix precisely to classify the error (`account_test_service_grok_modes.go:172–196`). The body is bounded-read and then fully replayed; it is not forwarded to the client. AUDIT's own "Bounded error reading" row contradicts this. |
| 5 | AUDIT §2.3 line 109 | Error prefix limited to **64 KiB** | Limit is `grokTestTextLimit + 1` = 65,537 bytes (`:172`), with an explicit oversized-prefix branch. |
| 6 | AUDIT §2.2 line 76 | Image response cap "max 16 MiB total (line 523)" | `grokTestRasterMIME` caps `Width*Height > 16<<20` — **16,777,216 pixels**, not bytes (`:523`). Byte caps are `grokTestImageLimit` 4 MiB for source (`:34`) and ~5.6 MiB base64 for the response read (`:337`). |
| 7 | CHECKLIST line 121 | Source-image validation fails with `"Invalid Grok image preview"` | Source failures return `"Source image must be a base64 raster data URL"` (`:508`) or `"Source image must be PNG, JPEG, GIF or WebP with valid dimensions and matching MIME type"` (`:516`). `"Invalid Grok image preview"` is the *response* decode/validate message (`:351,:355`). |
| 8 | CHECKLIST line 176 | Poll-limit error is `"Grok video test poll limit exceeded"` | Actual string: `"Grok video test exceeded its poll limit"` (`:432`). |
| 9 | CHECKLIST line 181 | Oversize error is `"Grok video content is too large"` | Actual string: `"Grok test response is too large"` (`:482,:489`), shared with every other bounded read. |
| 10 | CHECKLIST line 332 | "Send 429 from Grok; verify **'billing limit reached'** (rate limit treated as spending)" | An ordinary 429 yields `"…returned 429"`. `(billing limit reached)` requires a *spending* marker ("spending limit", "out of credits", "credits exhausted", or code `personal-team-blocked:spending-limit`) — `grok_spending_reauth.go:33–47`, `account_test_service_grok_modes.go:194`. The AC84 `ordinary-rate-limit` case asserts the plain 429 text, directly contradicting this checklist row. |
| 11 | CHECKLIST line 380 | "Concurrency gating (semaphore logic, slot release)" listed as **verified offline** | Had **zero** test coverage before this review. The gate is code-only. Fixed by §4 below. |
| 12 | CHECKLIST line 381 | "Timeout enforcement (65s context deadline)" verified offline | Tests assert only that *a* deadline exists (`grok_modes_test.go:79–80`). No test asserts 65s, and no test drives a timeout to the `"Grok account test timed out"` path. Code at `:93`. |
| 13 | CHECKLIST line 386 | "22 tests, all PASS" | See #3. |
| 14 | CHECKLIST §6.1 | Presents `grokQuotaProbeInput` (line 215) as the quota-diagnostic probe | `grokQuotaProbeInput = "hi"` is the **default prompt for a text-mode account test** (`grok_quota_service.go:27`). The real read-only quota diagnostic is `GrokQuotaService.QueryQuotaReadOnly` (input `"."`, `max_output_tokens=1`, `store=false`, 20s deadline — `grok_quota_manual_probe_ac84_test.go:49–95`), a different code path that the account-test mode does not call. |
| 15 | AUDIT §1.1 table | `runGrokTestResponses (line 100)` / `(line 101)` given as function locations | Those are dispatch lines in the `switch`; the function starts at `:200`. Cosmetic, but the column is labelled "Handler". |

Checked and **correct** (no action needed): mode lowercasing/trim, 256-byte model
and 8 KiB prompt bounds, media-only source-image rule, 4 MiB source cap, 2-slot
semaphore, 30×2 s polling, 65 s context, `store=false` and forced default model in
search mode, content-policy/free-quota/spending classification precedence, body
replay with `ContentLength`-aware reads, fixed diagnostic strings, `skipRecovery=true`
for every Grok path, and the handler's 6 MiB request-body cap.

---

## 3. Code and test gaps (not doc errors)

### G1 — Signed video preview bypasses the account egress proxy (medium)

`doGrokTestRequest` attaches `account.Proxy` only inside `if token != ""`
(`account_test_service_grok_modes.go:150–160`). The approved signed-CDN branch calls
`emitGrokTestVideo(..., token="")` (`:423`), so the `vidgen.x.ai` download goes
**direct**: no proxy, and also no `ApplyHeaderOverrides` (that part is deliberate and
covered by the test at `grok_modes_test.go:164`).

Consequences in staging: if the environment only permits egress through the account
proxy, video preview fails while `text/image/search` succeed; if the proxy exists to
hide the host IP, that IP is exposed to xAI's CDN. The relay branch does use the proxy.

The correct split is: keep credentials/header overrides off the third-party host, but
still pass the proxy. Alternatively, document the direct fetch as intentional. There
is no test either way, and no report in the tree mentions this asymmetry.

### G2 — Media-slot gate had no coverage (medium; fixed here)

Now covered by `account_test_service_grok_modes_media_slot_t21_test.go`:
saturation at 2, `"busy"` returned before transport, held slots not consumed by a
rejected call, text mode unaffected, and release after a failed image test (three
sequential failures all reach upstream). Two passes under denial.

### G3 — 65 s deadline value is asserted nowhere (low)

Only deadline *presence* is tested. A future edit to the constant would not fail any
test. The timeout branch (`:107–112`) is also untested — a fake upstream that blocks
past the deadline would exercise `"Grok account test timed out"`.

### G4 — Oversized single SSE line is misclassified (low)

`streamGrokTestText` sets `scan.Buffer(…, grokTestTextLimit)` and never checks
`scan.Err()` (`:274–305`). One `data:` line over 64 KiB makes `Scan` return false with
`bufio.ErrTooLong`, and the function reports `"Grok stream ended before response.completed"`
instead of a size error. The 64 KiB *accumulated* text bound is correctly reported as
`"Grok text preview is too large"`. No test covers either path.

### G5 — Redaction is safe today but latently unsafe (informational)

Both redaction sites are `strings.ReplaceAll(text, token, "[redacted]")` (`:265`, `:297`).
If `token` were ever empty, `ReplaceAll` would inject the marker between every rune.
Not reachable today — `grokTestCredential` returns an error on every empty-token path
(`:120–139`, `grok_token_provider.go:231–234`) — but a `if token == ""` guard would make
the invariant local instead of five call-sites away.

### G6 — The documented command does not compile in the current tree (environment)

Running the command exactly as written in AUDIT §5.1 fails:

```
internal/service/scheduler_snapshot_rebuild_timing_test.go:10:2: "strconv" imported and not used
internal/service/scheduler_snapshot_rebuild_timing_test.go:88:28: undefined: parseRebuildElapsedMS
FAIL github.com/Wei-Shaw/sub2api/internal/service [build failed]
```

That file is **untracked**, created 22:54 (after both T21 reports), and belongs to the
T02 scheduler-timing work in flight. It was not edited here. All runs in §1 used a
read-only Go `-overlay` in `/tmp` that substitutes an empty file for it.

This is the third instance of the same fragility: UI-REPORT §3.4 already had to overlay
two untracked `*_ac78_test.go` scratch files, and `.v06-t21/overlay/overlay.json` still
exists for them. Any "offline green" claim that names a bare `go test ./internal/service`
should therefore record the overlay set it needed, or the claim is not reproducible.

---

## 4. Test added

`backend/internal/service/account_test_service_grok_modes_media_slot_t21_test.go`
(`//go:build unit`, self-contained: own account/context/transport helpers, unique
`t21…` names, drains the package-global slot channel in `t.Cleanup`).

Verified:

```
--- PASS: TestT21GrokMediaSlotGateRejectsThirdMediaTestWithoutTransport (0.00s)
--- PASS: TestT21GrokMediaSlotReleasesAfterFailedMediaTest (0.00s)
```

Note for whoever runs the suite: while the untracked scheduler file is broken, this
test can only run with an overlay too. That is a property of the shared package, not
of this test.

No other files were modified. No shared manifests, final-status documents, release
notes, or other workers' files were touched.

---

## 5. What only real staging can prove (unchanged by this review)

Everything below remains unproven locally, and no local artifact in the tree should
be read as evidence for it.

1. **Text** — real xAI `/v1/responses` SSE shape: that `response.output_text.delta` /
   `response.completed` are the actual event names and that deltas arrive under 64 KiB
   per line; that the real token never appears in `delta`.
2. **Image** — that `/v1/images/generations` accepts `response_format: "b64_json"` with
   `n: 1`, and that `/v1/images/edits` accepts `{"image":{"type":"image_url","url":…}}`
   with an inline data URL (payload key names are asserted only against the fork's own
   expectation, never against xAI).
3. **Video** — real `request_id` → `pending/processing` → `done` transitions inside
   30 polls × 2 s and the 65 s context; that a real signed `vidgen.x.ai` URL passes
   `validateGrokVideoContentLocator`; that a real relay URL is used; whether the 480p/6 s
   request is accepted for the selected model.
4. **Search** — real `web_search_call` with `status=completed` and a `message` item;
   that `include: ["web_search_call.action.sources"]` is accepted; behavior when xAI
   returns a completed call with no message (fallback string path).
5. **OAuth refresh** — a real refresh through `GetAccessTokenForManualTest`, including
   the lock-held and expired-token branches, with a real `xai` OAuth endpoint. Only
   synthetic repo fixtures exist today.
6. **Quota / rate limit** — real 402 free-quota and 429 bodies, to confirm the string
   matchers (`free usage`/`free quota` + `exhaust`, `spending limit`, `out of credits`)
   match actual xAI wording, and that ordinary 429 stays a plain 429 with no cooldown.
   The read-only quota probe (`QueryQuotaReadOnly`) also needs a real account to confirm
   it writes nothing.
7. **Media concurrency** — the slot gate is now unit-tested, but only real concurrent
   image/video tests prove the upstream tolerates the resulting two-in-flight pattern
   and that no admin UI request hangs behind it.
8. **Proxy asymmetry** — confirm whether staging egress requires the account proxy for
   `vidgen.x.ai`; this decides whether G1 is a bug or a documented choice.
9. **Handler wiring** — the admin route, 6 MiB body cap, and team-probe claim/skip are
   code-verified but have no end-to-end test; `ClaimOpenAITeamProbeNow` returns nil for
   Grok because the account has no ChatGPT team id (`ratelimit_service.go:1754–1778`),
   which should be confirmed on a real Grok account row.

---

## 6. Verdict

The **code** for the four modes is consistent with the local claims: dispatch, bounds,
MIME validation, error classification, body replay, redaction sites, poll limits and
skip-recovery are all present and the offline tests pass under verified network denial.

The **evidence documents are not yet accurate enough to cite as-is**: 15 claims in §2
are wrong, including subtest counts, "two packages", the 429/billing expectation, three
error-message quotes, the pixel/MiB conflation, and two items listed as offline-verified
that had no test behind them. One genuine code asymmetry (G1) is unreported, and one
error-classification gap (G4) is untested.

Recommended before staging:

1. Correct the 15 claims in §2 (or replace the two reports with this one's §2 table).
2. Decide G1: pass the account proxy on the signed media fetch, or document the direct
   fetch.
3. Record the overlay set used for any `./internal/service` run, or land the in-flight
   T02 test file so the package builds clean.
