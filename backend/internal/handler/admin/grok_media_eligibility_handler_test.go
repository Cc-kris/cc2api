//go:build unit

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type grokMediaAdminFixture struct {
	service.AdminService
	account *service.Account
	writes  int
}

func (s *grokMediaAdminFixture) GetAccount(_ context.Context, _ int64) (*service.Account, error) {
	return s.account, nil
}

func (s *grokMediaAdminFixture) UpdateGrokMediaEligibility(_ context.Context, _ int64, value *bool) (*service.Account, error) {
	s.writes++
	if value == nil {
		delete(s.account.Extra, service.GrokMediaEligibleExtraKey)
	} else {
		s.account.Extra[service.GrokMediaEligibleExtraKey] = *value
	}
	return s.account, nil
}

func TestGrokMediaEligibilityAdminModes(t *testing.T) {
	fixture := &grokMediaAdminFixture{account: &service.Account{ID: 12, Platform: service.PlatformGrok, Type: service.AccountTypeOAuth, Extra: map[string]any{"unrelated": true}}}
	handler := &AccountHandler{adminService: fixture}
	router := gin.New()
	router.GET("/accounts/:id/grok-media-eligibility", handler.GetGrokMediaEligibility)
	router.PUT("/accounts/:id/grok-media-eligibility", handler.UpdateGrokMediaEligibility)
	request := func(method, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/accounts/12/grok-media-eligibility", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, req)
		return recorder
	}

	res := request(http.MethodGet, "")
	require.Equal(t, http.StatusOK, res.Code)
	require.Contains(t, res.Body.String(), `"reason":"billing_unobserved"`)
	for _, fixture := range []struct{ mode, reason string }{{"enabled", "override_enabled"}, {"disabled", "override_disabled"}, {"auto", "billing_unobserved"}} {
		res := request(http.MethodPut, `{"mode":"`+fixture.mode+`"}`)
		require.Equal(t, http.StatusOK, res.Code)
		require.Contains(t, res.Body.String(), `"mode":"`+fixture.mode+`"`)
		require.Contains(t, res.Body.String(), `"reason":"`+fixture.reason+`"`)
	}
	require.Equal(t, map[string]any{"unrelated": true}, fixture.account.Extra)
	require.Equal(t, http.StatusBadRequest, request(http.MethodPut, `{"mode":"other"}`).Code)
	fixture.account.Type = service.AccountTypeAPIKey
	require.Equal(t, http.StatusBadRequest, request(http.MethodGet, "").Code)
	require.Equal(t, http.StatusBadRequest, request(http.MethodPut, `{"mode":"enabled"}`).Code)
	require.Equal(t, 3, fixture.writes)
}
