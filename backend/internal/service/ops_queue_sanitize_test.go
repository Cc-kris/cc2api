package service

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSanitizeOpsUpstreamErrors_BoundsAndBodyWindow(t *testing.T) {
	const total = 270
	pid := int64(9)
	events := make([]*OpsUpstreamErrorEvent, 0, total)
	for i := 0; i < total; i++ {
		events = append(events, &OpsUpstreamErrorEvent{
			Platform:               PlatformOpenAI,
			AccountID:              int64(i + 1),
			AccountName:            "acct",
			ProxyID:                &pid,
			ProxyName:              "tokyo-proxy",
			DroppedEarlierAttempts: 999, // caller value must be ignored
			UpstreamStatusCode:     502,
			UpstreamURL:            "https://api.openai.com/v1/responses/" + strings.Repeat("u", 700),
			UpstreamResponseBody:   `{"error":{"message":"` + strings.Repeat("b", 1024) + `"}}`,
			Kind:                   "failover",
			Message:                strings.Repeat("m", 700),
			Detail:                 strings.Repeat("d", 1024),
		})
	}

	entry := &OpsInsertErrorLogInput{UpstreamErrors: events}
	require.NoError(t, sanitizeOpsUpstreamErrors(entry))
	require.Nil(t, entry.UpstreamErrors)
	require.NotNil(t, entry.UpstreamErrorsJSON)
	require.LessOrEqual(t, len(*entry.UpstreamErrorsJSON), opsUpstreamErrorsQueueMaxBytes)

	parsed, err := ParseOpsUpstreamErrors(*entry.UpstreamErrorsJSON)
	require.NoError(t, err)
	require.Len(t, parsed, opsUpstreamErrorsMaxEvents)

	// Oldest retained event records dropped count (270 - 256 = 14).
	require.Equal(t, total-opsUpstreamErrorsMaxEvents, parsed[0].DroppedEarlierAttempts)
	require.Equal(t, int64(total-opsUpstreamErrorsMaxEvents+1), parsed[0].AccountID)
	// Older events outside the 16-event body window have empty detail/body and 512B URL/message cap.
	require.Empty(t, parsed[0].Detail)
	require.Empty(t, parsed[0].UpstreamResponseBody)
	require.LessOrEqual(t, len(parsed[0].UpstreamURL), opsUpstreamErrorsOlderURLMaxLen)
	require.LessOrEqual(t, len(parsed[0].Message), opsUpstreamErrorsOlderMessageMaxLen)
	// Proxy attribution preserved.
	require.NotNil(t, parsed[0].ProxyID)
	require.Equal(t, pid, *parsed[0].ProxyID)
	require.Equal(t, "tokyo-proxy", parsed[0].ProxyName)

	// Newest 16 events retain detail/body and zero DroppedEarlierAttempts.
	newestIdx := len(parsed) - 1
	require.Equal(t, 0, parsed[newestIdx].DroppedEarlierAttempts)
	require.NotEmpty(t, parsed[newestIdx].Detail)
	require.NotEmpty(t, parsed[newestIdx].UpstreamResponseBody)
	require.Greater(t, len(parsed[newestIdx].Message), opsUpstreamErrorsOlderMessageMaxLen)
}

func TestSanitizeOpsUpstreamErrors_EmptyDropJudgedBeforeBodyWindow(t *testing.T) {
	events := make([]*OpsUpstreamErrorEvent, 0, 20)
	// Event 0 only has Detail (no status/message). Even though it falls outside the 16-event
	// body window and its Detail is cleared, it must NOT be dropped as an empty event.
	events = append(events, &OpsUpstreamErrorEvent{
		Platform:  PlatformOpenAI,
		AccountID: 1,
		Kind:      "request_error",
		Detail:    "connection reset by peer",
	})
	// Event 1 is genuinely empty and must be dropped.
	events = append(events, &OpsUpstreamErrorEvent{
		Platform:  PlatformOpenAI,
		AccountID: 2,
		Kind:      "request_error",
	})
	for i := 0; i < 18; i++ {
		events = append(events, &OpsUpstreamErrorEvent{
			Platform:           PlatformOpenAI,
			AccountID:          int64(10 + i),
			UpstreamStatusCode: 502,
			Kind:               "failover",
			Message:            "upstream failed",
		})
	}

	entry := &OpsInsertErrorLogInput{UpstreamErrors: events}
	require.NoError(t, sanitizeOpsUpstreamErrors(entry))
	require.NotNil(t, entry.UpstreamErrorsJSON)

	parsed, err := ParseOpsUpstreamErrors(*entry.UpstreamErrorsJSON)
	require.NoError(t, err)
	require.Len(t, parsed, 19)
	require.Equal(t, int64(1), parsed[0].AccountID)
	require.Empty(t, parsed[0].Detail)
}

func TestOpsService_GetErrorLogByID_NormalizesLegacyUpstreamErrorsJSON(t *testing.T) {
	legacy := `[{"custom_v1":"keep","platform":"openai","kind":"failover","upstream_status_code":502}]`
	repo := &opsRepoMock{
		GetErrorLogByIDFn: func(ctx context.Context, id int64) (*OpsErrorLogDetail, error) {
			return &OpsErrorLogDetail{
				OpsErrorLog: OpsErrorLog{
					ID: id,
				},
				UpstreamErrors: legacy,
			}, nil
		},
	}
	svc := &OpsService{opsRepo: repo}
	detail, err := svc.GetErrorLogByID(context.Background(), 123)
	require.NoError(t, err)
	require.NotNil(t, detail)
	require.Contains(t, detail.UpstreamErrors, `"custom_v1":"keep"`)
	require.Contains(t, detail.UpstreamErrors, `"proxy_id":null`)
	require.Contains(t, detail.UpstreamErrors, `"proxy_name":"unknown"`)
}
