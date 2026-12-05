//go:build unit

package repository

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// V07-AC64: a bulk update that carries both caller Extra and
// EnsureCodexFingerprintSeed used to emit two "extra =" assignments, which
// PostgreSQL rejects with `multiple assignments to same column "extra"`.
// The two must be merged into a single assignment.

func TestBuildAccountBulkUpdateSQLMergesExtraWithFingerprintSeed(t *testing.T) {
	ids := []int64{27, 28}
	extra := map[string]any{"codex_fingerprint_mode": "session"}
	payload, err := json.Marshal(extra)
	require.NoError(t, err)

	query, args, hasUpdates, err := buildAccountBulkUpdateSQL(ids, service.AccountBulkUpdate{
		Extra:                      extra,
		EnsureCodexFingerprintSeed: true,
	})
	require.NoError(t, err)
	require.True(t, hasUpdates)

	want := "UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) || $1::jsonb || " +
		ensureCodexFingerprintSeedSQL() +
		", updated_at = NOW() WHERE id = ANY($2) AND deleted_at IS NULL"
	require.Equal(t, want, query)

	// Exactly one assignment to extra: the duplicate assignment is the bug.
	require.Equal(t, 1, strings.Count(query, "extra ="))
	// The caller payload is merged first, then the seed is ensured.
	require.Less(t, strings.Index(query, "$1::jsonb"), strings.Index(query, "jsonb_build_object"))
	require.Equal(t, 1, strings.Count(query, "jsonb_build_object"))
	require.Equal(t, []any{payload, pq.Array(ids)}, args)
}

func TestBuildAccountBulkUpdateSQLExtraAndSeedPathsUnchanged(t *testing.T) {
	ids := []int64{27, 28}
	extra := map[string]any{"codex_fingerprint_mode": "session"}
	payload, err := json.Marshal(extra)
	require.NoError(t, err)

	t.Run("extra only", func(t *testing.T) {
		query, args, hasUpdates, err := buildAccountBulkUpdateSQL(ids, service.AccountBulkUpdate{
			Extra: extra,
		})
		require.NoError(t, err)
		require.True(t, hasUpdates)
		require.Equal(t,
			"UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) || $1::jsonb, "+
				"updated_at = NOW() WHERE id = ANY($2) AND deleted_at IS NULL",
			query)
		require.Equal(t, 1, strings.Count(query, "extra ="))
		require.NotContains(t, query, "jsonb_build_object")
		require.Equal(t, []any{payload, pq.Array(ids)}, args)
	})

	t.Run("ensure only", func(t *testing.T) {
		query, args, hasUpdates, err := buildAccountBulkUpdateSQL(ids, service.AccountBulkUpdate{
			EnsureCodexFingerprintSeed: true,
		})
		require.NoError(t, err)
		require.True(t, hasUpdates)
		require.Equal(t,
			"UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) || "+
				ensureCodexFingerprintSeedSQL()+
				", updated_at = NOW() WHERE id = ANY($1) AND deleted_at IS NULL",
			query)
		require.Equal(t, 1, strings.Count(query, "extra ="))
		require.Equal(t, []any{pq.Array(ids)}, args)
	})
}

func TestBulkUpdateMergesExtraWithFingerprintSeedThroughSQLMock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	repo := newAccountRepositoryWithSQL(client, db, nil)

	ids := []int64{27, 28}
	extra := map[string]any{"codex_fingerprint_mode": "session"}
	payload, err := json.Marshal(extra)
	require.NoError(t, err)

	// The statement the AC64 batch path must issue: one extra assignment that
	// first merges the caller payload and then ensures the seed exists.
	updateSQL := "UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) || $1::jsonb || " +
		ensureCodexFingerprintSeedSQL() +
		", updated_at = NOW() WHERE id = ANY($2) AND deleted_at IS NULL"
	require.Equal(t, 1, strings.Count(updateSQL, "extra ="))

	mock.ExpectExec(regexp.QuoteMeta(updateSQL)).
		WithArgs(payload, "{27,28}").
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(`(?s)INSERT INTO scheduler_outbox \(event_type, account_id, group_id, payload\)`).
		WithArgs(service.SchedulerOutboxEventAccountBulkChanged, nil, nil, []byte(`{"account_ids":[27,28]}`)).
		WillReturnResult(sqlmock.NewResult(1, 1))

	rows, err := repo.BulkUpdate(context.Background(), ids, service.AccountBulkUpdate{
		Extra:                      extra,
		EnsureCodexFingerprintSeed: true,
	})
	require.NoError(t, err)
	require.Equal(t, int64(2), rows)
	require.NoError(t, mock.ExpectationsWereMet())
}

// V07-AC64-FIX2: the bulk path must strip a caller-supplied
// codex_fingerprint_seed exactly like UpdateExtra. Otherwise the merged JSONB
// writes the handwritten seed first and the ensure COALESCE keeps it, letting
// an operator bypass the system-managed seed. The caller's map must not be
// mutated as a side effect.

func bulkUpdateExtraWithHandwrittenSeed() map[string]any {
	return map[string]any{
		"codex_fingerprint_mode": "session",
		"codex_fingerprint_seed": lifecycleUserSuppliedCodexSeed,
		"custom":                 "value",
	}
}

