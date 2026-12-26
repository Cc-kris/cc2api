//go:build unit

package service

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAccountTestErrorBoundaryRedactsSSEAndStructuredLog(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set(accountTestLogAccountIDKey, int64(88))
	c.Set(accountTestLogAccountNameKey, "fixture-account")
	c.Set(accountTestLogModelKey, "test-model")

	const secret = "sk-PLAIN-DO-NOT-LEAK"
	svc := &AccountTestService{}
	err := svc.sendErrorAndEnd(c, "upstream rejected api_key="+secret+" Authorization: Bearer bearer-secret")
	require.Error(t, err)
	for _, output := range []string{w.Body.String(), logs.String(), err.Error()} {
		require.NotContains(t, output, secret)
		require.NotContains(t, output, "bearer-secret")
	}
	require.Contains(t, logs.String(), "account_id=88")
	require.Contains(t, logs.String(), "account_name=fi***nt")
	require.Contains(t, logs.String(), "model=test-model")
}
