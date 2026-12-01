//go:build integration

package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGrokRepositoryAC78ModelCooldownNeverShortens(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	repo := newAccountRepositoryWithSQL(client, tx, nil)
	account := mustCreateGrokCatalogAccount(t, client, "ac78-model-cooldown")
	const model, sibling = "grok-4.5", "grok-4.6"
	now := time.Now().UTC().Truncate(time.Second)
	later := now.Add(8 * time.Hour)
	shorter := now.Add(2 * time.Hour)
	historical := later.In(time.FixedZone("fixture-offset", 5*3600)).Format(time.RFC3339)
	_, err := client.Account.UpdateOneID(account.ID).SetExtra(map[string]any{
		"unrelated": true,
		"model_rate_limits": map[string]any{
			model:   map[string]any{"rate_limit_reset_at": historical},
			sibling: map[string]any{"rate_limit_reset_at": "malformed"},
		},
	}).Save(ctx)
	require.NoError(t, err)

	require.NoError(t, repo.SetModelRateLimit(ctx, account.ID, model, shorter))
	require.Zero(t, grokCatalogOutboxCount(t, tx, account.ID))
	require.NoError(t, repo.SetModelRateLimit(ctx, account.ID, sibling, shorter))
	require.Equal(t, 1, grokCatalogOutboxCount(t, tx, account.ID))
	persisted, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	limits := persisted.Extra["model_rate_limits"].(map[string]any)
	require.Equal(t, historical, limits[model].(map[string]any)["rate_limit_reset_at"])
	require.Equal(t, shorter.Format(time.RFC3339), limits[sibling].(map[string]any)["rate_limit_reset_at"])
	require.Equal(t, true, persisted.Extra["unrelated"])

	latest := later.Add(time.Hour)
	require.NoError(t, repo.SetModelRateLimit(ctx, account.ID, model, latest))
	require.NoError(t, repo.SetModelRateLimit(ctx, account.ID, model, latest))
	require.NoError(t, repo.SetModelRateLimit(ctx, account.ID, model, shorter))
	// Pending account-changed events coalesce even across distinct models.
	require.Equal(t, 1, grokCatalogOutboxCount(t, tx, account.ID))
	persisted, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	limits = persisted.Extra["model_rate_limits"].(map[string]any)
	require.Equal(t, latest.Format(time.RFC3339), limits[model].(map[string]any)["rate_limit_reset_at"])
	require.Equal(t, shorter.Format(time.RFC3339), limits[sibling].(map[string]any)["rate_limit_reset_at"])
	require.ErrorIs(t, repo.SetModelRateLimit(ctx, -1, model, latest), service.ErrAccountNotFound)
}

func TestGrokRepositoryAC78ModelClearFencesOlderObservations(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	repo := newAccountRepositoryWithSQL(tx.Client(), tx, nil)
	account := mustCreateGrokCatalogAccount(t, tx.Client(), "ac78-clear-generation")
	const model = "grok-4.5"
	reset := time.Now().UTC().Add(time.Hour)
	require.NoError(t, repo.SetGrokModelRateLimitIfGeneration(ctx, account.ID, model, reset, 0))
	stored, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Contains(t, stored.Extra, "model_rate_limits")

	require.NoError(t, repo.ClearModelRateLimits(ctx, account.ID))
	require.NoError(t, repo.SetGrokModelRateLimitIfGeneration(ctx, account.ID, model, reset, 0))
	stored, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.NotContains(t, stored.Extra, "model_rate_limits")
	require.Equal(t, "1", buildSchedulerMetadataAccount(*stored).Extra[service.GrokModelQuotaClearGenerationExtraKey])

	require.NoError(t, repo.SetGrokModelRateLimitIfGeneration(ctx, account.ID, model, reset, 1))
	stored, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Contains(t, stored.Extra, "model_rate_limits")
}

