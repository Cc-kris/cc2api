//go:build unit

package repository

// T16 本地逐例对照：上游 45b51a8ac internal/repository/
// account_repo_grok_managed_extra_test.go 用 sqlmock 覆盖的「锁定行托管字段
// 合并」语义，本地收敛在纯函数 mergeManagedCatalogExtra 上（行锁定由
// lockAndMergeAccountProbeExtra 的 PG 集成测试覆盖）。这里固定同一组契约，
// 不需要数据库，也不发起任何网络请求。

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestGrokT16UpstreamManagedExtraMergeCases(t *testing.T) {
	freshModels := map[string]any{
		"fetched_at": "2026-10-25T12:00:00Z",
		"models":     []any{"fresh-model"},
	}
	freshMetadata := map[string]any{
		"models": map[string]any{"fresh-model": map[string]any{"id": "fresh-model"}},
	}
	failedModels := map[string]any{
		"fetched_at": "2026-10-25T12:00:00Z",
		"last_attempt": map[string]any{
			"error_code":  "transport",
			"finished_at": "2026-10-25T13:00:01Z",
			"started_at":  "2026-10-25T13:00:00Z",
			"status":      "failed",
		},
		"models": []any{"fresh-model"},
	}
	staleModels := map[string]any{
		"fetched_at": "2026-10-24T12:00:00Z",
		"models":     []any{"old-model"},
	}

	t.Run("old client snapshot and metadata lose to the locked row", func(t *testing.T) {
		got := mergeManagedCatalogExtra(
			map[string]any{
				"note":                             "from-form",
				service.GrokObservedModelsExtraKey: staleModels,
				service.UpstreamModelMetadataExtraKey: map[string]any{
					"models": map[string]any{"old-model": map[string]any{"id": "old-model"}},
				},
			},
			map[string]any{
				service.GrokObservedModelsExtraKey:    freshModels,
				service.UpstreamModelMetadataExtraKey: freshMetadata,
			},
		)
		require.Equal(t, "from-form", got["note"])
		require.Equal(t, freshModels, got[service.GrokObservedModelsExtraKey])
		require.Equal(t, freshMetadata, got[service.UpstreamModelMetadataExtraKey])
	})

	t.Run("payload that omits managed keys still restores them", func(t *testing.T) {
		got := mergeManagedCatalogExtra(
			map[string]any{"note": "from-form"},
			map[string]any{
				service.GrokObservedModelsExtraKey:    freshModels,
				service.UpstreamModelMetadataExtraKey: freshMetadata,
			},
		)
		require.Equal(t, "from-form", got["note"])
		require.Equal(t, freshModels, got[service.GrokObservedModelsExtraKey])
		require.Equal(t, freshMetadata, got[service.UpstreamModelMetadataExtraKey])
	})

	t.Run("injection does not create keys missing from the locked row", func(t *testing.T) {
		got := mergeManagedCatalogExtra(
			map[string]any{
				"note":                                "from-form",
				service.GrokObservedModelsExtraKey:    staleModels,
				service.UpstreamModelMetadataExtraKey: map[string]any{"models": map[string]any{}},
			},
			map[string]any{},
		)
		require.Equal(t, "from-form", got["note"])
		require.NotContains(t, got, service.GrokObservedModelsExtraKey)
		require.NotContains(t, got, service.UpstreamModelMetadataExtraKey)
	})

	t.Run("failed attempt is kept when the client sends an older success", func(t *testing.T) {
		got := mergeManagedCatalogExtra(
			map[string]any{
				"note":                             "from-form",
				service.GrokObservedModelsExtraKey: staleModels,
			},
			map[string]any{
				service.GrokObservedModelsExtraKey:    failedModels,
				service.UpstreamModelMetadataExtraKey: freshMetadata,
			},
		)
		require.Equal(t, failedModels, got[service.GrokObservedModelsExtraKey])
		require.Equal(t, freshMetadata, got[service.UpstreamModelMetadataExtraKey])
	})

	t.Run("credential identity change still keeps the locked success", func(t *testing.T) {
		got := mergeManagedCatalogExtra(
			map[string]any{
				"note":                             "from-form",
				service.GrokObservedModelsExtraKey: nil,
			},
			map[string]any{
				service.GrokObservedModelsExtraKey:    freshModels,
				service.UpstreamModelMetadataExtraKey: freshMetadata,
			},
		)
		require.Equal(t, freshModels, got[service.GrokObservedModelsExtraKey])
		require.Equal(t, freshMetadata, got[service.UpstreamModelMetadataExtraKey])
	})

	t.Run("all managed keys are restored, including quota and clear generation", func(t *testing.T) {
		current := map[string]any{
			service.GrokObservedModelsExtraKey:            freshModels,
			service.UpstreamModelMetadataExtraKey:         freshMetadata,
			service.GrokQuotaObservationExtraKey:          map[string]any{"fetched_at": "2026-10-25T12:00:00Z"},
			service.GrokBillingSnapshotExtraKey:           map[string]any{"available": true},
			service.GrokModelQuotaClearGenerationExtraKey: "7",
		}
		incoming := map[string]any{
			service.GrokObservedModelsExtraKey:            staleModels,
			service.UpstreamModelMetadataExtraKey:         map[string]any{"models": map[string]any{}},
			service.GrokQuotaObservationExtraKey:          map[string]any{"fetched_at": "2026-10-01T00:00:00Z"},
			service.GrokBillingSnapshotExtraKey:           nil,
			service.GrokModelQuotaClearGenerationExtraKey: "1",
		}
		got := mergeManagedCatalogExtra(incoming, current)
		for key, want := range current {
			require.Equal(t, want, got[key], key)
		}
	})
}
