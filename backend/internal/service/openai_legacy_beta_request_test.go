package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAINativeResponsesBetaHeaderContract(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const beta = "OpenAI-Beta"
	body := []byte(`{"model":"gpt-5","input":"fixture"}`)
	cases := []struct {
		name      string
		in, oauth []string
	}{
		{name: "absent"},
		{name: "all_legacy", in: []string{"responses=experimental", "Responses=Experimental"}},
		{name: "multi_agent_only", in: []string{"responses_multi_agent=v1"}, oauth: []string{"responses_multi_agent=v1"}},
		{name: "unknown_and_exact_match", in: []string{"responses=experimental_v2,unknown=v1"}, oauth: []string{"responses=experimental_v2,unknown=v1"}},
		{name: "mixed_order_and_lines", in: []string{"unknown=first, responses=experimental,responses_multi_agent=v1", "responses=experimental", "unknown=last,responses=experimental"}, oauth: []string{"unknown=first,responses_multi_agent=v1", "unknown=last"}},
	}
	for _, path := range []string{"/v1/responses", "/v1/responses/compact", "/v1/responses-fake"} {
		for _, accountType := range []string{AccountTypeOAuth, AccountTypeAPIKey} {
			for _, tc := range cases {
				t.Run(path+"/"+accountType+"/"+tc.name, func(t *testing.T) {
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequest(http.MethodPost, path, nil)
					for _, value := range tc.in {
						c.Request.Header.Add(beta, value)
					}
					svc := &OpenAIGatewayService{}
					account := &Account{Type: accountType, Platform: PlatformOpenAI}
					out, err := svc.buildUpstreamRequest(c.Request.Context(), c, account, body, "synthetic-token", false, "", false)
					require.NoError(t, err)
					t.Cleanup(func() { _ = out.Body.Close() })
					want := tc.in
					if accountType == AccountTypeOAuth {
						want = tc.oauth
					}
					if path == "/v1/responses-fake" {
						want = nil
						if accountType == AccountTypeOAuth {
							want = []string{"responses=experimental"}
						}
					}
					require.Equal(t, want, out.Header.Values(beta))
					if len(want) == 0 {
						require.NotContains(t, out.Header, beta)
					}
					require.Equal(t, tc.in, c.Request.Header.Values(beta), "the caller header must remain unchanged")
					wireBody, err := io.ReadAll(out.Body)
					require.NoError(t, err)
					require.Equal(t, body, wireBody)
				})
			}
		}
	}
}
