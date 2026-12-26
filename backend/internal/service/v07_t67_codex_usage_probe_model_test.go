//go:build unit

package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	openaipkg "github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/stretchr/testify/require"
)

// codexUsageProbeCapture records what the OAuth Codex usage probe sent to the
// stub upstream. Guarded by a mutex because the handler runs in its own
// goroutine.
type codexUsageProbeCapture struct {
	mu     sync.Mutex
	model  string
	auth   string
	method string
	called bool
}

func (c *codexUsageProbeCapture) record(r *http.Request) {
	var payload map[string]any
	if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
		if model, ok := payload["model"].(string); ok {
			c.model = model
		}
	}
	c.auth = r.Header.Get("Authorization")
	c.method = r.Method
	c.called = true
}

func (c *codexUsageProbeCapture) snapshot() (model, auth, method string, called bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.model, c.auth, c.method, c.called
}

type codexUsageProbeCaptureHandler struct {
	capture *codexUsageProbeCapture
	status  int
	headers map[string]string
}

func (h *codexUsageProbeCaptureHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var payload map[string]any
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	model, _ := payload["model"].(string)
	h.capture.mu.Lock()
	h.capture.model = model
	h.capture.auth = r.Header.Get("Authorization")
	h.capture.method = r.Method
	h.capture.called = true
	h.capture.mu.Unlock()

	for key, value := range h.headers {
		w.Header().Set(key, value)
	}
	status := h.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"id":"codex-usage-probe","status":"completed"}`))
}

// codexUsageProbeMemTransport serves probe requests by calling the capture
// handler in-process via httptest.ResponseRecorder. No listener, no socket, and
// no package-level URL is rewritten.
type codexUsageProbeMemTransport struct {
	handler http.Handler
}

func (m codexUsageProbeMemTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer func() { _ = req.Body.Close() }()
	}
	rec := httptest.NewRecorder()
	m.handler.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

// withCodexUsageProbeStub returns the capture and an in-memory RoundTripper for
// the caller to install on its own AccountUsageService (codexProbeRoundTripper).
func withCodexUsageProbeStub(t *testing.T, status int, headers map[string]string) (*codexUsageProbeCapture, http.RoundTripper) {
	t.Helper()
	capture := &codexUsageProbeCapture{}
	handler := &codexUsageProbeCaptureHandler{capture: capture, status: status, headers: headers}
	return capture, codexUsageProbeMemTransport{handler: handler}
}

func codexUsageProbeSnapshotHeaders() map[string]string {
	return map[string]string{
		"x-codex-primary-used-percent":                 "42.5",
		"x-codex-primary-reset-after-seconds":          "86400",
		"x-codex-primary-window-minutes":               "10080",
		"x-codex-secondary-used-percent":               "12.5",
		"x-codex-secondary-reset-after-seconds":        "3600",
		"x-codex-secondary-window-minutes":             "300",
		"x-codex-primary-over-secondary-limit-percent": "7.5",
	}
}

// V07-T67: the OAuth Codex usage snapshot probe must request the dedicated
// probe model instead of the shared connection-test model.
func TestCodexUsageProbeOAuthUsesDedicatedModel(t *testing.T) {
	capture, transport := withCodexUsageProbeStub(t, http.StatusOK, codexUsageProbeSnapshotHeaders())

	account := &Account{
		ID:       9101,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":       "oauth-access-token",
			"chatgpt_account_id": "acct-v07-t67",
		},
	}
	svc := &AccountUsageService{codexProbeRoundTripper: transport}

	updates, err := svc.probeOpenAICodexSnapshot(context.Background(), account)
	require.NoError(t, err)
	require.NotEmpty(t, updates)

	model, auth, method, called := capture.snapshot()
	require.True(t, called, "probe must call the stub upstream")
	require.Equal(t, http.MethodPost, method)
	require.Equal(t, openaipkg.CodexUsageProbeModel, model)
	require.Equal(t, "codex-auto-review", model)
	require.NotEqual(t, openaipkg.DefaultTestModel, model)
	require.Equal(t, "Bearer oauth-access-token", auth)

	// Snapshot parsing must not regress: secondary headers normalize to 5h and
	// primary headers to 7d.
	require.Equal(t, 12.5, updates["codex_5h_used_percent"])
	require.Equal(t, 42.5, updates["codex_7d_used_percent"])
	require.Equal(t, 7.5, updates["codex_primary_over_secondary_percent"])
	require.Contains(t, updates, "codex_usage_updated_at")
}

// V07-T67: Agent Identity accounts carry no access token; the probe must still
// use the dedicated model and authenticate with a fresh AgentAssertion.
func TestCodexUsageProbeAgentIdentityWithoutAccessTokenUsesDedicatedModel(t *testing.T) {
	capture, transport := withCodexUsageProbeStub(t, http.StatusOK, codexUsageProbeSnapshotHeaders())

	key, privateKey := newTestAgentIdentityKey(t)
	account := &Account{
		ID:       9102,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"auth_mode":          OpenAIAuthModeAgentIdentity,
			"agent_runtime_id":   key.runtimeID,
			"agent_private_key":  privateKey,
			"task_id":            key.taskID,
			"chatgpt_account_id": "acct-agent-v07-t67",
		},
	}
	require.Empty(t, account.GetOpenAIAccessToken(), "test must exercise the no-access-token branch")

	svc := &AccountUsageService{codexProbeRoundTripper: transport}
	updates, err := svc.probeOpenAICodexSnapshot(context.Background(), account)
	require.NoError(t, err)
	require.NotEmpty(t, updates)

	model, auth, method, called := capture.snapshot()
	require.True(t, called, "probe must call the stub upstream")
	require.Equal(t, http.MethodPost, method)
	require.Equal(t, openaipkg.CodexUsageProbeModel, model)
	require.Equal(t, "codex-auto-review", model)
	require.True(t, strings.HasPrefix(auth, "AgentAssertion "), "Agent Identity probe must send AgentAssertion, got %q", auth)
	require.NotContains(t, auth, privateKey)

	require.Equal(t, 12.5, updates["codex_5h_used_percent"])
	require.Equal(t, 42.5, updates["codex_7d_used_percent"])
	require.Contains(t, updates, "codex_usage_updated_at")
}

// V07-T67: the dedicated probe model must not leak into the shared connection
// test model or the default model catalog.
func TestCodexUsageProbeLeavesSharedTestModelAndCatalogUnchanged(t *testing.T) {
	require.Equal(t, "gpt-5.4", openaipkg.DefaultTestModel)
	require.NotEqual(t, openaipkg.CodexUsageProbeModel, openaipkg.DefaultTestModel)

	ids := openaipkg.DefaultModelIDs()
	require.Len(t, ids, len(openaipkg.DefaultModels))
	require.Equal(t, openaipkg.DefaultModels[0].ID, ids[0], "catalog first entry must be unchanged")
	require.NotEqual(t, openaipkg.CodexUsageProbeModel, ids[0])
	require.Contains(t, ids, "gpt-5.4")
	for i, model := range openaipkg.DefaultModels {
		require.Equal(t, model.ID, ids[i])
	}
}
