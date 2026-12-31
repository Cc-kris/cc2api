package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGetUnifiedErrorDetailBuildsReadableSections(t *testing.T) {
	createdAt := time.Date(2026, 6, 8, 11, 0, 0, 0, time.UTC)
	userID := int64(6)
	apiKeyID := int64(12)
	accountID := int64(88)
	groupID := int64(3)
	clientSub := OpsClientErrorSubcategoryParameter
	repo := &opsRepoMock{
		GetErrorLogByIDFn: func(ctx context.Context, id int64) (*OpsErrorLogDetail, error) {
			require.Equal(t, int64(9), id)
			return &OpsErrorLogDetail{
				OpsErrorLog: OpsErrorLog{
					ID:                       9,
					CreatedAt:                createdAt,
					Phase:                    "request",
					Type:                     "invalid_request_error",
					Owner:                    "client",
					Source:                   "client_request",
					ErrorCategory:            OpsErrorCategoryClient,
					ErrorSubcategory:         OpsClientErrorSubcategoryParameter,
					ClientErrorSubcategory:   &clientSub,
					ClassificationConfidence: OpsClassificationConfidenceHigh,
					ClassificationReason:     "请求参数缺少必填字段 model",
					Severity:                 "P2",
					StatusCode:               400,
					ClientStatusCode:         400,
					Platform:                 "openai",
					Model:                    "gpt-5.5",
					RequestID:                "req-9",
					ClientRequestID:          "client-9",
					Message:                  "validation error",
					UserID:                   &userID,
					UserEmail:                "user@example.com",
					APIKeyID:                 &apiKeyID,
					APIKeyLastFour:           "4321",
					AccountID:                &accountID,
					AccountName:              "上游账号A",
					GroupID:                  &groupID,
					GroupName:                "VIP",
					RequestPath:              "/v1/responses",
					InboundEndpoint:          "/v1/responses",
					RequestedModel:           "gpt-5.5",
				},
				ErrorBody:      strings.Repeat("敏", 520),
				UpstreamErrors: strings.Repeat("上", 520),
			}, nil
		},
		ListUnifiedErrorsFn: func(ctx context.Context, filter *OpsUnifiedErrorListFilter) (*OpsUnifiedErrorList, error) {
			require.Equal(t, []string{OpsUnifiedErrorResultFinalFailed}, filter.ErrorResults)
			require.Equal(t, []string{OpsErrorCategoryClient}, filter.ErrorCategories)
			require.Equal(t, []string{OpsClientErrorSubcategoryParameter}, filter.ErrorSubcategories)
			require.Equal(t, []string{clientSub}, filter.ClientErrorSubcategories)
			return &OpsUnifiedErrorList{Total: 2, Page: 1, PageSize: 20, Items: []*OpsUnifiedErrorItem{
				{ID: 9, ErrorCategory: OpsErrorCategoryClient, ErrorSubcategory: OpsClientErrorSubcategoryParameter, ClientErrorSubcategory: &clientSub, ErrorResult: OpsUnifiedErrorResultFinalFailed, User: &OpsUnifiedEntityRef{ID: userID}, APIKey: &OpsUnifiedEntityRef{ID: apiKeyID}, Group: &OpsUnifiedEntityRef{ID: groupID}, Model: "gpt-5.5", AIAnalysisStatus: "completed"},
				{ID: 10, ErrorCategory: OpsErrorCategoryClient, ErrorSubcategory: OpsClientErrorSubcategoryParameter, ClientErrorSubcategory: &clientSub, ErrorResult: OpsUnifiedErrorResultFinalFailed, User: &OpsUnifiedEntityRef{ID: 7}, APIKey: &OpsUnifiedEntityRef{ID: 13}, Group: &OpsUnifiedEntityRef{ID: groupID}, Model: "gpt-5.5", AIAnalysisStatus: OpsUnifiedAIAnalysisNotAnalyzed},
			}}, nil
		},
	}
	svc := NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	got, err := svc.GetUnifiedErrorDetail(context.Background(), 9)

	require.NoError(t, err)
	require.Equal(t, OpsUnifiedErrorResultFinalFailed, got.Conclusion.ErrorResult)
	require.True(t, got.Conclusion.FinalFailed)
	require.False(t, got.Recovery.Recovered)
	require.Equal(t, OpsErrorCategoryClient, got.Classification.ErrorCategory)
	require.Equal(t, OpsClientErrorSubcategoryParameter, *got.Classification.ClientErrorSubcategory)
	require.Equal(t, int64(6), got.RequestChain.User.ID)
	require.Equal(t, "API Key · ****4321", got.RequestChain.APIKey.Display)
	require.Equal(t, "gpt-5.5", got.RequestChain.UpstreamModel)
	require.Equal(t, int64(88), got.RequestChain.UpstreamAccount.ID)
	require.Equal(t, 2, got.ImpactScope.SameKindCount)
	require.Equal(t, 2, got.ImpactScope.AffectedUsers)
	require.Equal(t, "completed", got.AIAnalysis.Status)
	require.NotEmpty(t, got.RawRecord.ErrorBodyPreview)
	require.Len(t, []rune(got.RawRecord.ErrorBodyPreview), 500)
	require.Len(t, []rune(got.RawRecord.ErrorLog.ErrorBody), 500)
	require.Len(t, []rune(got.RawRecord.ErrorLog.UpstreamErrors), 500)
	require.Len(t, []rune(got.RawRecord.UpstreamErrors), 500)
	require.Len(t, got.SameKindErrors, 2)
}

