//go:build unit

package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func invalidAuthAbuseTestConfig(threshold int) *config.Config {
	return &config.Config{
		RunMode: config.RunModeSimple,
		APIKeyAuth: config.APIKeyAuthCacheConfig{InvalidAbuse: config.InvalidAuthAbuseConfig{
			Enabled: true, Threshold: threshold, WindowSeconds: 60, BlockSeconds: 60, Capacity: 256,
		}},
	}
}

func TestAPIKeyAuthInvalidAbuseReturns429BeforeRepository(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repoCalls := 0
	repo := &stubApiKeyRepo{getByKey: func(context.Context, string) (*service.APIKey, error) {
		repoCalls++
		return nil, service.ErrAPIKeyNotFound
	}}
	cfg := invalidAuthAbuseTestConfig(3)
	svc := service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, cfg)
	r := gin.New()
	r.Use(gin.HandlerFunc(NewAPIKeyAuthMiddleware(svc, nil, cfg)))
	r.POST("/v1/messages", func(c *gin.Context) { c.Status(http.StatusOK) })

	requests := []*http.Request{
		invalidAuthHTTPRequest(t, "/v1/messages", "", ""),
		invalidAuthHTTPRequest(t, "/v1/messages", "Basic malformed", ""),
		invalidAuthHTTPRequest(t, "/v1/messages", "", "random-invalid-key"),
	}
	for _, req := range requests {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.NotEqual(t, http.StatusTooManyRequests, w.Code)
	}

	w := httptest.NewRecorder()
	r.ServeHTTP(w, invalidAuthHTTPRequest(t, "/v1/messages", "", "another-random-key"))
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	require.Equal(t, "60", w.Header().Get("Retry-After"))
	require.Contains(t, w.Body.String(), "INVALID_AUTH_RATE_LIMITED")
	require.Equal(t, 1, repoCalls, "rate-limited request must not reach the repository")
}

func TestGoogleAPIKeyAuthInvalidAbuseReturnsProtocol429(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repoCalls := 0
	repo := fakeAPIKeyRepo{getByKey: func(context.Context, string) (*service.APIKey, error) {
		repoCalls++
		return nil, service.ErrAPIKeyNotFound
	}}
	cfg := invalidAuthAbuseTestConfig(2)
	svc := service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, cfg)
	r := gin.New()
	r.Use(APIKeyAuthGoogle(svc, cfg))
	r.POST("/v1beta/models/test:generateContent", func(c *gin.Context) { c.Status(http.StatusOK) })
	for _, key := range []string{"random-1", "random-2"} {
		w := httptest.NewRecorder()
		req := invalidAuthHTTPRequest(t, "/v1beta/models/test:generateContent", "", key)
		req.Header.Del("x-api-key")
		req.Header.Set("x-goog-api-key", key)
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusUnauthorized, w.Code)
	}
	w := httptest.NewRecorder()
	req := invalidAuthHTTPRequest(t, "/v1beta/models/test:generateContent", "", "random-3")
	req.Header.Del("x-api-key")
	req.Header.Set("x-goog-api-key", "random-3")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	require.Equal(t, "60", w.Header().Get("Retry-After"))
	require.Contains(t, w.Body.String(), "RESOURCE_EXHAUSTED")
	require.Equal(t, 2, repoCalls)
}

func TestInvalidAuthAbuseDoesNotCountValidDisabledOrOperationalFailures(t *testing.T) {
	gin.SetMode(gin.TestMode)
	user := &service.User{ID: 1, Status: service.StatusActive, Role: service.RoleUser, Balance: 1}
	repo := &stubApiKeyRepo{getByKey: func(_ context.Context, key string) (*service.APIKey, error) {
		switch key {
		case "valid-key":
			return &service.APIKey{ID: 1, UserID: 1, Key: key, Status: service.StatusActive, User: user}, nil
		case "disabled-key":
			return &service.APIKey{ID: 2, UserID: 1, Key: key, Status: service.StatusDisabled, User: user}, nil
		case "db-error":
			return nil, errors.New("database unavailable")
		default:
			return nil, service.ErrAPIKeyNotFound
		}
	}}
	cfg := invalidAuthAbuseTestConfig(10)
	svc := service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, cfg)
	r := gin.New()
	r.Use(gin.HandlerFunc(NewAPIKeyAuthMiddleware(svc, nil, cfg)))
	r.POST("/t", func(c *gin.Context) { c.Status(http.StatusOK) })

	for _, tc := range []struct {
		key  string
		want int
	}{
		{"invalid", 401},
		{"valid-key", 200},
		{"disabled-key", 401},
		{"db-error", 500},
		{"db-error", 500},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, invalidAuthHTTPRequest(t, "/t", "", tc.key))
		require.Equal(t, tc.want, w.Code)
	}
	w := httptest.NewRecorder()
	req := invalidAuthHTTPRequest(t, "/t", "", "")
	req.Header.Set("x-goog-api-key", "valid-key")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, uint64(1), svc.InvalidAuthAbuseHealth().Recorded)
}

