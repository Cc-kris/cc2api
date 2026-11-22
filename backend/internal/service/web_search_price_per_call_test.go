package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func wsCandidateDec(t *testing.T, s string) *decimal.Decimal {
	t.Helper()
	d, err := decimal.NewFromString(s)
	require.NoError(t, err)
	return &d
}

func TestWebSearchPriceValidateCandidate(t *testing.T) {
	require.NoError(t, ValidateWebSearchPricePerCall(nil))
	for _, ok := range []string{"0", "-0", "0.01", "0.00000001", "999999999999", "12345678901.5", "0.10000000000"} {
		require.NoError(t, ValidateWebSearchPricePerCall(wsCandidateDec(t, ok)), ok)
	}
	for _, bad := range []string{
		"-0.01",           // negative
		"0.000000001",     // 9 fractional digits
		"1.000000001",     // 9 fractional digits, nonzero
		"1e12",            // 13 integer digits
		"1234567890123.5", // 13 integer digits with fraction
	} {
		require.Error(t, ValidateWebSearchPricePerCall(wsCandidateDec(t, bad)), bad)
	}
}

func TestWebSearchPricePerCallForGroupCandidate(t *testing.T) {
	// nil group and nil field use the 0.01 default.
	p, err := webSearchPricePerCallForGroup(nil)
	require.NoError(t, err)
	require.InDelta(t, 0.01, p, 1e-12)

	p, err = webSearchPricePerCallForGroup(&Group{})
	require.NoError(t, err)
	require.InDelta(t, 0.01, p, 1e-12)

	// explicit zero is free, not the default.
	p, err = webSearchPricePerCallForGroup(&Group{WebSearchPricePerCall: wsCandidateDec(t, "0")})
	require.NoError(t, err)
	require.Equal(t, 0.0, p)

	p, err = webSearchPricePerCallForGroup(&Group{WebSearchPricePerCall: wsCandidateDec(t, "0.25")})
	require.NoError(t, err)
	require.InDelta(t, 0.25, p, 1e-12)

	// stored invalid value fails the call instead of silently billing the default.
	_, err = webSearchPricePerCallForGroup(&Group{WebSearchPricePerCall: wsCandidateDec(t, "1e12")})
	require.Error(t, err)
}

func TestCalculateWebSearchCostAtPriceCandidate(t *testing.T) {
	svc := NewBillingService(nil, nil)

	free := svc.CalculateWebSearchCostAtPrice(3, 0, 1.1)
	require.Equal(t, 0.0, free.TotalCost)
	require.Equal(t, 0.0, free.ActualCost)

	cost := svc.CalculateWebSearchCostAtPrice(2, 0.25, 1.5)
	require.InDelta(t, 0.5, cost.TotalCost, 1e-12)
	require.InDelta(t, 0.75, cost.ActualCost, 1e-12)

	// negative multiplier is clamped to zero, as the existing helper does.
	clamped := svc.CalculateWebSearchCostAtPrice(1, 0.25, -2)
	require.Equal(t, 0.0, clamped.ActualCost)

	require.Equal(t, 0.0, svc.CalculateWebSearchCostAtPrice(0, 0.25, 1).TotalCost)
}

func TestAPIKeyAuthGroupSnapshotWebSearchPriceJSONCandidate(t *testing.T) {
	// nil must be omitted so old cache entries and default groups stay distinct from zero.
	raw, err := json.Marshal(APIKeyAuthGroupSnapshot{})
	require.NoError(t, err)
	require.NotContains(t, string(raw), "web_search_price_per_call")

	// explicit zero must survive the round trip as a non-nil zero.
	raw, err = json.Marshal(APIKeyAuthGroupSnapshot{WebSearchPricePerCall: wsCandidateDec(t, "0")})
	require.NoError(t, err)
	require.Contains(t, string(raw), `"web_search_price_per_call":"0"`)

	var back APIKeyAuthGroupSnapshot
	require.NoError(t, json.Unmarshal(raw, &back))
	require.NotNil(t, back.WebSearchPricePerCall)
	require.True(t, back.WebSearchPricePerCall.IsZero())

	var nilBack APIKeyAuthGroupSnapshot
	require.NoError(t, json.Unmarshal([]byte(`{}`), &nilBack))
	require.Nil(t, nilBack.WebSearchPricePerCall)
}

func TestAPIKeyWebSearchPriceSnapshotRoundTrip(t *testing.T) {
	svc := &APIKeyService{}
	for _, price := range []*decimal.Decimal{nil, wsCandidateDec(t, "0"), wsCandidateDec(t, "0.12345678")} {
		input := &APIKey{User: &User{ID: 1}, Group: &Group{Platform: PlatformOpenAI, WebSearchPricePerCall: price}}
		snapshot := svc.snapshotFromAPIKey(context.Background(), input)
		raw, err := json.Marshal(snapshot)
		require.NoError(t, err)
		var restored APIKeyAuthSnapshot
		require.NoError(t, json.Unmarshal(raw, &restored))
		got, hit, err := svc.applyAuthCacheEntry("synthetic-key", &APIKeyAuthCacheEntry{Snapshot: &restored})
		require.NoError(t, err)
		require.True(t, hit)
		require.NotNil(t, got.Group)
		if price == nil {
			require.Nil(t, got.Group.WebSearchPricePerCall)
		} else {
			require.NotNil(t, got.Group.WebSearchPricePerCall)
			require.True(t, price.Equal(*got.Group.WebSearchPricePerCall))
		}
		restored.Version--
		got, hit, err = svc.applyAuthCacheEntry("synthetic-key", &APIKeyAuthCacheEntry{Snapshot: &restored})
		require.NoError(t, err)
		require.False(t, hit)
		require.Nil(t, got)
	}
}
