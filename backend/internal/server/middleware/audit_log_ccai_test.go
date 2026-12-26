package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestAuditLogCCAI_BodyOmittedRoutes 覆盖 V08-AC10 与 tech-design §3.3 全部 CCAI/V06/V07
// 凭据类路由：确认请求体整体不入库（固定占位符），同时 handler 仍能读取完整原始请求体。
func TestAuditLogCCAI_BodyOmittedRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)

	routes := []struct {
		method   string
		template string
		target   string
		payload  string
	}{
		{http.MethodPost, "/api/v1/admin/accounts/models/sync-upstream-preview", "/api/v1/admin/accounts/models/sync-upstream-preview", `{"api_key":"preview-secret","model_mapping":{"source":"preview-secret"}}`},
		// V08 Passkey 凭证载荷
		{http.MethodPost, "/api/v1/auth/passkey/login/finish", "/api/v1/auth/passkey/login/finish", `{"session_token":"tok","credential":{"id":"passkey-login-secret-14"}}`},
		{http.MethodPost, "/api/v1/user/passkeys/register/finish", "/api/v1/user/passkeys/register/finish", `{"session_token":"tok","credential":{"id":"passkey-register-secret-15"}}`},
		// V06/V07 新增
		{http.MethodPost, "/api/v1/admin/openai/create-from-codex-pat", "/api/v1/admin/openai/create-from-codex-pat", `{"pat":"codex-pat-secret-01"}`},
		{http.MethodPost, "/api/v1/admin/accounts/import/codex-session", "/api/v1/admin/accounts/import/codex-session", `{"auth_json":"{\"access_token\":\"codex-session-secret-02\"}"}`},
		{http.MethodPost, "/api/v1/admin/grok/sso-to-oauth", "/api/v1/admin/grok/sso-to-oauth", `{"sso":"grok-sso-secret-03"}`},
		{http.MethodPost, "/api/v1/admin/grok/oauth/exchange-code", "/api/v1/admin/grok/oauth/exchange-code", `{"code":"grok-code-secret-04"}`},
		{http.MethodPost, "/api/v1/admin/grok/oauth/refresh-token", "/api/v1/admin/grok/oauth/refresh-token", `{"refresh_token":"grok-rt-secret-05"}`},
		{http.MethodPost, "/api/v1/admin/grok/oauth/create-from-oauth", "/api/v1/admin/grok/oauth/create-from-oauth", `{"access_token":"grok-at-secret-06"}`},
		{http.MethodPut, "/api/v1/admin/backups/image-storage", "/api/v1/admin/backups/image-storage", `{"access_key_id":"AKIA-SECRET-07","secret_access_key":"s3-secret-07"}`},
		{http.MethodPost, "/api/v1/admin/backups/image-storage/test", "/api/v1/admin/backups/image-storage/test", `{"access_key_id":"AKIA-SECRET-08","secret_access_key":"s3-secret-08"}`},
		{http.MethodPut, "/api/v1/admin/settings/web-search-emulation", "/api/v1/admin/settings/web-search-emulation", `{"providers":[{"type":"tavily","api_key":"tvly-secret-09"}]}`},
		{http.MethodPost, "/api/v1/admin/settings/web-search-emulation/test", "/api/v1/admin/settings/web-search-emulation/test", `{"type":"brave","api_key":"brave-secret-10"}`},
		// CCAI 既有
		{http.MethodPut, "/api/v1/admin/ops/ai-analysis/config", "/api/v1/admin/ops/ai-analysis/config", `{"api_key":"ops-ai-secret-11"}`},
		{http.MethodPut, "/api/v1/admin/ops/email-notification/config", "/api/v1/admin/ops/email-notification/config", `{"smtp_password":"smtp-secret-12"}`},
		{http.MethodPost, "/api/v1/admin/upstream-wallets/:id/accounts", "/api/v1/admin/upstream-wallets/15/accounts", `{"credential":"wallet-cred-secret-13"}`},
		// 提示词审计（V08-T28）
		{http.MethodPut, "/api/v1/admin/prompt-audit/config", "/api/v1/admin/prompt-audit/config", `{"endpoints":[{"token":"prompt-audit-secret-14"}]}`},
		{http.MethodPost, "/api/v1/admin/prompt-audit/endpoints/probe", "/api/v1/admin/prompt-audit/endpoints/probe", `{"endpoint":{"token":"prompt-audit-secret-15"}}`},
		{http.MethodDelete, "/api/v1/admin/prompt-audit/events/:id", "/api/v1/admin/prompt-audit/events/101", `{}`},
		{http.MethodPost, "/api/v1/admin/prompt-audit/events/batch-delete", "/api/v1/admin/prompt-audit/events/batch-delete", `{"ids":[1,2]}`},
		{http.MethodPost, "/api/v1/admin/prompt-audit/events/delete-preview", "/api/v1/admin/prompt-audit/events/delete-preview", `{"keyword":"secret"}`},
		{http.MethodPost, "/api/v1/admin/prompt-audit/events/delete-by-filter", "/api/v1/admin/prompt-audit/events/delete-by-filter", `{"confirmation_token":"confirm-secret-16","confirm":true}`},
	}

	// 确保测试表与 auditBodyOmittedRoutes 一一对应，防止漏测或漂移。
	if len(routes) != len(auditBodyOmittedRoutes) {
		t.Fatalf("test cases (%d) != auditBodyOmittedRoutes (%d)", len(routes), len(auditBodyOmittedRoutes))
	}

	for _, tc := range routes {
		t.Run(tc.method+" "+tc.template, func(t *testing.T) {
			svc, repo := newTestAuditService()
			r := gin.New()
			r.Use(gin.HandlerFunc(NewAuditLogMiddleware(svc)))

			var handlerSaw string
			r.Handle(tc.method, tc.template, func(c *gin.Context) {
				b, _ := io.ReadAll(c.Request.Body)
				handlerSaw = string(b)
				c.Status(http.StatusOK)
			})

			req := httptest.NewRequest(tc.method, tc.target, strings.NewReader(tc.payload))
			req.Header.Set("Content-Type", "application/json")
			r.ServeHTTP(httptest.NewRecorder(), req)
			svc.Stop()

			if handlerSaw != tc.payload {
				t.Fatalf("handler received body %q, want %q", handlerSaw, tc.payload)
			}
			logs := repo.snapshot()
			if len(logs) != 1 {
				t.Fatalf("expected 1 audit log, got %d", len(logs))
			}
			if logs[0].RequestBody != "<credential-bearing body omitted>" {
				t.Fatalf("RequestBody = %q, want <credential-bearing body omitted>", logs[0].RequestBody)
			}
		})
	}
}

