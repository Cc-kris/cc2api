package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGatewayHandlerMessages_RejectsInvalidHaiku55TopP(t *testing.T) {
	const wantBody = `{"type":"error","error":{"type":"invalid_request_error","message":"top_p must be 0.99 for claude-haiku-5-5"}}`
	const prefix = `{"model":"claude-haiku-5-5","max_tokens":64,"messages":[{"role":"user","content":"hello"}]`

	cases := []struct {
		name string
		body string
	}{
		{name: "top_p 0.995", body: prefix + `,"top_p":0.995}`},
		{name: "top_p 1", body: prefix + `,"top_p":1}`},
		{name: "top_p string", body: prefix + `,"top_p":"0.99"}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			account := &service.Account{
				ID:          1,
				Platform:    service.PlatformAnthropic,
				Type:        service.AccountTypeAPIKey,
				Status:      service.StatusActive,
				Schedulable: true,
				Concurrency: 1,
			}
			h := newStreamBillingHarness(t, false, []*service.Account{account}, nil)
			t.Cleanup(h.cleanup)

			rec := h.serveBody(t, []byte(tc.body))
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.JSONEq(t, wantBody, rec.Body.String())
			require.Empty(t, h.upstream.requests)
		})
	}
}

func TestGatewayHandlerCountTokens_RejectsInvalidHaiku55TopP(t *testing.T) {
	const wantBody = `{"type":"error","error":{"type":"invalid_request_error","message":"top_p must be 0.99 for claude-haiku-5-5"}}`
	const body = `{"model":"claude-haiku-5-5","messages":[{"role":"user","content":"hello"}],"top_p":0.995}`

	account := &service.Account{
		ID:          1,
		Platform:    service.PlatformAnthropic,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 1,
	}
	h := newStreamBillingHarness(t, false, []*service.Account{account}, nil)
	t.Cleanup(h.cleanup)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
	ctx = context.WithValue(ctx, ctxkey.RequestID, "client-req-count-tokens")
	c.Request = req.WithContext(ctx)
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})

	h.handler.CountTokens(c)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.JSONEq(t, wantBody, rec.Body.String())
	require.Empty(t, h.upstream.requests)
}
