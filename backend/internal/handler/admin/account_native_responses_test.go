package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type nativeResponsesAdminStub struct {
	*stubAdminService
	account *service.Account
	updated *service.UpdateAccountInput
}

func (s *nativeResponsesAdminStub) GetAccount(_ context.Context, _ int64) (*service.Account, error) {
	return s.account, nil
}

func (s *nativeResponsesAdminStub) UpdateAccount(_ context.Context, _ int64, input *service.UpdateAccountInput) (*service.Account, error) {
	s.updated = input
	return s.account, nil
}

func TestAccountHandlerNativeResponsesCreateAndEdit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, platform := range []string{service.PlatformKimi, service.PlatformDeepSeek} {
		for _, protocol := range []string{service.OpenAIAPIProtocolResponses, service.OpenAIAPIProtocolAdaptive} {
			t.Run(platform+"/"+protocol, func(t *testing.T) {
				adminSvc := &nativeResponsesAdminStub{stubAdminService: newStubAdminService()}
				handler := NewAccountHandler(adminSvc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
				router := gin.New()
				router.POST("/api/v1/admin/accounts", handler.Create)
				router.PUT("/api/v1/admin/accounts/:id", handler.Update)
				credentials := map[string]any{
					"api_key":      "sk-synthetic",
					"api_protocol": protocol,
					"api_base_urls": map[string]any{
						"responses": "https://responses.example.com/v1",
					},
				}
				body, err := json.Marshal(map[string]any{
					"name":        "native-responses",
					"platform":    platform,
					"type":        service.AccountTypeAPIKey,
					"credentials": credentials,
				})
				require.NoError(t, err)
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts", bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(rec, req)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Len(t, adminSvc.createdAccounts, 1)
				require.Equal(t, credentials, adminSvc.createdAccounts[0].Credentials)

				adminSvc.account = &service.Account{
					ID: 300, Platform: platform, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Credentials: credentials,
				}
				for _, update := range []map[string]any{
					{"name": "renamed"},
					{"credentials": map[string]any{
						"api_protocol": protocol,
						"api_base_urls": map[string]any{
							"responses": "https://edited.example.com/v1",
						},
					}},
				} {
					body, err = json.Marshal(update)
					require.NoError(t, err)
					rec = httptest.NewRecorder()
					req = httptest.NewRequest(http.MethodPut, "/api/v1/admin/accounts/300", bytes.NewReader(body))
					req.Header.Set("Content-Type", "application/json")
					router.ServeHTTP(rec, req)
					require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
					require.NotNil(t, adminSvc.updated)
					if expected, exists := update["credentials"]; exists {
						require.Equal(t, expected, adminSvc.updated.Credentials)
					} else {
						require.Nil(t, adminSvc.updated.Credentials)
					}
				}
			})
		}
	}
}