// TestAuditLogCCAI_SensitiveReads 覆盖 V08-AC11 与 tech-design §3.3 全部敏感 GET 读取。
func TestAuditLogCCAI_SensitiveReads(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		template   string
		target     string
		wantAction string
	}{
		{"/api/v1/admin/accounts/data", "/api/v1/admin/accounts/data", "admin.accounts.export"},
		{"/api/v1/admin/proxies/data", "/api/v1/admin/proxies/data", "admin.proxies.export"},
		{"/api/v1/admin/redeem-codes/export", "/api/v1/admin/redeem-codes/export", "admin.redeem_codes.export"},
		{"/api/v1/admin/backups/:id/download-url", "/api/v1/admin/backups/bk-1/download-url", "admin.backups.download"},
		{"/api/v1/admin/settings/admin-api-key", "/api/v1/admin/settings/admin-api-key", "admin.admin_api_key.read"},
		{"/api/v1/admin/users/:id/api-keys", "/api/v1/admin/users/7/api-keys", "admin.users.api_keys.read"},
		{"/api/v1/admin/groups/:id/api-keys", "/api/v1/admin/groups/3/api-keys", "admin.groups.api_keys.read"},
		{"/api/v1/admin/backups/s3-config", "/api/v1/admin/backups/s3-config", "admin.backups.s3_config.read"},
		// CCAI 补充 4 条（V08-AC11）
		{"/api/v1/admin/finance/exports/:job_id/download", "/api/v1/admin/finance/exports/job-42/download", "admin.finance.export.download"},
		{"/api/v1/admin/ops/unified-errors/export", "/api/v1/admin/ops/unified-errors/export", "admin.ops.unified_errors.export"},
		{"/api/v1/admin/accounts/:id/finance/profile", "/api/v1/admin/accounts/18/finance/profile", "admin.accounts.finance_profile.read"},
		{"/api/v1/admin/backups/image-storage", "/api/v1/admin/backups/image-storage", "admin.backups.image_storage.read"},
	}

	if len(cases) != len(auditSensitiveReads) {
		t.Fatalf("test cases (%d) != auditSensitiveReads (%d)", len(cases), len(auditSensitiveReads))
	}

	for _, tc := range cases {
		t.Run(tc.template, func(t *testing.T) {
			svc, repo := newTestAuditService()
			r := gin.New()
			r.Use(gin.HandlerFunc(NewAuditLogMiddleware(svc)))
			r.GET(tc.template, func(c *gin.Context) {
				c.Status(http.StatusOK)
			})

			r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, tc.target, nil))
			svc.Stop()

			logs := repo.snapshot()
			if len(logs) != 1 {
				t.Fatalf("expected 1 audit log for sensitive GET %s, got %d", tc.template, len(logs))
			}
			if logs[0].Action != tc.wantAction {
				t.Fatalf("Action = %q, want %q", logs[0].Action, tc.wantAction)
			}
		})
	}
}