func TestGrokRepositoryAC78ModelCooldownPropagatesToWarmSchedulerCache(t *testing.T) {
	ctx := t.Context()
	client, db := isolatedSuiteDB(t)
	account := mustCreateGrokCatalogAccount(t, client, "ac78-model-cooldown-projection")
	repo := newAccountRepositoryWithSQL(client, db, nil)
	rdb := testRedis(t)
	publisherCache, readerCache := NewSchedulerCache(rdb), NewSchedulerCache(rdb)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.Scheduling.OutboxPollIntervalSeconds = 1
	publisher := service.NewSchedulerSnapshotService(publisherCache, NewSchedulerOutboxRepository(db), repo, nil, cfg)
	publisher.Start()
	t.Cleanup(publisher.Stop)

	const model, sibling = "grok-4.5", "grok-4.6"
	bucket := service.SchedulerBucket{Platform: service.PlatformGrok, Mode: service.SchedulerModeSingle}
	waitForSnapshot := func(generation string, modelSchedulable bool) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			accounts, hit, err := readerCache.GetSnapshot(ctx, bucket)
			require.NoError(c, err)
			require.True(c, hit)
			require.Len(c, accounts, 1)
			current := accounts[0]
			require.Equal(c, account.ID, current.ID)
			if generation == "" {
				require.NotContains(c, current.Extra, service.GrokModelQuotaClearGenerationExtraKey)
			} else {
				require.Equal(c, generation, current.Extra[service.GrokModelQuotaClearGenerationExtraKey])
			}
			require.Equal(c, modelSchedulable, current.IsSchedulableForModelWithContext(ctx, model))
			require.True(c, current.IsSchedulableForModelWithContext(ctx, sibling))
		}, 8*time.Second, 20*time.Millisecond)
	}
	waitForSnapshot("", true)

	deadline := time.Now().UTC().Add(time.Hour)
	blockedAt := time.Now()
	require.NoError(t, repo.SetGrokModelRateLimitIfGeneration(ctx, account.ID, model, deadline, 0))
	waitForSnapshot("", false)
	t.Logf("model cooldown observed by warm cache after %s", time.Since(blockedAt))

	clearedAt := time.Now()
	require.NoError(t, repo.ClearModelRateLimits(ctx, account.ID))
	// The writer with the pre-clear generation may still be in flight.
	require.NoError(t, repo.SetGrokModelRateLimitIfGeneration(ctx, account.ID, model, deadline, 0))
	waitForSnapshot("1", true)
	t.Logf("model cooldown clear observed by warm cache after %s", time.Since(clearedAt))
}

func TestGrokRepositoryAC78ConcurrentModelCooldownKeepsLongest(t *testing.T) {
	ctx := context.Background()
	client := integrationEntClient
	repo := newAccountRepositoryWithSQL(client, integrationDB, nil)
	account := mustCreateGrokCatalogAccount(t, client, fmt.Sprintf("ac78-model-race-%d", time.Now().UnixNano()))
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(ctx, `DELETE FROM scheduler_outbox WHERE account_id = $1`, account.ID)
		_ = client.Account.DeleteOneID(account.ID).Exec(ctx)
	})

	const model = "grok-4.5"
	now := time.Now().UTC().Truncate(time.Second)
	deadlines := []time.Time{now.Add(5 * time.Hour), now.Add(2 * time.Hour), now.Add(8 * time.Hour), now.Add(3 * time.Hour)}
	start := make(chan struct{})
	results := make(chan error, len(deadlines))
	for _, deadline := range deadlines {
		go func() {
			<-start
			results <- repo.SetModelRateLimit(ctx, account.ID, model, deadline)
		}()
	}
	close(start)
	for range deadlines {
		require.NoError(t, <-results)
	}

	stored, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	limits := stored.Extra["model_rate_limits"].(map[string]any)
	require.Equal(t, deadlines[2].Format(time.RFC3339), limits[model].(map[string]any)["rate_limit_reset_at"])
	require.Equal(t, 1, grokCatalogOutboxCount(t, integrationDB, account.ID))
}
