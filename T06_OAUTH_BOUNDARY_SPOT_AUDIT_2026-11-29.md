# T06 OAuth Boundary Spot Audit (2026-11-29)

Read-only, static. Inputs: `T20_OAUTH_SSO_STAGING_READINESS_AUDIT.md`, `T06_T20_LOCAL_EVIDENCE_REVIEW_2026-11-28.md`, `T06_OFFLINE_AUDIT_2026-11-28.md`, and the cited source/test lines. No tests run (bash was unavailable), no network, no existing files edited.

## Verdict

The T06 review separates in-process/fake evidence from live IdP and real Redis (§5.3, §9). T20 does not. Its executive summary and §1.4/§2 present redisfake and httptest evidence without a "fake" qualifier. One T20 replay claim credits the wrong mechanism.

## Checked against code

- Auth-url contract: response carries `auth_url`, `session_id`, `state`; no verifier field (`service/grok_oauth_service.go:35`; test reads those three at `handler/admin/grok_oauth_boundary_test.go:454-459`).
- Verifier generated and stored server-side: `grok_oauth_service.go:60, 74, 83-84`. Forwarded on exchange at `:167`. Posted upstream at `repository/grok_oauth_client.go:62`.
- Challenge is base64url(SHA256(verifier)) (`xai/oauth.go:575-577`), method S256 (`:599`).
- Single-use: local mutex `oauth.go:71-82`; Redis `SETNX` on used-key `redissession/store.go:112`; `TryConsumeSession` `oauth.go:201-210`; false maps to 400 `ALREADY_USED` at `grok_oauth_service.go:162-163`.
- TTL: `xai/oauth.go:37`.

## Findings

1. **T20 L15** "Redis cross-instance support: persistence layer ready for staging." No fake qualifier. The only cross-instance evidence is `redisfake` (T06 review §5.3, L162-165). Should read "tested against in-process miniredis; real Redis untested."
2. **T20 L269** "Redis cross-instance atomicity NOT tested." Contradicts T20 §2.3 and §7.1, and T06 review F6. Accurate form: single-winner logic is tested against redisfake; real-Redis behavior is not.
3. **T20 L71** replay "atomic consume prevents reuse" (the L74 "PASS" line inherits it). The test asserts `GROK_OAUTH_SESSION_NOT_FOUND` (`grok_oauth_boundary_test.go:486-487`), not `ALREADY_USED`. Replay here is rejected because the session is gone, not by the atomic consume. The atomic consume is covered by `TestSessionStoreRedisCrossInstanceSingleUse` and AC11, which T20 §1.4 does not cite for replay.
4. **T20 L68-72** "PKCE binding" for the handler test. The test's `exchangeFn` is nil (`grok_oauth_boundary_test.go:436`), and the default fixture never records the verifier (`:33-41`, `:482`). The test proves the exchange succeeds and replay is rejected. It does not prove challenge/verifier binding. T06 review F5 says the same.
5. **T20 L86** key prefix `oauth:session:xai`. The prefix is set at `oauth.go:118`. The store appends `used:` and the id (`redissession/store.go:38`). Ops checks should use the full key shape.
6. **T20 L189-191, L300** attribute the 60 s HTTP timeout and 30 min TTL to `grok_oauth_t20_timeout_test.go`. Per T06 review F1 that file does not assert either value. The 30 min TTL is at `oauth.go:37`. I did not re-check the 60 s value or the test file.
7. **T06 review L317** "Cross-instance verifier forwarding | PROVEN" lacks the "(fake)" qualifier that the adjacent Redis row carries (L321). Both rest on `redisfake`.
8. **T06 review L127-130** calls AC11 an "end-to-end binding proof" without restating the fake boundary. The qualifier appears only in §5.3 (L162-167).
9. **T06 offline audit L68-75** says the PKCE handler test fails on `data.code_challenge`. The current test reads `data.auth_url` (L456), and the T06 review §4 reports a pass. The failure claim is stale and should not be cited as current.

## Observation not in either report

`xai/oauth.go:97-98` serializes `code_verifier` into the Redis DTO, so in shared-Redis mode the verifier sits in plaintext in Redis for up to 30 min (`oauth.go:37`). Both reports say the verifier is "server-side, never shared with client." That holds for the HTTP client, but neither report notes Redis readers can see it. Redis access control should be listed as a staging requirement.

## Accurate as written

- T20 §1.1-1.2 contracts (no verifier in response or request struct) match the code and T06 review §5.1.
- T20 §8 items "real xAI handshake not tested" and "production-scale concurrency not tested."
- T06 review §9 NOT LOCAL rows.

## Not covered

- Test PASS results are taken from T06 review §4 and were not re-run here.
- `T20_PKCE_FIX_REPORT.md` and the T06 final re-audit were not read beyond what the reviews cite.
