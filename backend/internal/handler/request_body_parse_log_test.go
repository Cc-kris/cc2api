//go:build unit

package handler

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func newObservedLogger(t *testing.T) (*zap.Logger, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zap.WarnLevel)
	return zap.New(core), logs
}

func requireParseFailureLog(t *testing.T, logs *observer.ObservedLogs, want map[string]any, excluded ...string) {
	t.Helper()
	entries := logs.All()
	require.Len(t, entries, 1)
	entry := entries[0]
	require.Equal(t, zap.WarnLevel, entry.Level)
	require.Equal(t, "parse request body failed", entry.Message)
	require.Len(t, entry.Context, len(want))
	require.Equal(t, want, entry.ContextMap())
	for _, marker := range excluded {
		require.NotContains(t, entry.Message+fmt.Sprint(entry.ContextMap()), marker)
	}
}

func TestLogRequestBodyParseFailure_DerivesOffsetWhenNil(t *testing.T) {
	log, logs := newObservedLogger(t)
	body := []byte(`{"model": bad}`)

	logRequestBodyParseFailure(log, body, nil)

	requireParseFailureLog(t, logs, map[string]any{
		"body_len": int64(len(body)), "error_kind": "invalid_json", "error_offset": int64(11),
	})
}

func TestLogRequestBodyParseFailure_OmitsPayloadOnActiveRoute(t *testing.T) {
	const head = "fixture-private-prompt-head"
	const tail = "fixture-private-key-tail"
	// Missing closing brace; one marker in each of the former log excerpts.
	body := `{"input":"` + head + `","padding":"` + strings.Repeat("x", 1024) + `","api_key":"` + tail + `"`
	log, logs := newObservedLogger(t)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(body))
	c.Request = req.WithContext(logger.IntoContext(req.Context(), log))

	(&OpenAIGatewayHandler{}).GrokCountTokens(c)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "Failed to parse request body")
	requireParseFailureLog(t, logs, map[string]any{
		"component": "handler.openai_gateway.grok_count_tokens",
		"body_len":  int64(len(body)), "error_kind": "invalid_json", "error_offset": int64(len(body)),
	}, head, tail)
}

func TestLogRequestBodyParseFailure_OmitsRawValidationError(t *testing.T) {
	const marker = "fixture-private-error-detail"
	log, logs := newObservedLogger(t)
	body := []byte(`{"model":9}`)

	logRequestBodyParseFailure(log, body, errors.New(marker))

	requireParseFailureLog(t, logs, map[string]any{
		"body_len": int64(len(body)), "error_kind": "validation_failed",
	}, marker)
}

func TestLogRequestBodyParseFailure_NilLoggerNoPanic(t *testing.T) {
	require.NotPanics(t, func() {
		logRequestBodyParseFailure(nil, []byte(`{`), nil)
	})
}
