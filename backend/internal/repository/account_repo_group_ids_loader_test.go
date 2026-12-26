package repository

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/stretchr/testify/require"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	_ "modernc.org/sqlite"
)

// newGroupIDsLoaderRepo opens an isolated in-memory SQLite database for one test.
func newGroupIDsLoaderRepo(t *testing.T) (*accountRepository, *dbent.Client) {
	t.Helper()
	db, err := sql.Open("sqlite", fmt.Sprintf("file:group_ids_%s?mode=memory&cache=shared", t.Name()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(entsql.OpenDB(dialect.SQLite, db))))
	t.Cleanup(func() { _ = client.Close() })
	return &accountRepository{client: client, sql: db, db: db}, client
}

func createLoaderAccount(t *testing.T, client *dbent.Client, name string) *dbent.Account {
	t.Helper()
	acc, err := client.Account.Create().
		SetName(name).
		SetPlatform("anthropic").
		SetType("oauth").
		SetCredentials(map[string]any{}).
		SetExtra(map[string]any{}).
		Save(context.Background())
	require.NoError(t, err)
	return acc
}

func createLoaderGroup(t *testing.T, client *dbent.Client, name string) *dbent.Group {
	t.Helper()
	g, err := client.Group.Create().SetName(name).Save(context.Background())
	require.NoError(t, err)
	return g
}

func bindLoaderGroup(t *testing.T, client *dbent.Client, accountID, groupID int64, priority int) {
	t.Helper()
	_, err := client.AccountGroup.Create().SetAccountID(accountID).SetGroupID(groupID).SetPriority(priority).Save(context.Background())
	require.NoError(t, err)
}

// Regression: the bulk loader returns ids for every requested account, ordered by the
// binding priority, and omits accounts with no bindings.
func TestLoadAccountGroupIDsBulk_OrdersByPriorityAndSkipsUnbound(t *testing.T) {
	repo, client := newGroupIDsLoaderRepo(t)
	ctx := context.Background()

	bound := createLoaderAccount(t, client, "synthetic-bound")
	unbound := createLoaderAccount(t, client, "synthetic-unbound")
	g1 := createLoaderGroup(t, client, "synthetic-g1")
	g2 := createLoaderGroup(t, client, "synthetic-g2")
	g3 := createLoaderGroup(t, client, "synthetic-g3")
	// Insert out of priority order to prove the loader sorts by priority.
	bindLoaderGroup(t, client, bound.ID, g3.ID, 3)
	bindLoaderGroup(t, client, bound.ID, g1.ID, 1)
	bindLoaderGroup(t, client, bound.ID, g2.ID, 2)

	got, err := repo.loadAccountGroupIDsBulk(ctx, []int64{bound.ID, unbound.ID})
	require.NoError(t, err)
	require.Equal(t, map[int64][]int64{bound.ID: {g1.ID, g2.ID, g3.ID}}, got)
}

func TestLoadAccountGroupIDsBulk_EmptyInputReturnsEmptyMap(t *testing.T) {
	repo, _ := newGroupIDsLoaderRepo(t)
	got, err := repo.loadAccountGroupIDsBulk(context.Background(), nil)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Empty(t, got)
}

// Regression: when the caller runs inside a transaction, the loader must read through that
// transaction. Before the fix it used the root client, which cannot see the uncommitted binding
// and runs on a separate connection.
func TestLoadAccountGroupIDsBulk_ReadsThroughTransactionInContext(t *testing.T) {
	repo, client := newGroupIDsLoaderRepo(t)
	ctx := context.Background()

	acc := createLoaderAccount(t, client, "synthetic-tx")
	g := createLoaderGroup(t, client, "synthetic-tx-group")

	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	_, err = tx.AccountGroup.Create().SetAccountID(acc.ID).SetGroupID(g.ID).SetPriority(1).Save(ctx)
	require.NoError(t, err)

	// A regression that reads through the root client waits for the single in-memory connection
	// held by the open transaction. The test runs the reads on their own goroutine and fails on a
	// timer, so that regression fails fast rather than hanging the package.
	txCtx := dbent.NewTxContext(ctx, tx)
	done := make(chan struct{})
	var bulk map[int64][]int64
	var ids []int64
	var readErr error
	go func() {
		defer close(done)
		bulk, readErr = repo.loadAccountGroupIDsBulk(txCtx, []int64{acc.ID})
		if readErr != nil {
			return
		}
		ids, readErr = repo.loadAccountGroupIDs(txCtx, acc.ID)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("group id loader blocked on a second connection; reads must go through the transaction in context")
	}
	require.NoError(t, readErr)
	require.Equal(t, map[int64][]int64{acc.ID: {g.ID}}, bulk)
	require.Equal(t, []int64{g.ID}, ids)
}
