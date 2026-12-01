package handler

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGeminiV1Beta_AC153LongContextBillingAfterFailover(t *testing.T) {
	// Load the shipped catalog as the local primary source without a remote client.
	catalog, err := os.ReadFile("../../../data/model_pricing.json")
	require.NoError(t, err)
	pricingCfg := &config.Config{}
	pricingCfg.Pricing.DataDir = t.TempDir()
	pricingCfg.Pricing.UpdateIntervalHours = 24
	require.NoError(t, os.WriteFile(filepath.Join(pricingCfg.Pricing.DataDir, "model_pricing.json"), catalog, 0600))
	pricing := service.NewPricingService(pricingCfg, nil)
	require.NoError(t, pricing.Initialize())
	t.Cleanup(pricing.Stop)

	for _, tc := range []struct {
		name   string
		input  int
		priced bool
		cost   float64
	}{
		{name: "at_threshold", input: 200_000, priced: true, cost: 0.26},
		{name: "above_threshold", input: 300_000, priced: true, cost: 0.765},
		{name: "group_disables_above_threshold_rate", input: 300_000, cost: 0.385},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rejected := digestT69Account(digestT69FirstID, 0, digestT69SecondModel)
			accepted := digestT69Account(digestT69SecondID, 1, digestT69FirstModel)
			success := fmt.Sprintf(`{"responseId":"gemini-ac153-cost","candidates":[{"content":{"role":"model","parts":[{"text":"fixture"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":%d,"candidatesTokenCount":1000,"totalTokenCount":%d}}`, tc.input, tc.input+1000)
			steps := map[int64][]streamBillingUpstreamStep{
				rejected.ID: {{status: http.StatusTooManyRequests, body: digestT69Rejected}},
				accepted.ID: {{body: success}},
			}
			cache := &digestT69Cache{t69StickyCache: newT69StickyCache()}
			h, _ := newDigestT69HarnessWithPricing(t, []*service.Account{rejected, accepted}, steps, cache, pricing)
			t.Cleanup(h.cleanup)
			h.group.LongContextPricingEnabled = tc.priced
			body := digestT69Body(t, "synthetic Gemini catalog pricing turn")

			response := digestT69Serve(t, h, body)
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			require.Equal(t, []int64{rejected.ID, accepted.ID}, digestT69ServedAccounts(h))
			require.Equal(t, t69GeminiPath(digestT69SecondModel), h.upstream.requests[0].path)
			require.Equal(t, t69GeminiPath(digestT69FirstModel), h.upstream.requests[1].path)
			require.Equal(t, h.upstream.requests[0].body, h.upstream.requests[1].body)

			logs := h.waitBilling(t, 1)
			require.Len(t, logs, 1)
			entry := logs[0]
			require.Equal(t, accepted.ID, entry.AccountID)
			require.Equal(t, digestT69ClientModel, entry.RequestedModel)
			require.NotNil(t, entry.UpstreamModel)
			require.Equal(t, digestT69FirstModel, *entry.UpstreamModel)
			require.Equal(t, tc.input, entry.InputTokens)
			require.Equal(t, 1000, entry.OutputTokens)
			require.InDelta(t, tc.cost, entry.ActualCost, 1e-9)

			applied, count := h.billing.snapshot()
			require.Equal(t, 1, count)
			require.Len(t, applied, 1)
			require.Equal(t, accepted.ID, applied[0].AccountID)
			require.InDelta(t, tc.cost, applied[0].BalanceCost, 1e-9)
			require.Equal(t, service.HashUsageRequestPayload(body), applied[0].RequestPayloadHash)
		})
	}
}
