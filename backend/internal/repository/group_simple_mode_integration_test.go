//go:build integration

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
)

// This fixture uses a runner-owned empty cluster and explicit test tables.
// It never calls ApplyMigrations, including migration 334.
func simpleModeDeleteDB(t *testing.T) (*dbent.Client, *sql.DB) {
	t.Helper()
	dsn := os.Getenv("V09_T41_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires the dedicated disposable T41 PostgreSQL fixture")
	}
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	require.Equal(t, "postgres", parsed.Scheme)
	require.Equal(t, "127.0.0.1", parsed.Hostname())
	require.Equal(t, "/postgres", parsed.Path)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var directory string
	require.NoError(t, db.QueryRowContext(ctx, "SHOW data_directory").Scan(&directory))
	ownedDirectory := os.Getenv("V09_T41_DATA_DIRECTORY")
	require.NotEmpty(t, ownedDirectory)
	require.Equal(t, filepath.Clean(ownedDirectory), filepath.Clean(directory))
	require.Contains(t, filepath.Base(filepath.Dir(directory)), "v09-t41-postgres-")
	_, err = db.ExecContext(ctx, `
CREATE TABLE groups (
 id bigint PRIMARY KEY, platform text NOT NULL DEFAULT 'openai',
 subscription_type text NOT NULL DEFAULT 'standard', deleted_at timestamptz,
 updated_at timestamptz NOT NULL DEFAULT NOW()
);
CREATE TABLE accounts (id bigint PRIMARY KEY, deleted_at timestamptz);
CREATE TABLE account_groups (
 account_id bigint REFERENCES accounts(id), group_id bigint REFERENCES groups(id),
 priority integer NOT NULL DEFAULT 50, created_at timestamptz NOT NULL DEFAULT NOW(),
 PRIMARY KEY (account_id, group_id)
);
CREATE TABLE api_keys (
 id bigserial PRIMARY KEY, created_at timestamptz NOT NULL DEFAULT NOW(),
 updated_at timestamptz NOT NULL DEFAULT NOW(), deleted_at timestamptz,
 key text UNIQUE NOT NULL, name text NOT NULL, status text NOT NULL DEFAULT 'active',
 last_used_at timestamptz, ip_whitelist jsonb, ip_blacklist jsonb,
 quota numeric NOT NULL DEFAULT 0, quota_used numeric NOT NULL DEFAULT 0,
 expires_at timestamptz, rate_limit_5h numeric NOT NULL DEFAULT 0,
 rate_limit_1d numeric NOT NULL DEFAULT 0, rate_limit_7d numeric NOT NULL DEFAULT 0,
 usage_5h numeric NOT NULL DEFAULT 0, usage_1d numeric NOT NULL DEFAULT 0,
 usage_7d numeric NOT NULL DEFAULT 0, window_5h_start timestamptz,
 window_1d_start timestamptz, window_7d_start timestamptz,
 group_id bigint REFERENCES groups(id), user_id bigint NOT NULL
);
CREATE TABLE user_allowed_groups (
 user_id bigint, group_id bigint REFERENCES groups(id), created_at timestamptz NOT NULL DEFAULT NOW(),
 PRIMARY KEY (user_id, group_id)
);
CREATE TABLE user_subscriptions (user_id bigint, group_id bigint REFERENCES groups(id), deleted_at timestamptz);
CREATE TABLE settings (key text PRIMARY KEY, value text NOT NULL, updated_at timestamptz DEFAULT NOW());
CREATE TABLE scheduler_outbox (
 id bigserial PRIMARY KEY, event_type text, account_id bigint, group_id bigint,
 payload jsonb, dedup_key text
);
CREATE UNIQUE INDEX ON scheduler_outbox (dedup_key) WHERE dedup_key IS NOT NULL;
INSERT INTO accounts (id) VALUES (1);
`)
	require.NoError(t, err)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() {
		_, err := db.Exec(`DROP TABLE scheduler_outbox, settings, user_subscriptions, user_allowed_groups, api_keys, account_groups, accounts, groups`)
		require.NoError(t, err)
	})
	return client, db
}

func waitForSimpleModeGroupLock(t *testing.T, db *sql.DB, marker string) {
	t.Helper()
	require.Eventually(t, func() bool {
		var waiting bool
		err := db.QueryRow(`SELECT EXISTS (
 SELECT 1 FROM pg_stat_activity WHERE pid <> pg_backend_pid()
 AND datname = current_database() AND wait_event_type = 'Lock'
 AND position($1 in query) > 0
)`, marker).Scan(&waiting)
		require.NoError(t, err)
		return waiting
	}, 5*time.Second, 10*time.Millisecond, "expected a blocked production repository query")
}

