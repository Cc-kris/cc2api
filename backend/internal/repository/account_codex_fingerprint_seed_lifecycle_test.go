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

const (
	lifecycleUserSuppliedCodexSeed = "22222222-2222-4222-8222-222222222222"
	lifecycleExistingCodexSeed     = "550e8400-e29b-41d4-a716-446655440000"
)

// ensureCodexFingerprintSeedSQL must encode both lifecycle branches in one
// JSONB expression: an existing seed is preserved, a missing one is minted
// with gen_random_uuid(). The manual seed submitted by an operator never
// reaches this expression because it is stripped first.
const lifecycleExpectedEnsureFragment = "jsonb_build_object('codex_fingerprint_seed', COALESCE((extra->'codex_fingerprint_seed'), to_jsonb(gen_random_uuid()::text)))"

func TestUpdateExtraStripsHandwrittenCodexFingerprintSeedAndEnsuresAtomicSeed(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	repo := newAccountRepositoryWithSQL(client, db, nil)

	// The operator writes a seed together with the convergence mode. The
	// repository must drop the seed and let SQL own it.
	updates := map[string]any{
		"codex_fingerprint_mode": "session",
		"codex_fingerprint_seed": lifecycleUserSuppliedCodexSeed,
		"custom":                 "value",
	}
	wantPayload := `{"codex_fingerprint_mode":"session","custom":"value"}`

	updateSQL := "UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) || " +
		ensureCodexFingerprintSeedSQL() + " || $1::jsonb, updated_at = NOW() WHERE id = $2 AND deleted_at IS NULL"
	require.Contains(t, updateSQL, lifecycleExpectedEnsureFragment)
	// The ensure fragment is applied exactly once, before the caller payload.
	require.Equal(t, 1, strings.Count(updateSQL, "jsonb_build_object"))

	mock.ExpectExec(regexp.QuoteMeta(updateSQL)).
		WithArgs(wantPayload, int64(27)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	// codex_fingerprint_mode is a scheduling-relevant key, so the account
	// change must be published to the durable outbox.
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload, dedup_key)")).
		WithArgs(service.SchedulerOutboxEventAccountChanged, int64(27), nil, nil, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))

	require.NoError(t, repo.UpdateExtra(context.Background(), 27, updates))

	// The stripped value is gone before marshaling: the handwritten UUID can
	// never be persisted even though the caller supplied it.
	require.NotContains(t, wantPayload, lifecycleUserSuppliedCodexSeed)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestBuildAccountBulkUpdateSQLEnsuresCodexFingerprintSeed(t *testing.T) {
	ids := []int64{27, 28}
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
	// Exactly one assignment to extra: a second one would make PostgreSQL
	// reject the statement with "multiple assignments to same column".
	require.Equal(t, 1, strings.Count(query, "extra ="))
	require.Contains(t, query, lifecycleExpectedEnsureFragment)
	// The ensure fragment runs per row, so a row without a seed is minted a
	// fresh UUID while a row that already has one keeps it.
	require.Contains(t, query, "COALESCE((extra->'codex_fingerprint_seed'), to_jsonb(gen_random_uuid()::text))")
	require.Equal(t, []any{pq.Array(ids)}, args)
}

func TestBulkUpdateEnsuresCodexFingerprintSeedWhenMissing(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	repo := newAccountRepositoryWithSQL(client, db, nil)

	ids := []int64{27, 28}
	updateSQL := "UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) || " +
		ensureCodexFingerprintSeedSQL() + ", updated_at = NOW() WHERE id = ANY($1) AND deleted_at IS NULL"
	mock.ExpectExec(regexp.QuoteMeta(updateSQL)).
		WithArgs("{27,28}").
		WillReturnResult(sqlmock.NewResult(0, 2))
	// SchedulerOutboxEventAccountBulkChanged has no dedup key, so the insert
	// carries exactly four columns.
	mock.ExpectExec(`(?s)INSERT INTO scheduler_outbox \(event_type, account_id, group_id, payload\)`).
		WithArgs(service.SchedulerOutboxEventAccountBulkChanged, nil, nil, []byte(`{"account_ids":[27,28]}`)).
		WillReturnResult(sqlmock.NewResult(1, 1))

	rows, err := repo.BulkUpdate(context.Background(), ids, service.AccountBulkUpdate{
		EnsureCodexFingerprintSeed: true,
	})
	require.NoError(t, err)
	require.Equal(t, int64(2), rows)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestStripCodexFingerprintSeedFromExtraUpdateBoundaries(t *testing.T) {
	t.Run("nil map stays nil", func(t *testing.T) {
		require.Nil(t, stripCodexFingerprintSeedFromExtraUpdate(nil))
	})

	t.Run("empty map stays empty", func(t *testing.T) {
		require.Empty(t, stripCodexFingerprintSeedFromExtraUpdate(map[string]any{}))
	})

	t.Run("map without the seed key is untouched", func(t *testing.T) {
		updates := map[string]any{"codex_fingerprint_mode": "device", "custom": 7}
		require.Equal(t, map[string]any{"codex_fingerprint_mode": "device", "custom": 7},
			stripCodexFingerprintSeedFromExtraUpdate(updates))
	})

	t.Run("seed is removed and sibling keys survive", func(t *testing.T) {
		updates := map[string]any{
			"codex_fingerprint_mode": "full",
			"codex_fingerprint_seed": lifecycleUserSuppliedCodexSeed,
			"custom":                 "value",
		}
		stripped := stripCodexFingerprintSeedFromExtraUpdate(updates)
		require.Equal(t, map[string]any{"codex_fingerprint_mode": "full", "custom": "value"}, stripped)
		require.NotContains(t, stripped, "codex_fingerprint_seed")
	})

	t.Run("ensure fragment preserves an existing seed and mints a missing one", func(t *testing.T) {
		fragment := ensureCodexFingerprintSeedSQL()
		require.Equal(t, lifecycleExpectedEnsureFragment, fragment)
		require.Contains(t, fragment, "COALESCE((extra->'codex_fingerprint_seed')")
		require.Contains(t, fragment, "to_jsonb(gen_random_uuid()::text)")

		// The fragment is a single JSON object argument to ||; the operator's
		// value is never part of it.
		encoded, err := json.Marshal(map[string]any{"ensure": fragment})
		require.NoError(t, err)
		require.NotContains(t, string(encoded), lifecycleExistingCodexSeed)
	})
}
