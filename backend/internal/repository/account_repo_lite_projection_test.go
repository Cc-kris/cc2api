package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	_ "modernc.org/sqlite"
)

// newLiteProjectionRepo opens an isolated in-memory SQLite database whose client
// records every SQL statement it executes, so the test can inspect the columns
// the list query selects.
func newLiteProjectionRepo(t *testing.T) (*accountRepository, *dbent.Client, *[]string) {
	t.Helper()
	db, err := sql.Open("sqlite", fmt.Sprintf("file:lite_projection_%s?mode=memory&cache=shared", t.Name()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	var statements []string
	logf := func(args ...any) {
		for _, a := range args {
			if s, ok := a.(string); ok {
				statements = append(statements, s)
			}
		}
	}
	client := enttest.NewClient(t, enttest.WithOptions(
		dbent.Driver(entsql.OpenDB(dialect.SQLite, db)),
		dbent.Debug(),
		dbent.Log(logf),
	))
	t.Cleanup(func() { _ = client.Close() })
	return &accountRepository{client: client, sql: db, db: db}, client, &statements
}

// accountSelectColumns returns the projected column list of every SELECT that
// reads the accounts table rows (not COUNT), so assertions target the projection
// rather than WHERE clauses or unrelated group/proxy lookups.
func accountSelectColumns(statements []string) []string {
	const prefix = "query=SELECT "
	const from = " FROM `accounts`"
	var out []string
	for _, s := range statements {
		i := strings.Index(s, prefix)
		if i < 0 {
			continue
		}
		body := s[i+len(prefix):]
		j := strings.Index(body, from)
		if j < 0 || strings.HasPrefix(body, "COUNT(") {
			continue
		}
		out = append(out, body[:j])
	}
	return out
}

// Regression: the lite admin list must not read the credentials column from the
// database, while the full list keeps selecting it.
func TestAccountListLite_DoesNotSelectCredentials(t *testing.T) {
	repo, client, statements := newLiteProjectionRepo(t)
	ctx := context.Background()

	acc, err := client.Account.Create().
		SetName("synthetic-lite").
		SetPlatform("openai").
		SetType("oauth").
		SetCredentials(map[string]any{"access_token": "synthetic-secret"}).
		SetExtra(map[string]any{"privacy_mode": "training_off"}).
		Save(ctx)
	require.NoError(t, err)

	params := pagination.PaginationParams{Page: 1, PageSize: 10}

	*statements = nil
	liteRows, _, err := repo.ListWithFilters(service.ContextWithAccountListSkipGroups(ctx), params, "", "", "", "", 0, "")
	require.NoError(t, err)
	liteCols := accountSelectColumns(*statements)
	require.NotEmpty(t, liteCols, "expected an accounts row SELECT to be captured")
	for _, cols := range liteCols {
		require.NotContains(t, cols, "`accounts`.`credentials`", "lite list must not select credentials")
		require.NotContains(t, cols, "`accounts`.`deleted_at`", "lite list must not select deleted_at")
	}
	require.Len(t, liteRows, 1)
	require.Equal(t, acc.ID, liteRows[0].ID)
	require.Equal(t, "openai", liteRows[0].Platform)
	require.Equal(t, "training_off", liteRows[0].Extra["privacy_mode"])
	require.Nil(t, liteRows[0].Credentials, "lite rows carry no credentials")
	require.False(t, liteRows[0].OllamaCloudUsageEligible, "OAuth accounts are ineligible")
	require.False(t, liteRows[0].OllamaCloudSessionConfigured)

	*statements = nil
	fullRows, _, err := repo.ListWithFilters(ctx, params, "", "", "", "", 0, "")
	require.NoError(t, err)
	fullCols := accountSelectColumns(*statements)
	require.NotEmpty(t, fullCols)
	require.Contains(t, fullCols[0], "`accounts`.`credentials`", "full list keeps selecting credentials")
	require.Len(t, fullRows, 1)
	require.Equal(t, "synthetic-secret", fullRows[0].Credentials["access_token"])
}

func TestAccountListLite_ProjectsOllamaCloudMetadataWithoutCredentials(t *testing.T) {
	repo, client, statements := newLiteProjectionRepo(t)
	ctx := context.Background()
	eligible, err := client.Account.Create().
		SetName("synthetic-kimi-ollama").SetPlatform("kimi").SetType("apikey").
		SetCredentials(map[string]any{
			"base_url": "https://www.ollama.com/v1", "api_key": "synthetic-secret",
			"session_cookie": "session=synthetic",
		}).Save(ctx)
	require.NoError(t, err)
	lookalike, err := client.Account.Create().
		SetName("synthetic-lookalike").SetPlatform("openai").SetType("apikey").
		SetCredentials(map[string]any{
			"base_url": "https://ollama.com.attacker.example/v1", "session_cookie": " ",
		}).Save(ctx)
	require.NoError(t, err)

	*statements = nil
	rows, _, err := repo.ListWithFilters(service.ContextWithAccountListSkipGroups(ctx), pagination.PaginationParams{Page: 1, PageSize: 10}, "", "", "", "", 0, "")
	require.NoError(t, err)
	require.Len(t, rows, 2)
	byID := make(map[int64]service.Account, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
		require.Nil(t, row.Credentials, "lite rows must not contain credential maps")
	}
	require.True(t, byID[eligible.ID].OllamaCloudUsageEligible)
	require.True(t, byID[eligible.ID].OllamaCloudSessionConfigured)
	require.False(t, byID[lookalike.ID].OllamaCloudUsageEligible)
	require.False(t, byID[lookalike.ID].OllamaCloudSessionConfigured)
	for _, cols := range accountSelectColumns(*statements) {
		require.NotContains(t, cols, "`accounts`.`credentials`", "lite account row SELECT must not fetch credentials")
	}
}

func TestAccountListLite_OllamaMetadataMatchesFullCredentials(t *testing.T) {
	repo, client, _ := newLiteProjectionRepo(t)
	ctx := context.Background()
	for _, platform := range []string{"ollama", "openai", "anthropic", "kimi", "zhipu", "deepseek", "grok"} {
		for _, cookie := range []any{"session=synthetic", "\t\n　", 123, false, nil} {
			_, err := client.Account.Create().SetName(fmt.Sprintf("%s-%v", platform, cookie)).
				SetPlatform(platform).SetType("apikey").SetCredentials(map[string]any{
				"base_url": "https://ollama.com:443/v1", "session_cookie": cookie,
			}).Save(ctx)
			require.NoError(t, err)
		}
	}
	rows, _, err := repo.ListWithFilters(service.ContextWithAccountListSkipGroups(ctx), pagination.PaginationParams{Page: 1, PageSize: 100}, "", "", "", "", 0, "")
	require.NoError(t, err)
	require.Len(t, rows, 35)
	for _, row := range rows {
		require.Equal(t, row.Platform != "grok", row.OllamaCloudUsageEligible, row.Name)
		require.Equal(t, strings.HasSuffix(row.Name, "session=synthetic"), row.OllamaCloudSessionConfigured, row.Name)
		require.Nil(t, row.Credentials)
	}
	// Repositories built with only an Ent client retain the same list contract.
	repo.sql = nil
	clientRows, _, err := repo.ListWithFilters(service.ContextWithAccountListSkipGroups(ctx), pagination.PaginationParams{Page: 1, PageSize: 100}, "", "", "", "", 0, "")
	require.NoError(t, err)
	require.Equal(t, rows, clientRows)

	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	pending, err := tx.Account.Create().SetName("transaction-only").SetPlatform("kimi").SetType("apikey").
		SetCredentials(map[string]any{"base_url": "https://ollama.com", "session_cookie": "session=synthetic"}).Save(ctx)
	require.NoError(t, err)
	metadata, err := repo.loadOllamaCloudListMetadata(dbent.NewTxContext(ctx, tx), []int64{pending.ID})
	require.NoError(t, err)
	require.Equal(t, ollamaCloudListMetadata{eligible: true, sessionConfigured: true}, metadata[pending.ID])
}

// The compact projection preserves list filtering, stable sorting, and pagination.
func TestAccountListLite_FiltersSortAndPaginationMatchFullList(t *testing.T) {
	repo, client, _ := newLiteProjectionRepo(t)
	ctx := context.Background()
	group := createLoaderGroup(t, client, "synthetic-filter-group")
	create := func(name, platform, accountType, status string, priority int, extra map[string]any) *dbent.Account {
		t.Helper()
		row, err := client.Account.Create().SetName(name).SetPlatform(platform).
			SetType(accountType).SetStatus(status).SetPriority(priority).
			SetCredentials(map[string]any{"access_token": "synthetic-only"}).SetExtra(extra).Save(ctx)
		require.NoError(t, err)
		return row
	}
	alpha := create("Alpha fixture", "openai", "oauth", "error", 20, map[string]any{"privacy_mode": "training_off"})
	beta := create("Beta fixture", "openai", "oauth", "error", 10, map[string]any{"privacy_mode": "training_off"})
	gamma := create("Gamma fixture", "anthropic", "apikey", "disabled", 10, map[string]any{})
	delta := create("Delta fixture", "openai", "apikey", "error", 30, map[string]any{})
	bindLoaderGroup(t, client, alpha.ID, group.ID, 1)
	bindLoaderGroup(t, client, beta.ID, group.ID, 2)

	for _, tc := range []struct {
		name, platform, accountType, status, search, privacyMode string
		groupID                                                  int64
		params                                                   pagination.PaginationParams
		wantIDs                                                  []int64
		total                                                    int64
	}{
		{name: "platform", platform: "openai", wantIDs: []int64{alpha.ID, beta.ID, delta.ID}, total: 3},
		{name: "type", accountType: "apikey", wantIDs: []int64{delta.ID, gamma.ID}, total: 2},
		{name: "status", status: "disabled", wantIDs: []int64{gamma.ID}, total: 1},
		{name: "search case insensitive", search: "bETA", wantIDs: []int64{beta.ID}, total: 1},
		{name: "group", groupID: group.ID, wantIDs: []int64{alpha.ID, beta.ID}, total: 2},
		{name: "ungrouped", groupID: service.AccountListGroupUngrouped, wantIDs: []int64{delta.ID, gamma.ID}, total: 2},
		{name: "privacy", privacyMode: "training_off", wantIDs: []int64{alpha.ID, beta.ID}, total: 2},
		{name: "privacy unset", privacyMode: service.AccountPrivacyModeUnsetFilter, wantIDs: []int64{delta.ID, gamma.ID}, total: 2},
		{name: "combined", platform: "openai", accountType: "oauth", status: "error", search: "fixture", groupID: group.ID, privacyMode: "training_off", wantIDs: []int64{alpha.ID, beta.ID}, total: 2},
		{name: "id descending", params: pagination.PaginationParams{Page: 1, PageSize: 10, SortBy: "id", SortOrder: "desc"}, wantIDs: []int64{delta.ID, gamma.ID, beta.ID, alpha.ID}, total: 4},
		{name: "priority ascending stable id", params: pagination.PaginationParams{Page: 1, PageSize: 10, SortBy: "priority", SortOrder: "asc"}, wantIDs: []int64{beta.ID, gamma.ID, alpha.ID, delta.ID}, total: 4},
		{name: "priority descending stable id", params: pagination.PaginationParams{Page: 1, PageSize: 10, SortBy: "priority", SortOrder: "desc"}, wantIDs: []int64{delta.ID, alpha.ID, gamma.ID, beta.ID}, total: 4},
		{name: "filtered sorted page", platform: "openai", params: pagination.PaginationParams{Page: 2, PageSize: 1, SortBy: "priority", SortOrder: "asc"}, wantIDs: []int64{alpha.ID}, total: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := tc.params
			if params.PageSize == 0 {
				params = pagination.PaginationParams{Page: 1, PageSize: 10}
			}
			for _, lite := range []bool{false, true} {
				queryCtx := ctx
				if lite {
					queryCtx = service.ContextWithAccountListSkipGroups(ctx)
				}
				rows, page, err := repo.ListWithFilters(queryCtx, params, tc.platform, tc.accountType, tc.status, tc.search, tc.groupID, tc.privacyMode)
				require.NoError(t, err, "lite=%v", lite)
				ids := make([]int64, len(rows))
				for i := range rows {
					ids[i] = rows[i].ID
				}
				require.Equal(t, tc.wantIDs, ids, "lite=%v", lite)
				require.EqualValues(t, tc.total, page.Total, "lite=%v", lite)
			}
		})
	}
}

// The lite projection keeps membership IDs and omits the group graph.
func TestAccountListLite_KeepsGroupIDsWithoutGraph(t *testing.T) {
	repo, client, _ := newLiteProjectionRepo(t)
	ctx := context.Background()

	acc := createLoaderAccount(t, client, "synthetic-lite-groups")
	g := createLoaderGroup(t, client, "synthetic-lite-group")
	bindLoaderGroup(t, client, acc.ID, g.ID, 1)

	params := pagination.PaginationParams{Page: 1, PageSize: 10}
	liteRows, _, err := repo.ListWithFilters(service.ContextWithAccountListSkipGroups(ctx), params, "", "", "", "", 0, "")
	require.NoError(t, err)
	require.Len(t, liteRows, 1)
	require.Equal(t, []int64{g.ID}, liteRows[0].GroupIDs)
	require.Empty(t, liteRows[0].Groups)
	require.Empty(t, liteRows[0].AccountGroups)

	fullRows, _, err := repo.ListWithFilters(ctx, params, "", "", "", "", 0, "")
	require.NoError(t, err)
	require.Len(t, fullRows, 1)
	require.Equal(t, []int64{g.ID}, fullRows[0].GroupIDs)
	require.Len(t, fullRows[0].Groups, 1)
	require.Equal(t, g.ID, fullRows[0].Groups[0].ID)
}