func TestSimpleModeGroupDeletePostgres(t *testing.T) {
	client, db := simpleModeDeleteDB(t)
	groups := newGroupRepositoryWithSQL(client, db)
	accounts := newAccountRepositoryWithSQL(client, db, nil)
	keys := newAPIKeyRepositoryWithSQL(client, db)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var nextID int64
	newGroup := func(t *testing.T) int64 {
		t.Helper()
		nextID++
		_, err := db.ExecContext(ctx, "INSERT INTO groups (id) VALUES ($1)", nextID)
		require.NoError(t, err)
		return nextID
	}

	t.Run("account_bound_conflict_preserves_data", func(t *testing.T) {
		id := newGroup(t)
		require.NoError(t, accounts.AddToGroup(ctx, 1, id, 7))
		_, err := groups.DeleteCascadeIfEmpty(ctx, id)
		require.ErrorIs(t, err, service.ErrGroupNotEmpty)
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM account_groups WHERE group_id = $1 AND priority = 7", id).Scan(&count))
		require.Equal(t, 1, count)
		require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM groups WHERE id = $1 AND deleted_at IS NULL", id).Scan(&count))
		require.Equal(t, 1, count)
	})
	t.Run("key_bound_conflict_preserves_data", func(t *testing.T) {
		id := newGroup(t)
		_, err := db.ExecContext(ctx, "INSERT INTO api_keys (key,name,group_id,user_id) VALUES ('fixture-bound','fixture',$1,1)", id)
		require.NoError(t, err)
		_, err = groups.DeleteCascadeIfEmpty(ctx, id)
		require.ErrorIs(t, err, service.ErrGroupNotEmpty)
		var live bool
		require.NoError(t, db.QueryRowContext(ctx, "SELECT deleted_at IS NULL FROM groups WHERE id = $1", id).Scan(&live))
		require.True(t, live)
	})
	t.Run("empty_and_soft_deleted_bindings", func(t *testing.T) {
		id := newGroup(t)
		_, err := db.ExecContext(ctx, "INSERT INTO api_keys (key,name,group_id,user_id,deleted_at) VALUES ('fixture-deleted','fixture',$1,1,NOW())", id)
		require.NoError(t, err)
		_, err = groups.DeleteCascadeIfEmpty(ctx, id)
		require.NoError(t, err)
		var deleted bool
		require.NoError(t, db.QueryRowContext(ctx, "SELECT deleted_at IS NOT NULL FROM groups WHERE id = $1", id).Scan(&deleted))
		require.True(t, deleted)
	})

	const liveGroupLock = "account_group_live_group_lock"
	createKey := func(ctx context.Context, client *dbent.Client, id int64, groupID *int64) (*service.APIKey, error) {
		key := &service.APIKey{UserID: id, Key: fmt.Sprintf("fixture-key-%d", id), Name: "fixture", Status: service.StatusActive, GroupID: groupID}
		return key, newAPIKeyRepositoryWithSQL(client, client).Create(ctx, key)
	}
	_, err := db.ExecContext(ctx, "INSERT INTO groups (id) VALUES (1000)")
	require.NoError(t, err)
	oldGroupID := int64(1000)

	binders := []struct {
		name, marker string
		deletedError error
		bind         func(context.Context, *dbent.Client, int64) error
	}{
		{"account_add", liveGroupLock, service.ErrGroupNotFound, func(ctx context.Context, client *dbent.Client, id int64) error {
			return newAccountRepositoryWithSQL(client, client, nil).AddToGroup(ctx, 1, id, 3)
		}},
		{"account_replace", liveGroupLock, service.ErrGroupNotFound, func(ctx context.Context, client *dbent.Client, id int64) error {
			return newAccountRepositoryWithSQL(client, client, nil).BindGroups(ctx, 1, []int64{id})
		}},
		{"group_bind", liveGroupLock, service.ErrGroupNotFound, func(ctx context.Context, client *dbent.Client, id int64) error {
			return newGroupRepositoryWithSQL(client, client).BindAccountsToGroup(ctx, id, []int64{1})
		}},
		{"key_create", liveGroupLock, service.ErrGroupNotFound, func(ctx context.Context, client *dbent.Client, id int64) error {
			_, err := createKey(ctx, client, id, &id)
			return err
		}},
		{"key_update", "SELECT deleted_at IS NULL FROM groups", service.ErrAPIKeyNotFound, func(ctx context.Context, client *dbent.Client, id int64) error {
			key, err := createKey(ctx, client, id, nil)
			if err != nil {
				return err
			}
			key.GroupID = &id
			return newAPIKeyRepositoryWithSQL(client, client).Update(ctx, key, service.APIKeyUpdateFields{GroupID: true})
		}},
		{"key_replace", liveGroupLock, service.ErrGroupNotFound, func(ctx context.Context, client *dbent.Client, id int64) error {
			if _, err := createKey(ctx, client, id, &oldGroupID); err != nil {
				return err
			}
			_, err := newAPIKeyRepositoryWithSQL(client, client).UpdateGroupIDByUserAndGroup(ctx, id, oldGroupID, id)
			return err
		}},
		{"exclusive_grant_then_key_update", liveGroupLock, service.ErrGroupNotFound, func(ctx context.Context, client *dbent.Client, id int64) error {
			key, err := createKey(ctx, client, id, nil)
			if err != nil {
				return err
			}
			if err := newUserRepositoryWithSQL(client, client).AddGroupToAllowedGroups(ctx, key.UserID, id); err != nil {
				return err
			}
			key.GroupID = &id
			return newAPIKeyRepositoryWithSQL(client, client).Update(ctx, key, service.APIKeyUpdateFields{GroupID: true})
		}},
	}
	for _, binder := range binders {
		t.Run(binder.name+"_binding_commits_first", func(t *testing.T) {
			id := newGroup(t)
			tx, err := client.Tx(ctx)
			require.NoError(t, err)
			t.Cleanup(func() { _ = tx.Rollback() })
			require.NoError(t, binder.bind(dbent.NewTxContext(ctx, tx), tx.Client(), id))
			deleted := make(chan error, 1)
			go func() { _, err := groups.DeleteCascadeIfEmpty(ctx, id); deleted <- err }()
			waitForSimpleModeGroupLock(t, db, "SELECT platform, subscription_type FROM groups")
			require.NoError(t, tx.Commit())
			require.ErrorIs(t, <-deleted, service.ErrGroupNotEmpty)
		})
		t.Run(binder.name+"_deletion_commits_first", func(t *testing.T) {
			id := newGroup(t)
			tx, err := client.Tx(ctx)
			require.NoError(t, err)
			t.Cleanup(func() { _ = tx.Rollback() })
			_, err = newGroupRepositoryWithSQL(tx.Client(), tx.Client()).DeleteCascadeIfEmpty(ctx, id)
			require.NoError(t, err)
			bound := make(chan error, 1)
			go func() { bound <- binder.bind(ctx, client, id) }()
			waitForSimpleModeGroupLock(t, db, binder.marker)
			require.NoError(t, tx.Commit())
			require.ErrorIs(t, <-bound, binder.deletedError)
			var count int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT
 (SELECT COUNT(*) FROM account_groups WHERE group_id = $1) +
 (SELECT COUNT(*) FROM api_keys WHERE group_id = $1 AND deleted_at IS NULL) +
 (SELECT COUNT(*) FROM user_allowed_groups WHERE group_id = $1)`, id).Scan(&count))
			require.Zero(t, count)
		})
	}

	t.Run("standard_cascade_preserves_key_edit_compatibility", func(t *testing.T) {
		id := newGroup(t)
		key := &service.APIKey{UserID: 1, Key: "fixture-legacy", Name: "before", Status: service.StatusActive, GroupID: &id}
		require.NoError(t, keys.Create(ctx, key))
		_, err := groups.DeleteCascade(ctx, id)
		require.NoError(t, err)
		key.Name = "after"
		require.NoError(t, keys.Update(ctx, key, service.APIKeyUpdateFields{Name: true, GroupID: true}))
		var name string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT name FROM api_keys WHERE id = $1 AND group_id = $2", key.ID, id).Scan(&name))
		require.Equal(t, "after", name)
		other := &service.APIKey{UserID: 1, Key: "fixture-unbound", Name: "unbound", Status: service.StatusActive}
		require.NoError(t, keys.Create(ctx, other))
		other.GroupID = &id
		require.Error(t, keys.Update(ctx, other, service.APIKeyUpdateFields{GroupID: true}))
		var unbound bool
		require.NoError(t, db.QueryRowContext(ctx, "SELECT group_id IS NULL FROM api_keys WHERE id = $1", other.ID).Scan(&unbound))
		require.True(t, unbound)
	})
}
