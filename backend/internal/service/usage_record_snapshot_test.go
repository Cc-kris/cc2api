package service

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func testRequestChargeProtocolConfig() *FinanceProtocolConfig {
	return &FinanceProtocolConfig{
		Capabilities:  []string{FinanceCapabilityRequestCharge},
		CostMode:      FinanceCostModeRequestCharge,
		UnitSemantics: FinanceUnitFiatCurrency,
		Operations: map[string]FinanceProtocolOperation{
			FinanceCapabilityRequestCharge: {
				Mapping: map[string]string{
					"actual_cost": "$.usage.actual_cost",
					"currency":    "$.usage.currency",
				},
			},
		},
	}
}

func TestForwardResultCloneForUsageRecordDropsLargeBuffersAndPreservesRequestID(t *testing.T) {
	t.Run("ordinary_account_clears_billing_payload_and_unrelated_headers", func(t *testing.T) {
		account := &Account{
			ID:    1,
			Extra: map[string]any{AccountExtraUpstreamRequestIDHeader: "X-Custom-Req-Id"},
		}
		origHeaders := http.Header{
			"X-Custom-Req-Id": []string{"req-123"},
			"Set-Cookie":      []string{"session=huge-cookie-value"},
			"X-Other":         []string{"drop-me"},
		}
		origPayload := []byte(`{"usage":{"total_tokens":10},"huge":"payload"}`)
		orig := &ForwardResult{
			RequestID:              "client-1",
			Model:                  "claude-sonnet-4-6",
			UpstreamHeaders:        origHeaders,
			UpstreamBillingPayload: origPayload,
			ImageOutputSizes:       []string{"1K"},
			ImageSizeBreakdown:     map[string]int{"1K": 1},
		}

		snap := orig.CloneForUsageRecord(account)
		require.NotNil(t, snap)
		require.NotSame(t, orig, snap)
		require.Nil(t, snap.UpstreamBillingPayload)
		require.Len(t, snap.UpstreamHeaders, 1)
		require.Equal(t, "req-123", UpstreamRequestIDFromHeaders(account, snap.UpstreamHeaders))
		require.Empty(t, snap.UpstreamHeaders.Get("Set-Cookie"))
		require.Empty(t, snap.UpstreamHeaders.Get("X-Other"))

		// Original result must remain unmodified for any synchronous post-processing.
		require.Equal(t, origPayload, orig.UpstreamBillingPayload)
		require.Equal(t, "drop-me", orig.UpstreamHeaders.Get("X-Other"))

		// Mutating original slices/maps after snapshot must not leak into snapshot.
		orig.ImageOutputSizes[0] = "4K"
		orig.ImageSizeBreakdown["1K"] = 99
		require.Equal(t, []string{"1K"}, snap.ImageOutputSizes)
		require.Equal(t, map[string]int{"1K": 1}, snap.ImageSizeBreakdown)
	})

	for _, tc := range []struct {
		name     string
		costMode string
		cfg      *FinanceProtocolConfig
	}{
		{
			name:     "cumulative_actual_with_protocol_config_clears_billing_payload",
			costMode: FinanceCostModeCumulativeActual,
			cfg:      &FinanceProtocolConfig{CostMode: FinanceCostModeCumulativeActual},
		},
		{
			name:     "cumulative_list_and_actual_with_protocol_config_clears_billing_payload",
			costMode: FinanceCostModeCumulativeListAndActual,
			cfg:      &FinanceProtocolConfig{CostMode: FinanceCostModeCumulativeListAndActual},
		},
		{
			name:     "request_charge_without_protocol_config_clears_billing_payload",
			costMode: FinanceCostModeRequestCharge,
			cfg:      nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{
				ID:                    3,
				FinanceCostMode:       tc.costMode,
				FinanceProtocolConfig: tc.cfg,
			}
			orig := &ForwardResult{
				RequestID:              "client-cum",
				UpstreamBillingPayload: []byte(`{"usage":{"actual_cost":"0.25","currency":"USD"}}`),
			}
			snap := orig.CloneForUsageRecord(account)
			require.Nil(t, snap.UpstreamBillingPayload)
		})
	}

	t.Run("request_charge_with_protocol_config_preserves_end_to_end_charge_extraction", func(t *testing.T) {
		protoCfg := testRequestChargeProtocolConfig()
		account := &Account{
			ID:                    2,
			FinanceCostMode:       FinanceCostModeRequestCharge,
			FinanceProtocolConfig: protoCfg,
		}
		backing := []byte(`{"usage":{"actual_cost":"0.25","currency":"USD"}}`)
		orig := &ForwardResult{
			RequestID:              "client-2",
			Model:                  "claude-sonnet-4-6",
			UpstreamHeaders:        http.Header{"X-Request-Id": []string{"up-2"}, "Set-Cookie": []string{"drop"}},
			UpstreamBillingPayload: backing,
		}

		snap := orig.CloneForUsageRecord(account)
		require.Equal(t, `{"usage":{"actual_cost":"0.25","currency":"USD"}}`, string(snap.UpstreamBillingPayload))
		require.Equal(t, "up-2", UpstreamRequestIDFromHeaders(account, snap.UpstreamHeaders))
		require.Empty(t, snap.UpstreamHeaders.Get("Set-Cookie"))

		// Snapshot must own an independent compact copy of UpstreamBillingPayload.
		backing[0] = 'X'
		require.Equal(t, `{"usage":{"actual_cost":"0.25","currency":"USD"}}`, string(snap.UpstreamBillingPayload))

		// End-to-end verification through EnsureFinalUsageUpstreamAttempt.
		usageLog := &UsageLog{
			AccountID:              account.ID,
			RequestID:              snap.RequestID,
			Model:                  snap.Model,
			InputTokens:            100,
			OutputTokens:           50,
			FinanceCostMode:        account.FinanceCostMode,
			FinanceProtocolConfig:  account.FinanceProtocolConfig,
			UpstreamBillingPayload: snap.UpstreamBillingPayload,
		}
		EnsureFinalUsageUpstreamAttempt(usageLog)
		require.Len(t, usageLog.UpstreamAttempts, 1)
		require.NotNil(t, usageLog.UpstreamAttempts[0].UpstreamActualCharge)
		require.True(t, decimal.RequireFromString("0.25").Equal(*usageLog.UpstreamAttempts[0].UpstreamActualCharge))
		require.NotNil(t, usageLog.UpstreamAttempts[0].UpstreamActualChargeUSD)
		require.True(t, decimal.RequireFromString("0.25").Equal(*usageLog.UpstreamAttempts[0].UpstreamActualChargeUSD))
	})
}

