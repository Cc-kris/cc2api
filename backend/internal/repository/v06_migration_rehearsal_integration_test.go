//go:build integration

package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io/fs"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestV06MigrationRehearsal(t *testing.T) {
	ctx := context.Background()
	// Always use the disposable testcontainer DSN, never an operator-supplied DSN.
	name := fmt.Sprintf("v06_rehearsal_%d", atomic.AddUint64(&databaseSeq, 1))
	_, err := integrationDB.ExecContext(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := integrationDB.ExecContext(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		require.NoError(t, err)
	})
	dsn, err := url.Parse(integrationDSN)
	require.NoError(t, err)
	dsn.Path = "/" + name
	db, err := sql.Open("postgres", dsn.String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	// The advisory lock is session-scoped. This sequential rehearsal uses a
	// single connection and does not claim to test competing migration runners.
	db.SetMaxOpenConns(1)

	// 670ec8be0 adds SQL files 260 through 268 and 279 but does not edit the
	// v0.3.17 SQL tree or migration runner. Use that exact prefix for old startup.
	legacy := fstest.MapFS{}
	files, err := fs.Glob(migrations.FS, "*.sql")
	require.NoError(t, err)
	for _, file := range files {
		if file < "260_" {
			body, err := migrations.FS.ReadFile(file)
			require.NoError(t, err)
			legacy[file] = &fstest.MapFile{Data: body}
		}
	}
	exec := func(query string, args ...any) int64 {
		t.Helper()
		result, err := db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
		n, err := result.RowsAffected()
		require.NoError(t, err)
		return n
	}
	count := func(query string, args ...any) int64 {
		t.Helper()
		var n int64
		require.NoError(t, db.QueryRowContext(ctx, query, args...).Scan(&n))
		return n
	}
	price := func(name string) sql.NullString {
		t.Helper()
		var p sql.NullString
		require.NoError(t, db.QueryRowContext(ctx, `SELECT search_price_per_1k::text FROM groups WHERE name=$1`, name).Scan(&p))
		return p
	}
	ledger := func() map[string]string {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT filename,checksum FROM schema_migrations`)
		require.NoError(t, err)
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var filename, checksum string
			require.NoError(t, rows.Scan(&filename, &checksum))
			out[filename] = checksum
		}
		require.NoError(t, rows.Err())
		return out
	}

	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	baselineLedger := ledger()
	require.Len(t, baselineLedger, 259, "v0.3.17 applied SQL entries")
	exec(`INSERT INTO settings(key,value) VALUES ('x_search_price_per_request','0.012')
		ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`)
	exec(`INSERT INTO groups(name,platform,deleted_at,video_price_480p,video_price_720p,video_price_1080p) VALUES
		('reh-grok-1','grok',NULL,NULL,NULL,NULL),('reh-grok-2','grok',NULL,NULL,NULL,NULL),
		('reh-grok-deleted','grok',now(),NULL,NULL,NULL),('reh-openai','openai',NULL,0,.03,.07),
		('reh-anthropic','anthropic',now(),NULL,NULL,.09),('reh-seedace','seedace',NULL,0,.03,.07),
		('reh-composite','composite',NULL,0,.03,.07)`)
	var userID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash) VALUES ('reh-fixture@example.invalid','fixture') RETURNING id`).Scan(&userID))
	exec(`INSERT INTO user_platform_quotas(user_id,platform,daily_limit_usd,weekly_limit_usd,daily_usage_usd,deleted_at) VALUES
		($1,'anthropic',NULL,NULL,3,NULL),($1,'gemini',NULL,NULL,4,NULL),($1,'openai',0,NULL,5,NULL),
		($1,'antigravity',NULL,7,6,NULL),($1,'gemini',NULL,NULL,8,now())`, userID)
	oldVideoInsert := func(task string) int64 {
		return exec(`INSERT INTO grok_video_task_bindings(api_key_id,user_id,group_id,task_id,account_id)
			VALUES (1,$1,NULL,$2,9) ON CONFLICT (api_key_id,user_id,task_id) DO NOTHING`, userID, task)
	}
	require.EqualValues(t, 1, oldVideoInsert("old-before"))

	require.NoError(t, ApplyMigrations(ctx, db))
	upgradedLedger := ledger()
	for file, checksum := range baselineLedger {
		require.Equal(t, checksum, upgradedLedger[file], file)
	}
	expectedRows := len(baselineLedger)
	for _, file := range files {
		if file < "260_" {
			continue
		}
		body, err := migrations.FS.ReadFile(file)
		require.NoError(t, err)
		content := strings.TrimSpace(string(body))
		if content == "" {
			require.NotContains(t, upgradedLedger, file)
			continue
		}
		expectedRows++
		raw := sha256.Sum256(body)
		recorded := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
		require.Equal(t, recorded, upgradedLedger[file], file)
		t.Logf("%s raw=%x ledger=%s", file, raw, recorded)
	}
	require.Len(t, upgradedLedger, expectedRows)
	t.Logf("migration ledger: %d -> %d", len(baselineLedger), len(upgradedLedger))

	require.Equal(t, sql.NullString{String: "12.00000000", Valid: true}, price("reh-grok-1"))
	require.Equal(t, price("reh-grok-1"), price("reh-grok-2"))
	require.False(t, price("reh-grok-deleted").Valid)
	require.False(t, price("reh-openai").Valid)
	require.EqualValues(t, 2, count(`SELECT count(*) FROM groups WHERE name LIKE 'reh-%' AND search_price_per_1k IS NOT NULL`))
	var legacySetting string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='x_search_price_per_request'`).Scan(&legacySetting))
	require.Equal(t, "0.012", legacySetting)
	require.EqualValues(t, 2, count(`SELECT count(*) FROM groups_video_price_backup_264 b JOIN groups g ON b.group_id=g.id
		WHERE g.name IN ('reh-openai','reh-anthropic') AND g.video_price_480p IS NULL
		AND g.video_price_720p IS NULL AND g.video_price_1080p IS NULL AND g.video_model_prices IS NULL
		AND ((g.name='reh-openai' AND b.video_price_480p=0 AND b.video_price_720p=.03 AND b.video_price_1080p=.07)
		OR (g.name='reh-anthropic' AND b.video_price_1080p=.09))`))
	require.EqualValues(t, 2, count(`SELECT count(*) FROM groups WHERE name IN ('reh-seedace','reh-composite')
		AND video_price_480p=0 AND video_price_720p=.03 AND video_price_1080p=.07`))
	require.EqualValues(t, 2, count(`SELECT count(*) FROM user_platform_quotas_backup_266 WHERE user_id=$1 AND daily_usage_usd IN (3,4)`, userID))
	require.EqualValues(t, 2, count(`SELECT count(*) FROM user_platform_quotas WHERE user_id=$1 AND deleted_at IS NULL
		AND ((platform='openai' AND daily_limit_usd=0 AND daily_usage_usd=5) OR (platform='antigravity' AND weekly_limit_usd=7 AND daily_usage_usd=6))`, userID))
	require.EqualValues(t, 1, count(`SELECT count(*) FROM user_platform_quotas WHERE user_id=$1 AND deleted_at IS NOT NULL AND daily_usage_usd=8`, userID))
	require.EqualValues(t, 0, count(`SELECT count(*) FROM user_platform_quotas WHERE user_id=$1
		AND (daily_reset_at IS NOT NULL OR weekly_reset_at IS NOT NULL OR monthly_reset_at IS NOT NULL)`, userID))
	require.EqualValues(t, 1, count(`SELECT count(*) FROM user_platform_quota_journal_cursor WHERE singleton AND last_ms=0 AND last_seq=0`))

	video := &usageLogRepository{sql: db}
	snapshot := service.GrokVideoBillingSnapshot{Model: "grok-imagine-video", Resolution: "480p", Duration: 6}
	require.EqualValues(t, 1, oldVideoInsert("old-during"))
	for _, task := range []string{"old-before", "old-during"} {
		require.NoError(t, video.CreateGrokVideoTaskWithBilling(ctx, 1, userID, nil, task, 9, snapshot))
		b, err := video.GetGrokVideoTaskBinding(ctx, 1, userID, nil, task)
		require.NoError(t, err)
		require.Nil(t, b.Billing)
		require.True(t, b.FirstCompletedAt.IsZero())
		_, err = video.ObserveGrokVideoTaskCompletion(ctx, 1, userID, nil, task, 9, time.Now())
		require.ErrorIs(t, err, service.ErrUsageLogNotFound)
	}
	require.NoError(t, video.CreateGrokVideoTaskWithBilling(ctx, 1, userID, nil, "new-format", 9, snapshot))
	first := time.Date(2026, 11, 19, 8, 0, 0, 0, time.UTC)
	_, err = video.ObserveGrokVideoTaskCompletion(ctx, 1, userID, nil, "new-format", 9, first)
	require.NoError(t, err)
	// Old owner-only insert/read still work on the additive schema. This is
	// SQL compatibility, not approval to replay an old video create request.
	require.EqualValues(t, 0, oldVideoInsert("new-format"))
	owner, err := video.GetGrokVideoTaskAccountID(ctx, 1, userID, nil, "new-format")
	require.NoError(t, err)
	require.EqualValues(t, 9, owner)

	// Simulate rollback startup, keeping the new schema. Old quota resets do
	// not write journal fences; only use direct writes after draining producers.
	require.NoError(t, applyMigrationsFS(ctx, db, legacy))
	require.Equal(t, upgradedLedger, ledger())
	require.EqualValues(t, 1, oldVideoInsert("old-rollback"))
	exec(`UPDATE user_platform_quota_journal_cursor SET last_ms=42,last_seq=1 WHERE singleton`)
	exec(`UPDATE user_platform_quotas SET daily_reset_at=$2 WHERE user_id=$1 AND platform='openai'`, userID, first)
	require.EqualValues(t, 1, exec(`UPDATE user_platform_quotas SET daily_usage_usd=daily_usage_usd+2 WHERE user_id=$1 AND platform='openai' AND deleted_at IS NULL`, userID))
	require.EqualValues(t, 1, count(`SELECT count(*) FROM user_platform_quotas WHERE user_id=$1 AND platform='openai'
		AND daily_usage_usd=7 AND daily_reset_at=$2 AND weekly_reset_at IS NULL AND monthly_reset_at IS NULL`, userID, first))

	// A legacy writer can recreate an unlimited row. A forward rerun must not
	// silently rewrite the archive or clobber a post-cutover operator change.
	exec(`INSERT INTO user_platform_quotas(user_id,platform,daily_usage_usd) VALUES ($1,'anthropic',10)`, userID)
	exec(`UPDATE groups SET video_price_720p=.50 WHERE name='reh-openai'`)
	exec(`UPDATE settings SET value='0.020' WHERE key='x_search_price_per_request'`)
	require.NoError(t, ApplyMigrations(ctx, db))
	require.Equal(t, upgradedLedger, ledger())
	require.Equal(t, sql.NullString{String: "12.00000000", Valid: true}, price("reh-grok-1"))
	require.EqualValues(t, 1, count(`SELECT count(*) FROM groups WHERE name='reh-openai' AND video_price_720p=.50`))
	require.EqualValues(t, 1, count(`SELECT count(*) FROM user_platform_quotas WHERE user_id=$1 AND platform='anthropic' AND deleted_at IS NULL AND daily_usage_usd=10`, userID))
	require.EqualValues(t, 2, count(`SELECT count(*) FROM user_platform_quotas_backup_266 WHERE user_id=$1`, userID))
	require.EqualValues(t, 1, count(`SELECT count(*) FROM user_platform_quota_journal_cursor WHERE singleton AND last_ms=42 AND last_seq=1`))
	b, err := video.GetGrokVideoTaskBinding(ctx, 1, userID, nil, "new-format")
	require.NoError(t, err)
	require.Equal(t, &snapshot, b.Billing)
	require.True(t, first.Equal(b.FirstCompletedAt))
	require.EqualValues(t, 3, count(`SELECT count(*) FROM grok_video_task_bindings WHERE user_id=$1 AND billing_snapshot IS NULL AND first_completed_at IS NULL`, userID))
	t.Log("fixture reconciliation: 263 backfilled 2; 264 archived/cleared 2, preserved Seedace and Composite; 266 archived/pruned 2, retained two configured rows and one soft-deleted row; 267/268 retained three legacy NULL tasks and one new snapshot/timestamp; 279 retained cursor and reset fence across downgrade and re-upgrade")
}
