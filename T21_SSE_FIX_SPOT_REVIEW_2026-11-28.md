# T21 SSE Fix Spot Review: 2026-11-28

Scope: read-only review of `streamGrokTestText` (`backend/internal/service/account_test_service_grok_modes.go:274-311`), `account_test_service_grok_modes_sse_boundary_t21_test.go`, and `T21_SSE_BOUNDARY_SPOT_AUDIT_2026-11-28.md`. All checks were done by reading. No tests, builds, network calls, or edits were run or made.

## Verdict

The fix does what the T21 audit claims. An oversized SSE line now returns a distinct error instead of "stream ended before response.completed". Real supplier SSE validation remains open.

## Checks

1. **`scan.Err()` is checked only after the loop.** The only `scan.Err()` call is at line 307, after the `for scan.Scan()` loop closes at line 303. Inside the loop, the function returns early on `response.completed`/`response.done` (line 299) and on `response.failed`/`response.incomplete`/`error` (line 301), so a scanner error cannot override those outcomes.

2. **Valid EOF and completion behavior is preserved.** A clean EOF makes `Scan()` return false with `Err() == nil`, so control reaches line 310 and returns the original "stream ended" message. A stream that delivers `response.completed` returns `nil` at line 299 before any error check. The within-limit test covers the completed path, though it has not been run here.

3. **The returned error is bounded and non-secret.** Line 308 returns a fixed string literal. It does not include the scanner error text, the line content, the bearer token, or the URL. The audit proposed `fmt.Errorf("...: %w", err)`, which would have leaked reader error text. The implementation avoids that.

4. **The oversize test distinguishes old and new behavior.** The test line is 66,560 bytes against a 65,536-byte scanner maximum, so `Scan()` returns false with `bufio.ErrTooLong`. The old code returns "Grok stream ended before response.completed". The new code returns "Grok test stream read error". The test's `require.Equal` on the new string fails on the old code and passes on the new code. The discrimination holds by reading only. The test has not been run.

## Findings

- **Residual gap, not fixed by T21 (medium).** `io.LimitReader(body, grokTestJSONLimit)` at line 275 caps the whole stream at 256 KiB and then returns a silent EOF. A stream over 256 KiB in total, with no single oversized line, still ends as "stream ended before response.completed". This is the same misclassification with a different trigger, and no test covers it. It does not invalidate the T21 claim, but the audit's "Bounded by existing limits: partial" row points at it.

- **Audit PASS record does not match the current assertion (medium).** The audit reports `TestT21SSEBoundaryOversizeLine` as PASS. The current test asserts the post-fix message, which the pre-fix code cannot pass. Either the audit ran an earlier version of the test or the record is stale. The PASS claim needs to be reconciled with a focused offline rerun, which was not done here.

- **`TestT21SSEScannerErrIsNotChecked` does not guard the fix (low).** It exercises `bufio.Scanner` directly, not `streamGrokTestText`. It would pass with or without the fix. Rewriting it to call the production function would make it useful.

- **Message literal mismatch in the test comment (low).** The test's doc comment says the expected result is "Grok test response is too large" or similar. The assertion checks "Grok test stream read error". The comment should match the assertion.

- **Audit recommendation differs from the implementation (low).** The audit suggests wrapping the error with `"Grok stream parse error: %w"`. The code returns a fixed "Grok test stream read error". The implementation is the better choice. The audit text should say so if it is kept as a record.

## Not verified

- Real supplier or Grok SSE behavior. Every check used synthetic `strings.Reader` input. **Real supplier SSE validation is still open.**
- Compilation of the changed hunk. No `go build` or `go test` was run in this review.

## Recommendation

Accept the T21 fix as correct for offline oversized-line handling. Before treating T21 as closed, do these:

1. Reconcile the audit's PASS record with the current test by running the focused offline test once with the network denied at the OS level.
2. Decide whether the 256 KiB total cap should return a distinct error, and add a test if so.
3. Rewrite or remove `TestT21SSEScannerErrIsNotChecked`.
4. Align the test's doc comment with the asserted message.

Real supplier SSE validation stays open until someone runs it against an approved endpoint.
