package service

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

type countingPrivacyGroupRepo struct {
	GroupRepository
	group      *Group
	err        error
	liteCalls  atomic.Int32
	fullCalls  atomic.Int32
}

func (r *countingPrivacyGroupRepo) GetByIDLite(context.Context, int64) (*Group, error) {
	r.liteCalls.Add(1)
	if r.err != nil {
		return nil, r.err
	}
	return r.group, nil
}

func (r *countingPrivacyGroupRepo) GetByID(ctx context.Context, id int64) (*Group, error) {
	r.fullCalls.Add(1)
	return r.GetByIDLite(ctx, id)
}

// Direct requests schedule on the authenticated group, so the privacy gate
// comes from the auth snapshot in ctx instead of a group-table read per pick.
func TestOpenAIGatewayService_PrivacyGateReadsAuthGroupFromContext(t *testing.T) {
	groupID := int64(39101)
	for _, advanced := range []string{"false", "true"} {
		t.Run(map[string]string{"false": "legacy", "true": "advanced"}[advanced], func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)

			accounts := []Account{
				{ID: 39111, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0, GroupIDs: []int64{groupID}, Credentials: map[string]any{"plan_type": "team"}},
				{ID: 39112, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 5, GroupIDs: []int64{groupID}, Credentials: map[string]any{"plan_type": "team"}, Extra: map[string]any{"privacy_mode": PrivacyModeTrainingOff}},
			}
			repo := schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}}
			// The repository disagrees with ctx; reading it would admit 39111.
			groupRepo := &countingPrivacyGroupRepo{group: &Group{ID: groupID, Name: "stale", RequirePrivacySet: false}}
			svc := &OpenAIGatewayService{
				accountRepo:        repo,
				cache:              &schedulerTestGatewayCache{},
				cfg:                &config.Config{},
				rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService(advanced),
				concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{39111: true, 39112: true}}),
				schedulerSnapshot:  &SchedulerSnapshotService{accountRepo: repo, groupRepo: groupRepo},
			}
			ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{
				ID: groupID, Name: "privacy", Platform: PlatformOpenAI, Status: StatusActive,
				Hydrated: true, RequirePrivacySet: true,
			})

			selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
			require.NoError(t, err)
			require.NotNil(t, selection)
			require.Equal(t, int64(39112), selection.Account.ID)
			require.Zero(t, groupRepo.liteCalls.Load(), "privacy gate must not read the group table for the auth group")
			require.Zero(t, groupRepo.fullCalls.Load(), "privacy gate must never call full GetByID")
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
		})
	}
}

func TestOpenAIGatewayService_PrivacyGateMismatchedCtxGroupFallsBackToLiteAndFailClosed(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)

	scheduledGroupID := int64(39202)
	authGroupID := int64(39201)
	accounts := []Account{
		{ID: 39211, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0, GroupIDs: []int64{scheduledGroupID}, Credentials: map[string]any{"plan_type": "team"}},
		{ID: 39212, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 5, GroupIDs: []int64{scheduledGroupID}, Credentials: map[string]any{"plan_type": "team"}, Extra: map[string]any{"privacy_mode": PrivacyModeTrainingOff}},
	}
	repo := schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}}
	ctx := context.WithValue(context.Background(), ctxkey.Group, &Group{
		ID: authGroupID, Name: "composite-auth", Platform: PlatformComposite, Status: StatusActive,
		Hydrated: true, RequirePrivacySet: false,
	})

	t.Run("mismatched group falls back to GetByIDLite", func(t *testing.T) {
		groupRepo := &countingPrivacyGroupRepo{group: &Group{ID: scheduledGroupID, Name: "member", RequirePrivacySet: true}}
		svc := &OpenAIGatewayService{
			accountRepo:        repo,
			cache:              &schedulerTestGatewayCache{},
			cfg:                &config.Config{},
			rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService("true"),
			concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{39211: true, 39212: true}}),
			schedulerSnapshot:  &SchedulerSnapshotService{accountRepo: repo, groupRepo: groupRepo},
		}

		selection, _, err := svc.SelectAccountWithScheduler(ctx, &scheduledGroupID, "", "", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
		require.NoError(t, err)
		require.NotNil(t, selection)
		require.Equal(t, int64(39212), selection.Account.ID)
		require.GreaterOrEqual(t, groupRepo.liteCalls.Load(), int32(1))
		require.Zero(t, groupRepo.fullCalls.Load(), "must use GetByIDLite instead of GetByID")
		if selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
	})

	t.Run("group lookup error fails closed", func(t *testing.T) {
		groupRepo := &countingPrivacyGroupRepo{err: errors.New("db unavailable")}
		svc := &OpenAIGatewayService{
			accountRepo:        repo,
			cache:              &schedulerTestGatewayCache{},
			cfg:                &config.Config{},
			rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService("true"),
			concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{39211: true, 39212: true}}),
			schedulerSnapshot:  &SchedulerSnapshotService{accountRepo: repo, groupRepo: groupRepo},
		}

		selection, _, err := svc.SelectAccountWithScheduler(ctx, &scheduledGroupID, "", "", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
		require.NoError(t, err)
		require.NotNil(t, selection)
		require.Equal(t, int64(39212), selection.Account.ID, "lookup failure must fail closed and reject account without privacy set")
		require.Zero(t, groupRepo.fullCalls.Load())
		if selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
	})
}

func TestAPIKeyAuthSnapshotRequirePrivacySetRoundtrip(t *testing.T) {
	svc := &APIKeyService{}
	groupID := int64(39301)
	apiKey := &APIKey{
		ID:      101,
		UserID:  201,
		GroupID: &groupID,
		Key:     "sk-privacy-roundtrip",
		Status:  StatusActive,
		User:    &User{ID: 201, Status: StatusActive, Role: RoleUser},
		Group: &Group{
			ID:                groupID,
			Name:              "privacy-group",
			Platform:          PlatformOpenAI,
			Status:            StatusActive,
			SubscriptionType:  SubscriptionTypeStandard,
			RateMultiplier:    1,
			RequirePrivacySet: true,
		},
	}

	payload, err := json.Marshal(&APIKeyAuthCacheEntry{Snapshot: svc.snapshotFromAPIKey(context.Background(), apiKey)})
	require.NoError(t, err)
	var restored APIKeyAuthCacheEntry
	require.NoError(t, json.Unmarshal(payload, &restored))
	materialized, used, err := svc.applyAuthCacheEntry(apiKey.Key, &restored)
	require.NoError(t, err)
	require.True(t, used)
	require.True(t, materialized.Group.RequirePrivacySet)
}
