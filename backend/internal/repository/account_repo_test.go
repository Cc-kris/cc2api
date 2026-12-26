package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	_ "modernc.org/sqlite"
)

const parameterLimitTestDriverName = "sub2api_param_limit_test"

var (
	registerParameterLimitTestDriverOnce sync.Once
	parameterLimitRecorderMu             sync.Mutex
	parameterLimitRecorder               *parameterLimitStats
)

type parameterLimitStats struct {
	mu           sync.Mutex
	maxParams    int
	queryBatches []int
}

func (s *parameterLimitStats) record(paramCount int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queryBatches = append(s.queryBatches, paramCount)
	if paramCount > s.maxParams {
		s.maxParams = paramCount
	}
}

func TestAccountsToService_LargeActiveAccountSetDoesNotExceedPostgresParameterLimit(t *testing.T) {
	repo, stats := newParameterLimitAccountRepo(t)

	accounts := make([]*dbent.Account, 0, 65536)
	for i := range 65536 {
		proxyID := int64(i + 1)
		accounts = append(accounts, &dbent.Account{
			ID:          int64(i + 1),
			Name:        "large-active",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeOAuth,
			ProxyID:     &proxyID,
			Credentials: map[string]any{},
			Extra:       map[string]any{},
			Status:      service.StatusActive,
			Schedulable: true,
		})
	}

	got, err := repo.accountsToService(context.Background(), accounts)
	require.NoError(t, err)
	require.Len(t, got, len(accounts))
	require.LessOrEqual(t, stats.maxParams, postgresParameterBatchSize)
	// loadProxies (2 batches: 50000 + 15536) + loadAccountGroups (2 batches: 50000 + 15536)
	require.Equal(t, []int{50000, 15536, 50000, 15536}, stats.queryBatches)
}

func TestAccountRepo_BatchLoadersDeduplicateAndChunkOver50000IDs(t *testing.T) {
	repo, stats := newParameterLimitAccountRepo(t)

	ids := make([]int64, 0, 65540)
	ids = append(ids, 0, -1, 1, 1) // non-positive and duplicate entries must be ignored
	for i := range 65536 {
		ids = append(ids, int64(i+1))
	}

	_, err := repo.loadProxies(context.Background(), ids)
	require.NoError(t, err)
	_, err = repo.loadGroups(context.Background(), ids)
	require.NoError(t, err)
	_, err = repo.loadAccountGroupIDsBulk(context.Background(), ids)
	require.NoError(t, err)
	_, err = repo.GetByIDs(context.Background(), ids)
	require.NoError(t, err)

	require.LessOrEqual(t, stats.maxParams, postgresParameterBatchSize)
	require.Equal(t, []int{50000, 15536, 50000, 15536, 50000, 15536, 50000, 15536}, stats.queryBatches)
}

func TestAccountRepo_LoadAccountGroups_PreservesPriorityOrderAndDeduplicatesSQLite(t *testing.T) {
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
	t.Cleanup(func() { _ = client.Close() })
	repo := newAccountRepositoryWithSQL(client, db, nil)
	ctx := context.Background()

	g1 := client.Group.Create().SetName("grp-priority-1").SetPlatform(service.PlatformOpenAI).SaveX(ctx)
	g2 := client.Group.Create().SetName("grp-priority-2").SetPlatform(service.PlatformOpenAI).SaveX(ctx)
	g3 := client.Group.Create().SetName("grp-priority-3").SetPlatform(service.PlatformOpenAI).SaveX(ctx)
	acc := client.Account.Create().
		SetName("acc-order").
		SetPlatform(service.PlatformOpenAI).
		SetType(service.AccountTypeAPIKey).
		SetStatus(service.StatusActive).
		SetCredentials(map[string]any{"api_key": "sk-1"}).
		SaveX(ctx)

	// Insert higher priority and higher GroupID first so ordering depends on (Priority ASC, GroupID ASC).
	client.AccountGroup.Create().SetAccountID(acc.ID).SetGroupID(g3.ID).SetPriority(20).SaveX(ctx)
	client.AccountGroup.Create().SetAccountID(acc.ID).SetGroupID(g2.ID).SetPriority(20).SaveX(ctx)
	client.AccountGroup.Create().SetAccountID(acc.ID).SetGroupID(g1.ID).SetPriority(5).SaveX(ctx)

	groupsByAccount, groupIDsByAccount, accountGroupsByAccount, err := repo.loadAccountGroups(ctx, []int64{-1, 0, acc.ID, acc.ID})
	require.NoError(t, err)
	require.Equal(t, []int64{g1.ID, g2.ID, g3.ID}, groupIDsByAccount[acc.ID])
	require.Len(t, groupsByAccount[acc.ID], 3)
	require.Equal(t, g1.Name, groupsByAccount[acc.ID][0].Name)
	require.Equal(t, g2.Name, groupsByAccount[acc.ID][1].Name)
	require.Equal(t, g3.Name, groupsByAccount[acc.ID][2].Name)
	require.Len(t, accountGroupsByAccount[acc.ID], 3)
	require.Equal(t, 5, accountGroupsByAccount[acc.ID][0].Priority)
	require.Equal(t, 20, accountGroupsByAccount[acc.ID][1].Priority)
	require.Equal(t, g2.ID, accountGroupsByAccount[acc.ID][1].GroupID)
	require.Equal(t, g3.ID, accountGroupsByAccount[acc.ID][2].GroupID)
	require.NotNil(t, accountGroupsByAccount[acc.ID][0].Group)
	require.Equal(t, g1.ID, accountGroupsByAccount[acc.ID][0].Group.ID)
}

