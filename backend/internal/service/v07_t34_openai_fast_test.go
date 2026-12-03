//go:build unit

package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func v07T34FastGroup(id int64, platform string) *Group {
	return &Group{
		ID:              id,
		Name:            "v07-t34-fast",
		Platform:        platform,
		Status:          StatusActive,
		Hydrated:        true,
		ForceOpenAIFast: true,
		FreeOpenAIFast:  true,
		RateMultiplier:  1,
	}
}

func v07T34FastContext(group *Group) context.Context {
	return context.WithValue(context.Background(), ctxkey.Group, group)
}

func TestV07T34_GroupForceOpenAIFast_BodySetsPriority(t *testing.T) {
	svc := newOpenAIGatewayServiceWithSettings(t, DefaultOpenAIFastPolicySettings())
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	group := v07T34FastGroup(7, PlatformOpenAI)
	ctx := v07T34FastContext(group)

	for _, body := range []string{
		`{"model":"gpt-5.5"}`,
		`{"model":"gpt-5.5","service_tier":"flex"}`,
		`{"model":"gpt-5.5","service_tier":"default"}`,
	} {
		updated, err := svc.applyOpenAIFastPolicyToBody(ctx, account, "gpt-5.5", []byte(body))
		require.NoError(t, err)
		require.Equal(t, OpenAIFastTierPriority, gjson.GetBytes(updated, "service_tier").String(), body)
	}
}

func TestV07T34_GroupForceOpenAIFast_PolicyStillAuthoritative(t *testing.T) {
	svc := newOpenAIGatewayServiceWithSettings(t, openAIFastFilterPriorityPolicy())
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	group := v07T34FastGroup(8, PlatformOpenAI)
	ctx := v07T34FastContext(group)

	updated, err := svc.applyOpenAIFastPolicyToBody(ctx, account, "gpt-5.5", []byte(`{"model":"gpt-5.5"}`))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(updated, "service_tier").Exists(), "policy filter must still remove the tier")

	frame := []byte(`{"type":"response.create","model":"gpt-5.5"}`)
	updatedFrame, blocked, err := svc.applyOpenAIFastPolicyToWSResponseCreate(ctx, account, "gpt-5.5", frame)
	require.NoError(t, err)
	require.Nil(t, blocked)
	require.False(t, gjson.GetBytes(updatedFrame, "service_tier").Exists(), "WS policy filter must still remove the tier")
}

func TestV07T34_GroupForceOpenAIFast_NonOpenAIDoesNotApply(t *testing.T) {
	svc := newOpenAIGatewayServiceWithSettings(t, DefaultOpenAIFastPolicySettings())
	account := &Account{Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
	group := v07T34FastGroup(9, PlatformAnthropic)
	ctx := v07T34FastContext(group)

	body := []byte(`{"model":"claude-sonnet-5","service_tier":"flex"}`)
	updated, err := svc.applyOpenAIFastPolicyToBody(ctx, account, "claude-sonnet-5", body)
	require.NoError(t, err)
	require.Equal(t, string(body), string(updated))
}

func TestV07T34_GroupForceOpenAIFast_WSFrameSetsPriority(t *testing.T) {
	svc := newOpenAIGatewayServiceWithSettings(t, DefaultOpenAIFastPolicySettings())
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	group := v07T34FastGroup(10, PlatformOpenAI)
	ctx := v07T34FastContext(group)

	frame := []byte(`{"type":"response.create","model":"gpt-5.5"}`)
	updated, blocked, err := svc.applyOpenAIFastPolicyToWSResponseCreate(ctx, account, "gpt-5.5", frame)
	require.NoError(t, err)
	require.Nil(t, blocked)
	require.Equal(t, OpenAIFastTierPriority, gjson.GetBytes(updated, "service_tier").String())
}

func TestV07T34_FreeOpenAIFast_ChargesStandardActualCost(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	userRepo := &openAIRecordUsageUserRepoStub{}
	subRepo := &openAIRecordUsageSubRepoStub{}
	svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, subRepo, nil)

	groupID := int64(77)
	serviceTier := "priority"
	apiKey := &APIKey{
		ID:      1020,
		GroupID: &groupID,
		Group: &Group{
			ID: groupID, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
			RateMultiplier: 1, FreeOpenAIFast: true,
		},
	}

	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID:   "resp_v07_t34_free_fast",
			ServiceTier: &serviceTier,
			Usage:       OpenAIUsage{InputTokens: 100, OutputTokens: 50},
			Model:       "gpt-5.4",
			Duration:    time.Second,
		},
		APIKey:  apiKey,
		User:    &User{ID: 2020},
		Account: &Account{ID: 3020, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
	})
	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.NotNil(t, usageRepo.lastLog.ServiceTier)
	require.Equal(t, "priority", *usageRepo.lastLog.ServiceTier)

	baseCost, calcErr := svc.billingService.CalculateCost("gpt-5.4", UsageTokens{InputTokens: 100, OutputTokens: 50}, 1.0)
	require.NoError(t, calcErr)
	require.InDelta(t, baseCost.TotalCost*2, usageRepo.lastLog.TotalCost, 1e-10)
	require.InDelta(t, baseCost.TotalCost, usageRepo.lastLog.ActualCost, 1e-10)
}

