//go:build unit

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func newOpenCodeGoSQLMockEntClient(t *testing.T) (*dbent.Client, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	return client, mock
}

type openCodeGoRecordingExec struct {
	execQueries []string
	execArgs    [][]any
}

func (e *openCodeGoRecordingExec) ExecContext(_ context.Context, query string, args ...any) (sql.Result, error) {
	e.execQueries = append(e.execQueries, query)
	e.execArgs = append(e.execArgs, args)
	return sqlmock.NewResult(0, 1), nil
}

func (e *openCodeGoRecordingExec) QueryContext(_ context.Context, _ string, _ ...any) (*sql.Rows, error) {
	return nil, nil
}

func openCodeGoUsageRepositoryAccount() *service.Account {
	previousAttempt := time.Date(2026, time.August, 15, 8, 0, 0, 0, time.UTC)
	return &service.Account{
		ID:          17,
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "key", "base_url": "https://opencode.ai/zen/go/v1"},
		Extra: map[string]any{
			service.OpenCodeGoUsageAutoRefreshExtraKey: true,
			service.OpenCodeGoUsageSnapshotExtraKey: &service.OpenCodeGoUsageSnapshot{
				Status:        service.OpenCodeGoUsageStatusOK,
				LastAttemptAt: previousAttempt,
				NextRefreshAt: previousAttempt.Add(time.Hour),
			},
		},
	}
}

