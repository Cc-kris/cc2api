package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	concatenatedFixtureCreated   = `{"type":"response.created","response":{"id":"resp_joined","created_at":1}}`
	concatenatedFixtureCompleted = `{"type":"response.completed","response":{"id":"resp_joined","created_at":1,"output":[],"usage":{"input_tokens":3,"output_tokens":2}}}`
)

func TestSplitOpenAIConcatenatedJSONDocumentsBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"ordinary", concatenatedFixtureCreated, 0},
		{"complete_pair", concatenatedFixtureCreated + " \t" + concatenatedFixtureCompleted, 2},
		{"incomplete", concatenatedFixtureCreated + `{"type":`, 0},
		{"missing_type", concatenatedFixtureCreated + `{}`, 0},
		{"at_document_limit", strings.Repeat(concatenatedFixtureCreated, maxOpenAIConcatenatedJSONDocuments), maxOpenAIConcatenatedJSONDocuments},
		{"over_document_limit", strings.Repeat(concatenatedFixtureCreated, maxOpenAIConcatenatedJSONDocuments+1), 0},
		{"over_byte_limit", `{"type":"response.created","note":"` + strings.Repeat("x", maxOpenAIConcatenatedJSONBytes) + `"}` + concatenatedFixtureCompleted, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			docs, repaired := splitOpenAIConcatenatedJSONDocuments([]byte(tc.body))
			require.Equal(t, tc.want > 0, repaired)
			require.Len(t, docs, tc.want)
			for _, doc := range docs {
				require.True(t, gjson.ValidBytes(doc))
			}
		})
	}
}

func TestOpenAIConcatenatedHTTPEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{"ordinary", "ordinary_async", "passthrough"} {
		t.Run(mode, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			cfg := &config.Config{}
			if mode == "ordinary_async" {
				cfg.Gateway.StreamDataIntervalTimeout = 10
			}
			svc := &OpenAIGatewayService{cfg: cfg, toolCorrector: NewCodexToolCorrector()}
			input := "event: response.created\ndata: " + concatenatedFixtureCreated + concatenatedFixtureCompleted + "\n\n"
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(input))}
			account := &Account{ID: 2, Platform: PlatformOpenAI}
			if mode == "passthrough" {
				pass, err := svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "fixture-model", "fixture-model")
				require.NoError(t, err)
				require.Equal(t, 3, pass.usage.InputTokens)
			} else {
				result, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "fixture-model", "fixture-model")
				require.NoError(t, err)
				require.Equal(t, 3, result.usage.InputTokens)
			}
			require.Equal(t, []string{"response.created", "response.completed"}, concatenatedFixtureSSETypes(t, rec.Body.String()))
		})
	}
}

func TestOpenAIConcatenatedPooledWSKeepsOnlyCurrentTurn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	delta := `{"type":"response.output_text.delta","delta":"hello"}`
	for _, tc := range []struct {
		name       string
		body       string
		wantTypes  []string
		wantClosed bool
	}{
		{"terminal_last", concatenatedFixtureCreated + delta + concatenatedFixtureCompleted, []string{"response.created", "response.output_text.delta", "response.completed"}, false},
		{"terminal_then_unused_event", concatenatedFixtureCompleted + concatenatedFixtureCreated, []string{"response.completed"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := &openAIWSCaptureConn{events: [][]byte{[]byte(tc.body)}}
			cfg := &config.Config{}
			cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
			cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
			cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 2
			cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 2
			cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 2
			pool := newOpenAIWSConnPool(cfg)
			t.Cleanup(pool.Close)
			pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: conn})
			svc := &OpenAIGatewayService{cfg: cfg, openaiWSPool: pool, cache: &stubGatewayCache{}, toolCorrector: NewCodexToolCorrector()}
			account := &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Concurrency: 1}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			result, err := svc.forwardOpenAIWSV2(context.Background(), c, account, map[string]any{"model": "fixture-model", "stream": true}, "fixture-key",
				OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2}, false, true, "fixture-model", "fixture-model", time.Now(), 1, "", nil)
			require.NoError(t, err)
			require.Equal(t, 3, result.Usage.InputTokens)
			require.Equal(t, tc.wantTypes, concatenatedFixtureSSETypes(t, rec.Body.String()))
			conn.mu.Lock()
			closed := conn.closed
			conn.mu.Unlock()
			require.Equal(t, tc.wantClosed, closed)
		})
	}
}

func concatenatedFixtureSSETypes(t *testing.T, body string) []string {
	t.Helper()
	var types []string
	for _, line := range strings.Split(body, "\n") {
		if data, ok := extractOpenAISSEDataLine(line); ok {
			require.True(t, gjson.Valid(data), "expected independent JSON documents")
			types = append(types, gjson.Get(data, "type").String())
		}
	}
	return types
}