func TestAPIKeyAuthRejectsOversizedCredentialAndHeaderBeforeRepository(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repoCalls := 0
	repo := &stubApiKeyRepo{getByKey: func(context.Context, string) (*service.APIKey, error) {
		repoCalls++
		return nil, service.ErrAPIKeyNotFound
	}}
	cfg := invalidAuthAbuseTestConfig(10)
	svc := service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, cfg)
	r := gin.New()
	r.Use(gin.HandlerFunc(NewAPIKeyAuthMiddleware(svc, nil, cfg)))
	r.POST("/v1/messages", func(c *gin.Context) { c.Status(http.StatusOK) })

	// Single key > 128 bytes via Bearer inside valid-length Authorization header
	w1 := httptest.NewRecorder()
	r.ServeHTTP(w1, invalidAuthHTTPRequest(t, "/v1/messages", "Bearer "+strings.Repeat("k", service.MaxAPIKeyCredentialBytes+1), ""))
	require.Equal(t, http.StatusUnauthorized, w1.Code)
	require.Contains(t, w1.Body.String(), "INVALID_API_KEY")

	// Authorization header > 256 bytes
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, invalidAuthHTTPRequest(t, "/v1/messages", "Bearer "+strings.Repeat("k", maxAPIKeyAuthorizationHeaderBytes), ""))
	require.Equal(t, http.StatusUnauthorized, w2.Code)
	require.Contains(t, w2.Body.String(), "INVALID_API_KEY")

	require.Zero(t, repoCalls, "oversized credentials must be rejected before repository lookup")
	require.Equal(t, uint64(2), svc.InvalidAuthAbuseHealth().Recorded)
}

func TestNormalizeInvalidAuthClientIPGroupsIPv6By64(t *testing.T) {
	require.Equal(t, "2001:db8:abcd:1234::", normalizeInvalidAuthClientIP("2001:db8:abcd:1234:1111::1"))
	require.Equal(t, normalizeInvalidAuthClientIP("2001:db8:abcd:1234:1111::1"), normalizeInvalidAuthClientIP("2001:db8:abcd:1234:ffff::2"))
	require.Equal(t, "198.51.100.42", normalizeInvalidAuthClientIP("::ffff:198.51.100.42"))
	require.Equal(t, "0.0.0.0", normalizeInvalidAuthClientIP("not-an-ip"))
}

func TestRequestMetadataUTF8AndBoundsSanitization(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// ClientRequestID replaces overlong (>64B) context ID with UUID
	r1 := gin.New()
	r1.Use(ClientRequestID())
	r1.GET("/", func(c *gin.Context) {
		value, _ := c.Request.Context().Value(ctxkey.ClientRequestID).(string)
		c.String(http.StatusOK, value)
	})
	req1 := httptest.NewRequest(http.MethodGet, "/", nil)
	req1 = req1.WithContext(context.WithValue(req1.Context(), ctxkey.ClientRequestID, strings.Repeat("x", 200)))
	w1 := httptest.NewRecorder()
	r1.ServeHTTP(w1, req1)
	require.Len(t, w1.Body.String(), 36)

	// RequestLogger replaces overlong or invalid UTF-8 X-Request-ID with UUID
	r2 := gin.New()
	r2.Use(RequestLogger())
	r2.GET("/", func(c *gin.Context) {
		value, _ := c.Request.Context().Value(ctxkey.RequestID).(string)
		c.String(http.StatusOK, value)
	})
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.Header.Set("X-Request-ID", strings.Repeat("a", 65))
	w2 := httptest.NewRecorder()
	r2.ServeHTTP(w2, req2)
	require.Len(t, w2.Body.String(), 36)
	require.Equal(t, w2.Body.String(), w2.Header().Get("X-Request-ID"))

	// SessionBindingContext normalizes User-Agent to valid UTF-8 <= 512 bytes
	cfg := &config.Config{}
	r3 := gin.New()
	r3.Use(SessionBindingContext(cfg))
	var capturedUA string
	var bindingUA string
	r3.GET("/", func(c *gin.Context) {
		capturedUA = c.Request.UserAgent()
		if b := service.SessionBindingFromContext(c.Request.Context()); b != nil {
			bindingUA = b.UserAgent
		}
		c.Status(http.StatusOK)
	})
	badUA := string([]byte{0xff, 0xfe}) + strings.Repeat("中", 200)
	req3 := httptest.NewRequest(http.MethodGet, "/", nil)
	req3.Header.Set("User-Agent", badUA)
	w3 := httptest.NewRecorder()
	r3.ServeHTTP(w3, req3)
	require.True(t, utf8.ValidString(capturedUA))
	require.LessOrEqual(t, len(capturedUA), maxPersistentUserAgentBytes)
	require.Equal(t, capturedUA, bindingUA)
}

func invalidAuthHTTPRequest(t *testing.T, path, authorization, apiKey string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.RemoteAddr = "203.0.113.10:12345"
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	if apiKey != "" {
		req.Header.Set("x-api-key", apiKey)
	}
	return req
}
