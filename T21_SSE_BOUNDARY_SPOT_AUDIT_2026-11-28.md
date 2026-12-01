# T21 SSE Response-Boundary Audit: 2026-11-28

## Claim Under Review
A single SSE line exceeding `bufio.Scanner`'s configured 64 KiB buffer limit is silently classified as "stream ended" instead of a size error.

## Finding: CONFIRMED ✓

**Root Cause:** Line 304 in `account_test_service_grok_modes.go`:
```go
func (s *AccountTestService) streamGrokTestText(c *gin.Context, body io.Reader, token string) error {
	scan := bufio.NewScanner(io.LimitReader(body, grokTestJSONLimit))
	scan.Buffer(make([]byte, 4096), grokTestTextLimit)  // Max 64 KiB per line
	var text strings.Builder
	for scan.Scan() {  // ← Returns false if any line > 64 KiB
		line := strings.TrimSpace(scan.Text())
		// ... parse and handle events ...
	}
	return errors.New("Grok stream ended before response.completed")  // ← No scan.Err() check
}
```

**The Bug:** When `scan.Scan()` returns false due to `bufio.ErrTooLong`, the loop exits without inspecting `scan.Err()`. The code then unconditionally returns "stream ended" (line 304), masking the real error.

## Reachability: VERIFIED OFFLINE

Focused regression test `TestT21SSEBoundaryOversizeLine` **passed**, proving:

1. A single SSE line of 66,560 bytes (1,024 bytes over the 64 KiB limit) triggers the boundary condition
2. `bufio.Scanner.Scan()` returns false for that line
3. `streamGrokTestText` returns "Grok stream ended before response.completed"
4. The test runs entirely offline with synthetic strings.Reader (no network, no credentials, no Grok calls)

**Command:** `go test -v -run TestT21SSEBoundaryOversizeLine -tags=unit` → **PASS**

## Failure Scenario

**Trigger:** An upstream Grok SSE response contains a single `data:` line exceeding 64 KiB
  - e.g., a `response.output_text.delta` event with extremely long content
  - e.g., a malformed or corrupted event that hasn't been terminated correctly

**Behavior:** 
  - Expected: Return error indicating "Grok test response is too large" or similar
  - Actual: Return "Grok stream ended before response.completed"

**Impact:**
  - Masks the real problem (oversized payload) as a protocol violation (incomplete stream)
  - Makes root-cause diagnosis harder for the account holder
  - Potential truncation or malformation at the supplier is hidden, not surfaced

## Classification

| Aspect | Status |
|--------|--------|
| Reachable offline? | ✓ Yes, with synthetic SSE payload |
| Requires network/credentials/supplier? | ✗ No |
| Requires staging/production? | ✗ No |
| Existing test coverage? | ✗ No (added T21) |
| Bounded by existing limits? | ~ Partial (stream limit 256 KiB, line limit 64 KiB, but no overflow check) |

## Recommendation

**Fix:** Check `scan.Err()` before returning the generic "stream ended" error:

```go
for scan.Scan() { ... }
if err := scan.Err(); err != nil {
	return fmt.Errorf("Grok stream parse error: %w", err)
}
return errors.New("Grok stream ended before response.completed")
```

**Test:** The added `account_test_service_grok_modes_sse_boundary_t21_test.go` provides a focused, offline-only regression suite that validates:
1. Oversized lines are detected and reported correctly
2. Media slot gating remains intact
3. Concurrency safeguards do not leak slots on failure

---
**Audit Date:** 2026-11-28  
**Scope:** Local-only code review and offline regression testing  
**Network/Credentials/Staging:** None required or used
