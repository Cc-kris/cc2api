package service

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

type grokMappingSettingsRepo struct {
	settingUpdateRepoStub
	writeErr error
}

func (r *grokMappingSettingsRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	result := make(map[string]string, len(keys))
	for _, key := range keys {
		result[key] = r.values[key]
	}
	return result, nil
}

func (r *grokMappingSettingsRepo) SetMultiple(ctx context.Context, updates map[string]string) error {
	if r.writeErr != nil {
		return r.writeErr
	}
	return r.settingUpdateRepoStub.SetMultiple(ctx, updates)
}

type grokMappingMigrationRepo struct {
	grokMappingSettingsRepo
	concurrentValue string
	migrationErr    error
	writes          int
}

func (r *grokMappingMigrationRepo) CompareAndSwapValue(_ context.Context, key, oldValue, newValue string) (bool, error) {
	r.writes++
	if r.migrationErr != nil {
		return false, r.migrationErr
	}
	if r.concurrentValue != "" {
		r.values[key] = r.concurrentValue
	}
	if r.values[key] != oldValue {
		return false, nil
	}
	r.values[key] = newValue
	return true, nil
}

func TestLoadGrokModelMappingSettingsMigratesLegacyDefault(t *testing.T) {
	prior := xai.RuntimeModelMappingOptions()
	t.Cleanup(func() { xai.SetRuntimeModelMappingOptions(prior) })
	for _, tc := range []struct {
		name, stored, concurrent, wantStored, wantRuntime string
		failure                                           error
		writes                                            int
	}{
		{name: "legacy", stored: "grok-4.5", wantStored: "grok-4.6", wantRuntime: "grok-4.6", writes: 1},
		{name: "padded legacy", stored: " grok-4.5 ", wantStored: "grok-4.6", wantRuntime: "grok-4.6", writes: 1},
		{name: "custom", stored: "grok-4.7", wantStored: "grok-4.7", wantRuntime: "grok-4.7"},
		{name: "explicit alias", stored: "grok-4.5-latest", wantStored: "grok-4.5-latest", wantRuntime: "grok-4.5"},
		{name: "blank", wantRuntime: "grok-4.6"},
		{name: "concurrent save", stored: "grok-4.5", concurrent: "grok-4.7", wantStored: "grok-4.7", wantRuntime: "grok-4.7", writes: 1},
		{name: "write error", stored: "grok-4.5", wantStored: "grok-4.5", wantRuntime: "grok-4.5", failure: errors.New("fixture write error"), writes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &grokMappingMigrationRepo{concurrentValue: tc.concurrent, migrationErr: tc.failure}
			repo.values = map[string]string{SettingKeyGrokDefaultTextModel: tc.stored, SettingKeyGrokCrossClientModelMapEnabled: "true"}
			svc := NewSettingService(repo, &config.Config{})
			require.NoError(t, svc.LoadGrokModelMappingSettings(context.Background()))
			require.Equal(t, tc.wantStored, repo.values[SettingKeyGrokDefaultTextModel])
			require.Equal(t, tc.wantRuntime, xai.RuntimeModelMappingOptions().DefaultText)
			require.True(t, xai.RuntimeModelMappingOptions().EnableCrossClientMap)
			require.Equal(t, tc.writes, repo.writes)
		})
	}
}

func TestGrokMappingSettingsUpdatePreparedAccounts(t *testing.T) {
	prior := xai.RuntimeModelMappingOptions()
	t.Cleanup(func() { xai.SetRuntimeModelMappingOptions(prior) })
	ctx := context.Background()
	repo := &grokMappingSettingsRepo{}
	service := NewSettingService(repo, &config.Config{})
	require.NoError(t, service.LoadGrokModelMappingSettings(ctx))

	account := Account{Platform: PlatformGrok}
	account.PrepareSharedSnapshot()
	copy := account
	explicit := Account{Platform: PlatformGrok, Credentials: map[string]any{
		"model_mapping": map[string]any{"gpt-5": "grok-4.5", "grok-4.7": "grok-4.7"},
	}}
	explicit.PrepareSharedSnapshot()
	generation := xai.RuntimeModelMappingVersion()
	for _, name := range []string{"gpt-5", "claude-sonnet-4"} {
		require.False(t, copy.IsModelSupported(name))
		require.Equal(t, name, copy.GetMappedModel(name))
	}
	require.Equal(t, "grok-4.6", copy.GetMappedModel("grok-latest"))

	settings := &SystemSettings{GrokDefaultTextModel: " grok-4.7-latest ", GrokCrossClientModelMapEnabled: true}
	require.NoError(t, service.UpdateSettings(ctx, settings))
	require.Greater(t, xai.RuntimeModelMappingVersion(), generation)
	require.Equal(t, "grok-4.7", repo.values[SettingKeyGrokDefaultTextModel])
	require.Equal(t, "true", repo.values[SettingKeyGrokCrossClientModelMapEnabled])
	require.Equal(t, "grok-4.7", copy.GetMappedModel("gpt-5"))
	require.Equal(t, "grok-4.7", copy.GetMappedModel("claude-sonnet-4"))
	require.Equal(t, "grok-4.5", copy.GetMappedModel("grok-4.5-latest"))
	require.Equal(t, "grok-4.5", explicit.GetMappedModel("gpt-5"))
	require.False(t, explicit.IsModelSupported("claude-sonnet-4"))

	settings.GrokCrossClientModelMapEnabled = false
	repo.writeErr = errors.New("write failed")
	require.ErrorIs(t, service.UpdateSettings(ctx, settings), repo.writeErr)
	require.True(t, copy.IsModelSupported("gpt-5"))
	repo.writeErr = nil
	require.NoError(t, service.UpdateSettings(ctx, settings))
	require.False(t, copy.IsModelSupported("gpt-5"))
	require.Equal(t, "grok-4.7", copy.GetMappedModel("grok"))

	settings.GrokDefaultTextModel = "grok-imagine-video"
	require.Error(t, service.UpdateSettings(ctx, settings))
	require.Equal(t, "grok-4.7", repo.values[SettingKeyGrokDefaultTextModel])
}

func TestGrokMappingSnapshotConsistencyDuringConcurrentReads(t *testing.T) {
	prior := xai.RuntimeModelMappingOptions()
	t.Cleanup(func() { xai.SetRuntimeModelMappingOptions(prior) })
	first := xai.ModelMappingOptions{DefaultText: "grok-4.6"}
	second := xai.ModelMappingOptions{DefaultText: "grok-4.7", EnableCrossClientMap: true}
	xai.SetRuntimeModelMappingOptions(first)
	a := &Account{Platform: PlatformGrok}
	a.PrepareSharedSnapshot()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Go(func() {
			for j := 0; j < 300; j++ {
				m := a.GetModelMapping()
				if (m["grok"] == first.DefaultText && m["gpt-*"] == "") ||
					(m["grok"] == second.DefaultText && m["gpt-*"] == second.DefaultText) {
					continue
				}
				t.Errorf("mixed policy: grok=%q gpt-*=%q", m["grok"], m["gpt-*"])
				return
			}
		})
	}
	for i := 0; i < 300; i++ {
		xai.SetRuntimeModelMappingOptions(second)
		xai.SetRuntimeModelMappingOptions(first)
	}
	wg.Wait()
}
