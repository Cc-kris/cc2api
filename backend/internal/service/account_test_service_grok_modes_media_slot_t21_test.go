//go:build unit

package service

// T21 local evidence review (2026-11-28): the Grok account-test media slot
// gate (grokTestMediaSlots, capacity 2) and its release path had no automated
// coverage; the T21 audit listed "concurrency gating" as verified offline.
// These tests only use the package-local gate and a synthetic transport.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type t21MediaSlotTransport struct {
	HTTPUpstream
	do func(*http.Request) (*http.Response, error)
}

func (t t21MediaSlotTransport) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return t.do(req)
}

func t21MediaSlotAccount() *Account {
	return &Account{
		ID:       2100,
		Platform: PlatformGrok,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "t21-fixture-key",
		},
	}
}

func t21MediaSlotContext(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/admin/accounts/2100/test", nil)
	return c, recorder
}

func t21MediaSlotReply(code int, body string) *http.Response {
	return &http.Response{
		StatusCode:    code,
		Header:        make(http.Header),
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

// drainT21MediaSlots returns the package gate to its empty state regardless of
// what a failed assertion left behind.
func drainT21MediaSlots() {
	for {
		select {
		case <-grokTestMediaSlots:
		default:
			return
		}
	}
}

func TestT21GrokMediaSlotGateRejectsThirdMediaTestWithoutTransport(t *testing.T) {
	drainT21MediaSlots()
	t.Cleanup(drainT21MediaSlots)

	grokTestMediaSlots <- struct{}{}
	grokTestMediaSlots <- struct{}{}

	upstreamCalls := 0
	svc := &AccountTestService{httpUpstream: t21MediaSlotTransport{do: func(*http.Request) (*http.Response, error) {
		upstreamCalls++
		return t21MediaSlotReply(http.StatusOK, `{"data":[]}`), nil
	}}}

	for _, mode := range []string{"image", "video"} {
		c, recorder := t21MediaSlotContext(t)
		err := svc.testGrokAccountMode(c, t21MediaSlotAccount(), "", "", mode, AccountTestOptions{})
		require.EqualError(t, err, "Grok media tests are busy; try again later", "mode=%s", mode)
		require.Contains(t, recorder.Body.String(), `"type":"error"`)
		require.NotContains(t, recorder.Body.String(), `"type":"test_complete"`)
	}

	require.Zero(t, upstreamCalls, "a gated media test must not reach the supplier")
	require.Len(t, grokTestMediaSlots, 2, "rejected media tests must not consume or release a held slot")

	// Text mode is intentionally not gated: it must still reach the upstream
	// while both media slots are held.
	upstreamCalls = 0
	textSvc := &AccountTestService{httpUpstream: t21MediaSlotTransport{do: func(*http.Request) (*http.Response, error) {
		upstreamCalls++
		return t21MediaSlotReply(http.StatusOK,
			"data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\ndata: {\"type\":\"response.completed\"}\n"), nil
	}}}
	c, _ := t21MediaSlotContext(t)
	require.NoError(t, textSvc.testGrokAccountMode(c, t21MediaSlotAccount(), "", "", "text", AccountTestOptions{}))
	require.Equal(t, 1, upstreamCalls, "text mode must not be blocked by the media slot gate")
}

func TestT21GrokMediaSlotReleasesAfterFailedMediaTest(t *testing.T) {
	drainT21MediaSlots()
	t.Cleanup(drainT21MediaSlots)

	// Three sequential failures exceed the gate capacity of two; a leaked slot
	// would surface as "busy" on the third call instead of an upstream error.
	for i := 0; i < 3; i++ {
		calls := 0
		svc := &AccountTestService{httpUpstream: t21MediaSlotTransport{do: func(*http.Request) (*http.Response, error) {
			calls++
			return t21MediaSlotReply(http.StatusInternalServerError, `{"error":{"message":"t21-fixture-body"}}`), nil
		}}}
		c, recorder := t21MediaSlotContext(t)
		err := svc.testGrokAccountMode(c, t21MediaSlotAccount(), "", "", "image", AccountTestOptions{})
		require.EqualError(t, err, "Grok image test returned 500", "iteration=%d", i)
		require.Equal(t, 1, calls, "iteration=%d slot must be released before the next test", i)
		require.NotContains(t, recorder.Body.String(), "t21-fixture-body")
		require.Len(t, grokTestMediaSlots, 0, "iteration=%d must leave the gate empty", i)
	}
}
