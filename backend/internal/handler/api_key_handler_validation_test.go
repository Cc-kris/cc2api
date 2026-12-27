//go:build unit

package handler

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestValidateAPIKeyCreateRequest(t *testing.T) {
	zero, large, negative, nan, inf := 0.0, 1e100, -1.0, math.NaN(), math.Inf(1)
	positiveDays, zeroDays, negativeDays := 1, 0, -1
	require.NoError(t, validateAPIKeyCreateRequest(CreateAPIKeyRequest{}))
	require.NoError(t, validateAPIKeyCreateRequest(CreateAPIKeyRequest{
		Quota:         &zero,
		RateLimit5h:   &large,
		RateLimit1d:   &zero,
		RateLimit7d:   &zero,
		ExpiresInDays: &positiveDays,
	}))

	for _, req := range []CreateAPIKeyRequest{
		{Quota: &negative},
		{Quota: &nan},
		{RateLimit5h: &inf},
		{RateLimit1d: &negative},
		{RateLimit7d: &negative},
	} {
		err := validateAPIKeyCreateRequest(req)
		require.ErrorIs(t, err, service.ErrAPIKeyLimitInvalid)
		require.Equal(t, "API_KEY_LIMIT_INVALID", infraerrors.FromError(err).Reason)
	}

	for _, req := range []CreateAPIKeyRequest{
		{ExpiresInDays: &zeroDays},
		{ExpiresInDays: &negativeDays},
	} {
		err := validateAPIKeyCreateRequest(req)
		require.ErrorIs(t, err, service.ErrAPIKeyExpiryInvalid)
		require.Equal(t, "API_KEY_EXPIRY_INVALID", infraerrors.FromError(err).Reason)
	}
}

func TestValidateAPIKeyUpdateRequest(t *testing.T) {
	zero, large, negative, nan, inf := 0.0, 1e100, -1.0, math.NaN(), math.Inf(-1)
	require.NoError(t, validateAPIKeyUpdateRequest(UpdateAPIKeyRequest{Quota: &zero, RateLimit7d: &large}))
	require.NoError(t, validateAPIKeyUpdateRequest(UpdateAPIKeyRequest{Quota: &negative}))

	for _, req := range []UpdateAPIKeyRequest{
		{Quota: &nan},
		{Quota: &inf},
		{RateLimit5h: &nan},
		{RateLimit1d: &inf},
		{RateLimit7d: &negative},
	} {
		err := validateAPIKeyUpdateRequest(req)
		require.ErrorIs(t, err, service.ErrAPIKeyLimitInvalid)
		require.Equal(t, "API_KEY_LIMIT_INVALID", infraerrors.FromError(err).Reason)
	}
}

func TestAPIKeyHandlerCreateAndUpdateReturn400WithReasonOnInvalidLimits(t *testing.T) {
	gin.SetMode(gin.TestMode)

	h := NewAPIKeyHandler(nil)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 42})
		c.Next()
	})
	router.POST("/api/v1/keys", h.Create)
	router.PUT("/api/v1/keys/:id", h.Update)

	tests := []struct {
		name       string
		method     string
		path       string
		body       string
		wantReason string
	}{
		{
			name:       "create negative quota",
			method:     http.MethodPost,
			path:       "/api/v1/keys",
			body:       `{"name":"test","quota":-1}`,
			wantReason: "API_KEY_LIMIT_INVALID",
		},
		{
			name:       "create negative rate_limit_5h",
			method:     http.MethodPost,
			path:       "/api/v1/keys",
			body:       `{"name":"test","rate_limit_5h":-0.5}`,
			wantReason: "API_KEY_LIMIT_INVALID",
		},
		{
			name:       "create zero expires_in_days",
			method:     http.MethodPost,
			path:       "/api/v1/keys",
			body:       `{"name":"test","expires_in_days":0}`,
			wantReason: "API_KEY_EXPIRY_INVALID",
		},
		{
			name:       "update negative rate_limit_7d",
			method:     http.MethodPut,
			path:       "/api/v1/keys/10",
			body:       `{"rate_limit_7d":-10}`,
			wantReason: "API_KEY_LIMIT_INVALID",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(tt.method, tt.path, bytes.NewBufferString(tt.body))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(w, req)

			require.Equal(t, http.StatusBadRequest, w.Code)
			var resp struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
				Reason  string `json:"reason"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			require.Equal(t, tt.wantReason, resp.Reason)
		})
	}
}
