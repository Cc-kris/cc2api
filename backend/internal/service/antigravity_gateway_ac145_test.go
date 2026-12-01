//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAntigravityGatewayService_ForwardMergesSystemInstruction(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{
		"model":"claude-sonnet-4-5","max_tokens":8,
		"system":[{"type":"text","text":"fixture top-level instruction"}],
		"messages":[
			{"role":"system","content":"fixture string instruction"},
			{"role":"user","content":"fixture question"},
			{"role":"assistant","content":"fixture answer"},
			{"role":"system","content":[{"type":"text","text":"fixture block instruction"}]},
			{"role":"user","content":"fixture follow-up"}
		]
	}`)
	upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{antigravityCompatSuccessResponse()}}
	svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
	c, recorder := newAntigravityGatewayCompatContext(http.MethodPost, "/v1/messages", body)
	result, err := svc.Forward(c.Request.Context(), c, newAntigravityCompatAccount(AccountTypeOAuth), body, false)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Len(t, upstream.requestBodies, 1)

	var wire antigravity.V1InternalRequest
	require.NoError(t, json.Unmarshal(upstream.requestBodies[0], &wire))
	require.NotNil(t, wire.Request.SystemInstruction)
	var instructionParts []string
	for _, part := range wire.Request.SystemInstruction.Parts {
		instructionParts = append(instructionParts, part.Text)
	}
	instruction := strings.Join(instructionParts, "\n")
	previous := -1
	for _, text := range []string{"fixture top-level instruction", "fixture string instruction", "fixture block instruction"} {
		require.Equal(t, 1, strings.Count(instruction, text), text)
		next := strings.Index(instruction, text)
		require.Greater(t, next, previous, "instruction order: %s", text)
		previous = next
	}
	require.Len(t, wire.Request.Contents, 3)
	for i, want := range []struct{ role, text string }{
		{"user", "fixture question"}, {"model", "fixture answer"}, {"user", "fixture follow-up"},
	} {
		content := wire.Request.Contents[i]
		require.Equal(t, want.role, content.Role)
		require.Len(t, content.Parts, 1)
		require.Equal(t, want.text, content.Parts[0].Text)
	}
}

func TestAntigravityGatewayService_TestConnectionAndForwardUseConfiguredUserAgent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const model = "gemini-3.1-pro-high"
	// The environment is read during package initialization, before t.Setenv can run.
	fallbackVersion := antigravity.NormalizeUserAgentVersion(os.Getenv(antigravity.AntigravityUserAgentVersionEnv))
	if fallbackVersion == "" {
		fallbackVersion = "2.9.1"
	}
	for _, tc := range []struct{ name, setting, wantVersion string }{
		{name: "default", wantVersion: fallbackVersion},
		{name: "configured", setting: " 98.76.54 ", wantVersion: "98.76.54"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var userAgents []string
			upstream := &queuedHTTPUpstreamStub{
				responses: []*http.Response{antigravityCompatSuccessResponse(), antigravityCompatSuccessResponse()},
				onCall: func(req *http.Request, _ *queuedHTTPUpstreamStub) {
					userAgents = append(userAgents, req.UserAgent())
				},
			}
			cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
			svc := newAntigravityCompatService(cfg.Gateway, upstream)
			svc.settingService = NewSettingService(&settingAntigravityUARepoStub{values: map[string]string{
				SettingKeyAntigravityUserAgentVersion: tc.setting,
			}}, cfg)
			// Use the same resolver registration as application wiring, backed only by the fixture repo.
			antigravity.SetUserAgentVersionResolver(svc.settingService.GetAntigravityUserAgentVersion)
			t.Cleanup(func() { antigravity.SetUserAgentVersionResolver(nil) })
			account := newAntigravityCompatAccount(AccountTypeOAuth)
			want := "antigravity/" + tc.wantVersion + " windows/amd64"

			result, err := svc.TestConnection(context.Background(), account, model)
			require.NoError(t, err)
			require.Equal(t, "ok", result.Text)
			require.Equal(t, []string{want}, userAgents, "Test Connection header")

			body := []byte(`{"contents":[{"role":"user","parts":[{"text":"fixture question"}]}]}`)
			c, recorder := newAntigravityGatewayCompatContext(http.MethodPost, "/antigravity/v1beta/models/"+model+":streamGenerateContent", body)
			forwarded, err := svc.ForwardGemini(c.Request.Context(), c, account, model, "streamGenerateContent", true, body, false)
			require.NoError(t, err)
			require.NotNil(t, forwarded)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Equal(t, []string{want, want}, userAgents, "forwarded header")
		})
	}
}

// Keep the production eligibility and cache-key logic; only replace the token exchange.
type antigravityRefreshExchangeStub struct {
	*AntigravityTokenRefresher
	calls int
	err   error
}

func (s *antigravityRefreshExchangeStub) Refresh(_ context.Context, account *Account) (map[string]any, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	credentials := cloneCredentials(account.Credentials)
	credentials["access_token"] = "fixture-renewed-token"
	return credentials, nil
}

func TestAntigravityGatewayService_401ForcesSingleAccountRefreshAndClearsMarker(t *testing.T) {
	gin.SetMode(gin.TestMode)
	terminal := errors.New("invalid_grant: fixture token rejected")
	for _, tc := range []struct {
		name        string
		exchangeErr error
	}{
		{name: "success"},
		{name: "terminal failure", exchangeErr: terminal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := newAntigravityCompatAccount(AccountTypeOAuth)
			// Already configured in this fixture; the unrelated privacy hook uses a separate HTTP client.
			account.Extra = map[string]any{"privacy_mode": AntigravityPrivacySet}
			account.Credentials["access_token"] = "fixture-original-token"
			account.Credentials["refresh_token"] = "fixture-refresh-token"
			expiresAt := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
			account.Credentials["expires_at"] = expiresAt
			repo := &tokenRefreshAccountRepo{mockAccountRepoForGemini: mockAccountRepoForGemini{
				accountsByID: map[int64]*Account{account.ID: account},
			}}
			invalidator := &tokenCacheInvalidatorRecorder{}
			cfg := &config.Config{TokenRefresh: config.TokenRefreshConfig{MaxRetries: 3}}
			limiter := NewRateLimitService(repo, nil, cfg, nil, nil)
			limiter.SetTokenCacheInvalidator(invalidator)
			refresh := NewTokenRefreshService(repo, nil, nil, nil, nil, invalidator, nil, cfg, nil)
			refresh.SetRefreshAPI(NewOAuthRefreshAPI(repo, nil))
			exchange := &antigravityRefreshExchangeStub{AntigravityTokenRefresher: NewAntigravityTokenRefresher(nil), err: tc.exchangeErr}
			require.False(t, exchange.NeedsRefresh(account, 0), "unexpired without marker")

			var sentTokens []string
			upstream := &queuedHTTPUpstreamStub{
				responses: []*http.Response{{
					StatusCode: http.StatusUnauthorized,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Fixture unauthorized"}}`)),
				}},
				onCall: func(req *http.Request, _ *queuedHTTPUpstreamStub) {
					sentTokens = append(sentTokens, req.Header.Get("Authorization"))
				},
			}
			if tc.exchangeErr == nil {
				upstream.responses = append(upstream.responses, antigravityCompatSuccessResponse())
			}
			svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
			svc.tokenProvider = &AntigravityTokenProvider{} // Stored fixture token only; no OAuth client.
			svc.rateLimitService = limiter
			body := []byte(`{"model":"gemini-3.1-pro-high","input":"fixture question"}`)
			c, _ := newAntigravityGatewayCompatContext(http.MethodPost, "/v1/responses", body)
			_, err := svc.ForwardAsResponses(c.Request.Context(), c, account, body, nil)
			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Equal(t, http.StatusUnauthorized, failover.StatusCode)
			require.Equal(t, []string{"Bearer fixture-original-token"}, sentTokens)
			assertWireProject := func(index int) {
				var wire antigravity.V1InternalRequest
				require.NoError(t, json.Unmarshal(upstream.requestBodies[index], &wire))
				require.Equal(t, "project-3757", wire.Project)
			}
			require.Len(t, upstream.requestBodies, 1)
			assertWireProject(0)
			require.Equal(t, expiresAt, account.GetCredential("expires_at"), "401 must not rewrite the expiry")
			require.Equal(t, 1, repo.setTempUnschedCalls)
			require.Zero(t, repo.setErrorCalls, "401 leaves the account active for the refresh worker")
			require.Equal(t, 1, repo.updateExtraCalls)
			require.Equal(t, true, repo.lastExtraUpdates[antigravityForceTokenRefreshExtraKey])
			require.Equal(t, "401_invalid", repo.lastExtraUpdates[antigravityForceTokenRefreshReasonExtraKey])
			require.NotEmpty(t, repo.lastExtraUpdates[antigravityForceTokenRefreshAtExtraKey])
			require.Equal(t, []*Account{account}, invalidator.accounts)
			require.True(t, exchange.NeedsRefresh(account, 0), "401 marker forces refresh before expiry")

			err = refresh.refreshWithRetryWithRateGate(context.Background(), account, exchange, exchange, 0, nil)
			require.Equal(t, 1, exchange.calls, "one exchange for this account")
			require.Equal(t, "project-3757", account.GetCredential("project_id"))
			require.Equal(t, 2, repo.updateExtraCalls)
			require.Equal(t, map[string]any{
				antigravityForceTokenRefreshExtraKey:       false,
				antigravityForceTokenRefreshReasonExtraKey: "",
				antigravityForceTokenRefreshAtExtraKey:     "",
			}, repo.lastExtraUpdates)
			require.False(t, exchange.NeedsRefresh(account, 0), "cleared marker does not trigger another refresh")
			if tc.exchangeErr != nil {
				require.ErrorIs(t, err, tc.exchangeErr)
				require.Equal(t, 1, repo.setErrorCalls)
				require.Zero(t, repo.updateCredentialsCalls)
				require.Equal(t, []string{"Bearer fixture-original-token"}, sentTokens)
				return
			}

			require.NoError(t, err)
			require.Zero(t, repo.setErrorCalls)
			require.Equal(t, 1, repo.updateCredentialsCalls)
			require.Equal(t, "fixture-renewed-token", repo.lastAccount.GetCredential("access_token"))
			c, recorder := newAntigravityGatewayCompatContext(http.MethodPost, "/v1/responses", body)
			_, err = svc.ForwardAsResponses(c.Request.Context(), c, account, body, nil)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Equal(t, []string{"Bearer fixture-original-token", "Bearer fixture-renewed-token"}, sentTokens)
			require.Len(t, upstream.requestBodies, 2)
			assertWireProject(1)
		})
	}
}
