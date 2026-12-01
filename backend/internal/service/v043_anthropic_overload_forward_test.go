//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type v043AnthropicLoopback struct {
	target *url.URL
	client *http.Client
}

func (u *v043AnthropicLoopback) Do(r *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	copyReq := r.Clone(r.Context())
	copyReq.URL.Scheme = u.target.Scheme
	copyReq.URL.Host = u.target.Host
	copyReq.Host = u.target.Host
	copyReq.Header.Set("X-V043-Test-Account", strconv.FormatInt(id, 10))
	return u.client.Do(copyReq)
}
func (u *v043AnthropicLoopback) DoWithTLS(r *http.Request, p string, id int64, c int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(r, p, id, c)
}
func TestV043AnthropicPreOutputOverloadRealForward(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, passthrough := range []bool{false, true} {
		t.Run(map[bool]string{false: "native", true: "passthrough"}[passthrough], func(t *testing.T) {
			a := newAnthropicAPIKeyAccountForTest()
			initialAccountID := a.ID
			var hits atomic.Int32
			upstream := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := hits.Add(1)
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/v1/messages", r.URL.Path)
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.Equal(t, "claude-sonnet-4-5", gjson.GetBytes(body, "model").String())
				assert.True(t, gjson.GetBytes(body, "stream").Bool())
				assert.Equal(t, "hello", gjson.GetBytes(body, "messages.0.content").String())
				w.Header().Set("Content-Type", "text/event-stream")
				if attempt <= 3 {
					assert.Equal(t, fmt.Sprint(initialAccountID), r.Header.Get("X-V043-Test-Account"))
					io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"failed-attempt\",\"usage\":{\"input_tokens\":1}}}\n\nevent: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n")
					return
				}
				assert.Equal(t, fmt.Sprint(initialAccountID+1), r.Header.Get("X-V043-Test-Account"))
				io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"success\",\"usage\":{\"input_tokens\":1}}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":1}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			}))
			target := &url.URL{Scheme: "http", Host: "v043-anthropic-overload-fixture.invalid"}
			client := upstream.Client()
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			cfg := &config.Config{}
			cfg.Gateway.MaxLineSize = defaultMaxLineSize
			repo := &errorPolicyRepoStub{}
			svc := &GatewayService{cfg: cfg, httpUpstream: &v043AnthropicLoopback{target: target, client: client}, rateLimitService: NewRateLimitService(repo, nil, cfg, nil, nil)}
			a.Extra["anthropic_passthrough"] = passthrough
			a.Credentials["pool_mode"] = true
			a.Credentials["pool_mode_retry_count"] = 2
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
			body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":20,"stream":true,"messages":[{"role":"user","content":"hello"}]}`)
			parsed := &ParsedRequest{Body: body, Model: "claude-sonnet-4-5", Stream: true}
			for range 3 {
				_, err := svc.Forward(context.Background(), c, a, parsed)
				var failure *UpstreamFailoverError
				require.True(t, errors.As(err, &failure), "%v", err)
				require.Equal(t, 529, failure.StatusCode)
				require.True(t, failure.RetryableOnSameAccount)
				require.Empty(t, rec.Body.String())
				svc.TempUnscheduleRetryableError(context.Background(), a.ID, failure)
			}
			a.ID++ // The exhausted account is switched by the handler; emulate its next candidate.
			result, err := svc.Forward(context.Background(), c, a, parsed)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.EqualValues(t, 4, hits.Load())
			require.Contains(t, rec.Body.String(), "hello")
			require.NotContains(t, rec.Body.String(), "failed-attempt")
			require.Zero(t, repo.tempCalls)
			require.Zero(t, repo.setErrCalls)
		})
	}
}