func TestGetUnifiedErrorDetailMarksRecoveredAttemptFailed(t *testing.T) {
	accountID := int64(88)
	repo := &opsRepoMock{
		GetErrorLogByIDFn: func(ctx context.Context, id int64) (*OpsErrorLogDetail, error) {
			return &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{ID: id, CreatedAt: time.Now(), ErrorCategory: OpsErrorCategoryRateLimit, ErrorSubcategory: "upstream_rate_limit", StatusCode: 429, ClientStatusCode: 200, AccountID: &accountID, AccountName: "Op01", Platform: "openai", Model: "gpt-5.5"}, UpstreamErrors: `[{"status":429}]`}, nil
		},
		ListUnifiedErrorsFn: func(ctx context.Context, filter *OpsUnifiedErrorListFilter) (*OpsUnifiedErrorList, error) {
			require.Equal(t, []string{OpsUnifiedErrorResultFinalFailed}, filter.ErrorResults)
			require.Equal(t, []int{429}, filter.StatusCodes)
			return &OpsUnifiedErrorList{Total: 1, Items: []*OpsUnifiedErrorItem{{ID: 11, ErrorResult: OpsUnifiedErrorResultFinalFailed}}}, nil
		},
	}
	svc := NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	got, err := svc.GetUnifiedErrorDetail(context.Background(), 11)

	require.NoError(t, err)
	require.Equal(t, OpsUnifiedErrorResultFinalFailed, got.Conclusion.ErrorResult)
	require.True(t, got.Conclusion.FinalFailed)
	require.False(t, got.Recovery.Recovered)
	require.Equal(t, "none", got.Recovery.RecoveryMethod)
	require.Equal(t, 200, got.Classification.ClientStatusCode)
	require.Equal(t, 429, got.Classification.StatusCode)
}

