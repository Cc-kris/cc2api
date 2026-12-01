# T33 Boundary Review (2026-11-29)

**Reviewer**: review sub-agent, read-only, report-only
**Reviewed**: `T33_BOUNDARY_SPOT_AUDIT_2026-11-29.md`
**Compared against**: `T33_ROUTE_SPOT_AUDIT_2026-11-28.md`, `T33_LOCAL_AUDIT_2026-11-28.md`
**Source check**: `backend/internal/handler/grok_media_inbound_id_ac95_integration_test.go` (read only)
**Not done**: no network, no staging/production access, no edits to existing reports or shared state files, no commit/push/deploy/clean.

## Verdict

The boundary spot audit is accurate on all three review points. Its conclusions hold, and its headline scope is narrower than the route spot audit's headline. One wording nit is noted below.

## 1. Injected-client non-dispatch vs OS-level network denial

Accurate. The route spot audit (L170, L189) labels the result "Network: Denied at OS level" and "Network isolation". The evidence it cites is `dispatchSnapshot()` length. In the test source, `dispatches` is appended inside the injected `ac57VideoUpstream` callback (test lines 102, 111). That proves the injected upstream function was not called. It does not prove that the process could not reach the network. The sandbox profile is also unverified in the report itself, which cites `/private/tmp/t33-ac95/deny-net.sb` without showing its contents or a denial check. The Unix sockets for PG17 and Redis stay open (LOCAL_AUDIT L174), so "denied" is only partly true.

## 2. Static 6-vs-6 route count vs real gateway registration

Accurate. The test calls `gin.New()` (line 165) and registers its own routes with `router.GET` in a loop (line 180). It never mounts the `gateway.go` route groups or their middleware. The 6-vs-6 match is a count and pattern comparison made by reading and grepping `gateway.go`. The route spot audit marks this `✅ VERIFIED` (L37), which overstates it.

## 3. Title and conclusion scope

Accurate, with one nit. The route spot audit's title (L1) and conclusion (L195) say "No mismatch found" with no scope. The body limits the check to five static dimensions (L13-18). The open-boundaries list (L207-211) narrows the claim, but a reader who stops at the title gets a global pass.

The local audit does not have this problem. Its scope is stated in the table (L24) and its conclusion (L130) lists the open middleware and upstream boundaries.

## Nits in the new report

- "The test builds its own router (L57-63)" cites line numbers from the route spot audit's own markdown snippet, not from the test file. In the test file the router is built at lines 165-180. Say "the route spot audit's snippet, L57-63, reflects the test's router build at test lines 165-180" or drop the line numbers.
- Its phrase "Denied at OS level (sandbox profile)" is quoted from the route audit. Add that the profile file is not reviewed here, so the sandbox claim itself is unverified.

## Suggested wording (for the authors, not applied here)

- L170 and L189: "injected-client non-dispatch" instead of "network denied" or "network isolation".
- L37: "static count and pattern match against gateway.go", not "VERIFIED".
- L1 and L195: add "(static route parity and injected-dispatch checks only)".
