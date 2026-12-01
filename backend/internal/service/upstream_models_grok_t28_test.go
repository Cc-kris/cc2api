//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGrokCatalogConfiguredOAuthRelay(t *testing.T) {
	account := grokOAuthModelSyncTestAccount("https://models.example.invalid/openai/v1")
	account.Credentials["header_override_enabled"] = true
	account.Credentials["header_overrides"] = map[string]any{
		"x-userid": "synthetic-identity", "x-email": "synthetic-address",
		"x-grok-client-version": "synthetic-version", "x-xai-token-auth": "synthetic-marker",
		"x-tenant": "synthetic-tenant",
	}
	upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: http.StatusOK,
		Body: io.NopCloser(strings.NewReader(`{"data":[
			{"model":"models/Case-Sensitive","modelId":"ignored-camel","model_id":"ignored-snake","id":"ignored-id","name":"ignored-name"},
			{"modelId":"case-sensitive","model_id":"ignored-snake"},
			{"_meta":{"model_id":"From-Metadata"},"name":"ignored-name"},
			{"id":"oauth-access-token"},{"id":"https://models.example.invalid/secret-path"}],
			"models":["Case-Sensitive",{"name":"compat-name"}]}`)),
	}}
	svc := &AccountTestService{cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, grokTokenProvider: NewGrokTokenProvider(nil, nil)}
	models, err := svc.FetchUpstreamSupportedModels(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, []string{"Case-Sensitive", "From-Metadata", "case-sensitive", "compat-name"}, models)
	req := upstream.lastReq
	require.Equal(t, http.MethodGet, req.Method)
	require.Equal(t, "https://models.example.invalid/openai/v1/models", req.URL.String())
	require.Equal(t, "Bearer oauth-access-token", req.Header.Get("Authorization"))
	require.Equal(t, "synthetic-tenant", getHeaderRaw(req.Header, "x-tenant"))
	for _, header := range []string{"X-UserID", "X-Email", "X-Grok-Client-Version", "X-Grok-Client-Identifier", "X-Grok-Client-Mode", "X-XAI-Token-Auth", "User-Agent"} {
		require.Empty(t, getHeaderRaw(req.Header, header), header)
	}
	require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
}

func TestGrokCatalogRejectsInvalidBaseBeforeCredentialLookup(t *testing.T) {
	svc := &AccountTestService{cfg: upstreamModelSyncTestConfig()}
	for _, base := range []string{
		"unparseable-configured-origin", "https://models.example.invalid/v1?",
		"https://models.example.invalid/v1?key=fixture", "https://models.example.invalid/v1#fragment",
		"https://name:fixture@models.example.invalid/v1", "https://cli-chat-proxy.grok.com:8443/v1",
	} {
		t.Run(base, func(t *testing.T) {
			for _, account := range []*Account{
				grokOAuthModelSyncTestAccount(base),
				{Platform: PlatformGrok, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": base}},
			} {
				req, err := svc.buildGrokUpstreamModelsRequest(context.Background(), account)
				require.Nil(t, req)
				require.EqualError(t, err, "Invalid Grok base URL")
				require.ErrorIs(t, err, errGrokCatalogInvalidModelsURL)
			}
		})
	}
	svc.cfg.Security.URLAllowlist.Enabled = true
	svc.cfg.Security.URLAllowlist.UpstreamHosts = []string{"another.example.invalid"}
	_, err := svc.buildGrokUpstreamModelsRequest(context.Background(), grokOAuthModelSyncTestAccount("https://models.example.invalid/v1"))
	require.ErrorIs(t, err, errGrokCatalogInvalidModelsURL)
}

func TestGrokCatalogDoesNotAttestPartialOrRedirectResponses(t *testing.T) {
	for _, status := range []int{http.StatusPartialContent, http.StatusFound} {
		upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: status,
			Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"grok-4.6"}]}`)),
		}}
		svc := &AccountTestService{cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, grokTokenProvider: NewGrokTokenProvider(nil, nil)}
		models, err := svc.FetchUpstreamSupportedModels(context.Background(), grokOAuthModelSyncTestAccount(""))
		require.Empty(t, models)
		var syncErr *UpstreamModelSyncError
		require.ErrorAs(t, err, &syncErr)
		require.Equal(t, status, syncErr.StatusCode)
		require.Len(t, upstream.requests, 1)
		require.True(t, HTTPUpstreamRedirectsDisabled(upstream.lastReq.Context()))
	}
}

func TestGrokCatalogPreviewDoesNotWriteSuccessfulOrForbiddenObservation(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			account := grokOAuthModelSyncTestAccount("") // token is unexpired; this exercises catalog writes, not refresh writes
			account.Extra = map[string]any{
				grokObservedModelsExtraKey: map[string]any{"models": []any{"grok-4.6"}, "fetched_at": "2026-10-25T03:00:00Z"},
				"unrelated":                "keep",
			}
			before := cloneGrokCatalogMemoryAccount(account)
			repo := newGrokCatalogMemoryRepo(account)
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: status,
				Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"grok-4.7"}]}`)),
			}}
			svc := &AccountTestService{cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, accountRepo: repo, grokTokenProvider: NewGrokTokenProvider(repo, nil)}
			models, err := svc.FetchUpstreamSupportedModels(t.Context(), account)
			if status == http.StatusOK {
				require.NoError(t, err)
				require.Equal(t, []string{"grok-4.7"}, models)
			} else {
				var syncErr *UpstreamModelSyncError
				require.ErrorAs(t, err, &syncErr)
				require.Equal(t, status, syncErr.StatusCode)
				require.Empty(t, models)
			}
			require.Len(t, upstream.requests, 1)
			require.Equal(t, before, account)
			require.Equal(t, before, repo.account)
			require.Zero(t, repo.casCalls+repo.guardedCalls+repo.updateExtraCalls)
		})
	}
}

