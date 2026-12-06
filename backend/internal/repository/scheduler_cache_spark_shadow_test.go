package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Unit test: scheduler cache includes ParentAccountID and QuotaDimension
// in buildSchedulerMetadataAccount
func TestBuildSchedulerMetadataAccountIncludesSparkFields(t *testing.T) {
	account := service.Account{
		ID:              1001,
		Name:            "shadow-acct",
		ParentAccountID: ptrInt64(1000),
		QuotaDimension:  "spark",
		Platform:        "openai",
		Type:            "openai_oauth",
		Concurrency:     10,
		Priority:        5,
		Status:          "active",
	}

	// Call buildSchedulerMetadataAccount to verify fields are preserved
	meta := buildSchedulerMetadataAccount(account)

	// Verify shadow fields are in metadata snapshot
	require.NotNil(t, meta.ParentAccountID)
	require.Equal(t, int64(1000), *meta.ParentAccountID)
	require.Equal(t, "spark", meta.QuotaDimension)

	// Verify other essential fields still present
	require.Equal(t, int64(1001), meta.ID)
	require.Equal(t, "shadow-acct", meta.Name)
	require.Equal(t, "openai", meta.Platform)
}

// Round-trip: account -> JSON -> account should preserve shadow fields
func TestSchedulerCacheAccountMarshalRoundTrip(t *testing.T) {
	import_ := "encoding/json"
	_ = import_ // unused in this test skeleton

	account := service.Account{
		ID:              2001,
		Name:            "parent-acct",
		ParentAccountID: nil,
		QuotaDimension:  "global",
		Platform:        "openai",
		Type:            "openai_oauth",
		Concurrency:     5,
		Priority:        3,
		Status:          "active",
	}

	// Simulate what marshalSchedulerCacheAccount does
	fullPayload, metaPayload, err := marshalSchedulerCacheAccount(account)
	require.NoError(t, err)
	require.NotNil(t, fullPayload)
	require.NotNil(t, metaPayload)

	// Simulate decode back
	decoded, err := decodeCachedAccount(fullPayload)
	require.NoError(t, err)

	// Verify shadow fields are preserved
	require.Equal(t, account.ID, decoded.ID)
	require.Equal(t, account.ParentAccountID, decoded.ParentAccountID)
	require.Equal(t, account.QuotaDimension, decoded.QuotaDimension)
}

func TestBuildSchedulerMetadataAccountNormalAccount(t *testing.T) {
	// Normal account: ParentAccountID nil, QuotaDimension global
	account := service.Account{
		ID:              2000,
		Name:            "normal-acct",
		ParentAccountID: nil,
		QuotaDimension:  "global",
		Platform:        "openai",
		Type:            "openai_key",
		Status:          "active",
	}

	meta := buildSchedulerMetadataAccount(account)

	require.Nil(t, meta.ParentAccountID)
	require.Equal(t, "global", meta.QuotaDimension)
	require.Equal(t, int64(2000), meta.ID)
}
