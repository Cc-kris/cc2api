package middleware

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

type auditLogRepoStub struct {
	mu   sync.Mutex
	logs []*service.AuditLog
}

func (r *auditLogRepoStub) BatchInsert(_ context.Context, logs []*service.AuditLog) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, logs...)
	return int64(len(logs)), nil
}

func (r *auditLogRepoStub) Insert(_ context.Context, log *service.AuditLog) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, log)
	return nil
}

func (r *auditLogRepoStub) List(_ context.Context, _ *service.AuditLogFilter) (*service.AuditLogList, error) {
	return &service.AuditLogList{}, nil
}

func (r *auditLogRepoStub) GetByID(_ context.Context, _ int64) (*service.AuditLog, error) {
	return nil, service.ErrAuditLogNotFound
}

func (r *auditLogRepoStub) Count(_ context.Context) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return int64(len(r.logs)), nil
}

func (r *auditLogRepoStub) TruncateAll(_ context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = nil
	return nil
}

func (r *auditLogRepoStub) DeleteBefore(_ context.Context, _ time.Time, _ int) (int64, error) {
	return 0, nil
}

func (r *auditLogRepoStub) snapshot() []*service.AuditLog {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*service.AuditLog, len(r.logs))
	copy(out, r.logs)
	return out
}

func newTestAuditService() (*service.AuditLogService, *auditLogRepoStub) {
	repo := &auditLogRepoStub{}
	svc := service.NewAuditLogService(repo, nil)
	svc.Start()
	return svc, repo
}

type trackingReadCloser struct {
	io.Reader
	closed bool
}

func (t *trackingReadCloser) Close() error {
	t.closed = true
	return nil
}

