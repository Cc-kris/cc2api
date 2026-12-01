# T33 Boundary Spot Audit — Injected-vs-Production Claims (2026-11-29)

**Review sub-agent**: read-only, report-only
**Date**: 2026-11-29
**Inputs read only**: `T33_ROUTE_SPOT_AUDIT_2026-11-28.md`, `T33_LOCAL_AUDIT_2026-11-28.md`
**No** edits to existing files, tests, repo scan, network, Docker, deploy, commit, push, tag, reset, clean.

## Question

Do the two reports clearly separate (a) injected/local route tests from (b) complete
production middleware, HTTP/TLS/proxy/CDN, and live upstream/OAuth — and does any
headline claim exceed the test setup?

## T33_LOCAL_AUDIT_2026-11-28.md — boundary separation: CLEAR

- L24 lists AC95 as `本地部分` with explicit residual deps: `完整中间件链、真实 HTTP/TLS/代理、真实上游（非本地可补）`.
- L130 conclusion scoped: `本地路由矩阵完整 ✓（中间件链与真实上游仍开放）`.
- L145-149 names open boundaries: full middleware chain (`apiKeyAuth`, rate limit, ops log); real listen/TLS/reverse-proxy/CDN handling of `%2F`; real Grok upstream/staging (T20 AC38, T21 AC41).
- L174 is precise: integration opens PG17/Redis 8.4 via dedicated Unix socket, `无 TCP/UDP` — "offline" is not overstated to "no sockets".
- L183 card rating `部分 (Partial)`; L181-182 marks AC38/AC41 unmet. Conservative, no global-pass claim.
- Minor: L125/L130 `本地完整` is scoped to local determinism only (unit 26 items; Linux/amd64 run conditionally skipped, L21/L125); L143 `本地可补但未补的项: 无` cannot be confirmed from these two files alone.

## T33_ROUTE_SPOT_AUDIT_2026-11-28.md — boundary separation: PARTIAL, three overclaims

- Good: L207-211 explicitly declares unverified boundaries (real middleware chain, HTTP/TLS/proxy, real OAuth/upstream, staging/prod).
- Good: L44-63 shows the test builds its own gin engine and wires `h.GrokVideoStatus`/`h.GrokVideoContent` per route; L179-188 compares against `gateway.go` registrations by count/pattern.

Overclaim 1 — "network isolation" conflated with injected-client non-dispatch:
- L20-21/L170 assert `Network: Denied at OS level (sandbox profile)`; L189 labels the row `Network isolation`.
- Cited evidence is `dispatchSnapshot()` length (L125-126, L189), which proves the *injected* upstream client was not invoked — not that egress was blocked. The snapshot is a local recorder, not a network proof.
- The OS-level claim also omits that PG17/Redis Unix sockets stay open (LOCAL_AUDIT L174); "denied at OS level" is narrower than it reads.

Overclaim 2 — registration `VERIFIED` is static parity only:
- L37-49 `Route count ✅ VERIFIED` matches 6 `gateway.go` registrations to 6 test subtests. But the test builds its own router (L57-63) and never mounts `gateway.go`'s group/middleware; parity is count+pattern, not mounted-route equivalence. `✅ VERIFIED` overstates a static diff.
- The open list (L207-211) names missing middleware but never states that route registration itself is shadowed rather than exercised.

Overclaim 3 — headline scope:
- Title L1 `No Mismatch Found` and L195 `No concrete mismatch found` read as global; the body is limited to five static dimensions (L13-18). Acceptable only when read with L207-211.

## Verdict

- **LOCAL_AUDIT**: boundaries clearly drawn; no headline exceeds the setup.
- **ROUTE_SPOT_AUDIT**: boundaries present, but (i) "network isolation" is inferred from an injected-dispatch snapshot, (ii) route parity is labelled `VERIFIED` beyond a static comparison, (iii) the title reads global. Restate L170/L189 as "injected-client non-dispatch" and L37 as "count/pattern match".
