//go:build unit

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type refreshPersistenceAdminStub struct {
	*stubAdminService
	account      *service.Account
	updated      *service.Account
	privacyCalls int
	updateCalls  int
}

func (s *refreshPersistenceAdminStub) GetAccount(context.Context, int64) (*service.Account, error) {
	return s.account, nil
}

func (s *refreshPersistenceAdminStub) UpdateAccount(context.Context, int64, *service.UpdateAccountInput) (*service.Account, error) {
	s.updateCalls++
	return s.updated, nil
}

func (s *refreshPersistenceAdminStub) EnsureOpenAIPrivacy(context.Context, *service.Account) string {
	s.privacyCalls++
	return ""
}

func (s *refreshPersistenceAdminStub) EnsureAntigravityPrivacy(context.Context, *service.Account) string {
	s.privacyCalls++
	return ""
}

type refreshPersistenceInvalidator struct {
	ids []int64
}

func (s *refreshPersistenceInvalidator) InvalidateToken(_ context.Context, account *service.Account) error {
	s.ids = append(s.ids, account.ID)
	return nil
}

func TestValidateRefreshedAccountPersistenceRejectsInvalidExpectedID(t *testing.T) {
	for _, expectedID := range []int64{0, -1} {
		t.Run(map[int64]string{0: "zero", -1: "negative"}[expectedID], func(t *testing.T) {
			require.Error(t, validateRefreshedAccountPersistence(expectedID, &service.Account{ID: 51}))
		})
	}
}

func TestPersistAntigravityProjectIDMissingRefreshRejectsInvalidUpdatedAccount(t *testing.T) {
	for _, tc := range []struct {
		name    string
		updated *service.Account
	}{
		{name: "nil", updated: nil},
		{name: "mismatched id", updated: &service.Account{ID: 52}},
		{name: "zero id", updated: &service.Account{ID: 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adminSvc := &refreshPersistenceAdminStub{
				stubAdminService: newStubAdminService(),
				updated:          tc.updated,
			}
			invalidator := &refreshPersistenceInvalidator{}
			h := &AccountHandler{adminService: adminSvc, tokenCacheInvalidator: invalidator}

			updated, warning, err := h.persistAntigravityProjectIDMissingRefresh(t.Context(), 51, map[string]any{"access_token": "new"})

			require.Error(t, err)
			require.Nil(t, updated)
			require.Empty(t, warning)
			require.Equal(t, 1, adminSvc.updateCalls)
			require.Empty(t, invalidator.ids)
			require.Zero(t, adminSvc.privacyCalls)
		})
	}
}

func TestRefreshSingleAccountRejectsNonPositiveUpdatedAccountID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, updatedID := range []int64{0, -1} {
		t.Run(map[int64]string{0: "zero", -1: "negative"}[updatedID], func(t *testing.T) {
			account := &service.Account{
				ID:       51,
				Platform: service.PlatformOpenAI,
				Type:     service.AccountTypeOAuth,
				Credentials: map[string]any{
					"access_token": "existing-access-token",
					"expires_at":   time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
				},
			}
			adminSvc := &refreshPersistenceAdminStub{
				stubAdminService: newStubAdminService(),
				updated:          &service.Account{ID: updatedID},
			}
			invalidator := &refreshPersistenceInvalidator{}
			h := &AccountHandler{
				adminService:          adminSvc,
				openaiOAuthService:    service.NewOpenAIOAuthService(nil, nil),
				tokenCacheInvalidator: invalidator,
			}

			updated, warning, err := h.refreshSingleAccount(t.Context(), account)

			require.Error(t, err)
			require.Nil(t, updated)
			require.Empty(t, warning)
			require.Empty(t, invalidator.ids)
			require.Zero(t, adminSvc.privacyCalls)
		})
	}
}

func TestOpenAIOAuthHandlerRefreshRejectsNonPositiveUpdatedAccountID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, updatedID := range []int64{0, -1} {
		t.Run(map[int64]string{0: "zero", -1: "negative"}[updatedID], func(t *testing.T) {
			adminSvc := &refreshPersistenceAdminStub{
				stubAdminService: newStubAdminService(),
				account: &service.Account{
					ID:       51,
					Platform: service.PlatformOpenAI,
					Type:     service.AccountTypeOAuth,
					Credentials: map[string]any{
						"access_token": "existing-access-token",
						"expires_at":   time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
					},
				},
				updated: &service.Account{ID: updatedID},
			}
			h := NewOpenAIOAuthHandler(service.NewOpenAIOAuthService(nil, nil), adminSvc, nil, nil)
			router := gin.New()
			router.POST("/api/v1/admin/openai/accounts/:id/refresh", h.RefreshAccountToken)

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/api/v1/admin/openai/accounts/51/refresh", nil)
			router.ServeHTTP(recorder, request)

			require.Equal(t, http.StatusInternalServerError, recorder.Code)
			require.Equal(t, 1, adminSvc.updateCalls)
		})
	}
}
