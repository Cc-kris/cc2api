//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http/httptest"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"
)

type applyOAuthHTTPRepo struct {
	service.AccountRepository
	account service.Account
	saves   int
}

func (r *applyOAuthHTTPRepo) GetByID(context.Context, int64) (*service.Account, error) {
	a := r.account
	return &a, nil
}

func (*applyOAuthHTTPRepo) ListShadowsByParent(context.Context, int64) ([]*service.Account, error) {
	return nil, nil
}

func (r *applyOAuthHTTPRepo) SaveOAuthCredentials(_ context.Context, _ *service.Account, credentials, extra map[string]any, invalidate func() error) error {
	if err := invalidate(); err != nil {
		return err
	}
	r.saves++
	r.account.Credentials = credentials
	maps.Copy(r.account.Extra, extra)
	r.account.Status = service.StatusActive
	return nil
}

func TestApplyOAuthCredentialsClaudeCookieHTTP(t *testing.T) {
	// Both Cookie endpoints return TokenInfo, not a session cookie to persist.
	body, err := json.Marshal(gin.H{
		"credentials": service.TokenInfo{AccessToken: "issued-secret", RefreshToken: "rotated-secret", ExpiresIn: 3600, OrgUUID: "org"},
		"extra":       gin.H{"org_uuid": "org", "base_rpm": 999, "privacy_mode": "overwrite"},
	})
	require.NoError(t, err)
	for _, tc := range []struct {
		name, kind, body string
		scopedGroup      int64
		status           int
	}{
		{"oauth", service.AccountTypeOAuth, string(body), 0, 200},
		{"setup-token", service.AccountTypeSetupToken, string(body), 0, 200},
		{"requires exchange", service.AccountTypeSetupToken, `{"credentials":{"refresh_token":"rotated-secret","cookie":"raw-secret"}}`, 0, 400},
		{"API key", service.AccountTypeAPIKey, string(body), 0, 400},
		{"scoped", service.AccountTypeSetupToken, string(body), 1, 200},
		{"outside group", service.AccountTypeSetupToken, string(body), 2, 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &applyOAuthHTTPRepo{account: service.Account{ID: 7, GroupIDs: []int64{1}, Platform: service.PlatformAnthropic, Type: tc.kind, Status: service.StatusError,
				Credentials: map[string]any{"access_token": "old-secret"}, Extra: map[string]any{"base_rpm": 42, "privacy_mode": "keep"}}}
			r := gin.New()
			var client *dbent.Client
			if tc.scopedGroup != 0 {
				db, mock, err := sqlmock.New()
				require.NoError(t, err)
				defer func() { _ = db.Close() }()
				client = dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
				mock.ExpectBegin()
				for _, lock := range []string{"SELECT pg_advisory_xact_lock", "SELECT id FROM accounts", "SELECT account_id FROM account_groups"} {
					mock.ExpectExec(lock).WithArgs(int64(7)).WillReturnResult(sqlmock.NewResult(0, 1))
				}
				if tc.status == 200 {
					mock.ExpectCommit()
				} else {
					mock.ExpectRollback()
				}
				t.Cleanup(func() { require.NoError(t, mock.ExpectationsWereMet()) })
				principal := &adminaccess.Principal{Policy: adminaccess.Policy{Rules: []adminaccess.Rule{{Permissions: []string{"accounts.credentials"}, GroupIDs: []int64{tc.scopedGroup}, AccountTypes: []string{tc.kind}}}}}
				r.Use(func(c *gin.Context) {
					c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), principal))
				})
			}
			svc := service.NewAdminService(nil, nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, client, nil, nil, nil, nil, nil)
			h := &AccountHandler{adminService: svc, tokenCacheInvalidator: service.NewCompositeTokenCacheInvalidator(&upstreamModelsTokenCacheStub{})}
			r.Use(h.ScopedAdminKeyAccounts)
			r.POST("/api/v1/admin/accounts/:id/apply-oauth-credentials", h.ApplyOAuthCredentials)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/admin/accounts/7/apply-oauth-credentials", strings.NewReader(tc.body)))
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.NotContains(t, w.Body.String(), "-secret")
			if tc.status != 200 {
				require.Zero(t, repo.saves)
				require.Equal(t, "old-secret", repo.account.Credentials["access_token"])
				return
			}
			require.Equal(t, 1, repo.saves)
			require.Equal(t, "issued-secret", repo.account.Credentials["access_token"])
			require.Equal(t, "rotated-secret", repo.account.Credentials["refresh_token"])
			require.Equal(t, map[string]any{"org_uuid": "org", "base_rpm": 42, "privacy_mode": "keep"}, repo.account.Extra)
			if tc.scopedGroup != 0 {
				require.JSONEq(t, `{"code":0,"message":"success","data":{"id":7,"status":"active"}}`, w.Body.String())
			} else {
				require.Contains(t, w.Body.String(), `"type":"`+tc.kind+`"`)
				require.Contains(t, w.Body.String(), `"status":"active"`)
			}
		})
	}
}

type manualRefreshClient struct {
	service.OpenAIOAuthClient
	accessToken string
	err         error
}

func (c manualRefreshClient) RefreshTokenWithClientID(context.Context, string, string, string) (*openai.TokenResponse, error) {
	return &openai.TokenResponse{AccessToken: c.accessToken, RefreshToken: "rotated-secret"}, c.err
}

