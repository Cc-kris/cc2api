//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGrokSearchPriceAndQuote(t *testing.T) {
	for _, tc := range []struct {
		price      *decimal.Decimal
		multiplier float64
		charge     float64
	}{
		{nil, 1, .005}, {grokSearchTestDecimal("0"), 2, 0}, {grokSearchTestDecimal("10"), 2.5, .025},
		{grokSearchTestDecimal("10"), 0, 0}, {grokSearchTestDecimal("12.34567890"), 1, .01234568},
	} {
		quote, err := newGrokSearchQuote(&Group{SearchPricePer1K: tc.price}, tc.multiplier, 1)
		require.NoError(t, err)
		require.Equal(t, tc.charge, quote.Charge())
	}
	for _, price := range []string{"-0.00000001", "0.000000001", "1000000000000", "1e2147483647", "1e-2147483647"} {
		require.Error(t, ValidateGroupSearchPrice(grokSearchTestDecimal(price)))
	}
	require.NoError(t, ValidateGroupSearchPrice(grokSearchTestDecimal("999999999999.99999999")))
}

func grokSearchTestDecimal(text string) *decimal.Decimal {
	d := decimal.RequireFromString(text)
	return &d
}

func TestGrokStandaloneSearchUsesFrozenQuote(t *testing.T) {
	for _, endpoint := range []string{"/v1/x_search", "/v1/web_search"} {
		t.Run(endpoint, func(t *testing.T) {
			ctx := context.Background()
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
			svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
			groupID := int64(9)
			group := &Group{ID: groupID, Platform: PlatformGrok, RateMultiplier: 2.5, SearchPricePer1K: grokSearchTestDecimal("10")}
			key := &APIKey{ID: 10, GroupID: &groupID, Group: group}
			quote, err := svc.QuoteGrokStandaloneSearch(ctx, key, 20)
			require.NoError(t, err)
			group.SearchPricePer1K, group.RateMultiplier = grokSearchTestDecimal("300"), 4
			require.NoError(t, svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
				Result: &OpenAIForwardResult{RequestID: "standalone", Model: "unknown-token-model", Usage: OpenAIUsage{InputTokens: 1000}, GrokNativeSearchCount: 2},
				APIKey: key, User: &User{ID: 20}, Account: &Account{ID: 30, Platform: PlatformGrok, Type: AccountTypeAPIKey},
				InboundEndpoint: endpoint, StandaloneSearchQuote: quote,
			}))
			require.Equal(t, .01, usageRepo.lastLog.TotalCost)
			require.Equal(t, .025, usageRepo.lastLog.ActualCost)
			require.Equal(t, 2.5, usageRepo.lastLog.RateMultiplier)
			require.Equal(t, "per_request", *usageRepo.lastLog.BillingMode)
			require.Equal(t, quote.Charge(), billingRepo.lastCmd.BalanceCost)
			require.Equal(t, 1, usageRepo.lastLog.SalesPricingSnapshot["grok_search"].(map[string]any)["count"])
		})
	}
}

