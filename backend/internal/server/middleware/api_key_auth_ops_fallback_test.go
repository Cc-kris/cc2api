//go:build unit

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyAuth_SetsOpsFallbackAPIKeyOnEarlyExit(t *testing.T) {
	gin.SetMode(gin.TestMode)

	groupID := int64(42)
	baseGroup := &service.Group{
		ID:       groupID,
		Name:     "g1",
		Status:   service.StatusActive,
		Platform: service.PlatformAnthropic,
		Hydrated: true,
	}
	baseUser := &service.User{
		ID:      7,
		Role:    service.RoleUser,
		Status:  service.StatusActive,
		Balance: 10,
	}

	cases := []struct {
		name            string
		buildKey        func() *service.APIKey
		wantStatus      int
		wantAuthedInCtx bool
	}{
		{
			name: "disabled_api_key",
			buildKey: func() *service.APIKey {
				return &service.APIKey{
					ID:      101,
					UserID:  baseUser.ID,
					Key:     "sk-disabled-0123456789",
					Status:  service.StatusDisabled,
					User:    baseUser,
					GroupID: &groupID,
					Group:   baseGroup,
				}
			},
			wantStatus:      http.StatusUnauthorized,
			wantAuthedInCtx: false,
		},
		{
			name: "ip_restriction_denied",
			buildKey: func() *service.APIKey {
				wl := []string{"10.0.0.1"}
				return &service.APIKey{
					ID:                  102,
					UserID:              baseUser.ID,
					Key:                 "sk-ipdenied-0123456789",
					Status:              service.StatusActive,
					User:                baseUser,
					GroupID:             &groupID,
					Group:               baseGroup,
					IPWhitelist:         wl,
					CompiledIPWhitelist: ip.CompileIPRules(wl),
				}
			},
			wantStatus:      http.StatusForbidden,
			wantAuthedInCtx: false,
		},
		{
			name: "disabled_group",
			buildKey: func() *service.APIKey {
				disabledGroup := *baseGroup
				disabledGroup.Status = service.StatusDisabled
				return &service.APIKey{
					ID:      103,
					UserID:  baseUser.ID,
					Key:     "sk-disabledgrp-0123456789",
					Status:  service.StatusActive,
					User:    baseUser,
					GroupID: &groupID,
					Group:   &disabledGroup,
				}
			},
			wantStatus:      http.StatusForbidden,
			wantAuthedInCtx: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			keyObj := tc.buildKey()
			cfg := &config.Config{RunMode: config.RunModeStandard}
			repo := &stubApiKeyRepo{
				getByKey: func(_ context.Context, k string) (*service.APIKey, error) {
					if k != keyObj.Key {
						return nil, service.ErrAPIKeyNotFound
					}
					clone := *keyObj
					return &clone, nil
				},
			}
			apiKeySvc := service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, cfg)

			var capturedFallback *service.APIKey
			var capturedPrimary *service.APIKey
			router := gin.New()
			router.Use(func(c *gin.Context) {
				c.Next()
				capturedFallback, _ = GetOpsFallbackAPIKey(c)
				capturedPrimary, _ = GetAPIKeyFromContext(c)
			})
			router.GET("/v1/messages", apiKeyAuthWithSubscription(apiKeySvc, nil, cfg), func(c *gin.Context) {
				c.Status(http.StatusOK)
			})

			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/v1/messages", nil)
			req.RemoteAddr = "192.0.2.50:12345"
			req.Header.Set("x-api-key", keyObj.Key)
			router.ServeHTTP(w, req)

			require.Equal(t, tc.wantStatus, w.Code)
			require.NotNil(t, capturedFallback, "early-exit must populate ContextKeyOpsFallbackAPIKey")
			require.Equal(t, keyObj.ID, capturedFallback.ID)
			require.NotNil(t, capturedFallback.Group)
			require.Equal(t, service.PlatformAnthropic, capturedFallback.Group.Platform)
			if !tc.wantAuthedInCtx {
				require.Nil(t, capturedPrimary, "early-exit before auth must not set ContextKeyAPIKey")
			}
		})
	}
}

func TestAPIKeyAuthGoogle_SetsOpsFallbackAPIKeyOnEarlyExit(t *testing.T) {
	gin.SetMode(gin.TestMode)

	groupID := int64(88)
	user := &service.User{
		ID:      9,
		Role:    service.RoleUser,
		Status:  service.StatusActive,
		Balance: 10,
	}
	group := &service.Group{
		ID:       groupID,
		Name:     "gemini-group",
		Status:   service.StatusDisabled,
		Platform: service.PlatformGemini,
		Hydrated: true,
	}
	keyObj := &service.APIKey{
		ID:      201,
		UserID:  user.ID,
		Key:     "sk-goog-disabled-0123456789",
		Status:  service.StatusActive,
		User:    user,
		GroupID: &groupID,
		Group:   group,
	}

	cfg := &config.Config{RunMode: config.RunModeStandard}
	repo := fakeAPIKeyRepo{
		getByKey: func(_ context.Context, k string) (*service.APIKey, error) {
			if k != keyObj.Key {
				return nil, service.ErrAPIKeyNotFound
			}
			clone := *keyObj
			return &clone, nil
		},
	}
	apiKeySvc := service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, cfg)

	var capturedFallback *service.APIKey
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Next()
		capturedFallback, _ = GetOpsFallbackAPIKey(c)
	})
	router.POST("/v1beta/models/gemini-2.5-pro:generateContent", APIKeyAuthWithSubscriptionGoogle(apiKeySvc, nil, cfg), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:generateContent", nil)
	req.Header.Set("x-goog-api-key", keyObj.Key)
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusForbidden, w.Code)
	require.NotNil(t, capturedFallback, "Google early-exit must populate ContextKeyOpsFallbackAPIKey")
	require.Equal(t, keyObj.ID, capturedFallback.ID)
	require.NotNil(t, capturedFallback.User)
	require.Equal(t, user.ID, capturedFallback.User.ID)
	require.NotNil(t, capturedFallback.Group)
	require.Equal(t, service.PlatformGemini, capturedFallback.Group.Platform)
}
