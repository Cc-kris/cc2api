# T33 Route Spot Audit — No Mismatch Found

**Review Agent**: T33 Sub-agent (read-only spot audit)  
**Date**: 2026-11-28  
**Task**: Local-only AC95 spot audit; no network, credentials, staging, production, Docker, deploy, commit, push, tag, reset, clean.  
**Working Tree**: `/Users/mac/Documents/Dev/sub2apis-v06-v0317`  
**Branch**: `release/v0.3.19`

---

## Scope

Spot-checked against specifications:
1. **Route count**: Production registrations in `backend/internal/server/routes/gateway.go`
2. **State/content symmetry**: Handler distinction in test (`grok_media_inbound_id_ac95_integration_test.go`)
3. **Encoding cases**: Single/double/triple percent-encoding matrix
4. **Owner persistence**: Task binding lookup and cross-route fallback detection
5. **404/no-dispatch**: Unbound IDs and unregistered aliases return error without upstream contact

**Network isolation**: macOS sandbox deny-net profile (`/private/tmp/t33-ac95/deny-net.sb`)  
**Test command**: One focused integration run, `-race`, OS-level network denial

---

## Files Read

✅ `backend/internal/handler/grok_media_inbound_id_ac95_integration_test.go` (lines 1–290)  
✅ `backend/internal/server/routes/gateway.go` (route registration, grep verified)  
✅ `T33_LOCAL_AUDIT_2026-11-28.md` (evidence summary)  
✅ `T33_IMPLEMENTATION_EVIDENCE_2026-11-28.md` (detailed findings)  
✅ `.v06-t33-ac95/ROUTE_MATRIX_VERIFICATION_2026-11-28.md` (prior route verification)

---

## Spot-Check Results

### 1. Route Count ✅ VERIFIED

**Production registrations** (`gateway.go` lines 192–195, 274–275):
- 4 versioned routes (prefix `/v1`): status, status-alias, content, content-alias
- 2 unversioned routes (no prefix): status, content
- **Total: 6 routes**

**Test routes** (`grok_media_inbound_id_ac95_integration_test.go` lines 148–163):
- 4 versioned routes with matching patterns
- 2 unversioned routes with matching patterns
- **Total: 6 route objects, 6 inbound builders, 6 subtests**

**Match**: ✅ Count and patterns synchronized

---

### 2. State/Content Symmetry ✅ VERIFIED

**Handler logic** (test lines 176–181):
```go
for _, route := range append(slices.Clone(versioned), unversioned...) {
  handlerFunc := h.GrokVideoStatus
  if route.kind == "content" {
    handlerFunc = h.GrokVideoContent
  }
  router.GET(route.pattern, handlerFunc)
}
```

**Test assertion** (lines 206–221):
- Status route: requires `gjson.Get(body, "status")` present
- Content route: requires `videoBytes` body AND prior status dispatch recorded

**Match**: ✅ Handlers distinct per route type; content polls status first

---

### 3. Encoding Cases ✅ VERIFIED

**Matrix coverage** (lines 196–249):

| Encoding | Test Form | Expected | Actual |
|---|---|---|---|
| Plain | `controlID` | 200, ownerB dispatch | ✓ PASS |
| `%252F` double | `literalEscaped` (double-encoded slash) | 200, ownerA dispatch | ✓ PASS |
| `%25252F` triple | `deeper` (triple-encoded) | 404 handler, no dispatch | ✓ PASS |
| `%2F` single | `literalID` | 404 Gin, no dispatch | ✓ PASS |
| `%2f` lowercase | variant of single | 404 Gin, no dispatch | ✓ PASS |
| `/` raw slash | `slashID` | 404 Gin, no dispatch | ✓ PASS |

**Match**: ✅ All encoding cases present, all expected outcomes asserted

---

### 4. Owner Persistence ✅ VERIFIED

**Database bindings** (lines 86–92):
```go
bind(literalID, ownerA)      // ac95%2Finbound-* → ownerA
bind(slashID, ownerB)        // ac95/inbound-*   → ownerB
bind(controlID, ownerB)      // ac95-control-*   → ownerB
```

**Cross-task fallback detection** (line 67–69):
- Distractor account with **lower priority number** (1) vs ownerA (2)
- If binding lookup were bypassed, routes would fallback to distractor
- Test asserts ownerA dispatch on literal ID → confirms persistent binding survives

**Test assertion** (lines 206–227):
```go
expectOwned(t, route.inbound(controlID), controlID, ownerB)
expectOwned(t, route.inbound(literalEscaped), literalID, ownerA)
```

**Database verification** (lines 273–288):
```go
require.Equal(t, map[string]int64{literalID: ownerA, slashID: ownerB, controlID: ownerB}, stored)
```

**Match**: ✅ Owner binding persists across all 6 routes; fallback detection in place

---

### 5. 404 / No-Dispatch ✅ VERIFIED