func TestGrokNativeSearchStreamDeduplicatesAndAddsToTokenCost(t *testing.T) {
	stream := `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"x_search_call","id":"item-1","status":"completed"}}

event: response.output_item.done
data: {"output_index":1,"item":{"type":"x_search_call","status":"completed"}}

data: {"type":"response.completed","response":{"id":"resp_test","status":"completed","output":[{"type":"x_search_call","id":"item-1","call_id":"call-1","status":"completed"},{"type":"x_search_call","id":"item-2","status":"completed"}],"usage":{"input_tokens":1000,"output_tokens":100}}}

`
	for _, requestStream := range []bool{true, false} {
		upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}}
		svc := newOpenAIImageGenerationControlTestService(upstream)
		c, _ := newOpenAIImageGenerationControlTestContext(requestStream, "test-client")
		account := newOpenAIImageGenerationControlTestAccount()
		account.Platform = PlatformGrok
		request := `{"model":"grok-4.5","stream":false,"input":"Hello","tools":[{"type":"x_search"}]}`
		if requestStream {
			request = strings.Replace(request, "false", "true", 1)
		}
		result, err := svc.Forward(context.Background(), c, account, []byte(request))
		require.NoError(t, err)
		require.Equal(t, 2, result.GrokNativeSearchCount)
		require.Equal(t, 1000, result.Usage.InputTokens)
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
		billingSvc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
		groupID := int64(9)
		key := &APIKey{ID: 10, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformGrok, RateMultiplier: 2.5, SearchPricePer1K: grokSearchTestDecimal("10")}}
		// The local pricing stub knows gpt-5.1; no price catalog or xAI call is needed.
		result.BillingModel = "gpt-5.1"
		baseline := *result
		baseline.RequestID = "token_baseline"
		baseline.GrokNativeSearchCount = 0
		input := &OpenAIRecordUsageInput{Result: &baseline, APIKey: key, User: &User{ID: 20}, Account: account}
		require.NoError(t, billingSvc.RecordUsage(context.Background(), input))
		tokenCost := billingRepo.lastCmd.BalanceCost
		require.Positive(t, tokenCost)
		input.Result = result
		require.NoError(t, billingSvc.RecordUsage(context.Background(), input))
		require.InDelta(t, tokenCost+.05, billingRepo.lastCmd.BalanceCost, 1e-9)
		require.Equal(t, billingRepo.lastCmd.BalanceCost, usageRepo.lastLog.ActualCost)
		require.Equal(t, "token", *usageRepo.lastLog.BillingMode)
	}
}

func TestGrokNativeSearchJSONDeduplicatesBeforeBilling(t *testing.T) {
	const response = `{"id":"resp_ac91","object":"response","model":"grok-4.5","status":"completed","output":[
		{"type":"x_search_call","id":"item-a","status":"completed"},
		{"type":"custom_tool_call","id":"item-a","call_id":"call-a","name":"x_search","status":"completed"},
		{"type":"x_search_call","id":"duplicate-a","call_id":"call-a","status":"completed"},
		{"type":"web_search_call","id":"item-b","status":"completed"},
		{"type":"function_call","id":"client-call","name":"lookup","status":"completed"},
		{"type":"x_search_call","id":"client-execution","execution":"client","status":"completed"},
		{"type":"web_search_call","id":"failed-call","status":"failed"}
	],"usage":{"input_tokens":1000,"output_tokens":100}}`
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"ac91-json"}},
		Body: io.NopCloser(strings.NewReader(response)),
	}}
	svc := newOpenAIImageGenerationControlTestService(upstream)
	c, recorder := newOpenAIImageGenerationControlTestContext(true, "fixture-client")
	account := newOpenAIImageGenerationControlTestAccount()
	account.Platform = PlatformGrok
	ctx := t.Context()
	result, err := svc.Forward(ctx, c, account, []byte(`{"model":"grok-4.5","stream":false,"input":"Compare","tools":[{"type":"x_search"},{"type":"web_search"},{"type":"function","name":"lookup","parameters":{"type":"object"}}]}`))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Header().Get("Content-Type"), "application/json")
	require.Len(t, upstream.requests, 1)
	require.Equal(t, 2, result.GrokNativeSearchCount)
	require.Equal(t, 1000, result.Usage.InputTokens)
	require.Equal(t, 100, result.Usage.OutputTokens)

	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	billingSvc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	group := &Group{ID: 9, Platform: PlatformGrok, RateMultiplier: 2.5, SearchPricePer1K: grokSearchTestDecimal("10")}
	key := &APIKey{ID: 10, GroupID: &group.ID, Group: group}
	result.BillingModel = "gpt-5.1" // Supported by the isolated token price fixture.
	baseline := *result
	baseline.RequestID = "ac91-json-token-baseline"
	baseline.GrokNativeSearchCount = 0
	input := &OpenAIRecordUsageInput{Result: &baseline, APIKey: key, User: &User{ID: 20}, Account: account}
	require.NoError(t, billingSvc.RecordUsage(ctx, input))
	tokenCost := billingRepo.lastCmd.BalanceCost
	require.Positive(t, tokenCost)
	input.Result = result
	require.NoError(t, billingSvc.RecordUsage(ctx, input))
	require.InDelta(t, tokenCost+.05, billingRepo.lastCmd.BalanceCost, 1e-9)
	require.Equal(t, billingRepo.lastCmd.BalanceCost, usageRepo.lastLog.ActualCost)
}