func TestDeriveAuditAction(t *testing.T) {
	cases := []struct {
		method string
		path   string
		want   string
	}{
		{"PUT", "/api/v1/admin/accounts/:id", "admin.accounts.update"},
		{"POST", "/api/v1/admin/accounts", "admin.accounts.create"},
		{"DELETE", "/api/v1/admin/backups/:id", "admin.backups.delete"},
		{"GET", "/api/v1/admin/users/:id/api-keys", "admin.users.api_keys.read"},
		{"POST", "/api/v1/admin/redeem-codes/batch", "admin.redeem_codes.batch.create"},
	}
	for _, tc := range cases {
		if got := deriveAuditAction(tc.method, tc.path); got != tc.want {
			t.Fatalf("deriveAuditAction(%q, %q) = %q, want %q", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestAuditLogMiddleware_WriteRequestRecordsActorAuthMethodRequestIDAndRedactedBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, repo := newTestAuditService()

	r := gin.New()
	r.Use(RequestLogger())
	r.Use(func(c *gin.Context) {
		c.Set(string(ContextKeyUser), AuthSubject{UserID: 42, Concurrency: 5})
		c.Set(string(ContextKeyUserRole), service.RoleAdmin)
		c.Set(ContextKeyAuthEmail, "admin@example.com")
		c.Set("auth_method", service.AuditAuthMethodJWT)
		c.Next()
	})
	r.Use(gin.HandlerFunc(NewAuditLogMiddleware(svc)))

	var handlerSawBody string
	r.PUT("/api/v1/admin/groups/:id", func(c *gin.Context) {
		b, err := io.ReadAll(c.Request.Body)
		if err != nil {
			t.Fatalf("read body in handler: %v", err)
		}
		handlerSawBody = string(b)
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	payload := `{"name":"vip-group","api_key":"sk-super-secret-1234567890","provider_key":"stripe"}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/groups/99?token=tok_secret&page=1", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer eyJhbGciOiJIUzI1NiJ9.abcdef123456")
	req.Header.Set("X-Request-ID", "req-ac09-001")
	req.Header.Set("User-Agent", "audit-test-agent/1.0")
	rec := httptest.NewRecorder()

	r.ServeHTTP(rec, req)
	svc.Stop()

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if handlerSawBody != payload {
		t.Fatalf("handler received body %q, want %q", handlerSawBody, payload)
	}

	logs := repo.snapshot()
	if len(logs) != 1 {
		t.Fatalf("expected 1 audit log, got %d", len(logs))
	}
	got := logs[0]
	if got.ActorUserID == nil || *got.ActorUserID != 42 {
		t.Fatalf("ActorUserID = %v, want 42", got.ActorUserID)
	}
	if got.ActorEmail != "admin@example.com" {
		t.Fatalf("ActorEmail = %q, want admin@example.com", got.ActorEmail)
	}
	if got.ActorRole != service.RoleAdmin {
		t.Fatalf("ActorRole = %q, want admin", got.ActorRole)
	}
	if got.AuthMethod != service.AuditAuthMethodJWT {
		t.Fatalf("AuthMethod = %q, want jwt", got.AuthMethod)
	}
	if got.Action != "admin.groups.update" {
		t.Fatalf("Action = %q, want admin.groups.update", got.Action)
	}
	if got.RequestID != "req-ac09-001" {
		t.Fatalf("RequestID = %q, want req-ac09-001", got.RequestID)
	}
	if got.StatusCode != http.StatusOK {
		t.Fatalf("StatusCode = %d, want 200", got.StatusCode)
	}
	if strings.Contains(got.RequestBody, "sk-super-secret-1234567890") {
		t.Fatalf("RequestBody leaked api_key: %s", got.RequestBody)
	}
	if !strings.Contains(got.RequestBody, `"provider_key":"stripe"`) {
		t.Fatalf("RequestBody should preserve provider_key: %s", got.RequestBody)
	}
	if !strings.HasPrefix(got.CredentialMasked, "Bearer eyJhbG****3456") {
		t.Fatalf("CredentialMasked = %q, want masked bearer", got.CredentialMasked)
	}
	if got.Extra == nil {
		t.Fatal("expected Extra to contain params and query")
	}
	if params, ok := got.Extra["params"].(map[string]string); !ok || params["id"] != "99" {
		t.Fatalf("Extra[params] = %#v, want id=99", got.Extra["params"])
	}
	if q, _ := got.Extra["query"].(string); strings.Contains(q, "tok_secret") {
		t.Fatalf("Extra[query] leaked token: %q", q)
	}
}

func TestAuditLogMiddleware_FallsBackToClientRequestID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, repo := newTestAuditService()

	r := gin.New()
	r.Use(ClientRequestID())
	r.Use(gin.HandlerFunc(NewAuditLogMiddleware(svc)))
	r.POST("/api/v1/admin/groups", func(c *gin.Context) {
		c.Status(http.StatusCreated)
	})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/groups", strings.NewReader(`{"name":"g1"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), ctxkey.ClientRequestID, "client-req-123"))
	r.ServeHTTP(httptest.NewRecorder(), req)
	svc.Stop()

	logs := repo.snapshot()
	if len(logs) != 1 {
		t.Fatalf("expected 1 audit log, got %d", len(logs))
	}
	if logs[0].RequestID != "client-req-123" {
		t.Fatalf("RequestID = %q, want client-req-123", logs[0].RequestID)
	}
}

func TestAuditLogMiddleware_BoundedCaptureRestoresFullBodyAndClosesOriginal(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("oversized json body restored in full and original closed", func(t *testing.T) {
		svc, repo := newTestAuditService()
		r := gin.New()
		r.Use(gin.HandlerFunc(NewAuditLogMiddleware(svc)))

		var handlerPayload []byte
		r.POST("/api/v1/admin/accounts/data", func(c *gin.Context) {
			var err error
			handlerPayload, err = io.ReadAll(c.Request.Body)
			if err != nil {
				t.Fatalf("handler ReadAll failed: %v", err)
			}
			if err := c.Request.Body.Close(); err != nil {
				t.Fatalf("handler Close failed: %v", err)
			}
			c.Status(http.StatusOK)
		})

		big := append([]byte(`{"data":"`), bytes.Repeat([]byte("x"), service.AuditRequestBodyCaptureLimit+1024)...)
		big = append(big, []byte(`"}`)...)
		tracker := &trackingReadCloser{Reader: bytes.NewReader(big)}

		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/data", nil)
		req.Body = tracker
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(httptest.NewRecorder(), req)
		svc.Stop()

		if !bytes.Equal(handlerPayload, big) {
			t.Fatalf("handler received %d bytes, want full %d bytes", len(handlerPayload), len(big))
		}
		if !tracker.closed {
			t.Fatal("expected original request body Close() to be delegated")
		}
		logs := repo.snapshot()
		if len(logs) != 1 {
			t.Fatalf("expected 1 audit log, got %d", len(logs))
		}
		wantPlaceholder := "<body omitted: exceeds 262144 bytes>"
		if logs[0].RequestBody != wantPlaceholder {
			t.Fatalf("RequestBody = %q, want %q", logs[0].RequestBody, wantPlaceholder)
		}
	})

	t.Run("non-json body omitted and restored in full", func(t *testing.T) {
		svc, repo := newTestAuditService()
		r := gin.New()
		r.Use(gin.HandlerFunc(NewAuditLogMiddleware(svc)))

		var handlerSaw string
		r.POST("/api/v1/admin/accounts", func(c *gin.Context) {
			b, _ := io.ReadAll(c.Request.Body)
			_ = c.Request.Body.Close()
			handlerSaw = string(b)
			c.Status(http.StatusCreated)
		})

		rawForm := "username=admin&password=super-secret-value"
		tracker := &trackingReadCloser{Reader: strings.NewReader(rawForm)}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts", nil)
		req.Body = tracker
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.ServeHTTP(httptest.NewRecorder(), req)
		svc.Stop()

		if handlerSaw != rawForm {
			t.Fatalf("handler received %q, want %q", handlerSaw, rawForm)
		}
		if !tracker.closed {
			t.Fatal("expected original request body Close() to be delegated")
		}
		logs := repo.snapshot()
		if len(logs) != 1 {
			t.Fatalf("expected 1 audit log, got %d", len(logs))
		}
		if strings.Contains(logs[0].RequestBody, "super-secret-value") {
			t.Fatalf("non-json body leaked secret: %q", logs[0].RequestBody)
		}
		if !strings.HasPrefix(logs[0].RequestBody, "<non-json body omitted:") {
			t.Fatalf("RequestBody = %q, want non-json omitted placeholder", logs[0].RequestBody)
		}
	})
}

func TestAuditLogMiddleware_RefreshSuccessSkippedAndFailureRecorded(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, repo := newTestAuditService()

	r := gin.New()
	r.Use(gin.HandlerFunc(NewAuditLogMiddleware(svc)))
	r.POST("/api/v1/auth/refresh", func(c *gin.Context) {
		if c.GetHeader("X-Fail") == "1" {
			c.Status(http.StatusUnauthorized)
			return
		}
		c.Status(http.StatusOK)
	})

	reqOK := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", strings.NewReader(`{"refresh_token":"rt-1"}`))
	reqOK.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(httptest.NewRecorder(), reqOK)

	reqFail := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", strings.NewReader(`{"refresh_token":"rt-bad"}`))
	reqFail.Header.Set("Content-Type", "application/json")
	reqFail.Header.Set("X-Fail", "1")
	r.ServeHTTP(httptest.NewRecorder(), reqFail)
	svc.Stop()

	logs := repo.snapshot()
	if len(logs) != 1 {
		t.Fatalf("expected only failed refresh to be audited, got %d logs", len(logs))
	}
	if logs[0].Action != service.AuditActionTokenRefresh || logs[0].StatusCode != http.StatusUnauthorized {
		t.Fatalf("unexpected log: action=%q status=%d", logs[0].Action, logs[0].StatusCode)
	}
	if strings.Contains(logs[0].RequestBody, "rt-bad") {
		t.Fatalf("refresh_token leaked in audit body: %s", logs[0].RequestBody)
	}
}

func TestAuditLogMiddleware_ContextOverridesAndSkip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, repo := newTestAuditService()

	r := gin.New()
	r.Use(gin.HandlerFunc(NewAuditLogMiddleware(svc)))
	r.POST("/api/v1/auth/login", func(c *gin.Context) {
		SetAuditActor(c, 77, "login-user@example.com")
		SetAuditAction(c, "auth.login.custom")
		c.Status(http.StatusOK)
	})
	r.POST("/api/v1/admin/skipped", func(c *gin.Context) {
		SkipAudit(c)
		c.Status(http.StatusOK)
	})

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/admin/skipped", nil))
	svc.Stop()

	logs := repo.snapshot()
	if len(logs) != 1 {
		t.Fatalf("expected 1 audit log, got %d", len(logs))
	}
	if logs[0].ActorUserID == nil || *logs[0].ActorUserID != 77 || logs[0].ActorEmail != "login-user@example.com" {
		t.Fatalf("unexpected actor override: id=%v email=%q", logs[0].ActorUserID, logs[0].ActorEmail)
	}
	if logs[0].Action != "auth.login.custom" {
		t.Fatalf("Action = %q, want auth.login.custom", logs[0].Action)
	}
}

func TestAuditLogMiddleware_SetAuditExtraAllowlistAndTruncation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, repo := newTestAuditService()

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(string(ContextKeyUser), AuthSubject{UserID: 77})
		c.Set(string(ContextKeyUserRole), service.RoleAdmin)
		c.Next()
	})
	r.Use(gin.HandlerFunc(NewAuditLogMiddleware(svc)))
	r.PUT("/api/v1/admin/groups/:id", func(c *gin.Context) {
		SetAuditExtra(nil, map[string]any{"result": "ignored"})
		SetAuditExtra(c, map[string]any{
			"result":                    "initial",
			"config_version":            int64(9),
			"blocking_latest_turn_only": true,
			"token":                     "audit-canary-secret",
			"raw_prompt":                "audit-canary-prompt",
			"nested":                    map[string]any{"unsafe": true},
		})
		SetAuditExtra(c, map[string]any{
			"result":     "failed",
			"error_code": "  " + strings.Repeat("a", 160) + "  ",
		})
		c.JSON(http.StatusConflict, gin.H{"ok": false})
	})

	req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/groups/9", strings.NewReader(`{"name":"g"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(httptest.NewRecorder(), req)
	svc.Stop()

	logs := repo.snapshot()
	if len(logs) != 1 {
		t.Fatalf("expected 1 audit log, got %d", len(logs))
	}
	extra := logs[0].Extra
	if extra["result"] != "failed" {
		t.Fatalf("Extra[result] = %#v, want failed", extra["result"])
	}
	if extra["config_version"] != int64(9) {
		t.Fatalf("Extra[config_version] = %#v, want 9", extra["config_version"])
	}
	if extra["blocking_latest_turn_only"] != true {
		t.Fatalf("Extra[blocking_latest_turn_only] = %#v, want true", extra["blocking_latest_turn_only"])
	}
	if code, _ := extra["error_code"].(string); len([]rune(code)) != 128 {
		t.Fatalf("Extra[error_code] rune len = %d, want 128", len([]rune(code)))
	}
	for _, forbidden := range []string{"token", "raw_prompt", "nested"} {
		if _, exists := extra[forbidden]; exists {
			t.Fatalf("Extra must not accept non-allowlisted or non-scalar key %q", forbidden)
		}
	}
}

