package dto

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyFromService_MapsLastUsedAt(t *testing.T) {
	lastUsed := time.Now().UTC().Truncate(time.Second)
	lastUsedIP := "203.0.113.10"
	concurrency := 3
	src := &service.APIKey{
		ID:                 1,
		UserID:             2,
		Key:                "sk-map-last-used",
		Name:               "Mapper",
		Status:             service.StatusActive,
		LastUsedAt:         &lastUsed,
		LastUsedIP:         &lastUsedIP,
		CurrentConcurrency: &concurrency,
	}

	out := APIKeyFromService(src)
	require.NotNil(t, out)
	require.NotNil(t, out.LastUsedAt)
	require.WithinDuration(t, lastUsed, *out.LastUsedAt, time.Second)
	require.NotNil(t, out.LastUsedIP)
	require.Equal(t, "203.0.113.10", *out.LastUsedIP)
	require.NotNil(t, out.CurrentConcurrency)
	require.Equal(t, 3, *out.CurrentConcurrency)

	// Mutating source pointers after mapping must not alias DTO pointers.
	lastUsedIP = "198.51.100.99"
	concurrency = 99
	require.Equal(t, "203.0.113.10", *out.LastUsedIP)
	require.Equal(t, 3, *out.CurrentConcurrency)

	raw, err := json.Marshal(out)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"last_used_ip":"203.0.113.10"`)
	require.Contains(t, string(raw), `"current_concurrency":3`)
}

func TestAPIKeyFromService_MapsNilLastUsedAt(t *testing.T) {
	src := &service.APIKey{
		ID:     1,
		UserID: 2,
		Key:    "sk-map-last-used-nil",
		Name:   "MapperNil",
		Status: service.StatusActive,
	}

	out := APIKeyFromService(src)
	require.NotNil(t, out)
	require.Nil(t, out.LastUsedAt)
	require.Nil(t, out.LastUsedIP)
	require.Nil(t, out.CurrentConcurrency)

	raw, err := json.Marshal(out)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"last_used_ip":null`)
	require.Contains(t, string(raw), `"current_concurrency":null`)
}

func TestAPIKeyFromService_MapsZeroCurrentConcurrency(t *testing.T) {
	zero := 0
	src := &service.APIKey{
		ID:                 1,
		UserID:             2,
		Key:                "sk-map-zero-concurrency",
		Name:               "MapperZero",
		Status:             service.StatusActive,
		CurrentConcurrency: &zero,
	}

	out := APIKeyFromService(src)
	require.NotNil(t, out)
	require.NotNil(t, out.CurrentConcurrency)
	require.Equal(t, 0, *out.CurrentConcurrency)

	raw, err := json.Marshal(out)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"current_concurrency":0`)
}
