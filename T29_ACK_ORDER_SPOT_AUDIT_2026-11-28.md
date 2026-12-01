# T29 ACK-Order Spot Audit — 2026-11-28

Report-only check of the ordering claim in `backend/v06_t29_quota_journal_audit_report.md:145–164`.
No code, tests, reports, manifests or release docs modified; no tests run.

## Questions

1. Do PG usage **and** journal cursor commit before the Redis ACK?
2. Can an ACK failure roll back that commit?

## Answers

1. **Yes.** Drain runs Read → Apply (PG commit) → ACK in that fixed order; the ACK
   executes strictly after the SQL transaction committed.
2. **No.** The ACK is a separate Redis script run after `tx.Commit()` returned,
   sharing no transaction with it. An ACK error cannot undo committed rows; it only
   leaves stream entries for retry, which the cursor guard no-ops.

## Evidence

**Call order — `backend/internal/service/user_platform_quota_flusher.go`**
- `:135` `ReadQuotaUsage` — read journal batch.
- `:143` `ApplyQuotaUsage` — PG apply + cursor commit.
- `:148` `AckQuotaUsage` — Redis ACK, **after** Apply returned nil.
- `:154–158` any error (incl. ACK) aborts the tick via `return`; committed PG state
  is untouched.

**Transaction + cursor guard — `backend/internal/repository/user_platform_quota_journal_apply.go`**
- `:30` `withTx(...)` wraps the whole apply.
- `:31` `lockQuotaJournalCursor` — `:81–82` `SELECT last_ms,last_seq ... FOR UPDATE`; cursor locked before quota rows.
- `:35–39` only events past the cursor are kept (`quotaIDAfter`, `:73–75`): replaying a committed prefix is a no-op even if Redis still holds it.
- `:64` `BatchSnapshotUsage` — usage snapshots written.
- `:68` `UPDATE ..._cursor SET last_ms=$1,last_seq=$2 WHERE singleton` — cursor
  advanced **in the same transaction** (last event's `MS/Seq`).
- `:69` any error (snapshot or cursor UPDATE) propagates out, forcing rollback.

**Commit boundary — `backend/internal/repository/user_platform_quota_repo.go`**
- `:254–273` `withTx`: `:266` closure error returns without commit; `:270–272`
  otherwise `tx.Commit()` then `return nil`. `ApplyQuotaUsage` returns nil **only
  after** a successful commit, so flusher `:143` means "committed".

**ACK is disjoint Redis state — `backend/internal/repository/user_platform_quota_journal.go`**
- `:176–185` `AckQuotaUsage` runs a Lua script on `quotaJournalKey` +
  `quotaJournalPendingKey`; touches no SQL state.
- `:165–174` `XDEL` is idempotent; `HDEL` runs only when
  `ARGV[i+1] ~= '0' and HGET(KEY2, ARGV[i+1]) == ARGV[i]`, clearing the pending
  marker only for the exact row version read and committed (`RowID` at `:182`).

## Failure matrix

- **Apply fails** (snapshot or cursor UPDATE) → tx rolls back; no usage, no cursor move; ACK never runs.
- **Apply commits, ACK fails** → rows + cursor already committed. The error aborts the tick (`:154–158`); the next tick re-reads the same entries and the `:35–39` skip drops them. No double-apply.
- **Commit, then crash before ACK** → same as ACK-failure on restart.
- **All events ≤ cursor** → `:40–42` returns nil without touching rows or cursor; empty tx commits; ACK still runs.

## Correction to the existing report (not edited)

`v06_t29_quota_journal_audit_report.md:153` says the transaction rolls back if the
cursor update "fails (or is not executed due to ACK failure at Redis layer)". The
parenthetical is imprecise: an ACK failure happens **after** `tx.Commit()`, so it
cannot roll back. Accurate: a cursor-UPDATE failure rolls back; an ACK failure
leaves committed state intact, neutralised by the cursor guard next drain. The
report's conclusion (no double-apply, `:153–164`) holds.

## Verdict

Ordering is sound: PG usage and cursor commit atomically **before** the Redis ACK,
and an ACK failure cannot roll that commit back. Only the `:153` parenthetical needs
rewording; no behavioural gap found.