// TestAuditLogCCAI_ActionOverrides 覆盖 tech-design §3.3 新增的 CCAI 动作名映射。
func TestAuditLogCCAI_ActionOverrides(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		method     string
		template   string
		target     string
		wantAction string
	}{
		{http.MethodPost, "/api/v1/admin/accounts/models/sync-upstream-preview", "/api/v1/admin/accounts/models/sync-upstream-preview", "admin.accounts.models.preview"},
		{http.MethodPost, "/api/v1/admin/finance/backfill/run", "/api/v1/admin/finance/backfill/run", "admin.finance.backfill.run"},
		{http.MethodPost, "/api/v1/admin/finance/initialization/apply", "/api/v1/admin/finance/initialization/apply", "admin.finance.initialization.apply"},
		{http.MethodPost, "/api/v1/admin/finance/settlements/:id/reallocate", "/api/v1/admin/finance/settlements/99/reallocate", "admin.finance.settlement.reallocate"},
		{http.MethodPost, "/api/v1/admin/ops/system-logs/cleanup", "/api/v1/admin/ops/system-logs/cleanup", "admin.ops.system_logs.cleanup"},
	}

	for _, tc := range cases {
		t.Run(tc.method+" "+tc.template, func(t *testing.T) {
			svc, repo := newTestAuditService()
			r := gin.New()
			r.Use(gin.HandlerFunc(NewAuditLogMiddleware(svc)))
			r.Handle(tc.method, tc.template, func(c *gin.Context) {
				c.Status(http.StatusOK)
			})

			r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, tc.target, nil))
			svc.Stop()

			logs := repo.snapshot()
			if len(logs) != 1 {
				t.Fatalf("expected 1 audit log, got %d", len(logs))
			}
			if logs[0].Action != tc.wantAction {
				t.Fatalf("Action = %q, want %q", logs[0].Action, tc.wantAction)
			}
		})
	}
}

// TestAuditLogCCAI_OrdinaryGetAndGatewayErrorNotAudited 覆盖 V08-AC12：
// 普通 GET（如 /api/v1/admin/users）不写审计；网关路由（不挂载审计中间件）502 不写审计。
func TestAuditLogCCAI_OrdinaryGetAndGatewayErrorNotAudited(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc, repo := newTestAuditService()

	r := gin.New()
	admin := r.Group("/api/v1/admin")
	admin.Use(gin.HandlerFunc(NewAuditLogMiddleware(svc)))
	admin.GET("/users", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	// 网关路由不挂审计中间件，502 只进 ops_error_logs，不写 audit_logs。
	r.POST("/v1/messages", func(c *gin.Context) {
		c.Status(http.StatusBadGateway)
	})

	recGet := httptest.NewRecorder()
	r.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/api/v1/admin/users", nil))
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/admin/users status = %d, want 200", recGet.Code)
	}

	recGW := httptest.NewRecorder()
	r.ServeHTTP(recGW, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude"}`)))
	if recGW.Code != http.StatusBadGateway {
		t.Fatalf("POST /v1/messages status = %d, want 502", recGW.Code)
	}

	svc.Stop()

	if logs := repo.snapshot(); len(logs) != 0 {
		t.Fatalf("expected 0 audit logs for ordinary GET and gateway 502, got %d", len(logs))
	}
}

// TestAuditLogCCAI_NoNonExistentMainRoutes 确认 main 中不存在的上游路由未混入动作表，且提示词审计路由已登记。
func TestAuditLogCCAI_NoNonExistentMainRoutes(t *testing.T) {
	if _, ok := auditSensitiveReads["GET /api/v1/admin/data-management/s3/config"]; ok {
		t.Fatal("unexpected non-existent route GET /api/v1/admin/data-management/s3/config in auditSensitiveReads")
	}
	if got := auditActionOverrides["POST /api/v1/admin/accounts/batch-delete"]; got != "admin.accounts.batch_delete" {
		t.Fatalf("batch-delete audit action = %q", got)
	}
	// V09-AC223: the two proxy-restore routes must not fall back to the generic
	// path-derived verb (create), which would hide a binding reset in the log.
	expectedProxyRestore := map[string]string{
		"POST /api/v1/admin/accounts/:id/proxy/restore":   "admin.accounts.proxy.restore",
		"POST /api/v1/admin/proxies/:id/restore-accounts": "admin.proxies.accounts.restore",
	}
	for route, action := range expectedProxyRestore {
		if got := auditActionOverrides[route]; got != action {
			t.Fatalf("auditActionOverrides[%q] = %q, want %q", route, got, action)
		}
	}
	expectedPromptAudit := map[string]string{
		"PUT /api/v1/admin/prompt-audit/config":                   "admin.prompt_audit.config.update",
		"POST /api/v1/admin/prompt-audit/endpoints/probe":         "admin.prompt_audit.endpoint.probe",
		"DELETE /api/v1/admin/prompt-audit/events/:id":            "admin.prompt_audit.event.delete",
		"POST /api/v1/admin/prompt-audit/events/batch-delete":     "admin.prompt_audit.events.batch_delete",
		"POST /api/v1/admin/prompt-audit/events/delete-preview":   "admin.prompt_audit.events.delete_preview",
		"POST /api/v1/admin/prompt-audit/events/delete-by-filter": "admin.prompt_audit.events.filter_delete",
	}
	for route, action := range expectedPromptAudit {
		if got := auditActionOverrides[route]; got != action {
			t.Fatalf("auditActionOverrides[%q] = %q, want %q", route, got, action)
		}
		if _, ok := auditBodyOmittedRoutes[route]; !ok {
			t.Fatalf("expected %q in auditBodyOmittedRoutes", route)
		}
	}
}
