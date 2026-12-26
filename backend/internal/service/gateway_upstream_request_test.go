//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCheckAnthropicMessagesCredential(t *testing.T) {
	require.NoError(t, checkAnthropicMessagesCredential(nil))
	platforms := append(domain.ConcretePlatformIDs(), "unknown", "composite", "")
	for _, platform := range platforms {
		for _, kind := range []string{AccountTypeOAuth, AccountTypeSetupToken, AccountTypeAPIKey, AccountTypeBedrock, AccountTypeServiceAccount} {
			t.Run(platform+"/"+kind, func(t *testing.T) {
				account := &Account{Platform: platform, Type: kind}
				err := checkAnthropicMessagesCredential(account)
				spec, ok := domain.LookupPlatform(platform)
				if !account.IsOAuth() || (ok && spec.Gateway == domain.PlatformGatewayAnthropic) {
					require.NoError(t, err)
					return
				}
				assertForeignAnthropicOAuth(t, err)
			})
		}
	}
}

func assertForeignAnthropicOAuth(t *testing.T, err error) {
	t.Helper()
	var failure *UpstreamFailoverError
	require.ErrorAs(t, err, &failure)
	require.Equal(t, AnthropicMessagesForeignOAuthReason, failure.Reason)
	require.Equal(t, http.StatusBadGateway, failure.StatusCode)
	require.True(t, failure.ShouldRetryNextAccount())
	require.False(t, failure.RetryableOnSameAccount)
	require.False(t, failure.IsCredentialFailure())
	require.False(t, failure.ShouldReportAccountScheduleFailure())
	require.Empty(t, failure.ResponseBody)
	require.NotContains(t, err.Error(), "fixture-secret")
}

func TestCheckAnthropicMessagesCredential_RequestBuilders(t *testing.T) {
	const body = `{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"hello"}]}`
	builders := []struct {
		name  string
		build func(*GatewayService, *gin.Context, *Account) (*http.Request, error)
	}{
		{"messages", func(s *GatewayService, c *gin.Context, a *Account) (*http.Request, error) {
			return s.buildUpstreamRequest(context.Background(), c, a, []byte(body), "fixture-secret", "oauth", "claude-sonnet-4-6", false, true)
		}},
		{"messages passthrough", func(s *GatewayService, c *gin.Context, a *Account) (*http.Request, error) {
			return s.buildUpstreamRequestAnthropicAPIKeyPassthrough(context.Background(), c, a, []byte(body), "fixture-secret")
		}},
		{"count_tokens", func(s *GatewayService, c *gin.Context, a *Account) (*http.Request, error) {
			return s.buildCountTokensRequest(context.Background(), c, a, []byte(body), "fixture-secret", "oauth", "claude-sonnet-4-6", true)
		}},
		{"count_tokens passthrough", func(s *GatewayService, c *gin.Context, a *Account) (*http.Request, error) {
			return s.buildCountTokensRequestAnthropicAPIKeyPassthrough(context.Background(), c, a, []byte(body), "fixture-secret")
		}},
	}
	for _, platform := range []string{PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformGrok, "unknown"} {
		for _, kind := range []string{AccountTypeOAuth, AccountTypeSetupToken} {
			for _, builder := range builders {
				t.Run(platform+"/"+kind+"/"+builder.name, func(t *testing.T) {
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
					// Invalid API-key base URL and an empty identity service make the
					// credential check's precedence observable without any live hooks.
					account := &Account{Platform: platform, Type: kind, Credentials: map[string]any{"base_url": ":invalid"}}
					svc := &GatewayService{cfg: &config.Config{}, identityService: &IdentityService{}}
					req, err := builder.build(svc, c, account)
					assertForeignAnthropicOAuth(t, err)
					require.Nil(t, req)
				})
			}
		}
	}
}