func TestPasskeyLoginAuditUsesCanonicalLoginActionAndOmitsCredentialBody(t *testing.T) {
	loginRoute := "POST /api/v1/auth/passkey/login/finish"
	registerRoute := "POST /api/v1/user/passkeys/register/finish"
	if auditActionOverrides[loginRoute] != service.AuditActionLogin {
		t.Fatalf("auditActionOverrides[%q] = %q, want %q", loginRoute, auditActionOverrides[loginRoute], service.AuditActionLogin)
	}
	if _, ok := auditBodyOmittedRoutes[loginRoute]; !ok {
		t.Fatalf("%q must be in auditBodyOmittedRoutes", loginRoute)
	}
	if _, ok := auditBodyOmittedRoutes[registerRoute]; !ok {
		t.Fatalf("%q must be in auditBodyOmittedRoutes", registerRoute)
	}

	gin.SetMode(gin.TestMode)
	svc, repo := newTestAuditService()

	r := gin.New()
	r.Use(gin.HandlerFunc(NewAuditLogMiddleware(svc)))
	r.POST("/api/v1/auth/passkey/login/finish", func(c *gin.Context) {
		SetAuditActor(c, 88, "passkey-user@example.com")
		c.Set("auth_method", service.AuditAuthMethodPasskey)
		c.Status(http.StatusOK)
	})
	r.POST("/api/v1/user/passkeys/register/finish", func(c *gin.Context) {
		SetAuditActor(c, 88, "passkey-user@example.com")
		c.Status(http.StatusOK)
	})

	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/passkey/login/finish", strings.NewReader(`{"session_token":"tok","credential":{"id":"secret-cred-assertion"}}`))
	loginReq.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(httptest.NewRecorder(), loginReq)

	regReq := httptest.NewRequest(http.MethodPost, "/api/v1/user/passkeys/register/finish", strings.NewReader(`{"session_token":"tok","credential":{"id":"secret-cred-attestation"}}`))
	regReq.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(httptest.NewRecorder(), regReq)
	svc.Stop()

	logs := repo.snapshot()
	if len(logs) != 2 {
		t.Fatalf("expected 2 audit logs, got %d", len(logs))
	}
	loginLog := logs[0]
	if loginLog.Action != service.AuditActionLogin {
		t.Fatalf("login Action = %q, want %q", loginLog.Action, service.AuditActionLogin)
	}
	if loginLog.ActorUserID == nil || *loginLog.ActorUserID != 88 || loginLog.ActorEmail != "passkey-user@example.com" {
		t.Fatalf("unexpected login actor: id=%v email=%q", loginLog.ActorUserID, loginLog.ActorEmail)
	}
	if loginLog.AuthMethod != service.AuditAuthMethodPasskey {
		t.Fatalf("login AuthMethod = %q, want %q", loginLog.AuthMethod, service.AuditAuthMethodPasskey)
	}
	if strings.Contains(loginLog.RequestBody, "secret-cred-assertion") {
		t.Fatalf("login RequestBody leaked credential payload: %s", loginLog.RequestBody)
	}
	if strings.Contains(logs[1].RequestBody, "secret-cred-attestation") {
		t.Fatalf("register RequestBody leaked credential payload: %s", logs[1].RequestBody)
	}
}

