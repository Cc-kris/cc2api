package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequestTypeCyberBlocked(t *testing.T) {
	rt := RequestTypeCyberBlocked
	require.Equal(t, RequestType(4), rt)
}

func TestRequestTypeIsValid_CyberBlocked(t *testing.T) {
	require.True(t, RequestTypeCyberBlocked.IsValid())
}

func TestRequestTypeNormalize_CyberBlocked(t *testing.T) {
	rt := RequestTypeCyberBlocked
	require.Equal(t, rt, rt.Normalize())
}

func TestRequestTypeString_CyberBlocked(t *testing.T) {
	rt := RequestTypeCyberBlocked
	require.Equal(t, "cyber_blocked", rt.String())
}

func TestParseUsageRequestType_CyberBlocked(t *testing.T) {
	rt, err := ParseUsageRequestType("cyber_blocked")
	require.NoError(t, err)
	require.Equal(t, RequestTypeCyberBlocked, rt)
	require.Equal(t, "cyber_blocked", rt.String())
}

func TestParseUsageRequestType_AllTypes(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  RequestType
	}{
		{"sync", "sync", RequestTypeSync},
		{"stream", "stream", RequestTypeStream},
		{"ws_v2", "ws_v2", RequestTypeWSV2},
		{"cyber_blocked", "cyber_blocked", RequestTypeCyberBlocked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt, err := ParseUsageRequestType(tc.input)
			require.NoError(t, err)
			require.Equal(t, tc.want, rt)
		})
	}
}

func TestRequestTypeCyberBlocked_IsDistinctFromOtherTypes(t *testing.T) {
	// cyber_blocked请求应始终写入usage_logs行，即使tokens=0
	rt := RequestTypeCyberBlocked
	require.True(t, rt.IsValid())
	require.Equal(t, "cyber_blocked", rt.String())
	require.NotEqual(t, RequestTypeSync, rt)
	require.NotEqual(t, RequestTypeStream, rt)
}

func TestRecordUsage_CyberBlockedSetsRequestType(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)

	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID: "cyber_usage_request_type",
			Model:     "gpt-5.1",
			Usage:     OpenAIUsage{InputTokens: 10, OutputTokens: 5},
		},
		APIKey:       &APIKey{ID: 1, UserID: 2},
		User:         &User{ID: 2},
		Account:      &Account{ID: 3, Platform: PlatformOpenAI},
		CyberBlocked: true,
	})
	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.Equal(t, RequestTypeCyberBlocked, usageRepo.lastLog.RequestType,
		"cyber usage rows must carry request_type=4 so ops can separate them")
}
