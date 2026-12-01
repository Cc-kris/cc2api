//go:build integration

package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

// Exercise a conservative 264 restore on a disposable database transaction. A
// group edited or deleted after cutover is a reconciliation item, not a target
// for automatic restoration. This is not an operator migration.
func TestMigration264RollbackRehearsalPreservesPostCutoverEdits(t *testing.T) {
	ctx := t.Context()
	tx := testTx(t)
	exec := func(query string, args ...any) int64 {
		t.Helper()
		result, err := tx.ExecContext(ctx, query, args...)
		require.NoError(t, err)
		count, err := result.RowsAffected()
		require.NoError(t, err)
		return count
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		require.NoError(t, tx.QueryRowContext(ctx, query, args...).Scan(&n))
		return n
	}

	// The harness applied all migrations against an empty database. Recreate
	// the migration's snapshot in this transaction from explicit fixture rows.
	exec(`DROP TABLE groups_video_price_backup_264`)
	exec(`INSERT INTO groups (name, platform, video_price_480p, video_price_720p, video_price_1080p, video_model_prices)
		VALUES ('restore-untouched', 'openai', 0, .03, .07, '{"fixture":{"720p":0.2}}'),
		       ('restore-edited', 'openai', .01, .02, .03, NULL),
		       ('restore-intentional-clear', 'openai', NULL, NULL, .04, NULL),
		       ('restore-changed-platform', 'openai', .01, NULL, NULL, NULL),
		       ('restore-deleted', 'openai', NULL, NULL, .05, NULL),
		       ('restore-seedace', 'seedace', 0, .03, .07, NULL)`)
	forward, err := migrations.FS.ReadFile("264_clear_non_grok_video_generation_config.sql")
	require.NoError(t, err)
	exec(string(forward))
	require.Equal(t, 5, count(`SELECT count(*) FROM groups_video_price_backup_264 b
		JOIN groups g ON g.id=b.group_id WHERE g.name LIKE 'restore-%'`))

	exec(`UPDATE groups SET video_price_720p=.50, updated_at=now()+interval '1 second' WHERE name='restore-edited'`)
	// A later all-NULL edit is also an operator change, not an untouched row.
	exec(`UPDATE groups SET updated_at=now()+interval '1 second' WHERE name='restore-intentional-clear'`)
	exec(`UPDATE groups SET platform='grok' WHERE name='restore-changed-platform'`)
	exec(`UPDATE groups SET deleted_at=clock_timestamp() WHERE name='restore-deleted'`)

	const restore = `UPDATE groups g
		SET video_price_480p=b.video_price_480p, video_price_720p=b.video_price_720p,
		    video_price_1080p=b.video_price_1080p, video_model_prices=b.video_model_prices
		FROM groups_video_price_backup_264 b
		WHERE g.id=b.group_id AND g.platform=b.platform AND g.deleted_at IS NULL
		  AND g.updated_at<=b.backed_up_at
		  AND g.video_price_480p IS NULL AND g.video_price_720p IS NULL
		  AND g.video_price_1080p IS NULL AND g.video_model_prices IS NULL`
	require.EqualValues(t, 1, exec(restore))
	require.Zero(t, exec(restore), "repeating restore must not change already-restored rows")
	require.Equal(t, 1, count(`SELECT count(*) FROM groups WHERE name='restore-untouched'
		AND video_price_480p=0 AND video_price_720p=.03 AND video_price_1080p=.07
		AND video_model_prices='{"fixture":{"720p":0.2}}'::jsonb`))
	require.Equal(t, 1, count(`SELECT count(*) FROM groups WHERE name='restore-edited'
		AND video_price_480p IS NULL AND video_price_720p=.50 AND video_price_1080p IS NULL`))
	require.Equal(t, 3, count(`SELECT count(*) FROM groups
		WHERE (name='restore-intentional-clear' OR (name='restore-changed-platform' AND platform='grok')
		       OR (name='restore-deleted' AND deleted_at IS NOT NULL))
		  AND video_price_480p IS NULL AND video_price_720p IS NULL
		  AND video_price_1080p IS NULL AND video_model_prices IS NULL`))
	require.Equal(t, 1, count(`SELECT count(*) FROM groups WHERE name='restore-seedace'
		AND video_price_480p=0 AND video_price_720p=.03 AND video_price_1080p=.07`))
}