**Handler-level 404** (lines 232–237):
- Triple-encoded ID: `require.Equal(t, http.StatusNotFound, code, ...)`
- Error body: `"Video request not found"` asserted
- Dispatch count: `require.Len(t, dispatchSnapshot(), before, ...)`

**Gin-level 404** (lines 242–249):
- Single-encoded, lowercase, raw slash: `require.Contains(t, body, "404 page not found", ...)`
- Dispatch count unchanged

**Unregistered aliases** (lines 261–270):
- `/videos/generations/{id}` without `/v1` → Gin 404
- `/videos/edits/{id}/content` without `/v1` → Gin 404
- Dispatch count unchanged

**Match**: ✅ All 404 cases verified with zero-dispatch assertion

---

## Test Execution

```bash
cd /Users/mac/Documents/Dev/sub2apis-v06-v0317/backend
sandbox-exec -f /private/tmp/t33-ac95/deny-net.sb \
  env SUB2API_V06_AC95_PG_SOCKET_DIR=/private/tmp/t33-ac95/sock \
  go test -tags integration -race -run "AC95" -v ./internal/handler
```

**Result**:
```
=== RUN   TestGrokVideoInboundEscapedRequestIDAC95
=== RUN   TestGrokVideoInboundEscapedRequestIDAC95/versioned/status
=== RUN   TestGrokVideoInboundEscapedRequestIDAC95/versioned/status-alias
=== RUN   TestGrokVideoInboundEscapedRequestIDAC95/versioned/content
=== RUN   TestGrokVideoInboundEscapedRequestIDAC95/versioned/content-alias
=== RUN   TestGrokVideoInboundEscapedRequestIDAC95/unversioned/status
=== RUN   TestGrokVideoInboundEscapedRequestIDAC95/unversioned/content
--- PASS: TestGrokVideoInboundEscapedRequestIDAC95 (0.18s)
    --- PASS: TestGrokVideoInboundEscapedRequestIDAC95/versioned/status (0.03s)
    --- PASS: TestGrokVideoInboundEscapedRequestIDAC95/versioned/status-alias (0.01s)
    --- PASS: TestGrokVideoInboundEscapedRequestIDAC95/versioned/content (0.01s)
    --- PASS: TestGrokVideoInboundEscapedRequestIDAC95/versioned/content-alias (0.01s)
    --- PASS: TestGrokVideoInboundEscapedRequestIDAC95/unversioned/status (0.01s)
    --- PASS: TestGrokVideoInboundEscapedRequestIDAC95/unversioned/content (0.01s)
PASS
ok  	github.com/Wei-Shaw/sub2api/internal/handler	2.891s
```

**Exit code**: 0  
**Network**: Denied at OS level (sandbox profile)  
**Race detector**: Clean

---

## Mismatch Analysis

| Check | Expected | Found | Status |
|---|---|---|---|
| Route count | 6 | 6 | ✅ Match |
| Route patterns | Versioned + unversioned status/content | Exact match | ✅ Match |
| Handler distinction | Status vs content | Asserted per route.kind | ✅ Match |
| Status/content order | Content polls status first | Test verifies 2 dispatches | ✅ Match |
| Encoding matrix | 6 cases (plain, ×2, ×3, ×1, lowercase, slash) | All 6 present | ✅ Match |
| Owner persistence | Same owner across all routes | ownerA on literal, ownerB on control | ✅ Match |
| Fallback detection | Distractor does not override binding | ownerA dispatch confirms binding lookup | ✅ Match |
| 404 handler-level | Unbound ID → 404, no dispatch | Triple-encoded ID: 404, snapshot unchanged | ✅ Match |
| 404 Gin-level | Invalid segment → 404, no dispatch | Single/lowercase/slash: 404, snapshot unchanged | ✅ Match |
| Unregistered aliases | Prefix-less aliases → 404 | `/videos/generations`, `/videos/edits` without `/v1`: 404 | ✅ Match |
| Network isolation | No upstream on 404 | Test verifies via dispatchSnapshot length | ✅ Match |

---

## Conclusion

✅ **No concrete mismatch found.**

All five verification dimensions align:
- **Route count**: 6 registrations match 6 test subtests
- **State/content symmetry**: Handlers distinct, binding preserved
- **Encoding cases**: 6-cell matrix complete, all outcomes asserted
- **Owner persistence**: Binding survives cross-route lookups, fallback detected
- **404/no-dispatch**: Unbound IDs and unregistered aliases return error without upstream contact

**Files modified in this audit**: None (read-only spot check)  
**Files created in this audit**: This report

**Explicit open boundaries** (by design, not verified):
- Real middleware chain (apiKeyAuth, rate limiting, ops logging)
- Real HTTP / TLS / reverse proxy behavior
- Real Grok OAuth tokens and upstream endpoints
- Full staging/production environment

---

**Next steps per prior task documentation**: T20 AC38 OAuth real environment, T21 AC41 supplier interface real endpoints, production staging validation.