func TestUpdateOpenCodeGoUsageSnapshotWritesSnapshotOnly(t *testing.T) {
	client, mock := newOpenCodeGoSQLMockEntClient(t)
	account := openCodeGoUsageRepositoryAccount()
	previousSnapshotJSON, err := json.Marshal(account.Extra[service.OpenCodeGoUsageSnapshotExtraKey])
	require.NoError(t, err)

	attemptedAt := time.Date(2026, time.August, 15, 9, 0, 0, 0, time.UTC)
	snapshot := &service.OpenCodeGoUsageSnapshot{
		Status:        service.OpenCodeGoUsageStatusOK,
		LastAttemptAt: attemptedAt,
		NextRefreshAt: attemptedAt.Add(time.Hour),
	}
	expectedPayload, err := json.Marshal(map[string]any{
		service.OpenCodeGoUsageSnapshotExtraKey: snapshot,
	})
	require.NoError(t, err)
	require.NotContains(t, string(expectedPayload), service.OpenCodeGoUsageAutoRefreshExtraKey)

	credentials, err := json.Marshal(normalizeJSONMap(account.Credentials))
	require.NoError(t, err)
	mock.ExpectBegin()
	mock.ExpectQuery(`(?s)`+regexp.QuoteMeta("SELECT")+`.*`+regexp.QuoteMeta("FOR NO KEY UPDATE")).
		WithArgs("key", account.ID, account.Platform, account.Type, string(credentials), nil).
		WillReturnRows(sqlmock.NewRows([]string{"id", "anchor_matches", "auto_refresh", "snapshot"}).
			AddRow(account.ID, true, `true`, string(previousSnapshotJSON)))
	mock.ExpectExec(`(?s)`+regexp.QuoteMeta("UPDATE accounts")).
		WithArgs(string(expectedPayload), "key", sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	repo := newAccountRepositoryWithSQL(client, nil, nil)

	err = repo.UpdateOpenCodeGoUsageSnapshot(context.Background(), account, snapshot)

	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMergeOpenCodeGoManagedExtraForUpdateMatrix(t *testing.T) {
	proxy1 := int64(10)
	proxy2 := int64(20)
	savedSnap := map[string]any{"status": "ok"}
	currentRow := func(platform, mode, baseURL, apiKey string, proxyID *int64) *dbent.Account {
		creds := map[string]any{"api_key": apiKey}
		if baseURL != "" {
			creds["base_url"] = baseURL
		}
		if mode != "" {
			creds["account_mode"] = mode
		}
		return &dbent.Account{
			Platform:    platform,
			Type:        service.AccountTypeAPIKey,
			Credentials: creds,
			ProxyID:     proxyID,
			Extra: map[string]any{
				service.OpenCodeGoUsageAutoRefreshExtraKey: true,
				service.OpenCodeGoUsageSnapshotExtraKey:    savedSnap,
				"grok_media_eligible":                      true,
			},
		}
	}

	t.Run("identity and proxy unchanged backfills both over forged input", func(t *testing.T) {
		cur := currentRow(service.PlatformOpenAI, "", "https://opencode.ai/zen/go/v1", "k1", &proxy1)
		acc := &service.Account{
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "k1", "base_url": "https://opencode.ai:443/zen/go/"},
			ProxyID:     &proxy1,
		}
		got := mergeOpenCodeGoManagedExtraForUpdate(acc, cur, map[string]any{
			service.OpenCodeGoUsageAutoRefreshExtraKey: false,
			service.OpenCodeGoUsageSnapshotExtraKey:    map[string]any{"status": "forged"},
			"custom":                                   "ok",
		})
		require.Equal(t, true, got[service.OpenCodeGoUsageAutoRefreshExtraKey])
		require.Equal(t, savedSnap, got[service.OpenCodeGoUsageSnapshotExtraKey])
		require.Equal(t, "ok", got["custom"])
	})

	t.Run("only proxy changed keeps auto_refresh and clears snapshot", func(t *testing.T) {
		cur := currentRow(service.PlatformOpenCodeGo, service.AccountModeGo, "", "k1", &proxy1)
		acc := &service.Account{
			Platform:    service.PlatformOpenCodeGo,
			Type:        service.AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "k1", "account_mode": service.AccountModeGo},
			ProxyID:     &proxy2,
		}
		got := mergeOpenCodeGoManagedExtraForUpdate(acc, cur, map[string]any{"custom": "ok"})
		require.Equal(t, true, got[service.OpenCodeGoUsageAutoRefreshExtraKey])
		require.NotContains(t, got, service.OpenCodeGoUsageSnapshotExtraKey)
	})

	t.Run("api_key changed clears both managed keys", func(t *testing.T) {
		cur := currentRow(service.PlatformOpenCodeGo, service.AccountModeGo, "", "k1", &proxy1)
		acc := &service.Account{
			Platform:    service.PlatformOpenCodeGo,
			Type:        service.AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "k2", "account_mode": service.AccountModeGo},
			ProxyID:     &proxy1,
		}
		got := mergeOpenCodeGoManagedExtraForUpdate(acc, cur, map[string]any{
			service.OpenCodeGoUsageAutoRefreshExtraKey: true,
			service.OpenCodeGoUsageSnapshotExtraKey:    savedSnap,
		})
		require.NotContains(t, got, service.OpenCodeGoUsageAutoRefreshExtraKey)
		require.NotContains(t, got, service.OpenCodeGoUsageSnapshotExtraKey)
	})

	t.Run("opencode_go mode switched to zen clears both managed keys", func(t *testing.T) {
		cur := currentRow(service.PlatformOpenCodeGo, service.AccountModeGo, "", "k1", &proxy1)
		acc := &service.Account{
			Platform:    service.PlatformOpenCodeGo,
			Type:        service.AccountTypeAPIKey,
			Credentials: map[string]any{"api_key": "k1", "account_mode": service.AccountModeZen},
			ProxyID:     &proxy1,
		}
		got := mergeOpenCodeGoManagedExtraForUpdate(acc, cur, map[string]any{})
		require.NotContains(t, got, service.OpenCodeGoUsageAutoRefreshExtraKey)
		require.NotContains(t, got, service.OpenCodeGoUsageSnapshotExtraKey)
	})
}

