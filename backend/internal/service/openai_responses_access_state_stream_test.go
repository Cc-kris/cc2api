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
)

type openAIStreamAccessStateRepo struct {
	AccountRepository
	writes int
}

func (r *openAIStreamAccessStateRepo) SetError(context.Context, int64, string) error {
	r.writes++
	return nil
}

func (r *openAIStreamAccessStateRepo) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	r.writes++
	return nil
}

type openAIStreamAccessStateReaderFunc func([]byte) (int, error)

func (f openAIStreamAccessStateReaderFunc) Read(p []byte) (int, error) { return f(p) }

func TestOpenAIResponsesDeactivationTerminalPreservesCommittedText(t *testing.T) {
	const delta = `data: {"type":"response.output_text.delta","delta":"fixture partial text"}` + "\n\n"
	const failed = `data: {"type":"response.failed","response":{"id":"resp_fixture","status":"failed","error":{"code":"deactivated_workspace","message":"fixture workspace deactivated"}}}` + "\n\n"
	const tail = `data: {"type":"response.output_text.delta","delta":"fixture ignored after terminal"}` + "\n\n" +
		`data: {"type":"response.completed","response":{"id":"resp_fixture","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n"

	for _, mode := range []string{"standard", "passthrough"} {
		t.Run(mode, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			terminal := strings.NewReader(failed + tail)
			committedBeforeTerminal := false
			body := io.MultiReader(strings.NewReader(delta), openAIStreamAccessStateReaderFunc(func(p []byte) (int, error) {
				if !committedBeforeTerminal {
					// The terminal is only made available after the client received text.
					require.True(t, c.Writer.Written())
					require.True(t, rec.Flushed)
					require.Contains(t, rec.Body.String(), "fixture partial text")
					committedBeforeTerminal = true
				}
				return terminal.Read(p)
			}))
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(body),
			}}
			repo := &openAIStreamAccessStateRepo{}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, rateLimitService: &RateLimitService{accountRepo: repo}}
			svc.rateLimitService.SetAccountRuntimeBlocker(svc)
			account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{"access_token": "synthetic-token"}, Extra: map[string]any{"openai_passthrough": mode == "passthrough"}}

			_, err := svc.Forward(c.Request.Context(), c, account, []byte(`{"model":"gpt-5","input":"hi","stream":true}`))
			require.ErrorContains(t, err, "fixture workspace deactivated")
			var failover *UpstreamFailoverError
			require.NotErrorAs(t, err, &failover)
			require.Len(t, upstream.requests, 1)
			require.True(t, committedBeforeTerminal)
			out := rec.Body.String()
			require.Equal(t, 1, strings.Count(out, "fixture partial text"), out)
			require.Equal(t, 1, strings.Count(out, `"code":"deactivated_workspace"`), out)
			require.Contains(t, out, `"type":"response.failed"`)
			require.NotContains(t, out, `"type":"response.completed"`)
			require.NotContains(t, out, "fixture ignored after terminal")
			require.Zero(t, repo.writes)
			require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
		})
	}
}