func TestOpenAIForwardResultCloneForUsageRecordDropsLargeBuffersAndPreservesBilling(t *testing.T) {
	t.Run("ordinary_account_clears_media_headers_replay_and_billing_payload", func(t *testing.T) {
		account := &Account{ID: 10}
		orig := &OpenAIForwardResult{
			RequestID:              "req-openai-1",
			Model:                  "gpt-5.4",
			ImageCount:             2,
			GrokNativeSearchCount:  1,
			GrokMediaResponseBody:  []byte("huge-base64-media-response"),
			ResponseHeaders:        http.Header{"X-Codex-Usage": []string{"50%"}, "Set-Cookie": []string{"secret"}},
			UpstreamHeaders:        http.Header{"X-Request-Id": []string{"up-openai-1"}, "X-Large": []string{"drop"}},
			UpstreamBillingPayload: []byte(`{"huge":"billing-body"}`),
			AudioUsage:             &AudioUsage{Mode: "tts", DurationOrUnits: 1.5},
			AuxiliaryUsages:        []OpenAIAuxiliaryUsage{{Model: "gpt-5-mini", Usage: OpenAIUsage{InputTokens: 10}}},
			wsReplayInput:          []json.RawMessage{json.RawMessage(`{"type":"message"}`)},
			wsReplayInputExists:    true,
		}

		snap := orig.CloneForUsageRecord(account)
		require.NotNil(t, snap)
		require.NotSame(t, orig, snap)
		require.Nil(t, snap.GrokMediaResponseBody)
		require.Nil(t, snap.ResponseHeaders)
		require.Nil(t, snap.wsReplayInput)
		require.False(t, snap.wsReplayInputExists)
		require.Nil(t, snap.UpstreamBillingPayload)
		require.Len(t, snap.UpstreamHeaders, 1)
		require.Equal(t, "up-openai-1", UpstreamRequestIDFromHeaders(account, snap.UpstreamHeaders))
		require.Empty(t, snap.UpstreamHeaders.Get("X-Large"))
		require.Equal(t, 2, snap.ImageCount)
		require.Equal(t, 1, snap.GrokNativeSearchCount)

		// Original result stays intact for synchronous callers (e.g. UpdateCodexUsageSnapshotFromHeaders).
		require.NotNil(t, orig.GrokMediaResponseBody)
		require.Equal(t, "50%", orig.ResponseHeaders.Get("X-Codex-Usage"))
		require.True(t, orig.wsReplayInputExists)
	})

	for _, tc := range []struct {
		name     string
		costMode string
		cfg      *FinanceProtocolConfig
	}{
		{
			name:     "cumulative_actual_with_protocol_config_clears_billing_payload",
			costMode: FinanceCostModeCumulativeActual,
			cfg:      &FinanceProtocolConfig{CostMode: FinanceCostModeCumulativeActual},
		},
		{
			name:     "cumulative_list_and_actual_with_protocol_config_clears_billing_payload",
			costMode: FinanceCostModeCumulativeListAndActual,
			cfg:      &FinanceProtocolConfig{CostMode: FinanceCostModeCumulativeListAndActual},
		},
		{
			name:     "request_charge_without_protocol_config_clears_billing_payload",
			costMode: FinanceCostModeRequestCharge,
			cfg:      nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{
				ID:                    12,
				FinanceCostMode:       tc.costMode,
				FinanceProtocolConfig: tc.cfg,
			}
			orig := &OpenAIForwardResult{
				RequestID:              "req-openai-cum",
				UpstreamBillingPayload: []byte(`{"usage":{"actual_cost":"0.12","currency":"USD"}}`),
			}
			snap := orig.CloneForUsageRecord(account)
			require.Nil(t, snap.UpstreamBillingPayload)
		})
	}

	t.Run("ws_mode_clears_upstream_headers_and_request_charge_extracts_charge", func(t *testing.T) {
		protoCfg := testRequestChargeProtocolConfig()
		account := &Account{
			ID:                    11,
			FinanceCostMode:       FinanceCostModeRequestCharge,
			FinanceProtocolConfig: protoCfg,
		}
		orig := &OpenAIForwardResult{
			RequestID:              "req-ws-1",
			Model:                  "gpt-5.4",
			OpenAIWSMode:           true,
			UpstreamHeaders:        http.Header{"X-Request-Id": []string{"ignored-in-ws"}},
			UpstreamBillingPayload: []byte(`{"usage":{"actual_cost":"0.12","currency":"USD"}}`),
		}

		snap := orig.CloneForUsageRecord(account)
		require.Nil(t, snap.UpstreamHeaders)
		require.Equal(t, `{"usage":{"actual_cost":"0.12","currency":"USD"}}`, string(snap.UpstreamBillingPayload))

		usageLog := &UsageLog{
			AccountID:              account.ID,
			RequestID:              snap.RequestID,
			Model:                  snap.Model,
			InputTokens:            200,
			OutputTokens:           80,
			FinanceCostMode:        account.FinanceCostMode,
			FinanceProtocolConfig:  account.FinanceProtocolConfig,
			UpstreamBillingPayload: snap.UpstreamBillingPayload,
		}
		EnsureFinalUsageUpstreamAttempt(usageLog)
		require.Len(t, usageLog.UpstreamAttempts, 1)
		require.NotNil(t, usageLog.UpstreamAttempts[0].UpstreamActualCharge)
		require.True(t, decimal.RequireFromString("0.12").Equal(*usageLog.UpstreamAttempts[0].UpstreamActualCharge))
	})
}
