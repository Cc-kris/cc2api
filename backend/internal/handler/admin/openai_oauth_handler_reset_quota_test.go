package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// openAIResetAccountRepoStub serves a single account for ResetCredit's guard.
type openAIResetAccountRepoStub struct {
	service.AccountRepository
	account *service.Account
}

func (r *openAIResetAccountRepoStub) GetByID(_ context.Context, _ int64) (*service.Account, error) {
	return r.account, nil
}

func performOpenAIResetQuotaRequest(t *testing.T, handler *OpenAIOAuthHandler) (int, map[string]any) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	router := gin.New()
	router.POST("/api/v1/admin/openai/accounts/:id/reset-quota", handler.ResetQuota)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/admin/openai/accounts/42/reset-quota", nil)
	router.ServeHTTP(recorder, request)

	var body map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	return recorder.Code, body
}

func TestResetQuotaRejectsWhenQuotaServiceDisabled(t *testing.T) {
	handler := NewOpenAIOAuthHandler(nil, &stubAdminService{}, nil, nil)

	code, _ := performOpenAIResetQuotaRequest(t, handler)
	require.Equal(t, http.StatusBadRequest, code)
}

// TestResetQuotaAgentIdentityReturns409 (AC80, handler layer): the reset endpoint
// maps the Agent Identity rejection to 409 and never reaches the upstream client.
func TestResetQuotaAgentIdentityReturns409(t *testing.T) {
	account := &service.Account{
		ID:       42,
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"auth_mode": service.OpenAIAuthModeAgentIdentity,
		},
	}
	repo := &openAIResetAccountRepoStub{account: account}

	var upstreamCalls int
	factory := func(string) (*req.Client, error) {
		upstreamCalls++
		return nil, errors.New("upstream must not be reached")
	}
	quota := service.NewOpenAIQuotaService(repo, nil, nil, factory)
	handler := NewOpenAIOAuthHandler(nil, &stubAdminService{}, quota, nil)

	code, _ := performOpenAIResetQuotaRequest(t, handler)
	require.Equal(t, http.StatusConflict, code)
	require.Zero(t, upstreamCalls)
}
