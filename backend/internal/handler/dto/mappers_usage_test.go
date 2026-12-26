package dto

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUsageLogFromService_IncludesOpenAIWSMode(t *testing.T) {
	t.Parallel()

	wsLog := &service.UsageLog{
		RequestID:    "req_1",
		Model:        "gpt-5.3-codex",
		OpenAIWSMode: true,
	}
	httpLog := &service.UsageLog{
		RequestID:    "resp_1",
		Model:        "gpt-5.3-codex",
		OpenAIWSMode: false,
	}

	require.True(t, UsageLogFromService(wsLog).OpenAIWSMode)
	require.False(t, UsageLogFromService(httpLog).OpenAIWSMode)
	require.True(t, UsageLogFromServiceAdmin(wsLog).OpenAIWSMode)
	require.False(t, UsageLogFromServiceAdmin(httpLog).OpenAIWSMode)
}

func TestUsageLogFromService_PreservesNativeCompactionAndStream(t *testing.T) {
	t.Parallel()

	log := &service.UsageLog{
		RequestID:          "resp_compaction",
		Model:              "gpt-5.6-sol",
		RequestType:        service.RequestTypeStream,
		Stream:             true,
		NativeCompactionV2: true,
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)
	require.Equal(t, "stream", userDTO.RequestType)
	require.True(t, userDTO.Stream)
	require.True(t, userDTO.NativeCompactionV2)
	require.Equal(t, "stream", adminDTO.RequestType)
	require.True(t, adminDTO.Stream)
	require.True(t, adminDTO.NativeCompactionV2)
}

func TestUsageLogDTO_DefaultsNativeCompactionToFalse(t *testing.T) {
	t.Parallel()

	raw, err := json.Marshal(UsageLog{RequestID: "req_plain", RequestType: "stream", Stream: true})
	require.NoError(t, err)
	require.Contains(t, string(raw), `"native_compaction_v2":false`)
}

