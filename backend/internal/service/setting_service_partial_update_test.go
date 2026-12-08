//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type partialUpdateRepoStub struct {
	settingUpdateRepoStub
	getAllErr error
}

func (s *partialUpdateRepoStub) GetAll(ctx context.Context) (map[string]string, error) {
	if s.getAllErr != nil {
		return nil, s.getAllErr
	}
	out := make(map[string]string, len(s.values))
	for k, v := range s.values {
		out[k] = v
	}
	return out, nil
}

func resetSettingCachesForTest(t *testing.T) {
	t.Helper()
	backendModeCache.Store(&cachedBackendMode{})
	versionBoundsCache.Store(&cachedVersionBounds{})
	t.Cleanup(func() {
		backendModeCache.Store(&cachedBackendMode{})
		versionBoundsCache.Store(&cachedVersionBounds{})
	})
}

func TestUpdateSettingsOmittingDropsOmittedKeysAndRefreshesCacheFromStorage(t *testing.T) {
	resetSettingCachesForTest(t)
	repo := &partialUpdateRepoStub{
		settingUpdateRepoStub: settingUpdateRepoStub{
			values: map[string]string{
				SettingKeySiteName:             "Stored Site",
				SettingKeyBackendModeEnabled:   "true",
				SettingKeyMinClaudeCodeVersion: "1.0.0",
			},
		},
	}
	svc := NewSettingService(repo, &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}})

	// Prime caches with stored values first.
	require.True(t, svc.IsBackendModeEnabled(context.Background()))

	// Caller omits site_name, backend_mode_enabled, and min_claude_code_version,
	// so the request struct holds zero values for them.
	omitted := OmittedSettingKeys{
		SettingKeySiteName:             {},
		SettingKeyBackendModeEnabled:   {},
		SettingKeyMinClaudeCodeVersion: {},
	}
	err := svc.UpdateSettingsOmitting(context.Background(), &SystemSettings{
		SiteSubtitle: "New Subtitle",
	}, omitted)
	require.NoError(t, err)

	require.NotContains(t, repo.updates, SettingKeySiteName)
	require.NotContains(t, repo.updates, SettingKeyBackendModeEnabled)
	require.NotContains(t, repo.updates, SettingKeyMinClaudeCodeVersion)
	require.Equal(t, "New Subtitle", repo.values[SettingKeySiteSubtitle])
	require.Equal(t, "Stored Site", repo.values[SettingKeySiteName])
	require.Equal(t, "true", repo.values[SettingKeyBackendModeEnabled])

	// Caches must reflect storage ("true", "1.0.0"), not the zero values in the request struct.
	require.True(t, svc.IsBackendModeEnabled(context.Background()))
	minVer, _ := svc.GetClaudeCodeVersionBounds(context.Background())
	require.Equal(t, "1.0.0", minVer)
}

func TestUpdateSettingsOmittingWarnsOnCacheReloadFailureWithoutZeroingCache(t *testing.T) {
	resetSettingCachesForTest(t)
	repo := &partialUpdateRepoStub{
		settingUpdateRepoStub: settingUpdateRepoStub{
			values: map[string]string{
				SettingKeyBackendModeEnabled:   "true",
				SettingKeyMinClaudeCodeVersion: "1.5.0",
			},
		},
	}
	svc := NewSettingService(repo, &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}})

	// Warm caches via a full-document write first so they are populated in-process.
	require.NoError(t, svc.UpdateSettings(context.Background(), &SystemSettings{
		BackendModeEnabled:   true,
		MinClaudeCodeVersion: "1.5.0",
	}))
	require.True(t, svc.IsBackendModeEnabled(context.Background()))

	// Now inject a GetAll failure for the partial-update cache refresh.
	repo.getAllErr = errors.New("storage read boom")

	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	omitted := OmittedSettingKeys{
		SettingKeyBackendModeEnabled:   {},
		SettingKeyMinClaudeCodeVersion: {},
	}
	err := svc.UpdateSettingsOmitting(context.Background(), &SystemSettings{
		SiteSubtitle: "Updated",
	}, omitted)
	require.NoError(t, err)
	require.Equal(t, "Updated", repo.values[SettingKeySiteSubtitle])
	require.Contains(t, logBuf.String(), "refresh cached settings after partial update failed")
	require.Contains(t, logBuf.String(), "storage read boom")

	// Existing cached values must NOT have been overwritten with zero values.
	require.True(t, svc.IsBackendModeEnabled(context.Background()))
	minVer, _ := svc.GetClaudeCodeVersionBounds(context.Background())
	require.Equal(t, "1.5.0", minVer)
}

func TestUpdateSettingsNilOrEmptyOmittedKeepsWholeDocumentSemantics(t *testing.T) {
	for _, tc := range []struct {
		name    string
		omitted OmittedSettingKeys
	}{
		{name: "nil omitted", omitted: nil},
		{name: "empty omitted", omitted: OmittedSettingKeys{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetSettingCachesForTest(t)
			repo := &partialUpdateRepoStub{
				settingUpdateRepoStub: settingUpdateRepoStub{
					values: map[string]string{
						SettingKeySiteName:           "Old Site",
						SettingKeyBackendModeEnabled: "true",
					},
				},
			}
			svc := NewSettingService(repo, &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}})
			// Prime cache to true.
			require.True(t, svc.IsBackendModeEnabled(context.Background()))

			// Whole-document write with zero values must overwrite stored values and cache
			// without needing GetAll.
			repo.getAllErr = errors.New("should not call GetAll for whole-document write")
			err := svc.UpdateSettingsOmitting(context.Background(), &SystemSettings{
				SiteName:           "",
				BackendModeEnabled: false,
			}, tc.omitted)
			require.NoError(t, err)

			require.Contains(t, repo.updates, SettingKeySiteName)
			require.Equal(t, "", repo.values[SettingKeySiteName])
			require.Equal(t, "false", repo.values[SettingKeyBackendModeEnabled])
			require.False(t, svc.IsBackendModeEnabled(context.Background()))
		})
	}
}
