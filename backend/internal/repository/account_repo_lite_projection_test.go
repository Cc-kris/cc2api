package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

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
	require.NotNil(t, liteRows[0].OpenCodeGoUsageEligible)
	require.False(t, *liteRows[0].OpenCodeGoUsageEligible)

	*statements = nil
	fullRows, _, err := repo.ListWithFilters(ctx, params, "", "", "", "", 0, "")
	require.NoError(t, err)
	fullCols := accountSelectColumns(*statements)
	require.NotEmpty(t, fullCols)
	require.Contains(t, fullCols[0], "`accounts`.`credentials`", "full list keeps selecting credentials")
	require.Len(t, fullRows, 1)
	require.Equal(t, "synthetic-secret", fullRows[0].Credentials["access_token"])
	require.Nil(t, fullRows[0].OpenCodeGoUsageEligible, "full rows leave lite projection unset")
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

func TestAccountListLite_OpenCodeGoMetadataMatchesFullCredentials(t *testing.T) {
	repo, client, statements := newLiteProjectionRepo(t)
	ctx := context.Background()
	now := time.Date(2026, time.December, 29, 1, 30, 0, 0, time.UTC)
	usageExtra := map[string]any{
		service.OpenCodeGoUsageAutoRefreshExtraKey: true,
		service.OpenCodeGoUsageSnapshotExtraKey: map[string]any{
			"status":          service.OpenCodeGoUsageStatusOK,
			"last_attempt_at": now.Format(time.RFC3339),
			"next_refresh_at": now.Add(time.Hour).Format(time.RFC3339),
			"data": map[string]any{
				"rolling": map[string]any{"status": "ok", "percent": 18.5},
			},
		},
	}

	type testCase struct {
		name         string
		platform     string
		accountType  string
		credentials  map[string]any
		wantEligible bool
	}

	cases := []testCase{
		{
			name:         "opencode_go default empty mode",
			platform:     service.PlatformOpenCodeGo,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-go-default"},
			wantEligible: true,
		},
		{
			name:         "opencode_go explicit go mode",
			platform:     service.PlatformOpenCodeGo,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-go", "account_mode": service.AccountModeGo},
			wantEligible: true,
		},
		{
			name:         "opencode_go zen mode",
			platform:     service.PlatformOpenCodeGo,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-zen", "account_mode": service.AccountModeZen},
			wantEligible: false,
		},
		{
			name:         "opencode_go zen mode with whitespace",
			platform:     service.PlatformOpenCodeGo,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-zen-ws", "account_mode": " \tzen\n "},
			wantEligible: false,
		},
		{
			name:         "opencode_go oauth ineligible",
			platform:     service.PlatformOpenCodeGo,
			accountType:  service.AccountTypeOAuth,
			credentials:  map[string]any{"access_token": "synthetic-oauth", "account_mode": service.AccountModeGo},
			wantEligible: false,
		},
		{
			name:         "opencode_go non-string account_mode number",
			platform:     service.PlatformOpenCodeGo,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-num", "account_mode": 123},
			wantEligible: true,
		},
		{
			name:         "opencode_go non-string account_mode object",
			platform:     service.PlatformOpenCodeGo,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-obj", "account_mode": map[string]any{"mode": "zen"}},
			wantEligible: true,
		},
		{
			name:         "opencode_go non-string account_mode bool",
			platform:     service.PlatformOpenCodeGo,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-bool", "account_mode": false},
			wantEligible: true,
		},
		{
			name:         "opencode_go null account_mode",
			platform:     service.PlatformOpenCodeGo,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-null", "account_mode": nil},
			wantEligible: true,
		},
		{
			name:         "mount openai go v1",
			platform:     service.PlatformOpenAI,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-openai-go", "base_url": "https://opencode.ai/zen/go/v1"},
			wantEligible: true,
		},
		{
			name:         "mount anthropic go root",
			platform:     service.PlatformAnthropic,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-anthropic-go", "base_url": "https://opencode.ai/zen/go"},
			wantEligible: true,
		},
		{
			name:         "mount kimi go port 443",
			platform:     service.PlatformKimi,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-kimi-go", "base_url": "https://opencode.ai:443/zen/go/v1/"},
			wantEligible: true,
		},
		{
			name:         "mount zhipu go v1",
			platform:     service.PlatformZhipu,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-zhipu-go", "base_url": "https://opencode.ai/zen/go/v1"},
			wantEligible: true,
		},
		{
			name:         "mount deepseek go v1",
			platform:     service.PlatformDeepSeek,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-deepseek-go", "base_url": "https://opencode.ai/zen/go/v1"},
			wantEligible: true,
		},
		{
			name:         "mount minimax go v1",
			platform:     service.PlatformMiniMax,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-minimax-go", "base_url": "https://opencode.ai/zen/go/v1"},
			wantEligible: true,
		},
		{
			name:         "mount openai zen url rejected",
			platform:     service.PlatformOpenAI,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-openai-zen", "base_url": "https://opencode.ai/zen/v1"},
			wantEligible: false,
		},
		{
			name:         "mount openai direct url rejected",
			platform:     service.PlatformOpenAI,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-openai-direct", "base_url": "https://api.openai.com/v1"},
			wantEligible: false,
		},
		{
			name:         "mount openai lookalike host rejected",
			platform:     service.PlatformOpenAI,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-openai-evil", "base_url": "https://opencode.ai.attacker.example/zen/go/v1"},
			wantEligible: false,
		},
		{
			name:         "mount openai non-string base_url object rejected",
			platform:     service.PlatformOpenAI,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-openai-badurl", "base_url": map[string]any{"url": "https://opencode.ai/zen/go/v1"}},
			wantEligible: false,
		},
		{
			name:         "mount openai non-string base_url number rejected",
			platform:     service.PlatformOpenAI,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-openai-numurl", "base_url": 42},
			wantEligible: false,
		},
		{
			name:         "mount openai oauth ineligible",
			platform:     service.PlatformOpenAI,
			accountType:  service.AccountTypeOAuth,
			credentials:  map[string]any{"access_token": "synthetic-openai-oauth", "base_url": "https://opencode.ai/zen/go/v1"},
			wantEligible: false,
		},
		{
			name:         "non-whitelist grok rejected",
			platform:     service.PlatformGrok,
			accountType:  service.AccountTypeAPIKey,
			credentials:  map[string]any{"api_key": "synthetic-grok", "base_url": "https://opencode.ai/zen/go/v1"},
			wantEligible: false,
		},
	}

	wantByID := make(map[int64]testCase, len(cases))
	for _, tc := range cases {
		acc, err := client.Account.Create().
			SetName(tc.name).
			SetPlatform(tc.platform).
			SetType(tc.accountType).
			SetCredentials(tc.credentials).
			SetExtra(usageExtra).
			Save(ctx)
		require.NoError(t, err, tc.name)
		wantByID[acc.ID] = tc
	}

	params := pagination.PaginationParams{Page: 1, PageSize: 100}
	fullRows, _, err := repo.ListWithFilters(ctx, params, "", "", "", "", 0, "")
	require.NoError(t, err)
	require.Len(t, fullRows, len(cases))
	fullByID := make(map[int64]service.Account, len(fullRows))
	for _, row := range fullRows {
		fullByID[row.ID] = row
		require.Nil(t, row.OpenCodeGoUsageEligible, row.Name)
	}

	*statements = nil
	liteRows, _, err := repo.ListWithFilters(service.ContextWithAccountListSkipGroups(ctx), params, "", "", "", "", 0, "")
	require.NoError(t, err)
	require.Len(t, liteRows, len(cases))
	for _, cols := range accountSelectColumns(*statements) {
		require.NotContains(t, cols, "`accounts`.`credentials`", "lite list must not select credentials")
	}

	for i := range liteRows {
		liteRow := liteRows[i]
		fullRow := fullByID[liteRow.ID]
		tc := wantByID[liteRow.ID]

		require.Nil(t, liteRow.Credentials, "lite row must omit credentials: %s", tc.name)
		require.NotNil(t, liteRow.OpenCodeGoUsageEligible, "lite row must carry projected OpenCode Go eligibility: %s", tc.name)
		require.Equal(t, tc.wantEligible, *liteRow.OpenCodeGoUsageEligible, tc.name)

		fullState := service.OpenCodeGoUsageStateFromAccount(&fullRow)
		liteState := service.OpenCodeGoUsageStateFromAccount(&liteRow)
		require.Equal(t, tc.wantEligible, fullState.Eligible, "full eligibility mismatch: %s", tc.name)
		require.Equal(t, fullState, liteState, "lite and full OpenCodeGoUsageState must match 100%%: %s", tc.name)
	}

	// Repositories built with only an Ent client retain the same contract and never select api_key/credentials.
	repo.sql = nil
	*statements = nil
	clientRows, _, err := repo.ListWithFilters(service.ContextWithAccountListSkipGroups(ctx), params, "", "", "", "", 0, "")
	require.NoError(t, err)
	require.Equal(t, liteRows, clientRows)
	for _, cols := range accountSelectColumns(*statements) {
		require.NotContains(t, cols, "`accounts`.`credentials`", "lite list via ent client must not select credentials")
	}
	for _, stmt := range *statements {
		require.NotContains(t, stmt, "api_key", "lite list SQL must never project api_key")
		require.NotContains(t, stmt, "access_token", "lite list SQL must never project access_token")
	}

	// Transaction-only rows are also resolved accurately.
	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	pendingZen, err := tx.Account.Create().SetName("tx-opencode-zen").SetPlatform(service.PlatformOpenCodeGo).SetType(service.AccountTypeAPIKey).
		SetCredentials(map[string]any{"api_key": "synthetic-tx-zen", "account_mode": service.AccountModeZen}).Save(ctx)
	require.NoError(t, err)
	pendingMount, err := tx.Account.Create().SetName("tx-minimax-go").SetPlatform(service.PlatformMiniMax).SetType(service.AccountTypeAPIKey).
		SetCredentials(map[string]any{"api_key": "synthetic-tx-mm", "base_url": "https://opencode.ai/zen/go/v1"}).Save(ctx)
	require.NoError(t, err)
	txMeta, err := repo.loadOllamaCloudListMetadata(dbent.NewTxContext(ctx, tx), []int64{pendingZen.ID, pendingMount.ID})
	require.NoError(t, err)
	require.Equal(t, ollamaCloudListMetadata{openCodeGoEligible: false}, txMeta[pendingZen.ID])
	require.Equal(t, ollamaCloudListMetadata{openCodeGoEligible: true}, txMeta[pendingMount.ID])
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
