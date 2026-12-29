//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type capacityShedModelRuleCall struct {
	accountID int64
	scope     string
	resetAt   time.Time
	reason    string
}

type capacityShedModelRuleRepoStub struct {
	mockAccountRepoForGemini
	modelRateLimitCalls []capacityShedModelRuleCall
	tempCalls           int
}

func (r *capacityShedModelRuleRepoStub) SetModelRateLimit(_ context.Context, id int64, scope string, resetAt time.Time) error {
	r.modelRateLimitCalls = append(r.modelRateLimitCalls, capacityShedModelRuleCall{
		accountID: id,
		scope:     scope,
		resetAt:   resetAt,
	})
	return nil
}

func (r *capacityShedModelRuleRepoStub) SetModelRateLimitWithReason(_ context.Context, id int64, scope string, resetAt time.Time, reason string) error {
	r.modelRateLimitCalls = append(r.modelRateLimitCalls, capacityShedModelRuleCall{
		accountID: id,
		scope:     scope,
		resetAt:   resetAt,
		reason:    reason,
	})
	return nil
}

func (r *capacityShedModelRuleRepoStub) SetTempUnschedulable(_ context.Context, _ int64, _ time.Time, _ string) error {
	r.tempCalls++
	return nil
}

func openAICapacityShedModelRuleAccount(accountType string) *Account {
	return &Account{
		ID: 101, Platform: PlatformOpenAI, Type: accountType, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{
			"temp_unschedulable_enabled": true,
			"temp_unschedulable_rules": []any{map[string]any{
				"error_code":       http.StatusServiceUnavailable,
				"keywords":         []any{"overloaded"},
				"duration_minutes": 5,
				"scope":            TempUnschedScopeModel,
			}},
			"model_mapping": map[string]any{"alias": "gpt-6.1-sol", "gpt-6.1-sol": "must-not-remap"},
		},
	}
}

func TestCapacityShedModelRule_StreamReaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	readers := []struct {
		name string
		run  func(*OpenAIGatewayService, *gin.Context, *http.Response, *Account, []byte) error
	}{
		{"stream", func(s *OpenAIGatewayService, c *gin.Context, r *http.Response, a *Account, _ []byte) error {
			_, err := s.handleStreamingResponse(c.Request.Context(), r, c, a, time.Now(), "alias", "gpt-6.1-sol")
			return err
		}},
		{"passthrough", func(s *OpenAIGatewayService, c *gin.Context, r *http.Response, a *Account, _ []byte) error {
			_, err := s.handleStreamingResponsePassthrough(c.Request.Context(), r, c, a, time.Now(), "alias", "gpt-6.1-sol")
			return err
		}},
		{"buffered", func(s *OpenAIGatewayService, c *gin.Context, r *http.Response, a *Account, body []byte) error {
			_, err := s.handleSSEToJSON(r, c, body, "alias", "gpt-6.1-sol", a)
			return err
		}},
		{"buffered_passthrough", func(s *OpenAIGatewayService, c *gin.Context, r *http.Response, a *Account, body []byte) error {
			_, err := s.handlePassthroughSSEToJSON(r, c, body, "alias", "gpt-6.1-sol", a)
			return err
		}},
	}
	for _, accountType := range []string{AccountTypeOAuth, AccountTypeSetupToken, AccountTypeAPIKey} {
		for _, reader := range readers {
			for _, frame := range []struct{ name, payload string }{
				{"error", `{"type":"error","error":{"code":"server_is_overloaded","type":"service_unavailable_error","message":"Our servers are currently overloaded. Please try again later."}}`},
				{"response.failed", `{"type":"response.failed","response":{"error":{"code":"slow_down","message":"overloaded"}}}`},
			} {
				t.Run(accountType+"/"+reader.name+"/"+frame.name, func(t *testing.T) {
					repo := &capacityShedModelRuleRepoStub{}
					svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
					account := openAICapacityShedModelRuleAccount(accountType)
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					body := "data: " + frame.payload + "\n\n"
					resp := &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"text/event-stream"}},
						Body:       io.NopCloser(strings.NewReader(body)),
					}

					err := reader.run(svc, c, resp, account, []byte(body))

					var failover *UpstreamFailoverError
					require.ErrorAs(t, err, &failover)
					require.Len(t, repo.modelRateLimitCalls, 1)
					require.False(t, failover.RetryableOnSameAccount, "matching model cooldown must stop same-account replay")
					require.True(t, failover.RequestScopedTransient)
					require.Equal(t, http.StatusServiceUnavailable, failover.ClientStatusCode)
					call := repo.modelRateLimitCalls[0]
					require.Equal(t, "gpt-6.1-sol", call.scope, "must use canonical model without double-mapping")
					require.WithinDuration(t, time.Now().Add(5*time.Minute), call.resetAt, 2*time.Second)
					var state TempUnschedState
					require.NoError(t, json.Unmarshal([]byte(call.reason), &state))
					require.Equal(t, TempUnschedScopeModel, state.Scope)
					require.Equal(t, http.StatusServiceUnavailable, state.StatusCode)
					require.Zero(t, repo.tempCalls)
					require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
					require.False(t, c.Writer.Written())
					require.Empty(t, rec.Body.String())
				})
			}
		}
	}
}

