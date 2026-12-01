//go:build unit

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

var grokImportFixtureNextID atomic.Int64

type grokImportAdminService struct {
	*stubAdminService
	firstID int64
	nextID  atomic.Int64
}

func newGrokImportAdminService() *grokImportAdminService {
	// The process-wide scheduler keeps an ID outstanding until the worker
	// returns from logging, which can be after the test receives prober.done.
	// Give each independent fixture its own IDs, like persisted accounts.
	baseID := 500 + grokImportFixtureNextID.Add(10)
	s := &grokImportAdminService{stubAdminService: newStubAdminService(), firstID: baseID + 1}
	s.nextID.Store(baseID)
	return s
}

func (s *grokImportAdminService) CreateAccount(_ context.Context, input *service.CreateAccountInput) (*service.Account, error) {
	return &service.Account{
		ID:          s.nextID.Add(1),
		Name:        input.Name,
		Platform:    input.Platform,
		Type:        input.Type,
		Credentials: input.Credentials,
		Extra:       input.Extra,
		ProxyID:     input.ProxyID,
		Concurrency: input.Concurrency,
		Status:      service.StatusActive,
		Schedulable: true,
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}, nil
}

type grokImportOAuthClientStub struct{}

func (grokImportOAuthClientStub) ExchangeCode(context.Context, string, string, string, string, string) (*xai.TokenResponse, error) {
	return &xai.TokenResponse{AccessToken: "access-token", RefreshToken: "refresh-token", ExpiresIn: 3600}, nil
}

func (grokImportOAuthClientStub) RefreshToken(context.Context, string, string, string) (*xai.TokenResponse, error) {
	return &xai.TokenResponse{AccessToken: "access-token", RefreshToken: "refresh-token", ExpiresIn: 3600}, nil
}

func (grokImportOAuthClientStub) ConvertSSOToBuild(context.Context, string, string) (*xai.TokenResponse, error) {
	return &xai.TokenResponse{AccessToken: "access-token", RefreshToken: "refresh-token", ExpiresIn: 3600}, nil
}

func TestGrokSSOBatchImportKeepsCreatedAccountsWhenOneAutomaticProbeFails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	adminService := newGrokImportAdminService()
	oauthService := service.NewGrokOAuthService(nil, grokImportOAuthClientStub{})
	defer oauthService.Stop()
	prober := newGrokImportProbeStub(3)
	first := adminService.firstID
	prober.failures[first+1] = infraerrors.New(502, "GROK_TEST_PROBE_FAILED", "sensitive-upstream-body")
	handler := NewGrokOAuthHandler(oauthService, adminService, nil, nil)
	handler.importProber = prober

	router := gin.New()
	router.POST("/api/v1/admin/grok/sso-to-oauth", handler.CreateAccountsFromSSO)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/admin/grok/sso-to-oauth",
		strings.NewReader(`{"sso_tokens":["sso-one","sso-two","sso-three"]}`),
	)
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), `"created"`)
	require.NotContains(t, recorder.Body.String(), `GROK_TEST_PROBE_FAILED`)
	for i := 0; i < 3; i++ {
		awaitGrokProbeSignal(t, prober.done)
	}
	calls, _, _ := prober.snapshot()
	require.Equal(t, map[int64]int{first: 1, first + 1: 1, first + 2: 1}, calls)
}

func TestAccountCreateWithoutAutomaticGrokProbeServiceStillSucceeds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := NewAccountHandler(
		newGrokImportAdminService(),
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)

	router := gin.New()
	router.POST("/api/v1/admin/accounts", handler.Create)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/admin/accounts",
		strings.NewReader(`{"name":"grok-rt","platform":"grok","type":"oauth","credentials":{"refresh_token":"secret"}}`),
	)
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
}

func TestAccountCreateSchedulesAutomaticGrokProbe(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prober := newGrokImportProbeStub(1)
	adminService := newGrokImportAdminService()
	handler := NewAccountHandler(
		adminService,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	handler.SetGrokServices(nil, prober)

	router := gin.New()
	router.POST("/api/v1/admin/accounts", handler.Create)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/admin/accounts",
		strings.NewReader(`{"name":"grok-create","platform":"grok","type":"oauth","credentials":{"refresh_token":"secret"}}`),
	)
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	awaitGrokProbeSignal(t, prober.done)
	calls, _, _ := prober.snapshot()
	require.Equal(t, map[int64]int{adminService.firstID: 1}, calls)
}

func TestBatchCreateSchedulesAutomaticGrokProbes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prober := newGrokImportProbeStub(2)
	adminService := newGrokImportAdminService()
	handler := NewAccountHandler(
		adminService,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	handler.SetGrokServices(nil, prober)

	router := gin.New()
	router.POST("/api/v1/admin/accounts/batch", handler.BatchCreate)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/admin/accounts/batch",
		strings.NewReader(`{"accounts":[
			{"name":"grok-batch-1","platform":"grok","type":"oauth","credentials":{"refresh_token":"one"}},
			{"name":"grok-batch-2","platform":"grok","type":"oauth","credentials":{"refresh_token":"two"}}
		]}`),
	)
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	awaitGrokProbeSignal(t, prober.done)
	awaitGrokProbeSignal(t, prober.done)
	calls, _, _ := prober.snapshot()
	require.Equal(t, map[int64]int{adminService.firstID: 1, adminService.firstID + 1: 1}, calls)
}

func TestDataImportSchedulesAutomaticGrokProbe(t *testing.T) {
	prober := newGrokImportProbeStub(1)
	adminService := newGrokImportAdminService()
	handler := NewAccountHandler(
		adminService,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	handler.SetGrokServices(nil, prober)

	result, err := handler.importData(context.Background(), DataImportRequest{Data: DataPayload{
		Accounts: []DataAccount{{
			Name:        "grok-import",
			Platform:    service.PlatformGrok,
			Type:        service.AccountTypeOAuth,
			Credentials: map[string]any{"refresh_token": "secret"},
		}},
	}})

	require.NoError(t, err)
	require.Equal(t, 1, result.AccountCreated)
	awaitGrokProbeSignal(t, prober.done)
	calls, _, _ := prober.snapshot()
	require.Equal(t, map[int64]int{adminService.firstID: 1}, calls)
}