type manualRefreshAdmin struct {
	*scopedRefreshPrivacyService
	account service.Account
	writes  int
}

func (s *manualRefreshAdmin) GetAccount(context.Context, int64) (*service.Account, error) {
	return &s.account, nil
}

func (s *manualRefreshAdmin) GetAccountsByIDs(context.Context, []int64) ([]*service.Account, error) {
	return []*service.Account{&s.account}, nil
}

func (s *manualRefreshAdmin) UpdateAccount(_ context.Context, _ int64, input *service.UpdateAccountInput) (*service.Account, error) {
	s.writes++
	if s.updateAccountErr != nil {
		return nil, s.updateAccountErr
	}
	s.account.Credentials = input.Credentials
	return &s.account, nil
}

func TestRefreshAccountOpenAIPrivacyAndRedaction(t *testing.T) {
	upstreamErr := infraerrors.New(502, "OPENAI_OAUTH_TOKEN_REFRESH_FAILED", "invalid_grant: old-secret refresh-secret provider-secret")
	for _, tc := range []struct {
		name, accessToken       string
		exchangeErr, saveErr    error
		privacySet              bool
		status, writes, privacy int
	}{
		{name: "exchange failure", exchangeErr: upstreamErr, status: 502},
		{name: "empty access token", accessToken: " ", status: 502},
		{name: "persistence failure", accessToken: "new-secret", saveErr: infraerrors.InternalServer("WRITE", "storage-secret"), status: 500, writes: 1},
		{name: "success", accessToken: "new-secret", status: 200, writes: 1, privacy: 1},
		{name: "already private", accessToken: "new-secret", privacySet: true, status: 200, writes: 1},
	} {
		for _, prefix := range []string{"/accounts", "/openai/accounts"} {
			t.Run(tc.name+prefix, func(t *testing.T) {
				original := map[string]any{"access_token": "old-secret", "refresh_token": "refresh-secret"}
				svc := &manualRefreshAdmin{scopedRefreshPrivacyService: &scopedRefreshPrivacyService{stubAdminService: newStubAdminService()}, account: service.Account{
					ID: 7, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Credentials: maps.Clone(original),
				}}
				svc.updateAccountErr = tc.saveErr
				if tc.privacySet {
					svc.account.Extra = map[string]any{"privacy_mode": service.PrivacyModeTrainingOff}
				}
				oauth := service.NewOpenAIOAuthService(nil, manualRefreshClient{accessToken: tc.accessToken, err: tc.exchangeErr})
				t.Cleanup(oauth.Stop)
				// The exchange's metadata enrichment must not PATCH settings before persistence.
				oauth.SetPrivacyClientFactory(func(string) (*req.Client, error) {
					return req.C().WrapRoundTripFunc(func(req.RoundTripper) req.RoundTripFunc {
						return func(r *req.Request) (*req.Response, error) {
							require.Equal(t, "GET", r.Method)
							return nil, errors.New("offline metadata probe")
						}
					}), nil
				})
				h := &AccountHandler{adminService: svc, openaiOAuthService: oauth}
				r := gin.New()
				r.POST("/accounts/:id/refresh", h.Refresh)
				r.POST("/openai/accounts/:id/refresh", NewOpenAIOAuthHandler(oauth, svc, nil, nil).RefreshAccountToken)
				w := httptest.NewRecorder()
				r.ServeHTTP(w, httptest.NewRequest("POST", prefix+"/7/refresh", nil))
				require.Equal(t, tc.status, w.Code, w.Body.String())
				require.NotContains(t, w.Body.String(), "-secret")
				require.Equal(t, tc.writes, svc.writes)
				require.Equal(t, tc.privacy, svc.privacy)
				if tc.status != 200 {
					require.Equal(t, original, svc.account.Credentials)
				} else {
					require.Equal(t, "new-secret", svc.account.Credentials["access_token"])
				}
			})
		}
	}
}

type tierDriveStub struct{}

func (tierDriveStub) GetStorageQuota(context.Context, string, string) (*geminicli.DriveStorageInfo, error) {
	return &geminicli.DriveStorageInfo{Limit: 1 << 40}, nil
}

func TestBatchRefreshTierRedactsPersistenceError(t *testing.T) {
	svc := &manualRefreshAdmin{scopedRefreshPrivacyService: &scopedRefreshPrivacyService{stubAdminService: newStubAdminService()}, account: service.Account{
		ID: 7, Platform: service.PlatformGemini, Type: service.AccountTypeOAuth, Credentials: map[string]any{"oauth_type": "google_one", "access_token": "tier-secret"},
	}}
	svc.updateAccountErr = errors.New("database failure tier-secret")
	oauth := service.NewGeminiOAuthService(nil, nil, nil, tierDriveStub{}, nil)
	t.Cleanup(oauth.Stop)
	h := &AccountHandler{adminService: svc, geminiOAuthService: oauth}
	r := gin.New()
	r.POST("/accounts/batch-refresh-tier", h.BatchRefreshTier)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/accounts/batch-refresh-tier", strings.NewReader(`{"account_ids":[7]}`)))
	require.Equal(t, 200, w.Code)
	require.Equal(t, 1, svc.writes)
	require.NotContains(t, w.Body.String(), "tier-secret")
	require.Contains(t, w.Body.String(), `"error":"failed to save Gemini tier"`)
}
