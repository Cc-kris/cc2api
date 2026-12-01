//go:build integration

package repository

import (
	"context"
	"database/sql"
	"maps"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// AC53: the admin save/reload path distinguishes an absent setting from false
// and persists the JSON boolean alongside the other account settings.
func TestGrokClientToolCacheAdminSettingRoundTrip(t *testing.T) {
	ctx := context.Background()
	client, db := isolatedSuiteDB(t)
	const key = "grok_client_tool_cache_enabled"
	extra := map[string]any{"unrelated_setting": "keep", "unrelated_object": map[string]any{"flag": true}}
	account := mustCreateAccount(t, client, &service.Account{
		Name:     "grok-cache-admin",
		Platform: service.PlatformGrok,
		Type:     service.AccountTypeOAuth,
		Extra:    extra,
	})
	newAdmin := func() service.AdminService {
		return service.NewAdminService(nil, nil, NewAccountRepository(client, db, nil), nil, nil, nil,
			nil, nil, nil, nil, nil, nil, client, nil, nil, nil, nil, nil)
	}
	read := func() *service.Account {
		t.Helper()
		got, err := newAdmin().GetAccount(ctx, account.ID)
		require.NoError(t, err)
		return got
	}
	assertSQL := func(want sql.NullString) {
		t.Helper()
		var kind, value sql.NullString
		err := db.QueryRowContext(ctx, `SELECT jsonb_typeof(extra -> $1::text), extra ->> $1::text FROM accounts WHERE id = $2`, key, account.ID).Scan(&kind, &value)
		require.NoError(t, err)
		if want.Valid {
			require.Equal(t, sql.NullString{String: "boolean", Valid: true}, kind)
		} else {
			require.False(t, kind.Valid)
		}
		require.Equal(t, want, value)
	}

	require.Equal(t, extra, read().Extra)
	assertSQL(sql.NullString{})
	for _, step := range []struct {
		on   bool
		text string
	}{{true, "true"}, {false, "false"}} {
		// The edit form sends the entire extra object with a boolean update.
		next := maps.Clone(read().Extra)
		next[key] = step.on
		saved, err := newAdmin().UpdateAccount(ctx, account.ID, &service.UpdateAccountInput{Extra: next})
		require.NoError(t, err)
		require.Equal(t, next, saved.Extra)
		require.Equal(t, next, read().Extra)
		assertSQL(sql.NullString{String: step.text, Valid: true})
	}
	_, err := newAdmin().UpdateAccount(ctx, account.ID, &service.UpdateAccountInput{Name: "renamed"})
	require.NoError(t, err)
	require.Equal(t, false, read().Extra[key])
	assertSQL(sql.NullString{String: "false", Valid: true})
}