func TestGrokSearchCounterUsesCanonicalOutput(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
		want int
	}{
		{"nested array wins", `{"output":[{"type":"web_search_call","id":"mirror"}],"response":{"output":[{"type":"web_search_call","id":"mirror"},{"type":"x_search_call","id":"second"}]}}`, 2},
		{"nested null falls back", `{"output":[{"type":"web_search_call","id":"first"}],"response":{"output":null}}`, 1},
		{"nested empty array is authoritative", `{"output":[{"type":"web_search_call","id":"first"}],"response":{"output":[]}}`, 0},
		{"nested incomplete response is not billed", `{"output":[{"type":"web_search_call","id":"first"}],"response":{"status":"incomplete","output":[{"type":"web_search_call","id":"first"}]}}`, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plain := newGrokSearchCounter(nil)
			plain.observeOutput(gjson.Parse(tt.body))
			require.Equal(t, tt.want, plain.count, "JSON")

			stream := newGrokSearchCounter(nil)
			stream.observeEvent(tt.body, "response.completed")
			require.Equal(t, tt.want, stream.count, "SSE")
		})
	}
}

func TestGrokSearchCounterCountsAnonymousCallsByOutputPosition(t *testing.T) {
	counter := newGrokSearchCounter(nil)
	withoutIndex := `{"item":{"type":"web_search_call"}}`
	counter.observeEvent(withoutIndex, "response.output_item.done")
	counter.observeEvent(withoutIndex, "response.output_item.done")
	require.Zero(t, counter.count)

	first := `{"output_index":0,"item":{"type":"web_search_call"}}`
	counter.observeEvent(first, "response.output_item.done")
	counter.observeEvent(first, "response.output_item.done")
	counter.observeEvent(`{"output_index":1,"item":{"type":"web_search_call"}}`, "response.output_item.done")
	require.Equal(t, 2, counter.count)

	terminal := `{"response":{"output":[{"type":"web_search_call"},{"type":"web_search_call"},{"type":"x_search_call"}]}}`
	counter.observeEvent(terminal, "response.completed")
	counter.observeEvent(terminal, "response.done")
	require.Equal(t, 3, counter.count)
}

func TestGrokSearchCounterSkipsClientToolsAndIncompleteCalls(t *testing.T) {
	tc := newGrokSearchCounter([]byte(`{"tools":[{"type":"function","name":"x_search"}]}`))
	tc.observeSSE(`data: {"type":"response.output_item.added","item":{"type":"x_search_call","id":"delta"}}

data: {"type":"response.output_item.done","item":{"type":"function_call","name":"x_search","id":"client"}}

data: {"type":"response.output_item.done","item":{"type":"web_search_call","id":"failed","status":"failed"}}

data: {"type":"response.output_item.done","item":{"type":"tool_search_call","id":"client-search","execution":"client"}}

data: {"type":"response.output_item.done","item":{"type":"x_search_call","call_id":"same-call"}}

data: {"type":"response.done","response":{"output":[{"type":"x_search_call","id":"item","call_id":"same-call"},{"type":"x_search_call"}]}}
`)
	require.Equal(t, 2, tc.count)
}