func TestCapacityShedModelRule_HTTPPassthroughAndEchoIsolation(t *testing.T) {
	t.Run("http_passthrough_honors_rule", func(t *testing.T) {
		account := openAICapacityShedModelRuleAccount(AccountTypeOAuth)
		repo := &capacityShedModelRuleRepoStub{}
		svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		body := []byte(`{"error":{"code":"server_is_overloaded","message":"overloaded"}}`)

		err := svc.handleFailoverErrorResponsePassthrough(
			context.Background(),
			&http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}},
			c, account, []byte(`{"model":"alias"}`), body,
		)
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.False(t, failover.RetryableOnSameAccount)
		require.True(t, failover.RequestScopedTransient)
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, "gpt-6.1-sol", repo.modelRateLimitCalls[0].scope)
		require.Zero(t, repo.tempCalls)
		require.False(t, c.Writer.Written())
	})

	t.Run("echoed_input_keyword_does_not_trigger_rule", func(t *testing.T) {
		account := openAICapacityShedModelRuleAccount(AccountTypeOAuth)
		account.Credentials["temp_unschedulable_rules"] = []any{map[string]any{
			"error_code":       http.StatusServiceUnavailable,
			"keywords":         []any{"secret-echo-token"},
			"duration_minutes": 5,
			"scope":            TempUnschedScopeModel,
		}}
		repo := &capacityShedModelRuleRepoStub{}
		svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
		body := []byte(`{"error":{"code":"server_is_overloaded","message":"model at capacity"},"echo":"secret-echo-token"}`)

		disabled := svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, http.Header{}, body, "gpt-6.1-sol")
		require.False(t, disabled)
		require.Empty(t, repo.modelRateLimitCalls)
		require.Zero(t, repo.tempCalls)
	})
}

func TestCapacityShedModelRule_ProtectionBoundariesAndPlatformIsolation(t *testing.T) {
	body := []byte(`{"error":{"code":"server_is_overloaded","message":"overloaded"}}`)
	for _, tt := range []struct {
		name   string
		change func(*Account, map[string]any)
		model  string
	}{
		{"disabled", func(a *Account, _ map[string]any) { a.Credentials["temp_unschedulable_enabled"] = false }, "gpt-6.1-sol"},
		{"no_rules", func(a *Account, _ map[string]any) { delete(a.Credentials, "temp_unschedulable_rules") }, "gpt-6.1-sol"},
		{"unknown_model", func(*Account, map[string]any) {}, ""},
		{"account_scope", func(_ *Account, r map[string]any) { r["scope"] = TempUnschedScopeAccount }, "gpt-6.1-sol"},
		{"legacy_scope", func(_ *Account, r map[string]any) { delete(r, "scope") }, "gpt-6.1-sol"},
		{"keyword_mismatch", func(_ *Account, r map[string]any) { r["keywords"] = []any{"other error"} }, "gpt-6.1-sol"},
		{"status_mismatch", func(_ *Account, r map[string]any) { r["error_code"] = http.StatusBadGateway }, "gpt-6.1-sol"},
		{"pool_mode", func(a *Account, _ map[string]any) { a.Credentials["pool_mode"] = true }, "gpt-6.1-sol"},
		{"excluded_status", func(a *Account, _ map[string]any) {
			a.Credentials["custom_error_codes_enabled"] = true
			a.Credentials["custom_error_codes"] = []any{float64(http.StatusTooManyRequests)}
		}, "gpt-6.1-sol"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			account := openAICapacityShedModelRuleAccount(AccountTypeAPIKey)
			rules := account.Credentials["temp_unschedulable_rules"].([]any)
			rule := rules[0].(map[string]any)
			tt.change(account, rule)

			repo := &capacityShedModelRuleRepoStub{}
			svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
			disabled := svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusServiceUnavailable, http.Header{}, body, tt.model)
			require.False(t, disabled)
			require.Empty(t, repo.modelRateLimitCalls)
			require.Zero(t, repo.tempCalls)
			require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
		})
	}

	t.Run("non_openai_platform_unaffected", func(t *testing.T) {
		repo := &capacityShedModelRuleRepoStub{}
		rl := &RateLimitService{accountRepo: repo}
		anthropic := &Account{ID: 102, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}
		gemini := &Account{ID: 103, Platform: PlatformGemini, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}
		require.False(t, rl.HandleOpenAICapacityShedModelCooldown(context.Background(), anthropic, http.StatusServiceUnavailable, body, "claude-opus-4-6"))
		require.False(t, rl.HandleOpenAICapacityShedModelCooldown(context.Background(), gemini, http.StatusServiceUnavailable, body, "gemini-2.5-pro"))
		require.Empty(t, repo.modelRateLimitCalls)
	})
}
