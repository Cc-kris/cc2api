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
	concurrency := 3
	src := &service.APIKey{
		ID:                 1,
		UserID:             2,
		Key:                "sk-map-last-used",
		Name:               "Mapper",
		Status:             service.StatusActive,
		LastUsedAt:         &lastUsed,
		CurrentConcurrency: &concurrency,
	}

	out := APIKeyFromService(src)
	require.NotNil(t, out)
	require.NotNil(t, out.LastUsedAt)
	require.WithinDuration(t, lastUsed, *out.LastUsedAt, time.Second)
	require.NotNil(t, out.CurrentConcurrency)
	require.Equal(t, 3, *out.CurrentConcurrency)

	// Mutating source pointer after mapping must not alias DTO pointer.
	concurrency = 99
	require.Equal(t, 3, *out.CurrentConcurrency)

	raw, err := json.Marshal(out)
	require.NoError(t, err)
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
	require.Nil(t, out.CurrentConcurrency)

	raw, err := json.Marshal(out)
	require.NoError(t, err)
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
