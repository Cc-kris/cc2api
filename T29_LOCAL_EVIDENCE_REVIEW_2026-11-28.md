# T29 Local Evidence Review — 2026-11-28

**Role:** independent research/audit sub-agent (read-only over production code and other workers' files).
**Worktree:** `/Users/mac/Documents/Dev/sub2apis-v06-v0317` (branch `feat/v06-on-v0317`).
**Scope:** audit the existing T29 quota-journal recovery evidence. No network, credentials, Docker
pulls, staging/production access, deploy, commit, push, tag, reset or clean. Tests executed only
through OS-level network denial (`sandbox-exec`).
**Files touched (new only):**
- `backend/internal/service/user_platform_quota_flusher_t29_ack_boundary_test.go` — one focused,
  offline, `//go:build unit` test (see §6).
- this report.
No existing file was modified, no shared manifest / final-status / release doc was edited, and every
pre-existing untracked file was preserved.

---

## 1. Verdict per claim

| # | Claim under audit | Evidence in code | Local test that pins it | Verdict |
|---|---|---|---|---|
| C1 | drain is **read → apply → ACK**, and a failure at any step skips the later ones and retains the batch | `service/user_platform_quota_flusher.go:132-172` (nested `if err == nil { ... }` at `:135-149`) | `TestQuotaFlusherReadErrorSkipsApplyAndAckThenRetries`, `TestQuotaFlusherRetainsUntilCommitAndAck`, `TestQuotaFlusherMidDrainWriteFailureRetainsUnacknowledgedSuffix` | **Accurate** |
| C2 | malformed stream ID fails the *whole* read, with no partial slice applied/ACKed, and the batch is retained + alerted; repairing the entry lets it drain once | `repository/user_platform_quota_journal.go:131-134` (`splitQuotaJournalID` err → return nil, err), `:155-163` | `TestV06AC70ReadQuotaUsageMalformedIDReturnsErrorWithoutPartialEvents`, `TestV06AC70MalformedJournalIDRetainsBatchWithoutPartialApply` | **Accurate for the fail-safe half**; the *liveness* half (one bad ID blocks the batch until manual repair) is a real, documented limitation, not a regression |
| C3 | mid-drain read failure keeps the committed prefix, retains the unread suffix, stops without hot-looping, and resumes at the retained head | `flusher.go:132-158` (ACK precedes the next read; `return` on error) | `TestT29AC70MidDrainReadFailureKeepsCommittedPrefixAndRetriesSuffix` | **Accurate** |
| C4 | cursor update and usage snapshot are written in **one PG transaction**, so restart after a lost ACK cannot double-apply | `repository/user_platform_quota_journal_apply.go:30-71`; `BatchSnapshotUsage` resolves the tx client via `clientFromContext(ctx,…)` → `BatchSnapshotUsage` reuses `dbent.TxFromContext` (`user_platform_quota_repo.go:453-507`, `:254-274`; `ent/ent.go:115-123`) | Structurally true in code; **real** atomicity only under `-tags integration` (`TestQuotaJournalCaptureReplayResetAndRecreation` etc.) | **Accurate in code; unit suite models it only with a fake writer** (see §5) |
| C5 | "Apply succeeds + **ACK fails** ⇒ the whole transaction rolls back and usage is **not** committed" | `flusher.go:143-149`: `ApplyQuotaUsage` (PG tx + commit) runs and returns **before** `AckQuotaUsage`; ACK is a Redis script (`journal.go:165-185`), not part of the PG tx | — | **INACCURATE** in `backend/v06_t29_quota_journal_audit_report.md:151-157`. The code does the opposite of the claim; the property still holds, but for a different reason (§4) |

---

## 2. What the code actually guarantees at the ACK boundary (C5)

`drain` calls `repo.ApplyQuotaUsage`, which opens a transaction, locks the singleton cursor
(`lockQuotaJournalCursor`, `FOR UPDATE`), skips events at/before the cursor, folds the rest into
absolute snapshots, writes them, and advances the cursor — **then commits**. Only after that returns
`nil` does `drain` call `cache.AckQuotaUsage`, which runs the Redis `XDEL`/`HDEL` script.

So on **lost ACK**, the PG usage *and* cursor are already durable. What prevents double-apply is the
cursor guard `quotaIDAfter` at `apply.go:36` — the replayed batch is filtered to zero events and the
transaction commits as a no-op. The correctness argument is *cursor deduplication*, **not** rollback.
The audit report's phrasing ("If ACK fails afterward → … the entire transaction rolls back and usage
is NOT committed") is wrong on both mechanisms; the sibling doc
`backend/v06_t29_quota_journal_test_evidence.md:147-149` states the correct mechanism
("cursor is already committed … restart skips"), so the two docs contradict each other.

Why this matters in practice: a reader who trusts the audit report would believe a lost ACK is a
safe *rollback*. It is not — the usage is committed immediately and only re-ACKed later. That is
still fail-safe, but the failure window is larger (unflushed Redis entries until the next ACK), and
the rollback framing would lead a future editor to "fix" the code toward a non-existent design.

---

## 3. Concrete coverage gap (closed in §6)

The unit fixtures all use writers that **never advance a cursor**:
- `orderedQuotaWriterFixture` (`…_ordered_retry_test.go:44-60`) records `applied` batches but always
  succeeds and has no cursor.
- `quotaBatchFake` (`…_flusher_test.go:41-53`) returns `nil` unconditionally.
- `TestQuotaFlusherRetainsUntilCommitAndAck` exercises a lost ACK but its writer is the cursorless
  fake, so it proves "ACK is retried", not "the retried batch applies nothing".

Consequently **no unit test distinguished a cursor-dedup replay from a genuine double-apply**. The
only place that property was asserted was the integration suite, which needs real PG + Redis. This is
the one deterministic, narrow, offline-expressible gap in the T29 recovery evidence, and it maps
directly onto C4/C5.

---

## 4. Other inaccuracies found in the existing evidence

1. **Non-existent test cited as passing.** `backend/v06_t29_quota_journal_test_evidence.md:14-17`
   quotes live output for `TestT29AC70FinalDrainACKFailureAfterApplySuccessReteinsJournal`, and
   `:108-116` describes its `t29FinalDrainACKFailureJournal/Writer` fixtures. Neither the test nor
   those fixtures exist anywhere in the tree:
   ```
   $ grep -rn "TestT29AC70FinalDrainACKFailureAfterApplySuccess\|t29FinalDrainACKFailureJournal\|t29FinalDrainACKFailureWriter" internal/
   (no matches)
   ```
   The *scenario* is genuinely covered by `TestQuotaFlusherRetainsUntilCommitAndAck`, but the report's
   evidence block is fabricated relative to this tree. (Report is untracked/owned by another worker;
   flagged here rather than edited.)
2. **"Transaction holds lock during read + apply + ACK write"** (`audit_report.md:23`) — the ACK is a
   Redis script outside the PG transaction. Line-level correction to the same claim repeated at
   `:25` ("Failed … ACK leaves cursor unchanged"): a failed ACK leaves the cursor **advanced**; the
   Redis entries are what is retained.
3. **Test counts drift** between the two docs ("43", "44", "15 T29/AC70") and are not reproducible
   from `-run` filters, so they should not be used as a gate.

---

## 5. Liveness limitation worth recording (not a local test gap)

`ReadQuotaUsage` returns the whole read as an error on the first non-`<ms>-<seq>` stream ID
(`journal.go:131-134`). A real stream entry can only be `XADD`-ed by Redis with a valid ID, so a
malformed ID implies corruption/restore damage, not normal operation — but the consequence is that
**every** drain fails (`flush_error` climbs every interval, the `ALERT: quota batch retained for
retry` fires) until an operator repairs the entry, and valid entries behind it do not advance. This
is already documented as a known limitation (`evidence/t29-ac70-mid-drain-read-failure.md:87`,
deep review §3.3) and correctly pinned offline; it is called out here only so it is not mistaken for
covered, healthy operation. A distinguishing stat (e.g. "read_error_kind=malformed_id") would make
this visible, but that is a product change, out of scope for an evidence audit.

---

## 6. Change made (unambiguous ownership, tiny, offline)

**File:** `backend/internal/service/user_platform_quota_flusher_t29_ack_boundary_test.go`
(`//go:build unit`, in-memory, no Redis/DB/socket/clock).

`TestT29AC70LostACKAfterCommitReplayIsDeduplicatedByCursor` models `ApplyQuotaUsage`'s real
prefix-skip contract in a writer (`t29AckBoundaryWriter`: commits strictly-ordered events, advances a
cursor, reports an *effective* apply count only for events past the cursor) and a journal whose ACK
can fail without removing entries (`t29AckBoundaryJournal`). It asserts:

- drain 1 — writer receives `[1-0,2-0]`, **effective = 2**, cursor advances once, ACK fails ⇒
  entries retained, `flush_error=1`, `flush_success=0`, the lost-ACK alert reaches the sink;
- drain 2 (recovered ACK) — the same `[1-0,2-0]` is **re-presented** to the writer but
  **effective = 0** (cursor deduplicates it), cursor does **not** advance again, entries are finally
  removed, `flush_error` stays 1, `flush_success=1`.

This pins C4/C5 at the unit level and makes the *correct* mechanism (dedup, not rollback) executable.

---

## 7. Exact commands and results (OS-level network denial)

Environment: Go 1.27.4 darwin/arm64, `sandbox-exec -p '(version 1)(allow default)(deny network*)'`,
`GOPROXY=off GOFLAGS=-mod=mod`.

```bash
cd backend

# Baseline before any change (T29/AC70 + neighbours)
sandbox-exec -p '(version 1)(allow default)(deny network*)' env GOPROXY=off GOFLAGS=-mod=mod \
  go test -tags unit -race -count=1 -run 'TestT29AC70|TestQuotaFlusher|TestV06AC70|TestQuotaCapture|TestQuotaJournal' \
  ./internal/service ./internal/repository
# => ok ./internal/service 2.724s ; ok ./internal/repository 2.368s   EXIT 0

# New test alone
sandbox-exec -p '(version 1)(allow default)(deny network*)' env GOPROXY=off GOFLAGS=-mod=mod \
  go test -tags unit -race -count=1 -v -run 'TestT29AC70LostACKAfterCommitReplayIsDeduplicatedByCursor$' ./internal/service
# => --- PASS: TestT29AC70LostACKAfterCommitReplayIsDeduplicatedByCursor (0.00s)   EXIT 0

# Negative control: remove the cursor-skip guard from the fixture -> test must FAIL
# (temporary mutation, reverted from a /tmp copy immediately after)
# => FAIL ... "the replayed batch must apply nothing: the cursor deduplicates it, not the ACK"
#        - (int) 0   + (int) 2          EXIT 1     (proves the test discriminates double-apply)

# Vet + full targeted suite with the new test in place
sandbox-exec -p '(version 1)(allow default)(deny network*)' env GOPROXY=off GOFLAGS=-mod=mod \
  go vet -tags unit ./internal/service ./internal/repository
# => VET_OK                                                              EXIT 0
sandbox-exec -p '(version 1)(allow default)(deny network*)' env GOPROXY=off GOFLAGS=-mod=mod \
  go test -tags unit -race -count=1 -run 'TestT29AC70|TestQuotaFlusher|TestV06AC70|TestQuotaCapture|TestQuotaJournal|TestValidQuotaEvent' \
  ./internal/service ./internal/repository
# => ok ./internal/service 3.814s ; ok ./internal/repository 2.221s     EXIT 0
```

The `@0s` timing on the new test is consistent with how the existing `synctest`-free drain tests
report; the test uses no clock and makes no I/O beyond the in-memory fakes.

---

## 8. Remaining real-staging boundaries (not reachable locally)

1. **True multi-instance stop/recovery** — two-or-more processes sharing one Redis + one PG, real
   signals, real rolling order. Local fixtures prove single-process ordering and cursor dedup, not
   that two instances interleaving on one cursor cannot double-apply (the `FOR UPDATE` is the
   argument; it is unexercised across processes).
2. **Real PG transaction isolation** — that `BatchSnapshotUsage` writes and the cursor `UPDATE`
   commit atomically under the real pool; only asserted by `-tags integration`, which this task may
   not run.
3. **Real Redis stream semantics** — `XADD`/`XRANGE`/`XDEL` under a live connection, including
   failover mid-ACK; local fixtures emulate, not exercise, these.
4. **Production copy recovery** — actual row counts, pending/stream length, recovery wall-time/space.
5. **External alert delivery** — local sink proves the `ALERT: …` line exists; PagerDuty/Datadog
   routing, collection and paging are production-path only.
6. **Network partition during a drain** — `deny network*` refuses connections from process start; it
   does not simulate a connection dying between a successful `Apply` and the `AckQuotaUsage`.

---

## 9. Bottom line

- C1, C2 (fail-safe half), C3, C4: **accurately claimed**, with local tests that match the code.
- C5 as written: **inaccurate mechanism** (claims rollback; reality is commit + cursor dedup). The
  fail-safe property holds, but the audit report and the test-evidence doc disagree, and one cited
  test in the evidence doc does not exist in this tree.
- One real, narrow, offline-expressible coverage gap (unit-level proof that a replayed un-ACKed batch
  applies nothing) was **closed** with a focused test, verified green and verified to fail under a
  deliberate double-apply mutation.
- T29 remains **partial** at the staging level for reasons in §8; no local test can close those.
