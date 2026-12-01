# T21 Proxy Spot Audit: Signed Video Preview (2026-11-28)

**Scope:** G1 finding from T21 Local Evidence Review — whether the signed CDN video preview fetch bypasses `account.Proxy`.

**Worktree:** `/Users/mac/Documents/Dev/sub2apis-v06-v0317` (branch `feat/v06-on-v0317`)

**Executed:** OS-level network denial sandbox, `TestAccountTestServiceGrokModesVideoApprovedPreview` under `-tags=unit`.

---

## Finding: Confirmed Asymmetry

### Code Path

`doGrokTestRequest` (`:150–160`) gates proxy attachment on `token != ""`:

```go
proxy := ""
if token != "" {
    req.Header.Set("Authorization", "Bearer "+token)
    // ... (header overrides)
    if account.ProxyID != nil && account.Proxy != nil {
        proxy = account.Proxy.URL()  // ← Only set here
    }
}
resp, err := s.httpUpstream.Do(req, proxy, account.ID, account.Concurrency)
```

Video preview dispatch (`:415–423`):

```go
switch strings.ToLower(strings.TrimSpace(gjson.GetBytes(status, "status").String())) {
case "done", "completed", "succeeded":
    if !relay && signed == "" {
        return errors.New("Grok video test did not return a preview")
    }
    if relay {
        return s.emitGrokTestVideo(c, ctx, account, token, statusURL+"/content")
    }
    return s.emitGrokTestVideo(c, ctx, account, "", signed)  // ← token = ""
}
```

**Result:**
- **Relay branch** (`/v1/videos/task-1/content`): calls `emitGrokTestVideo(..., token)` → proxy is set
- **Signed CDN branch** (`https://vidgen.x.ai/…`): calls `emitGrokTestVideo(..., "")` → proxy is **NOT** set

### Test Verification

`TestAccountTestServiceGrokModesVideoApprovedPreview` (`:128–182`) covers both branches:

| Branch | Test Line | Locator | Host | Auth Header | Proxy Passed |
|--------|-----------|---------|------|-------------|--------------|
| Signed | 134 | `https://vidgen.x.ai/fixture.mp4?sig=…` | `vidgen.x.ai` | `""` ✓ | No |
| Relay  | 135 | `/v1/videos/task-1/content` | `api.x.ai` | `Bearer fixture-…` ✓ | Yes |

Both paths execute under `sandbox-exec` with network denial (`deny network*`). Test passes, confirming the code is reachable and the asymmetry is intentional (or unowned, see verdict below).

---

## Consequences

If production network policy **requires** all egress through `account.Proxy`:

1. **Text/image/search** modes succeed (all use `token != ""`)
2. **Video preview (signed CDN)** fails: direct connection to `vidgen.x.ai` is blocked; account proxy cannot relay
3. **Video preview (relay)** succeeds: uses proxy normally

---

## Intentionality: Unresolved

The asymmetry **is not documented** in the code or comments. Two interpretations:

1. **Intentional design:** Signed CDN URLs carry a time-limited signature and encode the host; feeding them through a proxy that may rewrite headers could corrupt the signature or violate xAI's CDN cache rules. The test asserts no `Authorization` header on the signed fetch, suggesting credentials are deliberately omitted.

2. **Unowned gap:** The relay branch was added to handle cases where xAI does not return a signed URL, but the proxy decision was not reconsidered for the third-party fetch.

---

## Verdict

**G1 is confirmed as a code asymmetry.** It is not a defect in the signed-CDN logic itself (the fetch is correct: no credentials, no header overrides). But it is an **unresolved design decision**:

- If the account proxy is a network-only requirement (firewall/egress control), **pass it on the signed fetch too**; the proxy cannot rewrite the URL path or query string without breaking the signature, but it can forward the connection.
- If the proxy is infrastructure-only or the signed URL must bypass it by design, **document it** in the code and add a comment explaining why the relay branch uses `token` and the signed branch does not.

No local test can distinguish these without real staging network policy or xAI CDN documentation.

---

## Test Result

```
--- PASS: TestAccountTestServiceGrokModesVideoApprovedPreview (0.00s)
    --- PASS: TestAccountTestServiceGrokModesVideoApprovedPreview/signed (0.00s)
    --- PASS: TestAccountTestServiceGrokModesVideoApprovedPreview/relay (0.00s)
PASS
ok  github.com/Wei-Shaw/sub2api/internal/service  1.547s
```

**Command:** `GOPROXY=off sandbox-exec -p '(version 1)(allow default)(deny network*)' go test -overlay=/tmp/t21-audit/overlay.json -tags=unit -count=1 -run 'TestAccountTestServiceGrokModesVideoApprovedPreview' -v ./internal/service`

Executed under OS-level network denial. DNS resolution blocked (control confirmed earlier). No staging/production calls, no credentials, no Docker.