func TestGrokCatalogSyncErrorsKeepCauseOutOfText(t *testing.T) {
	cause := errors.New("GET https://models.example.invalid/private-fixture: transport failure")
	upstream := &httpUpstreamRecorder{err: cause}
	svc := &AccountTestService{cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, grokTokenProvider: NewGrokTokenProvider(nil, nil)}
	models, err := svc.FetchUpstreamSupportedModels(context.Background(), grokOAuthModelSyncTestAccount("https://models.example.invalid/private-fixture/v1"))
	require.Empty(t, models)
	require.EqualError(t, err, "Failed to request upstream model list")
	require.ErrorIs(t, err, cause)
	require.Equal(t, "transport", grokCatalogErrorCode(err))
}

func TestGrokCatalogDiagnosticsDoNotAttestBareAliasesOrDifferentCase(t *testing.T) {
	account := grokOAuthModelSyncTestAccount("")
	account.Credentials["model_mapping"] = map[string]any{
		"bare": "xai/grok-latest", "exact": "Custom-Model", "different-case": "custom-model",
	}
	scope, err := NewGrokCatalogScope(account.ID, account.Type, "https://cli-chat-proxy.grok.com/v1/models")
	require.NoError(t, err)
	snapshot := &GrokObservedModelsSnapshot{Models: []string{"grok", "grok-latest", "grok-4.6", "Custom-Model"}, Scope: scope,
		Source: "upstream_v1_models", FetchedAt: "2026-10-25T03:00:00Z"}
	now := time.Date(2026, 10, 25, 4, 0, 0, 0, time.UTC)
	diagnostics := EvaluateGrokModelDiagnostics(account, scope, snapshot, now)
	require.Equal(t, "fresh", diagnostics.State)
	byRequested := diagnosticByRequested(diagnostics.Mappings)
	require.Equal(t, GrokModelDiagnosticItem{Requested: "bare", Upstream: "xai/grok-latest", Status: "unverifiable"}, byRequested["bare"])
	require.Equal(t, GrokModelDiagnosticItem{Requested: "exact", Upstream: "Custom-Model", Status: "listed"}, byRequested["exact"])
	require.Equal(t, GrokModelDiagnosticItem{Requested: "different-case", Upstream: "custom-model", Status: "unverifiable"}, byRequested["different-case"])
}

func TestGrokCatalogDiagnosticsSuppressInvalidRFC3339(t *testing.T) {
	account := grokOAuthModelSyncTestAccount("")
	scope, err := NewGrokCatalogScope(account.ID, account.Type, "https://cli-chat-proxy.grok.com/v1/models")
	require.NoError(t, err)
	now := time.Date(2026, 10, 25, 4, 0, 0, 0, time.UTC)
	for _, timestamp := range []string{"2026-02-29T03:00:00Z", "2026-10-25T3:00:00Z", "2026-10-25T03:00:00,1Z", "2026-10-25T03:00:00+24:00", "2026-10-25T03:00:00+01:60"} {
		t.Run(timestamp, func(t *testing.T) {
			snapshot := &GrokObservedModelsSnapshot{Models: []string{"grok-4.6"}, Scope: scope, FetchedAt: timestamp,
				LastAttempt: &GrokCatalogAttempt{Status: "success", StartedAt: timestamp, FinishedAt: timestamp}}
			got := EvaluateGrokModelDiagnostics(account, scope, snapshot, now)
			require.Equal(t, "unknown", got.State)
			require.Empty(t, got.FetchedAt)
			require.Empty(t, got.ExpiresAt)
			require.Nil(t, got.LastAttempt)
		})
	}
	parsed, ok := parseGrokCatalogTimestamp("2026-10-25T03:00:00.123456789+01:30")
	require.True(t, ok)
	require.Equal(t, "2026-10-25T01:30:00.123456789Z", parsed.UTC().Format(time.RFC3339Nano))
}