func bulkUpdateStrippedExtraPayload(t *testing.T) []byte {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"codex_fingerprint_mode": "session",
		"custom":                 "value",
	})
	require.NoError(t, err)
	return payload
}

func TestBuildAccountBulkUpdateSQLStripsHandwrittenFingerprintSeed(t *testing.T) {
	ids := []int64{27, 28}
	extra := bulkUpdateExtraWithHandwrittenSeed()
	wantPayload := bulkUpdateStrippedExtraPayload(t)

	query, args, hasUpdates, err := buildAccountBulkUpdateSQL(ids, service.AccountBulkUpdate{
		Extra:                      extra,
		EnsureCodexFingerprintSeed: true,
	})
	require.NoError(t, err)
	require.True(t, hasUpdates)

	// The handwritten seed is stripped before SQL is built: only the sibling
	// keys reach the JSONB payload, and the ensure fragment still runs.
	want := "UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) || $1::jsonb || " +
		ensureCodexFingerprintSeedSQL() +
		", updated_at = NOW() WHERE id = ANY($2) AND deleted_at IS NULL"
	require.Equal(t, want, query)
	require.Equal(t, 1, strings.Count(query, "extra ="))
	require.Equal(t, 1, strings.Count(query, "jsonb_build_object"))
	require.Equal(t, []any{wantPayload, pq.Array(ids)}, args)

	require.NotContains(t, string(wantPayload), lifecycleUserSuppliedCodexSeed)
	require.NotContains(t, string(wantPayload), "codex_fingerprint_seed")

	// Stripping must copy, not mutate the caller-owned map.
	require.Equal(t, lifecycleUserSuppliedCodexSeed, extra["codex_fingerprint_seed"])
	require.Equal(t, map[string]any{
		"codex_fingerprint_mode": "session",
		"codex_fingerprint_seed": lifecycleUserSuppliedCodexSeed,
		"custom":                 "value",
	}, extra)
}

func TestBuildAccountBulkUpdateSQLSeedOnlyExtraFallsBackToEnsure(t *testing.T) {
	ids := []int64{27}
	extra := map[string]any{"codex_fingerprint_seed": lifecycleUserSuppliedCodexSeed}

	query, args, hasUpdates, err := buildAccountBulkUpdateSQL(ids, service.AccountBulkUpdate{
		Extra:                      extra,
		EnsureCodexFingerprintSeed: true,
	})
	require.NoError(t, err)
	require.True(t, hasUpdates)

	// Once the only key is stripped there is nothing left to merge, so the
	// statement degenerates to the ensure-only form with no JSONB payload arg.
	require.Equal(t,
		"UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) || "+
			ensureCodexFingerprintSeedSQL()+
			", updated_at = NOW() WHERE id = ANY($1) AND deleted_at IS NULL",
		query)
	require.Equal(t, 1, strings.Count(query, "extra ="))
	require.Equal(t, []any{pq.Array(ids)}, args)
	require.Contains(t, extra, "codex_fingerprint_seed")
}

func TestBuildAccountBulkUpdateSQLKeepsSeedlessExtraUnchanged(t *testing.T) {
	ids := []int64{27}
	extra := map[string]any{
		"codex_fingerprint_mode": "session",
		"custom":                 "value",
	}
	wantPayload, err := json.Marshal(extra)
	require.NoError(t, err)

	query, args, hasUpdates, err := buildAccountBulkUpdateSQL(ids, service.AccountBulkUpdate{
		Extra:                      extra,
		EnsureCodexFingerprintSeed: true,
	})
	require.NoError(t, err)
	require.True(t, hasUpdates)

	require.Equal(t,
		"UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) || $1::jsonb || "+
			ensureCodexFingerprintSeedSQL()+
			", updated_at = NOW() WHERE id = ANY($2) AND deleted_at IS NULL",
		query)
	require.Equal(t, []any{wantPayload, pq.Array(ids)}, args)
}

func TestBulkUpdateStripsHandwrittenFingerprintSeedThroughSQLMock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	repo := newAccountRepositoryWithSQL(client, db, nil)

	ids := []int64{27, 28}
	extra := bulkUpdateExtraWithHandwrittenSeed()
	wantPayload := bulkUpdateStrippedExtraPayload(t)

	updateSQL := "UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) || $1::jsonb || " +
		ensureCodexFingerprintSeedSQL() +
		", updated_at = NOW() WHERE id = ANY($2) AND deleted_at IS NULL"
	mock.ExpectExec(regexp.QuoteMeta(updateSQL)).
		WithArgs(wantPayload, "{27,28}").
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(`(?s)INSERT INTO scheduler_outbox \(event_type, account_id, group_id, payload\)`).
		WithArgs(service.SchedulerOutboxEventAccountBulkChanged, nil, nil, []byte(`{"account_ids":[27,28]}`)).
		WillReturnResult(sqlmock.NewResult(1, 1))

	rows, err := repo.BulkUpdate(context.Background(), ids, service.AccountBulkUpdate{
		Extra:                      extra,
		EnsureCodexFingerprintSeed: true,
	})
	require.NoError(t, err)
	require.Equal(t, int64(2), rows)
	require.NoError(t, mock.ExpectationsWereMet())

	// The request-owned map keeps its value; only the SQL payload was sanitized.
	require.Equal(t, lifecycleUserSuppliedCodexSeed, extra["codex_fingerprint_seed"])
}
