//go:build unit

package repository

import (
	"context"
	"errors"
	"regexp"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestGrokCatalogGuardedCASBindsGuardFieldsAndReportsRows(t *testing.T) {
	t.Parallel()

	proxyID := int64(9)
	nextJSON := jsonRaw(`{"fetched_at":"2026-10-25T02:00:01Z","models":["grok-4.7"]}`)
	cases := []struct {
		name      string
		proxy     *int64
		affected  int64
		execErr   error
		resultErr error
		want      bool
		wantErr   string
		wantProxy any
	}{
		{name: "applied with proxy", proxy: &proxyID, affected: 1, want: true, wantProxy: int64(9)},
		{name: "applied without proxy binds NULL", affected: 1, want: true, wantProxy: nil},
		{name: "guard mismatch", proxy: &proxyID, affected: 0, want: false, wantProxy: int64(9)},
		{name: "db error", execErr: errors.New("db down"), wantErr: "db down", wantProxy: nil},
		{name: "rows affected error", affected: 1, resultErr: errors.New("rows failed"), wantErr: "rows failed", wantProxy: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var queries []string
			repo, mock := newGrokCatalogCASRepo(t, &queries)
			guard := service.GrokCatalogGuard{
				Type:        service.AccountTypeOAuth,
				Status:      service.StatusActive,
				Schedulable: true,
				ProxyID:     tc.proxy,
				BaseURL:     "https://api.x.ai/v1",
			}
			expectation := mock.ExpectExec(regexp.QuoteMeta(compareAndSwapGrokObservedModelsGuardedSQL)).
				WithArgs(int64(25), "null", string(nextJSON), service.AccountTypeOAuth, service.StatusActive, true, tc.wantProxy, "https://api.x.ai/v1")
			if tc.execErr != nil {
				expectation.WillReturnError(tc.execErr)
			} else if tc.resultErr != nil {
				expectation.WillReturnResult(sqlmock.NewErrorResult(tc.resultErr))
			} else {
				expectation.WillReturnResult(sqlmock.NewResult(0, tc.affected))
			}

			applied, err := repo.CompareAndSwapGrokObservedModelsGuarded(context.Background(), 25, nil, nextJSON, guard)

			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				require.False(t, applied)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.want, applied)
			}
			require.NoError(t, mock.ExpectationsWereMet())
			require.Len(t, queries, 1)
			require.Contains(t, queries[0], "proxy_id IS NOT DISTINCT FROM")
			require.Contains(t, queries[0], "COALESCE(credentials ->> 'base_url', '') =")
			require.Contains(t, queries[0], "(expires_at IS NULL OR NOT auto_pause_on_expired OR expires_at > clock_timestamp())")
			require.Contains(t, queries[0], "(overload_until IS NULL OR overload_until <= clock_timestamp())")
			require.Contains(t, queries[0], "(rate_limit_reset_at IS NULL OR rate_limit_reset_at <= clock_timestamp())")
			require.Contains(t, queries[0], "(temp_unschedulable_until IS NULL OR temp_unschedulable_until <= clock_timestamp())")
			require.NotContains(t, queries[0], "grok-4.7")
		})
	}
}