func newParameterLimitAccountRepo(t *testing.T) (*accountRepository, *parameterLimitStats) {
	t.Helper()

	registerParameterLimitTestDriverOnce.Do(func() {
		sql.Register(parameterLimitTestDriverName, parameterLimitDriver{})
	})

	stats := &parameterLimitStats{}
	parameterLimitRecorderMu.Lock()
	parameterLimitRecorder = stats
	parameterLimitRecorderMu.Unlock()
	t.Cleanup(func() {
		parameterLimitRecorderMu.Lock()
		parameterLimitRecorder = nil
		parameterLimitRecorderMu.Unlock()
	})

	db, err := sql.Open(parameterLimitTestDriverName, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	drv := entsql.OpenDB(dialect.Postgres, db)
	client := dbent.NewClient(dbent.Driver(drv))
	t.Cleanup(func() { _ = client.Close() })

	return newAccountRepositoryWithSQL(client, nil, nil), stats
}

type parameterLimitDriver struct{}

func (parameterLimitDriver) Open(string) (driver.Conn, error) {
	return parameterLimitConn{}, nil
}

type parameterLimitConn struct{}

func (parameterLimitConn) Prepare(query string) (driver.Stmt, error) {
	return parameterLimitStmt{query: query}, nil
}

func (parameterLimitConn) Close() error {
	return nil
}

func (parameterLimitConn) Begin() (driver.Tx, error) {
	return parameterLimitTx{}, nil
}

func (parameterLimitConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return queryWithParameterLimit(query, args)
}

type parameterLimitStmt struct {
	query string
}

func (s parameterLimitStmt) Close() error {
	return nil
}

func (s parameterLimitStmt) NumInput() int {
	return -1
}

func (s parameterLimitStmt) Exec(args []driver.Value) (driver.Result, error) {
	return driver.RowsAffected(0), parameterLimitError(len(args))
}

func (s parameterLimitStmt) Query(args []driver.Value) (driver.Rows, error) {
	namedArgs := make([]driver.NamedValue, len(args))
	for i, arg := range args {
		namedArgs[i] = driver.NamedValue{Ordinal: i + 1, Value: arg}
	}
	return queryWithParameterLimit(s.query, namedArgs)
}

type parameterLimitTx struct{}

func (parameterLimitTx) Commit() error {
	return nil
}

func (parameterLimitTx) Rollback() error {
	return nil
}

func queryWithParameterLimit(query string, args []driver.NamedValue) (driver.Rows, error) {
	parameterLimitRecorderMu.Lock()
	rec := parameterLimitRecorder
	parameterLimitRecorderMu.Unlock()
	if rec != nil {
		rec.record(len(args))
	}
	if err := parameterLimitError(len(args)); err != nil {
		return nil, err
	}
	return parameterLimitRows{columns: columnsForParameterLimitQuery(query)}, nil
}

func parameterLimitError(paramCount int) error {
	if paramCount <= 65535 {
		return nil
	}
	return fmt.Errorf("pq: got %d parameters but PostgreSQL only supports 65535 parameters", paramCount)
}

func columnsForParameterLimitQuery(query string) []string {
	if query == "" {
		return nil
	}
	if strings.Contains(query, `"accounts"`) {
		return []string{"id", "name"}
	}
	if strings.Contains(query, `"proxies"`) {
		return []string{"id", "name", "protocol", "host", "port", "username", "password", "status", "created_at", "updated_at"}
	}
	if strings.Contains(query, `"groups"`) {
		return []string{"id", "name"}
	}
	return []string{"account_id", "group_id", "priority", "created_at"}
}

type parameterLimitRows struct {
	columns []string
}

func (r parameterLimitRows) Columns() []string {
	return r.columns
}

func (parameterLimitRows) Close() error {
	return nil
}

func (parameterLimitRows) Next([]driver.Value) error {
	return io.EOF
}