func TestUpdateCredentialsOpenCodeGoSQLMatrix(t *testing.T) {
	client, mock := newOpenCodeGoSQLMockEntClient(t)
	mock.ExpectExec(`(?s)UPDATE accounts.*AND credentials IS DISTINCT FROM \$1::jsonb.*platform = 'opencode_go'.*IS NOT TRUE.*- 'opencode_go_usage_auto_refresh'.*- 'opencode_go_usage_snapshot'`).
		WithArgs(`{"api_key":"new-key","base_url":"https://opencode.ai/zen/go/v1"}`, int64(17)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	repo := newAccountRepositoryWithSQL(client, nil, nil)

	err := repo.UpdateCredentials(context.Background(), 17, map[string]any{
		"api_key": "new-key", "base_url": "https://opencode.ai/zen/go/v1",
	})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestBulkUpdateOpenCodeGoMatrixSQL(t *testing.T) {
	t.Run("api_key change clears auto_refresh and snapshot", func(t *testing.T) {
		exec := &openCodeGoRecordingExec{}
		repo := newAccountRepositoryWithSQL(nil, exec, nil)
		_, err := repo.BulkUpdate(context.Background(), []int64{17}, service.AccountBulkUpdate{
			Credentials: map[string]any{"api_key": "new-key"},
		})
		require.NoError(t, err)
		require.NotEmpty(t, exec.execQueries)
		q := strings.Join(strings.Fields(exec.execQueries[0]), " ")
		require.Contains(t, q, "platform = 'opencode_go'")
		require.Contains(t, q, "platform IN ("+opencodeGoUsageMountPlatformsSQL+")")
		require.Contains(t, q, "- 'opencode_go_usage_auto_refresh' - 'opencode_go_usage_snapshot'")
	})

	t.Run("null base_url uses NULL-safe IS NOT TRUE", func(t *testing.T) {
		exec := &openCodeGoRecordingExec{}
		repo := newAccountRepositoryWithSQL(nil, exec, nil)
		_, err := repo.BulkUpdate(context.Background(), []int64{17}, service.AccountBulkUpdate{
			Credentials: map[string]any{"base_url": nil},
		})
		require.NoError(t, err)
		q := strings.Join(strings.Fields(exec.execQueries[0]), " ")
		require.Contains(t, q, "IS NOT TRUE")
	})

	t.Run("proxy change clears snapshot only and preserves auto_refresh", func(t *testing.T) {
		exec := &openCodeGoRecordingExec{}
		repo := newAccountRepositoryWithSQL(nil, exec, nil)
		proxyID := int64(9)
		_, err := repo.BulkUpdate(context.Background(), []int64{17}, service.AccountBulkUpdate{
			ProxyID: &proxyID,
		})
		require.NoError(t, err)
		q := strings.Join(strings.Fields(exec.execQueries[0]), " ")
		require.Contains(t, q, "- 'opencode_go_usage_snapshot'")
		require.NotContains(t, q, "- 'opencode_go_usage_auto_refresh'")
	})

	t.Run("forged managed keys are stripped from bulk extra", func(t *testing.T) {
		query, args, hasUpdates, err := buildAccountBulkUpdateSQL([]int64{17}, service.AccountBulkUpdate{
			Extra: map[string]any{
				service.OpenCodeGoUsageAutoRefreshExtraKey: true,
				service.OpenCodeGoUsageSnapshotExtraKey:    map[string]any{"status": "forged"},
			},
		})
		require.NoError(t, err)
		require.False(t, hasUpdates)
		require.Empty(t, query)
		require.Empty(t, args)
	})
}

func TestOpenCodeGoBaseURLRegexSQLAcceptsDefaultPort443(t *testing.T) {
	re := regexp.MustCompile(opencodeGoBaseURLRegexSQL)
	for _, u := range []string{
		"https://opencode.ai/zen/go/v1",
		"https://opencode.ai/zen/go/v1/",
		"https://opencode.ai:443/zen/go/v1",
		"https://opencode.ai:443/zen/go/v1/",
		"https://opencode.ai/zen/go",
		"https://opencode.ai/zen/go/",
		"https://opencode.ai:443/zen/go",
		"HTTPS://OPENCODE.AI:443/ZEN/GO/V1",
	} {
		require.True(t, re.MatchString(u), "SQL regex must accept %s", u)
	}
	for _, u := range []string{
		"https://opencode.ai:444/zen/go/v1",
		"https://opencode.ai/v1",
		"https://ollama.com/zen/go/v1",
		"https://opencode.ai/zen/go/v1?x=1",
		"https://opencode.ai/zen",
		"https://opencode.ai/zen/",
		"https://opencode.ai/zen/v1",
		"https://opencode.ai/zen/v1/",
		"http://opencode.ai/zen/go/v1",
		"https://www.opencode.ai/zen/go/v1",
		"https://opencode.ai/zen/gov1",
	} {
		require.False(t, re.MatchString(u), "SQL regex must reject %s", u)
	}
}

func TestOpenCodeGoUsagePlatformWhitelistMatchesServicePredicate(t *testing.T) {
	matches := regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(opencodeGoUsageMountPlatformsSQL, -1)
	sqlPlatforms := make(map[string]struct{}, len(matches))
	for _, match := range matches {
		sqlPlatforms[match[1]] = struct{}{}
	}
	require.Len(t, sqlPlatforms, 6)
	for _, platform := range []string{
		service.PlatformOpenAI, service.PlatformAnthropic,
		service.PlatformKimi, service.PlatformZhipu, service.PlatformDeepSeek, "minimax",
		service.PlatformGemini, service.PlatformGrok, service.PlatformAntigravity,
		service.PlatformComposite, "kiro",
	} {
		account := openCodeGoUsageRepositoryAccount()
		account.Platform = platform
		_, inSQL := sqlPlatforms[platform]
		require.Equal(t, inSQL, service.IsOpenCodeGoUsageAccount(account), platform)
	}
	_, opencodeInSQL := sqlPlatforms[service.PlatformOpenCodeGo]
	require.False(t, opencodeInSQL)
	require.Contains(t, opencodeGoUsageEligibleSQL, "COALESCE(btrim(credentials ->> 'account_mode') <> 'zen', true)")
}

func TestOpenCodeAccountModeOnlyTrimmedZenIsZen(t *testing.T) {
	tests := []struct {
		name        string
		accountMode func(map[string]any)
		wantMode    string
		wantGoPlan  bool
	}{
		{name: "missing", accountMode: func(map[string]any) {}, wantMode: service.AccountModeGo, wantGoPlan: true},
		{name: "nil", accountMode: func(c map[string]any) { c["account_mode"] = nil }, wantMode: service.AccountModeGo, wantGoPlan: true},
		{name: "empty", accountMode: func(c map[string]any) { c["account_mode"] = "" }, wantMode: service.AccountModeGo, wantGoPlan: true},
		{name: "go", accountMode: func(c map[string]any) { c["account_mode"] = service.AccountModeGo }, wantMode: service.AccountModeGo, wantGoPlan: true},
		{name: "zen", accountMode: func(c map[string]any) { c["account_mode"] = service.AccountModeZen }, wantMode: service.AccountModeZen, wantGoPlan: false},
		{name: "trimmed zen", accountMode: func(c map[string]any) { c["account_mode"] = " zen " }, wantMode: service.AccountModeZen, wantGoPlan: false},
		{name: "uppercase ZEN", accountMode: func(c map[string]any) { c["account_mode"] = "ZEN" }, wantMode: service.AccountModeGo, wantGoPlan: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			account := &service.Account{
				ID:          17,
				Platform:    service.PlatformOpenCodeGo,
				Type:        service.AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "key"},
			}
			tt.accountMode(account.Credentials)
			require.Equal(t, tt.wantMode, account.GetOpenCodeAccountMode())
			require.Equal(t, tt.wantGoPlan, account.IsOpenCodeGoPlan())
			require.Equal(t, !tt.wantGoPlan, account.IsOpenCodeZen())
			require.Equal(t, tt.wantGoPlan, service.IsOpenCodeGoUsageAccount(account))
		})
	}
}

