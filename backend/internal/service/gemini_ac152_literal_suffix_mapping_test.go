//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// AC152 Gemini Messages evidence: GeminiMessagesCompatService.Forward does not strip
// the literal "[1m]" suffix before account model mapping. An exact mapping written
// against the suffixed name selects the upstream model, and the suffixed name never
// reaches the upstream URL. This test covers only the Gemini Messages path (not the
// native generateContent path) and runs against an in-process stub with a synthetic
// .invalid base URL; no socket is opened.
func TestAC152GeminiMessagesLiteralSuffixExactMappingSelectsUpstreamModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const requested = "gemini-3.7-flash[1m]"
	const mapped = "gemini-3.7-pro"

	for _, tc := range []struct {
		name   string
		stream bool
	}{
		{name: "non_stream", stream: false},
		{name: "stream", stream: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			respBody := `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1}}`
			contentType := "application/json"
			if tc.stream {
				respBody = "data: " + respBody + "\n\n"
				contentType = "text/event-stream"
			}
			var wirePaths []string
			upstream := &queuedHTTPUpstreamStub{
				responses: []*http.Response{{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{contentType}},
					Body:       io.NopCloser(strings.NewReader(respBody)),
				}},
				onCall: func(req *http.Request, _ *queuedHTTPUpstreamStub) {
					wirePaths = append(wirePaths, req.URL.Path)
				},
			}

			account := &Account{
				ID:          612,
				Platform:    PlatformGemini,
				Type:        AccountTypeAPIKey,
				Status:      StatusActive,
				Schedulable: true,
				Concurrency: 1,
				Credentials: map[string]any{
					"api_key":       "fixture-not-a-real-key",
					"base_url":      "https://gemini.fixture.invalid/v1beta",
					"model_mapping": map[string]any{requested: mapped},
				},
			}
			account.PrepareSharedSnapshot()

			svc := &GeminiMessagesCompatService{httpUpstream: upstream, cfg: &config.Config{}}
			body := []byte(`{"model":"` + requested + `","stream":` + map[bool]string{true: "true", false: "false"}[tc.stream] +
				`,"max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)
			c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/messages", body)

			result, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Equal(t, 1, upstream.callCount, "exactly one upstream dispatch")
			require.Len(t, wirePaths, 1)
			require.Contains(t, wirePaths[0], "/models/"+mapped+":", "upstream path must carry the mapped model")
			require.NotContains(t, wirePaths[0], "[1m]", "literal suffix must not reach the upstream URL")
			require.Len(t, upstream.requestBodies, 1)
			require.NotEmpty(t, gjson.GetBytes(upstream.requestBodies[0], "contents").Raw)
		})
	}
}