// MCP OAuth 是机器凭证：只读工具同样可以批量读取邮箱等数据，必须全部入审计并带上 grant。
func TestAuditRecordsEveryMCPOAuthReadWithGrant(t *testing.T) {
	gin.SetMode(gin.TestMode)
	auditService, repository := newTestAuditService()

	for _, authMethod := range []string{service.AuditAuthMethodMCPOAuth, ""} {
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Set(string(ContextKeyUser), AuthSubject{UserID: 77})
			c.Set(string(ContextKeyUserRole), service.RoleAdmin)
			if authMethod != "" {
				c.Set("auth_method", authMethod)
				SetAuditExtra(c, map[string]any{"mcp_grant_id": "grant-1", "mcp_tool": "admin_list_users"})
			}
			c.Next()
		})
		router.Use(gin.HandlerFunc(NewAuditLogMiddleware(auditService)))
		router.GET("/api/v1/admin/users", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"items": []any{}}) })
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/admin/users?search=a", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", recorder.Code)
		}
	}
	auditService.Stop()

	logs := repository.snapshot()
	if len(logs) != 1 {
		t.Fatalf("expected 1 audit log (browser reads stay outside the audit log), got %d", len(logs))
	}
	if logs[0].AuthMethod != service.AuditAuthMethodMCPOAuth {
		t.Fatalf("AuthMethod = %q, want %q", logs[0].AuthMethod, service.AuditAuthMethodMCPOAuth)
	}
	if logs[0].Action != "admin.users.read" {
		t.Fatalf("Action = %q, want %q", logs[0].Action, "admin.users.read")
	}
	if logs[0].Extra["mcp_grant_id"] != "grant-1" {
		t.Fatalf("Extra[mcp_grant_id] = %#v, want grant-1", logs[0].Extra["mcp_grant_id"])
	}
	if logs[0].Extra["mcp_tool"] != "admin_list_users" {
		t.Fatalf("Extra[mcp_tool] = %#v, want admin_list_users", logs[0].Extra["mcp_tool"])
	}
}