func TestOpsUnifiedErrorResultEffectiveStatus(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		client, upstream, effective int
		want                        string
	}{
		{"stream failed", 200, 503, 503, OpsUnifiedErrorResultFinalFailed},
		{"upstream success", 502, 200, 200, OpsUnifiedErrorResultRecovered},
		{"account auth zero", 503, 0, 503, OpsUnifiedErrorResultFinalFailed},
		{"no client status", 0, 503, 503, OpsUnifiedErrorResultFinalFailed},
		{"neither observed", 0, 0, 0, OpsUnifiedErrorResultUnknown},
		{"below boundary", 399, 0, 399, OpsUnifiedErrorResultRecovered},
		{"boundary", 400, 0, 400, OpsUnifiedErrorResultFinalFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail := &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{ID: 1, StatusCode: tc.effective, ClientStatusCode: tc.client, CreatedAt: time.Now()}, UpstreamStatusCode: &tc.upstream}
			ApplyOpsErrorClassificationToDetail(detail)
			queried := false
			repo := &opsRepoMock{
				GetErrorLogByIDFn: func(context.Context, int64) (*OpsErrorLogDetail, error) { return detail, nil },
				ListUnifiedErrorsFn: func(_ context.Context, f *OpsUnifiedErrorListFilter) (*OpsUnifiedErrorList, error) {
					queried = true
					require.Equal(t, []string{tc.want}, f.ErrorResults)
					require.Equal(t, []int{tc.effective}, f.StatusCodes)
					return &OpsUnifiedErrorList{Total: 3}, nil
				},
			}
			svc := NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			got, err := svc.GetUnifiedErrorDetail(context.Background(), 1)
			require.NoError(t, err)
			require.True(t, queried)
			require.Equal(t, tc.want, got.Conclusion.ErrorResult)
			require.Equal(t, tc.want == OpsUnifiedErrorResultFinalFailed, got.Conclusion.FinalFailed)
			require.Equal(t, tc.want == OpsUnifiedErrorResultRecovered, got.Recovery.Recovered)
			require.Equal(t, tc.effective, got.Classification.StatusCode)
			require.Equal(t, tc.client, got.Classification.ClientStatusCode)
		})
	}
}

func TestOpsUnifiedErrorResultDisconnectPrecedesStatus(t *testing.T) {
	upstream := 503
	d := &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{Phase: "request", Owner: "client", Message: "context canceled", ClientStatusCode: 499, StatusCode: 503}, UpstreamStatusCode: &upstream}
	ApplyOpsErrorClassificationToDetail(d)
	require.Equal(t, OpsUnifiedErrorResultClientAborted, opsUnifiedErrorResultFromDetail(d))
}

func TestApplyOpsEntityFieldPolicyKeepsAPIKeySuffixWithoutExposingID(t *testing.T) {
	ref := &OpsUnifiedEntityRef{ID: 42, Name: "production", Display: "production · ****9876"}

	for _, role := range []string{"", "ops"} {
		got := applyOpsEntityFieldPolicy(ref, normalizeFieldPermissionRole(role), opsEntityAPIKey)
		require.NotNil(t, got)
		require.Equal(t, "production · ****9876", got.Display)
		require.NotContains(t, got.Display, "42")
	}
	for _, role := range []string{"business", "support"} {
		got := applyOpsEntityFieldPolicy(ref, normalizeFieldPermissionRole(role), opsEntityAPIKey)
		require.NotNil(t, got)
		require.Equal(t, "API Key · ****9876", got.Display)
		require.Empty(t, got.Name)
	}

	withoutSuffix := applyOpsEntityFieldPolicy(&OpsUnifiedEntityRef{ID: 42}, fieldPermissionBusiness, opsEntityAPIKey)
	require.Equal(t, "API Key", withoutSuffix.Display)
}

func TestOpsUnifiedErrorDisconnectEvidence(t *testing.T) {
	for _, tc := range []struct {
		phase, owner, source, message string
		status                        int
		aborted                       bool
	}{
		{"upstream", "provider", "", "incomplete body", 503, true},
		{"upstream", "provider", "", "INCOMPLETE_BODY", 503, true},
		{"upstream", "provider", "", "incompleteXbody", 503, false},
		{"upstream", "provider", "", "context canceled", 503, false},
		{"request", "client", "", "context canceled", 499, true},
		{"request", "", "client_request", "connection reset", 200, true},
		{"request", "", "", "broken pipe", 503, false},
		{"request", "", "", "unexpected EOF", 0, true},
		{"account_auth", "provider", "", "incomplete body", 401, false},
		{"request", "client", "", "image generation is not enabled for this group: context canceled", 403, false},
	} {
		t.Run(tc.phase+"/"+tc.message, func(t *testing.T) {
			d := &OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{Phase: tc.phase, Owner: tc.owner, Source: tc.source, Message: tc.message, StatusCode: tc.status}}
			ApplyOpsErrorClassificationToDetail(d)
			require.Equal(t, tc.aborted, d.ErrorSubcategory == OpsClientErrorSubcategoryDisconnect)
			require.Equal(t, tc.aborted, opsUnifiedErrorResultFromDetail(d) == OpsUnifiedErrorResultClientAborted)
		})
	}
}