func TestCheckAnthropicMessagesCredential_Forward(t *testing.T) {
	const body = `{"model":"claude-sonnet-4-6","max_tokens":16,"messages":[{"role":"user","content":"hello"}],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`
	for _, platform := range []string{PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformGrok, "unknown"} {
		for _, kind := range []string{AccountTypeOAuth, AccountTypeSetupToken} {
			for _, stream := range []bool{false, true} {
				name := platform + "/" + kind + "/unary"
				if stream {
					name = platform + "/" + kind + "/stream"
				}
				t.Run(name, func(t *testing.T) {
					upstream := &anthropicHTTPUpstreamRecorder{err: errors.New("unexpected model request")}
					search := &messagesWebSearchRecorder{}
					svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream, webSearchSearcher: search}
					// Missing credentials prove rejection happens before GetAccessToken.
					// Foreign OAuth has no applicable Claude refresh/post-refresh hook.
					account := &Account{ID: 91, Platform: platform, Type: kind, Status: StatusActive, Schedulable: true,
						Extra: map[string]any{featureKeyWebSearchEmulation: WebSearchModeEnabled}}
					parsed, err := ParseGatewayRequest([]byte(body), PlatformAnthropic)
					require.NoError(t, err)
					defer parsed.ReleaseParsedObjectGraph()
					parsed.Stream = stream
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
					result, err := svc.Forward(context.Background(), c, account, parsed)
					assertForeignAnthropicOAuth(t, err)
					require.Nil(t, result)
					require.Zero(t, upstream.calls)
					require.Empty(t, search.requests)
					require.False(t, c.Writer.Written())
					require.Empty(t, rec.Body.String())
					require.True(t, account.Schedulable)
					require.Nil(t, account.TempUnschedulableUntil)
				})
			}
		}
	}
}

func TestCheckAnthropicMessagesCredential_CountTokens404(t *testing.T) {
	for _, platform := range []string{PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformGrok, "unknown"} {
		for _, kind := range []string{AccountTypeOAuth, AccountTypeSetupToken} {
			t.Run(platform+"/"+kind, func(t *testing.T) {
				upstream := &anthropicHTTPUpstreamRecorder{err: errors.New("unexpected count_tokens request")}
				svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream}
				account := &Account{ID: 92, Platform: platform, Type: kind}
				parsed, err := ParseGatewayRequest([]byte(`{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"hello"}]}`), PlatformAnthropic)
				require.NoError(t, err)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil)
				require.NoError(t, svc.ForwardCountTokens(context.Background(), c, account, parsed))
				require.Equal(t, http.StatusNotFound, rec.Code)
				require.Equal(t, "not_found_error", gjson.Get(rec.Body.String(), "error.type").String())
				require.Contains(t, gjson.Get(rec.Body.String(), "error.message").String(), "not supported")
				require.Zero(t, upstream.calls)
				for _, key := range []string{OpsUpstreamStatusCodeKey, OpsUpstreamErrorMessageKey, OpsUpstreamErrorsKey} {
					_, exists := c.Get(key)
					require.False(t, exists, key)
				}
			})
		}
	}
}

type foreignOAuthPenaltyRepo struct {
	AccountRepository
	calls int
}

func (r *foreignOAuthPenaltyRepo) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	r.calls++
	return nil
}

func TestCheckAnthropicMessagesCredential_NoAccountPenalty(t *testing.T) {
	repo := &foreignOAuthPenaltyRepo{}
	svc := &GatewayService{accountRepo: repo}
	failure := &UpstreamFailoverError{StatusCode: http.StatusBadGateway, Reason: AnthropicMessagesForeignOAuthReason, RetryableOnSameAccount: true}
	svc.TempUnscheduleRetryableError(context.Background(), 93, failure)
	require.Zero(t, repo.calls)
	require.False(t, failure.ShouldReportAccountScheduleFailure())
	// Ordinary account failures must retain their existing penalty behavior.
	svc.TempUnscheduleRetryableError(context.Background(), 93, &UpstreamFailoverError{StatusCode: http.StatusBadGateway, RetryableOnSameAccount: true})
	require.Equal(t, 1, repo.calls)
	require.True(t, (&UpstreamFailoverError{StatusCode: http.StatusBadGateway}).ShouldReportAccountScheduleFailure())
}

func TestCheckAnthropicMessagesCredential_BedrockForwardAllowed(t *testing.T) {
	for _, authMode := range []string{"apikey", "sigv4"} {
		t.Run(authMode, func(t *testing.T) {
			upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
				Body: io.NopCloser(strings.NewReader(`{"type":"message","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`))}}
			svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{ID: 94, Platform: PlatformAnthropic, Type: AccountTypeBedrock, Credentials: map[string]any{
				"auth_mode": authMode, "api_key": "fixture-secret", "aws_access_key_id": "fixture-id", "aws_secret_access_key": "fixture-secret",
			}}
			parsed, err := ParseGatewayRequest([]byte(`{"model":"claude-opus-4-6","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`), PlatformAnthropic)
			require.NoError(t, err)
			defer parsed.ReleaseParsedObjectGraph()
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			result, err := svc.Forward(context.Background(), c, account, parsed)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, 1, upstream.calls)
			require.Contains(t, upstream.lastReq.URL.Host, "bedrock-runtime")
			require.NotEmpty(t, upstream.lastReq.Header.Get("Authorization"))
		})
	}
}