func TestUsageLogFromService_PrefersRequestTypeForLegacyFields(t *testing.T) {
	t.Parallel()

	log := &service.UsageLog{
		RequestID:    "req_2",
		Model:        "gpt-5.3-codex",
		RequestType:  service.RequestTypeWSV2,
		Stream:       false,
		OpenAIWSMode: false,
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	require.Equal(t, "ws_v2", userDTO.RequestType)
	require.True(t, userDTO.Stream)
	require.True(t, userDTO.OpenAIWSMode)
	require.Equal(t, "ws_v2", adminDTO.RequestType)
	require.True(t, adminDTO.Stream)
	require.True(t, adminDTO.OpenAIWSMode)
}

func TestUsageCleanupTaskFromService_RequestTypeMapping(t *testing.T) {
	t.Parallel()

	requestType := int16(service.RequestTypeStream)
	task := &service.UsageCleanupTask{
		ID:     1,
		Status: service.UsageCleanupStatusPending,
		Filters: service.UsageCleanupFilters{
			RequestType: &requestType,
		},
	}

	dtoTask := UsageCleanupTaskFromService(task)
	require.NotNil(t, dtoTask)
	require.NotNil(t, dtoTask.Filters.RequestType)
	require.Equal(t, "stream", *dtoTask.Filters.RequestType)
}

func TestRequestTypeStringPtrNil(t *testing.T) {
	t.Parallel()
	require.Nil(t, requestTypeStringPtr(nil))
}

func TestUsageLogFromService_IncludesServiceTierForUserAndAdmin(t *testing.T) {
	t.Parallel()

	serviceTier := "priority"
	inboundEndpoint := "/v1/chat/completions"
	upstreamEndpoint := "/v1/responses"
	log := &service.UsageLog{
		RequestID:             "req_3",
		Model:                 "gpt-5.4",
		ServiceTier:           &serviceTier,
		InboundEndpoint:       &inboundEndpoint,
		UpstreamEndpoint:      &upstreamEndpoint,
		AccountRateMultiplier: f64Ptr(1.5),
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	require.NotNil(t, userDTO.ServiceTier)
	require.Equal(t, serviceTier, *userDTO.ServiceTier)
	require.NotNil(t, userDTO.InboundEndpoint)
	require.Equal(t, inboundEndpoint, *userDTO.InboundEndpoint)
	require.Nil(t, userDTO.UpstreamEndpoint, "upstream_endpoint must not be exposed to regular users")
	require.NotNil(t, adminDTO.ServiceTier)
	require.Equal(t, serviceTier, *adminDTO.ServiceTier)
	require.NotNil(t, adminDTO.InboundEndpoint)
	require.Equal(t, inboundEndpoint, *adminDTO.InboundEndpoint)
	require.NotNil(t, adminDTO.UpstreamEndpoint)
	require.Equal(t, upstreamEndpoint, *adminDTO.UpstreamEndpoint)
	require.NotNil(t, adminDTO.AccountRateMultiplier)
	require.InDelta(t, 1.5, *adminDTO.AccountRateMultiplier, 1e-12)
}

func TestUsageLogFromService_UsesRequestedModelAndKeepsUpstreamAdminOnly(t *testing.T) {
	t.Parallel()

	upstreamModel := "claude-sonnet-4-20250514"
	log := &service.UsageLog{
		RequestID:      "req_4",
		Model:          upstreamModel,
		RequestedModel: "claude-sonnet-4",
		UpstreamModel:  &upstreamModel,
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	require.Equal(t, "claude-sonnet-4", userDTO.Model)
	require.Equal(t, "claude-sonnet-4", adminDTO.Model)

	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.NotContains(t, string(userJSON), "upstream_model")

	adminJSON, err := json.Marshal(adminDTO)
	require.NoError(t, err)
	require.Contains(t, string(adminJSON), `"upstream_model":"claude-sonnet-4-20250514"`)
}

func TestUsageLogFromService_FallsBackToLegacyModelWhenRequestedModelMissing(t *testing.T) {
	t.Parallel()

	log := &service.UsageLog{
		RequestID: "req_legacy",
		Model:     "claude-3",
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	require.Equal(t, "claude-3", userDTO.Model)
	require.Equal(t, "claude-3", adminDTO.Model)
}

func TestUsageLogFromService_IncludesImageBillingMetadataForUserAndAdmin(t *testing.T) {
	t.Parallel()

	imageSize := "4K"
	inputSize := "1024x1024"
	outputSize := "3840x2160"
	source := "output"
	log := &service.UsageLog{
		RequestID:          "req_image_metadata",
		Model:              "gpt-image-2",
		ImageOutputTokens:  383,
		ImageOutputCost:    0.01149,
		ImageCount:         2,
		ImageSize:          &imageSize,
		ImageInputSize:     &inputSize,
		ImageOutputSize:    &outputSize,
		ImageSizeSource:    &source,
		ImageSizeBreakdown: map[string]int{"4K": 2},
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	for _, got := range []*UsageLog{userDTO, &adminDTO.UsageLog} {
		require.Equal(t, 383, got.ImageOutputTokens)
		require.InDelta(t, 0.01149, got.ImageOutputCost, 1e-12)
		require.Equal(t, 2, got.ImageCount)
		require.NotNil(t, got.ImageSize)
		require.Equal(t, imageSize, *got.ImageSize)
		require.NotNil(t, got.ImageInputSize)
		require.Equal(t, inputSize, *got.ImageInputSize)
		require.NotNil(t, got.ImageOutputSize)
		require.Equal(t, outputSize, *got.ImageOutputSize)
		require.NotNil(t, got.ImageSizeSource)
		require.Equal(t, source, *got.ImageSizeSource)
		require.Equal(t, map[string]int{"4K": 2}, got.ImageSizeBreakdown)
	}
}

func TestUsageLogFromService_PreservesHistoricalMissingImageSize(t *testing.T) {
	t.Parallel()

	log := &service.UsageLog{
		RequestID:  "req_legacy_image_missing_size",
		Model:      "gpt-image-2",
		ImageCount: 1,
		ImageSize:  nil,
	}

	dto := UsageLogFromService(log)
	require.Equal(t, 1, dto.ImageCount)
	require.Nil(t, dto.ImageSize)
	require.Nil(t, dto.ImageInputSize)
	require.Nil(t, dto.ImageOutputSize)
	require.Nil(t, dto.ImageSizeSource)
	require.Nil(t, dto.ImageSizeBreakdown)

	body, err := json.Marshal(dto)
	require.NoError(t, err)
	require.Contains(t, string(body), `"image_size":null`)
	require.NotContains(t, string(body), `"image_size":"2K"`)
}

func f64Ptr(value float64) *float64 {
	return &value
}

func TestUsageLogFromService_HidesInternalMappedReasoningEffortAndExposesLongContext(t *testing.T) {
	t.Parallel()

	mappedEffort := "xhigh"
	requestedEffort := "low"
	logMapped := &service.UsageLog{
		RequestID:                 "req_effort_mapped",
		Model:                     "gpt-5.4",
		ReasoningEffort:           &mappedEffort,
		RequestedReasoningEffort:  &requestedEffort,
		LongContextBillingApplied: true,
	}
	userDTO := UsageLogFromService(logMapped)
	adminDTO := UsageLogFromServiceAdmin(logMapped)
	require.NotNil(t, userDTO.ReasoningEffort)
	require.Equal(t, "low", *userDTO.ReasoningEffort)
	require.True(t, userDTO.LongContextBillingApplied)
	require.NotNil(t, adminDTO.ReasoningEffort)
	require.Equal(t, "low", *adminDTO.ReasoningEffort)
	require.NotNil(t, adminDTO.UpstreamReasoningEffort)
	require.Equal(t, "xhigh", *adminDTO.UpstreamReasoningEffort)
	require.True(t, adminDTO.LongContextBillingApplied)

	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.Contains(t, string(userJSON), `"reasoning_effort":"low"`)
	require.NotContains(t, string(userJSON), "upstream_reasoning_effort")
	require.NotContains(t, string(userJSON), "xhigh")

	// When requested and forwarded match, upstream_reasoning_effort is omitted.
	sameEffort := "high"
	logSame := &service.UsageLog{
		RequestID:                "req_effort_same",
		Model:                    "gpt-5.4",
		ReasoningEffort:          &sameEffort,
		RequestedReasoningEffort: &sameEffort,
	}
	adminSame := UsageLogFromServiceAdmin(logSame)
	require.NotNil(t, adminSame.ReasoningEffort)
	require.Equal(t, "high", *adminSame.ReasoningEffort)
	require.Nil(t, adminSame.UpstreamReasoningEffort)
}

func TestSanitizeUserErrorMessage_RedactsAndTruncates(t *testing.T) {
	t.Parallel()

	raw := `  failed: Bearer sk-1234567890abcdef token=my_secret_value {"api_key":"json_key_123","password":"pw","account_id":888,"channel_name":"priv-chan"} account_id=777 channel_id=55 upstream_url=https://internal.svc/v1`
	got := SanitizeUserErrorMessage(raw)
	for _, secret := range []string{"sk-1234567890abcdef", "my_secret_value", "json_key_123", `"pw"`, "888", "priv-chan", "777", "55", "internal.svc"} {
		require.NotContains(t, got, secret)
	}
	require.Contains(t, got, "[REDACTED]")

	long := make([]rune, 400)
	for i := range long {
		long[i] = '中'
	}
	trunc := SanitizeUserErrorMessage(string(long))
	require.LessOrEqual(t, len([]rune(trunc)), 300)
}

func TestUserErrorRequestFromService_EnforcesWhitelistAndGenericInternalMessages(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		phase       string
		errType     string
		adminCat    string
		rawMsg      string
		wantCat     string
		wantGeneric string
	}{
		{
			name:        "upstream returns generic message and ignores admin category",
			phase:       "upstream",
			errType:     "api_error",
			adminCat:    "account_pool",
			rawMsg:      "account=99 upstream 502 from internal.host",
			wantCat:     "upstream",
			wantGeneric: "Upstream service error, please try again later",
		},
		{
			name:        "internal returns generic message",
			phase:       "internal",
			errType:     "panic",
			adminCat:    "platform_error",
			rawMsg:      "sql: connection refused 10.0.0.1:5432",
			wantCat:     "internal",
			wantGeneric: "Internal server error, please try again later",
		},
		{
			name:        "routing returns service_unavailable generic message",
			phase:       "routing",
			errType:     "no_available_account",
			adminCat:    "account_pool",
			rawMsg:      "no active account in channel_id=12",
			wantCat:     "service_unavailable",
			wantGeneric: "Service temporarily unavailable, please try again later",
		},
		{
			name:     "request rate_limit ignores admin category and sanitizes message",
			phase:    "request",
			errType:  "rate_limit_error",
			adminCat: "business_limited",
			rawMsg:   `rate limited for {"token":"secret123"}`,
			wantCat:  "rate_limit",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := UserErrorRequestFromService(&service.OpsErrorLog{
				ID:               1,
				Phase:            tc.phase,
				Type:             tc.errType,
				ErrorCategory:    tc.adminCat,
				StatusCode:       503,
				ClientStatusCode: 429,
				Message:          tc.rawMsg,
			})
			require.NotNil(t, got)
			require.Equal(t, tc.wantCat, got.ErrorCategory)
			require.Equal(t, 429, got.StatusCode, "must strictly use ClientStatusCode without upstream fallback")
			if tc.wantGeneric != "" {
				require.Equal(t, tc.wantGeneric, got.Message)
			} else {
				require.NotContains(t, got.Message, "secret123")
			}
		})
	}
}
