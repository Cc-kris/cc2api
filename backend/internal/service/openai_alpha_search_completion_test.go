package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// alphaSearchPATCompletedWithoutWebSearchCall is a stream whose only terminal
// payload carries text and a citation, with no web_search_call evidence.
const alphaSearchPATCompletedWithoutWebSearchCall = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"Synthetic answer.\",\"annotations\":[{\"type\":\"url_citation\",\"url\":\"https://example.invalid/b\",\"title\":\"B\"}]}]}]}}\n\n" +
	"data: [DONE]\n\n"

// AC170: a stream that ends in a valid response.completed is a success and bills
// exactly one WebSearchCalls, regardless of whether web_search_call evidence is present.
func TestForwardAlphaSearch_PATCompletedStreamSucceedsAndBills(t *testing.T) {
	cases := map[string]string{
		"delta then completed":               alphaSearchPATCompletedSSE,
		"completed only, no web_search_call": alphaSearchPATCompletedWithoutWebSearchCall,
	}
	for name, sse := range cases {
		t.Run(name, func(t *testing.T) {
			stub := &alphaSearchUpstreamStub{status: http.StatusOK, body: sse}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: stub}
			gctx, rec := alphaSearchPATContext(t)

			res, err := svc.ForwardAlphaSearch(context.Background(), gctx, alphaSearchPATAccount(), []byte(`{"model":"gpt-5.1"}`))
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Equal(t, 1, res.WebSearchCalls, "a completed stream bills exactly one WebSearchCalls")
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "Synthetic answer.", gjson.Get(rec.Body.String(), "output").String())
			require.NotEmpty(t, gjson.Get(rec.Body.String(), "results").Array(), "citation is surfaced")
		})
	}
}

// AC171: any non-completed terminal condition fails over with no downstream bytes
// and no billing.
func TestForwardAlphaSearch_PATNonCompletedTerminalFailsWithoutBilling(t *testing.T) {
	cases := map[string]string{
		"error event":                  "data: {\"type\":\"error\",\"message\":\"synthetic failure\"}\n\n",
		"response failed":              "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\"}}\n\n",
		"response incomplete":          "data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\"}}\n\n",
		"completed status in_progress": "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"in_progress\"}}\n\n",
		"completed missing response":   "data: {\"type\":\"response.completed\"}\n\n",
		"empty stream":                 "",
		"truncated delta":              "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n",
		"bare done":                    "data: [DONE]\n\n",
	}
	for name, sse := range cases {
		t.Run(name, func(t *testing.T) {
			stub := &alphaSearchUpstreamStub{status: http.StatusOK, body: sse}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: stub}
			gctx, rec := alphaSearchPATContext(t)

			res, err := svc.ForwardAlphaSearch(context.Background(), gctx, alphaSearchPATAccount(), []byte(`{"model":"gpt-5.1"}`))
			require.Error(t, err)
			require.Nil(t, res, "no billable result on a non-completed terminal")
			require.Empty(t, rec.Body.String(), "no downstream bytes")
		})
	}
}
