package handler

import (
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestAppendBillableUsageAttemptFromFailoverSnapshotsAccountAndMultiplier(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	multiplier := decimal.RequireFromString("0.7300")
	account := &service.Account{
		ID:                     9411,
		UpstreamCostMultiplier: &multiplier,
	}
	failover := &service.UpstreamFailoverError{
		ResponseBody: []byte(`{"usage":{"input_tokens":12,"output_tokens":7}}`),
	}

	appendBillableUsageAttemptFromFailover(ctx, account, "gpt-5.4", failover)

	attempts := usageUpstreamAttemptsSnapshot(ctx)
	require.Len(t, attempts, 1)
	require.Equal(t, account.ID, attempts[0].AccountID)
	require.Equal(t, "gpt-5.4", attempts[0].UpstreamModel)
	require.NotNil(t, attempts[0].UpstreamCostMultiplier)
	require.True(t, attempts[0].UpstreamCostMultiplier.Equal(decimal.RequireFromString("0.7300")))

	multiplier = decimal.RequireFromString("9.9999")
	require.True(t, attempts[0].UpstreamCostMultiplier.Equal(decimal.RequireFromString("0.7300")))
}
