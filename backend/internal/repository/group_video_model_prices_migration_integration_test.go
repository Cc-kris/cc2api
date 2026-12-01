//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestMigration264KeepsSeedaceVideoPrices(t *testing.T) {
	ctx := context.Background()
	tx := testTx(t)
	exec := func(statement string) {
		t.Helper()
		_, err := tx.ExecContext(ctx, statement)
		require.NoError(t, err)
	}
	apply := func(filename string) {
		t.Helper()
		content, err := migrations.FS.ReadFile(filename)
		require.NoError(t, err)
		exec(string(content))
	}
	// A transaction-local schema allows replay from exactly the pre-261
	// table shape without mutating the fully migrated integration fixture.
	exec(`CREATE SCHEMA video_pricing_migration_test;
	      SET LOCAL search_path = video_pricing_migration_test;
	      CREATE TABLE groups (id bigint PRIMARY KEY, platform text NOT NULL,
	          video_price_480p numeric, video_price_720p numeric, video_price_1080p numeric, deleted_at timestamptz);`)
	apply("261_group_video_model_prices.sql")
	exec(`INSERT INTO groups (id, platform, video_price_480p, video_price_720p, video_price_1080p, video_model_prices, deleted_at)
	      SELECT id, platform, 0, 0.03, 0.07,
	        '{"grok-imagine-video-1.5":{"720p":0.15}}'::jsonb, deleted_at
	      FROM (VALUES (1,'grok',NULL::timestamptz),(2,'seedace',NULL),(3,'openai',now()),(4,'composite',NULL)) AS g(id,platform,deleted_at)`)
	for range 2 {
		apply("261_group_video_model_prices.sql")
		apply("264_clear_non_grok_video_generation_config.sql")
		var preserved, cleared, backups int
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM groups WHERE platform IN ('grok','seedace','composite') AND video_price_480p=0 AND video_price_720p=0.03 AND video_price_1080p=0.07 AND video_model_prices='{"grok-imagine-video-1.5":{"720p":0.15}}'::jsonb`).Scan(&preserved))
		require.Equal(t, 3, preserved)
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM groups WHERE platform='openai' AND video_price_480p IS NULL AND video_price_720p IS NULL AND video_price_1080p IS NULL AND video_model_prices IS NULL`).Scan(&cleared))
		require.Equal(t, 1, cleared)
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM groups_video_price_backup_264`).Scan(&backups))
		require.Equal(t, 1, backups)
		var groupID int64
		var platform, modelPrice string
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT group_id, platform, video_model_prices->'grok-imagine-video-1.5'->>'720p' FROM groups_video_price_backup_264`).Scan(&groupID, &platform, &modelPrice))
		require.Equal(t, int64(3), groupID)
		require.Equal(t, "openai", platform)
		require.Equal(t, "0.15", modelPrice)
	}
}