func TestProxyUpdateInvalidatesBoundOpenCodeGoUsageSnapshotOnly(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(entsql.OpenDB(dialect.SQLite, db))))
	t.Cleanup(func() { _ = client.Close() })

	ctx := context.Background()
	proxyRepo := NewProxyRepository(client, db)
	p := &service.Proxy{Name: "p1", Protocol: "http", Host: "proxy-a.invalid", Port: 8080, Status: service.StatusActive}
	require.NoError(t, proxyRepo.Create(ctx, p))

	acc, err := client.Account.Create().
		SetName("oc-go").
		SetPlatform(service.PlatformOpenCodeGo).
		SetType(service.AccountTypeAPIKey).
		SetCredentials(map[string]any{"api_key": "k"}).
		SetExtra(map[string]any{
			service.OpenCodeGoUsageAutoRefreshExtraKey: true,
			service.OpenCodeGoUsageSnapshotExtraKey:    map[string]any{"status": "ok"},
			"keep_me":                                  "yes",
		}).
		SetProxyID(p.ID).
		SetConcurrency(1).
		SetPriority(1).
		SetStatus(service.StatusActive).
		SetSchedulable(true).
		Save(ctx)
	require.NoError(t, err)

	// Changing proxy host clears snapshot while preserving auto_refresh and other keys.
	p.Host = "proxy-b.invalid"
	require.NoError(t, proxyRepo.Update(ctx, p))

	reloaded, err := client.Account.Get(ctx, acc.ID)
	require.NoError(t, err)
	require.Equal(t, true, reloaded.Extra[service.OpenCodeGoUsageAutoRefreshExtraKey])
	require.NotContains(t, reloaded.Extra, service.OpenCodeGoUsageSnapshotExtraKey)
	require.Equal(t, "yes", reloaded.Extra["keep_me"])
}