func TestV07T34_FreeOpenAIFast_MissingPricingKeepsZeroCostLog(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	userRepo := &openAIRecordUsageUserRepoStub{}
	subRepo := &openAIRecordUsageSubRepoStub{}
	svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, subRepo, nil)

	groupID := int64(78)
	serviceTier := "priority"
	apiKey := &APIKey{
		ID:      1021,
		GroupID: &groupID,
		Group: &Group{
			ID: groupID, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
			RateMultiplier: 1, FreeOpenAIFast: true,
		},
	}

	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID:   "resp_v07_t34_free_fast_missing_pricing",
			ServiceTier: &serviceTier,
			Usage:       OpenAIUsage{InputTokens: 1200, OutputTokens: 300},
			Model:       "pricing-missing-v07-t34",
			Duration:    time.Second,
		},
		APIKey:  apiKey,
		User:    &User{ID: 2021},
		Account: &Account{ID: 3021, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
	})
	require.NoError(t, err)
	require.Equal(t, 1, usageRepo.calls)
	require.NotNil(t, usageRepo.lastLog)
	require.Zero(t, usageRepo.lastLog.TotalCost)
	require.Zero(t, usageRepo.lastLog.ActualCost)
	require.NotNil(t, usageRepo.lastLog.ServiceTier)
	require.Equal(t, "priority", *usageRepo.lastLog.ServiceTier)
}

func TestV07T34_GroupBillsOpenAIFastAtStandard_RequiresOpenAIAccount(t *testing.T) {
	apiKey := &APIKey{Group: &Group{Platform: PlatformOpenAI, FreeOpenAIFast: true}}
	require.True(t, groupBillsOpenAIFastAtStandard(apiKey, &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, "priority"))
	require.True(t, groupBillsOpenAIFastAtStandard(apiKey, &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, "fast"))
	require.False(t, groupBillsOpenAIFastAtStandard(apiKey, &Account{Platform: PlatformGrok, Type: AccountTypeAPIKey}, "priority"))
	require.False(t, groupBillsOpenAIFastAtStandard(apiKey, &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, "default"))
}

func TestV07T34_CreateGroup_NormalizesFastFlagsByPlatform(t *testing.T) {
	for _, tc := range []struct {
		name     string
		platform string
		want     bool
	}{
		{name: "openai", platform: PlatformOpenAI, want: true},
		{name: "antigravity", platform: PlatformAntigravity, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &groupRepoStubForAdmin{}
			svc := &adminServiceImpl{groupRepo: repo}
			_, err := svc.CreateGroup(context.Background(), &CreateGroupInput{
				Name: "fast-" + tc.name, Platform: tc.platform, RateMultiplier: 1,
				ForceOpenAIFast: true, FreeOpenAIFast: true,
			})
			require.NoError(t, err)
			require.NotNil(t, repo.created)
			require.Equal(t, tc.want, repo.created.ForceOpenAIFast)
			require.Equal(t, tc.want, repo.created.FreeOpenAIFast)
		})
	}
}

func TestV07T34_UpdateGroup_ClearsFastFlagsWhenPlatformChanges(t *testing.T) {
	repo := &groupRepoStubForAdmin{getByID: v07T34FastGroup(1, PlatformOpenAI)}
	invalidator := &authCacheInvalidatorStub{}
	svc := &adminServiceImpl{groupRepo: repo, authCacheInvalidator: invalidator}

	_, err := svc.UpdateGroup(context.Background(), 1, &UpdateGroupInput{Platform: PlatformAntigravity})
	require.NoError(t, err)
	require.NotNil(t, repo.updated)
	require.False(t, repo.updated.ForceOpenAIFast)
	require.False(t, repo.updated.FreeOpenAIFast)
	require.Equal(t, []int64{1}, invalidator.groupIDs)
}

func TestV07T34_UpdateGroup_PreservesFastFlagsOnOpenAI(t *testing.T) {
	repo := &groupRepoStubForAdmin{getByID: v07T34FastGroup(2, PlatformOpenAI)}
	svc := &adminServiceImpl{groupRepo: repo}
	enabled := true

	_, err := svc.UpdateGroup(context.Background(), 2, &UpdateGroupInput{
		ForceOpenAIFast: &enabled, FreeOpenAIFast: &enabled,
	})
	require.NoError(t, err)
	require.NotNil(t, repo.updated)
	require.True(t, repo.updated.ForceOpenAIFast)
	require.True(t, repo.updated.FreeOpenAIFast)
}

func TestV07T34_DuplicateGroup_PreservesFastFlags(t *testing.T) {
	source := v07T34FastGroup(3, PlatformOpenAI)
	duplicate := cloneGroupForDuplicate(source)
	require.True(t, duplicate.ForceOpenAIFast)
	require.True(t, duplicate.FreeOpenAIFast)
	require.Equal(t, duplicateGroupInactiveStatus, duplicate.Status)
}

func TestV07T34_AuthSnapshot_RoundtripsFastFlags(t *testing.T) {
	groupID := int64(50)
	apiKey := &APIKey{
		ID: 82, UserID: 40, GroupID: &groupID, Key: "sk-v07-t34-fast", Status: StatusActive,
		User:  &User{ID: 40, Status: StatusActive},
		Group: v07T34FastGroup(groupID, PlatformOpenAI),
	}
	svc := &APIKeyService{}

	snapshot := svc.snapshotFromAPIKey(context.Background(), apiKey)
	require.Equal(t, apiKeyAuthSnapshotVersion, snapshot.Version)
	require.NotNil(t, snapshot.Group)
	require.True(t, snapshot.Group.ForceOpenAIFast)
	require.True(t, snapshot.Group.FreeOpenAIFast)

	payload, err := json.Marshal(&APIKeyAuthCacheEntry{Snapshot: snapshot})
	require.NoError(t, err)
	var cached APIKeyAuthCacheEntry
	require.NoError(t, json.Unmarshal(payload, &cached))

	materialized, used, err := svc.applyAuthCacheEntry(apiKey.Key, &cached)
	require.NoError(t, err)
	require.True(t, used)
	require.NotNil(t, materialized.Group)
	require.True(t, materialized.Group.ForceOpenAIFast)
	require.True(t, materialized.Group.FreeOpenAIFast)
}
