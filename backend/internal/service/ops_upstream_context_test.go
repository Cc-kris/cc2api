package service

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSafeUpstreamURL(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"strips query", "https://api.anthropic.com/v1/messages?beta=true", "https://api.anthropic.com/v1/messages"},
		{"strips fragment", "https://api.openai.com/v1/responses#frag", "https://api.openai.com/v1/responses"},
		{"strips both", "https://host/path?token=secret#x", "https://host/path"},
		{"no query or fragment", "https://host/path", "https://host/path"},
		{"empty string", "", ""},
		{"whitespace only", "  ", ""},
		{"query before fragment", "https://h/p?a=1#f", "https://h/p"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, safeUpstreamURL(tt.input))
		})
	}
}

func TestOpsUpstreamProxyAttribution(t *testing.T) {
	pid := int64(42)
	zero := int64(0)

	id, name := opsUpstreamProxyAttribution(nil)
	require.Nil(t, id)
	require.Equal(t, opsProxyNameUnknown, name)

	id, name = opsUpstreamProxyAttribution(&Account{ID: 1})
	require.Nil(t, id)
	require.Equal(t, opsProxyNameDirect, name)

	// Hydrated Proxy without durable ID => unknown (never id=null + custom name).
	id, name = opsUpstreamProxyAttribution(&Account{
		ID:      1,
		ProxyID: &pid,
		Proxy:   &Proxy{ID: 0, Name: "ephemeral"},
	})
	require.Nil(t, id)
	require.Equal(t, opsProxyNameUnknown, name)

	// Managed proxy with blank name => "proxy".
	id, name = opsUpstreamProxyAttribution(&Account{
		ID:      1,
		ProxyID: &pid,
		Proxy:   &Proxy{ID: pid, Name: "   ", Host: "proxy.secret.internal", Username: "u", Password: "p"},
	})
	require.NotNil(t, id)
	require.Equal(t, pid, *id)
	require.Equal(t, opsProxyNameUnnamed, name)

	// Managed proxy with name => (id, name), never URL or credentials.
	id, name = opsUpstreamProxyAttribution(&Account{
		ID:      1,
		ProxyID: &pid,
		Proxy:   &Proxy{ID: pid, Name: "jp-tokyo-01", Host: "10.0.0.1", Port: 8080, Username: "alice", Password: "secret"},
	})
	require.NotNil(t, id)
	require.Equal(t, pid, *id)
	require.Equal(t, "jp-tokyo-01", name)

	// WS variant: no managed proxy => unknown, never direct/no_proxy.
	wsID, wsName := opsUpstreamWSProxyAttribution(&Account{ID: 1})
	require.Nil(t, wsID)
	require.Equal(t, opsProxyNameUnknown, wsName)

	wsID, wsName = opsUpstreamWSProxyAttribution(&Account{
		ID:      1,
		ProxyID: &pid,
		Proxy:   &Proxy{ID: pid, Name: "ws-proxy"},
	})
	require.NotNil(t, wsID)
	require.Equal(t, pid, *wsID)
	require.Equal(t, "ws-proxy", wsName)

	// Normalizer enforces proxy_id==null <=> sentinel name.
	ev := &OpsUpstreamErrorEvent{ProxyID: &zero, ProxyName: "stale-name"}
	normalizeOpsUpstreamProxyAttribution(ev)
	require.Nil(t, ev.ProxyID)
	require.Equal(t, opsProxyNameUnknown, ev.ProxyName)

	evDirect := &OpsUpstreamErrorEvent{ProxyID: nil, ProxyName: opsProxyNameDirect}
	normalizeOpsUpstreamProxyAttribution(evDirect)
	require.Nil(t, evDirect.ProxyID)
	require.Equal(t, opsProxyNameDirect, evDirect.ProxyName)
}

func TestNormalizeOpsUpstreamErrorsJSON_PreservesUnknownKeysAndOrder(t *testing.T) {
	// Legacy JSON with unknown keys and specific key order.
	legacy := `[{"legacy_field":"keep-me","platform":"openai","kind":"failover"},{"platform":"anthropic","proxy_name":"direct/no_proxy","extra":123},{"platform":"gemini","proxy_id":7,"proxy_name":""},{"platform":"openai","proxy_id":0,"proxy_name":"bad-name"}]`

	normalized, err := normalizeOpsUpstreamErrorsJSON(legacy)
	require.NoError(t, err)

	// Unknown keys survive and original key order is preserved (legacy_field still first).
	require.Contains(t, normalized, `"legacy_field":"keep-me"`)
	require.Contains(t, normalized, `"extra":123`)
	require.Less(t,
		indexOf(normalized, `"legacy_field"`),
		indexOf(normalized, `"platform":"openai"`),
	)

	events, err := ParseOpsUpstreamErrors(normalized)
	require.NoError(t, err)
	require.Len(t, events, 4)

	require.Nil(t, events[0].ProxyID)
	require.Equal(t, opsProxyNameUnknown, events[0].ProxyName)

	require.Nil(t, events[1].ProxyID)
	require.Equal(t, opsProxyNameDirect, events[1].ProxyName)

	require.NotNil(t, events[2].ProxyID)
	require.Equal(t, int64(7), *events[2].ProxyID)
	require.Equal(t, opsProxyNameUnnamed, events[2].ProxyName)

	require.Nil(t, events[3].ProxyID)
	require.Equal(t, opsProxyNameUnknown, events[3].ProxyName)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestOpsLocalErrorTypeAndStreamError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	SetOpsLocalErrorType(c, "invalid_request_error", "BAD_ARG")
	errType, code := OpsLocalErrorType(c)
	require.Equal(t, "invalid_request_error", errType)
	require.Equal(t, "BAD_ARG", code)
	require.False(t, IsOpsRequestScopedError(c))

	MarkOpsRequestScopedError(c, "not_found_error")
	errType, code = OpsLocalErrorType(c)
	require.Equal(t, "not_found_error", errType)
	require.Equal(t, "", code)
	require.True(t, IsOpsRequestScopedError(c))

	// First-wins for MarkOpsStreamError.
	MarkOpsStreamError(c, "rate_limit_error", "Too many pending requests", http.StatusTooManyRequests)
	MarkOpsStreamError(c, "upstream_error", "Upstream request failed", http.StatusBadGateway)
	se, ok := GetOpsStreamError(c)
	require.True(t, ok)
	require.Equal(t, "rate_limit_error", se.ErrType)
	require.Equal(t, "Too many pending requests", se.Message)
	require.Equal(t, http.StatusTooManyRequests, se.IntendedStatus)
	require.False(t, se.CountTowardsSLA)

	// Business limited reason getter.
	MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
	require.True(t, HasOpsClientBusinessLimited(c))
	require.Equal(t, OpsClientBusinessLimitedReasonLocalPolicyDenied, OpsClientBusinessLimitedReason(c))
}

func TestWriteOpenAIFastPolicyBlockedResponse_MarksLocalPolicyDenied(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	writeOpenAIFastPolicyBlockedResponse(c, &OpenAIFastBlockedError{
		Message: "OpenAI service_tier=priority is not allowed for model gpt-5",
	})

	require.Equal(t, http.StatusForbidden, rec.Code)
	require.True(t, HasOpsClientBusinessLimited(c))
	require.Equal(t, OpsClientBusinessLimitedReasonLocalPolicyDenied, OpsClientBusinessLimitedReason(c))
	// Must not record any upstream error event.
	_, hasUpstream := c.Get(OpsUpstreamErrorsKey)
	require.False(t, hasUpstream)
}
