package service

// T59 / AC143 WS 集成夹具（合成数据）：Antigravity 账户经用量记录入口，WS 轮次即使带有配置的请求 ID 头，
// 也不得写入 upstream_request_id；同一账户与同一头的非 WS 对照写入该值，且费用快照不变。
// 不访问网络、不运行上游请求、不使用凭据或工具执行。

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpenAIRecordUsage_AntigravityWSTurnRecordsNoUpstreamRequestID(t *testing.T) {
	account := &Account{ID: 705, Platform: PlatformAntigravity, Extra: map[string]any{AccountExtraUpstreamRequestIDHeader: "X-Ag-Request-Id"}}
	headers := http.Header{}
	headers.Set("X-Ag-Request-Id", "ag-ws-synthetic")
	headers.Set("X-Request-ID", "ag-default-synthetic")

	run := func(ws bool) (*UsageLog, float64) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		userRepo := &openAIRecordUsageUserRepoStub{}
		svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{}, nil)
		require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID: "ag_ws_upstream_request_id", Model: "gemini-2.5-pro", Duration: time.Second,
				Usage: OpenAIUsage{InputTokens: 120, OutputTokens: 30}, UpstreamHeaders: headers, OpenAIWSMode: ws,
			},
			APIKey: &APIKey{ID: 505}, User: &User{ID: 605}, Account: account,
		}))
		require.NotNil(t, usageRepo.lastLog)
		return usageRepo.lastLog, userRepo.lastAmount
	}

	wsLog, wsDeducted := run(true)
	require.Nil(t, wsLog.UpstreamRequestID, "WS turn must not record any upstream request id")
	require.True(t, wsLog.OpenAIWSMode)

	httpLog, httpDeducted := run(false)
	require.NotNil(t, httpLog.UpstreamRequestID)
	require.Equal(t, "ag-ws-synthetic", *httpLog.UpstreamRequestID, "non-WS control reads the configured header")
	require.Equal(t, snapshotUsageAuditBilling(httpLog, httpDeducted), snapshotUsageAuditBilling(wsLog, wsDeducted), "billing unchanged by WS vs HTTP ID handling")
}
