package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAICountTokensOAuthUnsupportedStatusMatrix(t *testing.T) {
	const body = `{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}]}`
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(body))
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"message":"synthetic upstream detail"}}`))}}
			s := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			a := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "synthetic"}}
			require.NoError(t, s.ForwardCountTokensAsAnthropic(context.Background(), c, a, []byte(body), ""))
			require.Equal(t, http.StatusNotFound, w.Code)
			require.JSONEq(t, `{"type":"error","error":{"type":"not_found_error","message":"Token counting is not supported for this OpenAI account type"}}`, w.Body.String())
			require.Len(t, upstream.requests, 1)
		})
	}
}
