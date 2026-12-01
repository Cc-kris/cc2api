# T06/T20 Evidence-Boundary Spot Audit (2026-11-29)

**Narrow, report-only review.** Question: does `T06_T20_LOCAL_EVIDENCE_REVIEW_2026-11-28.md`
distinguish fake/in-process Redis and fake OAuth-client evidence from live
IdP / real Redis evidence, and does any claim assert staging/production was
actually exercised?

- Worktree: `/Users/mac/Documents/Dev/sub2apis-v06-v0317`; input: the review
  report only, four cited tests spot-checked by grep. This file is the sole
  artifact. No edits/tests/network/credentials/IdP/staging/production/Docker/
  deploy/commit/push/tag/reset/clean; all files preserved.

## A. Fake vs. live distinction — PRESENT

The report separates the two categories explicitly and repeatedly:

1. Scope verdict definition (lines 22-26): PROVEN / CODE-ONLY / **NOT LOCAL**,
   where NOT LOCAL = "requires a live IdP / real Redis / staging; out of scope
   here."
2. §5.3 title (line 150): "Redis cross-instance behavior — **PROVEN locally,
   against a fake**", with a Boundary paragraph (lines 162-167): `redisfake` is
   "in-process miniredis ... does not prove behavior under real Redis eviction,
   failover, or split-brain."
3. §5.6 (lines 193-197): "no credentials, no live IdP, no real Redis ... token/SSO
   calls go to httptest or stubs."
4. §9 table (lines 311-330) is headed "Local proof vs staging / live IdP
   requirements" and rows are labelled accordingly: "Redis single-winner
   **(fake)** | PROVEN" (line 321); "Real xAI authorization-code flow |
   **NOT LOCAL** | needs live IdP" (line 326); "Real Redis
   eviction/failover/split-brain | **NOT LOCAL** | needs real Redis" (line 329).
5. Verdict (lines 346-349): "Locally verified; not staging-ready as documented
   ... §9's 'NOT LOCAL' rows require a live IdP / real Redis / staging and
   remain open."

The four cited tests back the labels: AC11 (`grok_oauth_ac11_concurrency_test.go:16,20,55`)
uses `redisfake.New` plus an in-process concurrency stub; SSO precedence
(`grok_oauth_t20_sso_precedence_test.go:19-34`) is "In-process stub only; no
transport, listener or network"; handler tests
(`grok_oauth_boundary_test.go:8,28,163-165`) use `httptest` + `exchangeFn` stub;
redis store tests (`oauth_redis_fallback_test.go:12,17,38`) use `redisfake.New`.
So the "fake" labels are accurate, not inverted.

## B. Staging/production-exercised claim — NONE

No passage asserts staging or production was exercised. The report opens by
disclaiming it (lines 4-6: "no real OAuth/IdP, no staging/production access"),
frames §9 as comparing local proof against live requirements, and closes with
"not staging-ready as documented" (line 346). §6 F6 (lines 236-240) even
corrects the upstream T20 report for understating local coverage, while
re-affirming that real Redis topology stays NOT LOCAL.

## C. Labeling nuances (not overclaims)

Four spots say "PROVEN" without repeating "fake"; the document-level boundary
above supplies it, and each is bounded by §5.3/§5.6/§9/§10:
- §5.2 heading (line 136) "Session/state single-use and replay — PROVEN".
- §5.4 (line 169) "OAuth forwarding — PROVEN", though it names "the AC11 stub"
  (lines 174-177).
- §9 "Cross-instance verifier forwarding | PROVEN" (line 317) lacks the "(fake)"
  qualifier the adjacent Redis row carries, though both rest on `redisfake`.
- §5.1 (line 128) "from shared Redis" = two store instances over one in-process
  fake, not a live server.

## D. Bottom line

**None found.** The report distinguishes fake/in-process Redis and fake OAuth
client evidence from live IdP / real Redis evidence, and makes no claim that
staging or production was actually exercised.
