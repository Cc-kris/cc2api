//go:build unit

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
)

const grokCatalogCASQuery = `UPDATE accounts
SET extra = jsonb_set(COALESCE(extra, '{}'::jsonb), '{grok_observed_models}', $3::jsonb, true),
    updated_at = NOW()
WHERE id = $1 AND deleted_at IS NULL AND platform = 'grok'
  AND COALESCE(extra -> 'grok_observed_models', 'null'::jsonb) = $2::jsonb`

func TestGrokCatalogCASWritesSingleKeyAndReportsRows(t *testing.T) {
	t.Parallel()

	nextJSON := jsonRaw(`{"fetched_at":"2026-10-25T02:00:01Z","models":["grok-4.7"]}`)
	cases := []struct {
		name      string
		affected  int64
		execErr   error
		resultErr error
		want      bool
		wantErr   string
	}{
		{name: "applied", affected: 1, want: true},
		{name: "conflict", affected: 0, want: false},
		{name: "db error", execErr: errors.New("db down"), wantErr: "db down"},
		{name: "rows affected error", affected: 1, resultErr: errors.New("rows failed"), wantErr: "rows failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var queries []string
			repo, mock := newGrokCatalogCASRepo(t, &queries)
			expectation := mock.ExpectExec(regexp.QuoteMeta(grokCatalogCASQuery)).
				WithArgs(int64(25), "null", string(nextJSON))
			if tc.execErr != nil {
				expectation.WillReturnError(tc.execErr)
			} else if tc.resultErr != nil {
				expectation.WillReturnResult(sqlmock.NewErrorResult(tc.resultErr))
			} else {
				expectation.WillReturnResult(sqlmock.NewResult(0, tc.affected))
			}

			applied, err := repo.CompareAndSwapGrokObservedModels(context.Background(), 25, nil, nextJSON)

			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				require.False(t, applied)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.want, applied)
			}
			require.NoError(t, mock.ExpectationsWereMet())
			require.Len(t, queries, 1)
			require.NotContains(t, queries[0], "credentials")
			require.NotContains(t, queries[0], "rate_multiplier")
			require.NotContains(t, queries[0], "status")
			require.NotContains(t, queries[0], "scheduler_outbox")
			require.NotContains(t, queries[0], "grok-4.7")
			require.NotContains(t, queries[0], "unrelated")
		})
	}
}

func TestGrokCatalogCASNormalizesEmptyJSONAndRejectsInvalidJSON(t *testing.T) {
	t.Parallel()

	t.Run("empty values are null", func(t *testing.T) {
		t.Parallel()
		repo, mock := newGrokCatalogCASRepo(t, nil)
		mock.ExpectExec(regexp.QuoteMeta(grokCatalogCASQuery)).
			WithArgs(int64(25), "null", "null").
			WillReturnResult(sqlmock.NewResult(0, 1))

		applied, err := repo.CompareAndSwapGrokObservedModels(context.Background(), 25, jsonRaw(" \n\t"), nil)

		require.NoError(t, err)
		require.True(t, applied)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("invalid json does not execute", func(t *testing.T) {
		t.Parallel()
		repo, mock := newGrokCatalogCASRepo(t, nil)

		applied, err := repo.CompareAndSwapGrokObservedModels(context.Background(), 25, jsonRaw("{"), jsonRaw(`{"models":["grok-4.7"]}`))

		require.ErrorIs(t, err, errGrokCatalogInvalidJSON)
		require.False(t, applied)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("existing json keeps its bytes", func(t *testing.T) {
		t.Parallel()
		expected := jsonRaw(`{"models":["grok-4.5"],"fetched_at":"2026-10-25T02:00:01Z"}`)
		nextJSON := jsonRaw(`{"fetched_at":"2026-10-25T03:00:01Z","models":["grok-4.7"]}`)
		repo, mock := newGrokCatalogCASRepo(t, nil)
		mock.ExpectExec(regexp.QuoteMeta(grokCatalogCASQuery)).
			WithArgs(int64(25), string(expected), string(nextJSON)).
			WillReturnResult(sqlmock.NewResult(0, 0))

		applied, err := repo.CompareAndSwapGrokObservedModels(context.Background(), 25, expected, nextJSON)

		require.NoError(t, err)
		require.False(t, applied)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func newGrokCatalogCASRepo(t *testing.T, queries *[]string) (*accountRepository, sqlmock.Sqlmock) {
	t.Helper()
	var (
		db   *sql.DB
		mock sqlmock.Sqlmock
		err  error
	)
	if queries == nil {
		db, mock, err = sqlmock.New()
	} else {
		db, mock, err = sqlmock.New(sqlmock.QueryMatcherOption(grokCatalogQueryCapture{queries: queries}))
	}
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	return newAccountRepositoryWithSQL(client, db, nil), mock
}

type grokCatalogQueryCapture struct {
	queries *[]string
}

func (m grokCatalogQueryCapture) Match(expectedSQL, actualSQL string) error {
	if m.queries != nil {
		*m.queries = append(*m.queries, actualSQL)
	}
	return sqlmock.QueryMatcherRegexp.Match(expectedSQL, actualSQL)
}

func jsonRaw(s string) json.RawMessage {
	return json.RawMessage(s)
}

func TestGrokClearRateLimitIfObservedScopesGenerationAndOutbox(t *testing.T) {
	t.Parallel()

	limited := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	reset := limited.Add(time.Hour)
	clearQueryPattern := regexp.MustCompile(`WHERE\s+a\.id = \$1\s+AND a\.deleted_at IS NULL\s+AND a\.platform = \$2\s+AND a\.type = \$3\s+AND a\.rate_limited_at = \$4\s+AND a\.rate_limit_reset_at = \$5`)

	cases := []struct {
		name     string
		affected int64
		execErr  error
		want     bool
		wantErr  string
	}{
		{name: "matching generation clears and enqueues", affected: 1, want: true},
		{name: "stale or other-scope row is a no-op", affected: 0, want: false},
		{name: "db error is returned without applied", execErr: errors.New("db down"), wantErr: "db down"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, mock := newGrokCatalogCASRepo(t, nil)
			expectation := mock.ExpectExec(clearQueryPattern.String()).
				WithArgs(int64(25), service.PlatformGrok, service.AccountTypeOAuth, limited, reset, service.SchedulerOutboxEventAccountChanged)
			if tc.execErr != nil {
				expectation.WillReturnError(tc.execErr)
			} else {
				expectation.WillReturnResult(sqlmock.NewResult(0, tc.affected))
			}

			applied, err := repo.ClearRateLimitIfObserved(context.Background(), 25, limited, reset)

			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				require.False(t, applied)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.want, applied)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
