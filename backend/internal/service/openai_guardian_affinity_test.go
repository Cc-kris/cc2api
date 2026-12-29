//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type guardianAffinityGroupRepo struct {
	GroupRepository
	group *Group
	err   error
}

type guardianAffinityAccountRepo struct {
	schedulerGroupAwareOpenAIAccountRepo
	setErrorCalls int
}

func (r *guardianAffinityAccountRepo) SetError(context.Context, int64, string) error {
	r.setErrorCalls++
	return nil
}

func (r guardianAffinityGroupRepo) GetByID(context.Context, int64) (*Group, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.group, nil
}

func (r guardianAffinityGroupRepo) GetByIDLite(context.Context, int64) (*Group, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.group, nil
}

func guardianAffinityTestContext(t *testing.T, model, subagent, parentHeader, metadata string) context.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	c.Request.Header.Set(openAISubagentHeader, subagent)
	if parentHeader != "" {
		c.Request.Header.Set(codexParentThreadIDHeader, parentHeader)
	}
	if metadata != "" {
		c.Request.Header.Set(codexTurnMetadataHeader, metadata)
	}
	return WithOpenAIGuardianParentAffinity(context.Background(), c, nil, model)
}

func newGuardianSchedulerRateLimitService(advanced, stickyWeighted string) *RateLimitService {
	rl := newOpenAIAdvancedSchedulerRateLimitService(advanced)
	if stickyWeighted != "" {
		rl.settingService.settingRepo.(*openAIAdvancedSchedulerSettingRepoStub).values["openai_advanced_scheduler_sticky_weighted_enabled"] = stickyWeighted
	}
	return rl
}

func TestWithOpenAIGuardianParentAffinity_RequiresUnambiguousReviewLineage(t *testing.T) {
	parentID := "11111111-1111-4111-8111-111111111111"
	wantHash := DeriveSessionHashFromSeed(parentID)

	for _, subagent := range []string{"guardian", "review", "GUARDIAN"} {
		t.Run(subagent, func(t *testing.T) {
			ctx := guardianAffinityTestContext(t, codexAutoReviewModel, subagent, parentID, `{"parent_thread_id":"`+parentID+`"}`)
			affinity, ok := openAIGuardianParentAffinityFromContext(ctx)
			require.True(t, ok)
			require.Equal(t, wantHash, affinity.currentSessionHash)
		})
	}

	t.Run("metadata only", func(t *testing.T) {
		ctx := guardianAffinityTestContext(t, codexAutoReviewModel, "guardian", "", `{"parent_thread_id":"`+parentID+`"}`)
		_, ok := openAIGuardianParentAffinityFromContext(ctx)
		require.True(t, ok)
	})

	t.Run("websocket envelope metadata", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/openai/v1/responses", nil)
		body := []byte(`{"type":"response.create","response":{"model":"codex-auto-review","client_metadata":{"x-codex-turn-metadata":"{\"parent_thread_id\":\"` + parentID + `\",\"subagent_kind\":\"guardian\"}"}}}`)
		ctx := WithOpenAIGuardianParentAffinity(context.Background(), c, body, codexAutoReviewModel)
		affinity, ok := openAIGuardianParentAffinityFromContext(ctx)
		require.True(t, ok)
		require.Equal(t, wantHash, affinity.currentSessionHash)
	})

	for name, ctx := range map[string]context.Context{
		"ordinary model":       guardianAffinityTestContext(t, "gpt-5.4", "guardian", parentID, ""),
		"ordinary subagent":    guardianAffinityTestContext(t, codexAutoReviewModel, "collab_spawn", parentID, ""),
		"missing parent":       guardianAffinityTestContext(t, codexAutoReviewModel, "guardian", "", ""),
		"conflicting lineage":  guardianAffinityTestContext(t, codexAutoReviewModel, "guardian", parentID, `{"parent_thread_id":"different-parent"}`),
		"conflicting subagent": guardianAffinityTestContext(t, codexAutoReviewModel, "guardian", parentID, `{"parent_thread_id":"`+parentID+`","subagent_kind":"collab_spawn"}`),
	} {
		t.Run(name, func(t *testing.T) {
			_, ok := openAIGuardianParentAffinityFromContext(ctx)
			require.False(t, ok)
		})
	}
}

func TestOpenAIGatewayService_GuardianParentAffinitySelectsParentAccountAcrossSchedulers(t *testing.T) {
	parentID := "22222222-2222-4222-8222-222222222222"
	parentHash := DeriveSessionHashFromSeed(parentID)
	groupID := int64(102001)

	for _, mode := range []struct {
		name           string
		advanced       string
		stickyWeighted string
		childSession   string
	}{
		{name: "legacy", advanced: "false", childSession: "guardian-child-session"},
		{name: "legacy empty child session", advanced: "false", childSession: ""},
		{name: "advanced", advanced: "true", childSession: "guardian-child-session"},
		{name: "advanced sticky weighted", advanced: "true", stickyWeighted: "true", childSession: "guardian-child-session"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			accounts := []Account{
				{
					ID: 39001, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
					Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 10,
					GroupIDs: []int64{groupID}, Credentials: map[string]any{"plan_type": "team"},
				},
				{
					ID: 39002, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
					Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0,
					GroupIDs: []int64{groupID}, Credentials: map[string]any{"plan_type": "team"},
				},
			}
			cfg := &config.Config{}
			cfg.Gateway.OpenAIWS.LBTopK = 2
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + parentHash: 39001}}
			svc := &OpenAIGatewayService{
				accountRepo:        schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}},
				cache:              cache,
				cfg:                cfg,
				rateLimitService:   newGuardianSchedulerRateLimitService(mode.advanced, mode.stickyWeighted),
				concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{39001: true, 39002: true}}),
			}

			ctx := guardianAffinityTestContext(t, codexAutoReviewModel, "guardian", parentID, "")
			selection, decision, err := svc.SelectAccountWithScheduler(
				ctx, &groupID, "", mode.childSession, codexAutoReviewModel,
				nil, OpenAIUpstreamTransportAny, false,
			)
			require.NoError(t, err)
			require.NotNil(t, selection)
			require.Equal(t, int64(39001), selection.Account.ID)
			require.Equal(t, openAIAccountScheduleLayerGuardianParent, decision.Layer)
			require.Zero(t, cache.deletedSessions["openai:"+parentHash])
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
		})
	}
}

func TestOpenAIGatewayService_GuardianParentAffinityFallsBackWithoutCrossGroupOrFailoverBypass(t *testing.T) {
	parentID := "33333333-3333-4333-8333-333333333333"
	parentHash := DeriveSessionHashFromSeed(parentID)
	groupID := int64(102011)
	otherGroupID := int64(102012)
	now := time.Now().UTC()

	for _, tc := range []struct {
		name         string
		parentGroups []int64
		parentExtra  map[string]any
		excluded     map[int64]struct{}
	}{
		{name: "parent moved out of group", parentGroups: []int64{otherGroupID}},
		{name: "parent excluded after upstream failure", parentGroups: []int64{groupID}, excluded: map[int64]struct{}{39011: {}}},
		{
			name:         "parent quota auto-paused falls back cleanly",
			parentGroups: []int64{groupID},
			parentExtra: map[string]any{
				"codex_5h_used_percent":   99.0,
				"auto_pause_5h_threshold": 0.95,
				"codex_usage_updated_at":  now.Format(time.RFC3339),
				"codex_5h_reset_at":       now.Add(time.Hour).Format(time.RFC3339),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := []Account{
				{ID: 39011, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0, GroupIDs: tc.parentGroups, Credentials: map[string]any{"plan_type": "team"}, Extra: tc.parentExtra},
				{ID: 39012, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 5, GroupIDs: []int64{groupID}, Credentials: map[string]any{"plan_type": "team"}},
			}
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + parentHash: 39011}}
			svc := &OpenAIGatewayService{
				accountRepo:        schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}},
				cache:              cache,
				cfg:                &config.Config{},
				rateLimitService:   newGuardianSchedulerRateLimitService("true", ""),
				concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{39011: true, 39012: true}}),
			}

			ctx := guardianAffinityTestContext(t, codexAutoReviewModel, "guardian", parentID, "")
			selection, _, err := svc.SelectAccountWithScheduler(
				ctx, &groupID, "", "guardian-fallback-child", codexAutoReviewModel,
				tc.excluded, OpenAIUpstreamTransportAny, false,
			)
			require.NoError(t, err)
			require.NotNil(t, selection)
			require.Equal(t, int64(39012), selection.Account.ID)
			require.Zero(t, cache.deletedSessions["openai:"+parentHash], "a child request must never delete its parent's binding")
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
		})
	}
}

func TestOpenAIGatewayService_GuardianParentHashCollisionPreservesParentBinding(t *testing.T) {
	parentID := "44444444-4444-4444-8444-444444444444"
	parentHash := DeriveSessionHashFromSeed(parentID)
	groupID := int64(102021)
	otherGroupID := int64(102022)

	for _, advanced := range []string{"false", "true"} {
		t.Run(map[string]string{"false": "legacy", "true": "advanced"}[advanced], func(t *testing.T) {
			accounts := []Account{
				{ID: 39021, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0, GroupIDs: []int64{otherGroupID}, Credentials: map[string]any{"plan_type": "team"}},
				{ID: 39022, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 5, GroupIDs: []int64{groupID}, Credentials: map[string]any{"plan_type": "team"}},
			}
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + parentHash: 39021}}
			svc := &OpenAIGatewayService{
				accountRepo:        schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}},
				cache:              cache,
				cfg:                &config.Config{},
				rateLimitService:   newGuardianSchedulerRateLimitService(advanced, ""),
				concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{39021: true, 39022: true}}),
			}

			ctx := guardianAffinityTestContext(t, codexAutoReviewModel, "guardian", parentID, "")
			selection, _, err := svc.SelectAccountWithScheduler(
				ctx, &groupID, "", parentHash, codexAutoReviewModel,
				nil, OpenAIUpstreamTransportAny, false,
			)
			require.NoError(t, err)
			require.NotNil(t, selection)
			require.Equal(t, int64(39022), selection.Account.ID)
			require.NoError(t, svc.BindStickySession(ctx, &groupID, parentHash, selection.Account.ID))
			require.Equal(t, int64(39021), cache.sessionBindings["openai:"+parentHash])
			require.Zero(t, cache.deletedSessions["openai:"+parentHash])
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
		})
	}
}

func TestOpenAIGatewayService_GuardianParentAffinityHonorsRequiredPrivacy(t *testing.T) {
	parentID := "55555555-5555-4555-8555-555555555555"
	parentHash := DeriveSessionHashFromSeed(parentID)
	groupID := int64(102031)

	for _, advanced := range []string{"false", "true"} {
		t.Run(map[string]string{"false": "legacy", "true": "advanced"}[advanced], func(t *testing.T) {
			accounts := []Account{
				{ID: 39031, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0, GroupIDs: []int64{groupID}, Credentials: map[string]any{"plan_type": "team"}},
				{ID: 39032, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 5, GroupIDs: []int64{groupID}, Credentials: map[string]any{"plan_type": "team"}, Extra: map[string]any{"privacy_mode": PrivacyModeTrainingOff}},
			}
			repo := &guardianAffinityAccountRepo{schedulerGroupAwareOpenAIAccountRepo: schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}}}
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + parentHash: 39031}}
			svc := &OpenAIGatewayService{
				accountRepo:        repo,
				cache:              cache,
				cfg:                &config.Config{},
				rateLimitService:   newGuardianSchedulerRateLimitService(advanced, ""),
				concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{39031: true, 39032: true}}),
				schedulerSnapshot: &SchedulerSnapshotService{
					accountRepo: repo,
					groupRepo:   guardianAffinityGroupRepo{group: &Group{ID: groupID, Name: "privacy", RequirePrivacySet: true}},
				},
			}

			ctx := guardianAffinityTestContext(t, codexAutoReviewModel, "guardian", parentID, "")
			selection, _, err := svc.SelectAccountWithScheduler(
				ctx, &groupID, "", "guardian-privacy-child", codexAutoReviewModel,
				nil, OpenAIUpstreamTransportAny, false,
			)
			require.NoError(t, err)
			require.NotNil(t, selection)
			require.Equal(t, int64(39032), selection.Account.ID)
			require.Zero(t, repo.setErrorCalls, "a group-scoped privacy gate must not globally error a shared account")
			require.False(t, svc.isOpenAIAccountRuntimeBlocked(&accounts[0]))
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
		})
	}
}

func TestOpenAIGatewayService_PreviousResponseHonorsGroupAndRequiredPrivacy(t *testing.T) {
	groupID := int64(3904)

	tests := []struct {
		name         string
		boundAccount Account
		groupErr     error
	}{
		{
			name: "privacy unset",
			boundAccount: Account{
				ID: 39041, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Status: StatusActive, Schedulable: true, Concurrency: 1,
				GroupIDs: []int64{groupID},
				Extra:    map[string]any{"openai_apikey_responses_websockets_v2_enabled": true},
			},
		},
		{
			name: "privacy policy lookup error fails closed",
			boundAccount: Account{
				ID: 39041, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Status: StatusActive, Schedulable: true, Concurrency: 1,
				GroupIDs: []int64{groupID},
				Extra:    map[string]any{"openai_apikey_responses_websockets_v2_enabled": true},
			},
			groupErr: errors.New("group repository unavailable"),
		},
		{
			name: "different group",
			boundAccount: Account{
				ID: 39041, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Status: StatusActive, Schedulable: true, Concurrency: 1,
				GroupIDs: []int64{groupID + 1},
				Extra: map[string]any{
					"openai_apikey_responses_websockets_v2_enabled": true,
					"privacy_mode": PrivacyModeTrainingOff,
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fallback := Account{
				ID: 39042, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 5,
				GroupIDs: []int64{groupID},
				Extra: map[string]any{
					"openai_apikey_responses_websockets_v2_enabled": true,
					"privacy_mode": PrivacyModeTrainingOff,
				},
			}
			accounts := []Account{tc.boundAccount, fallback}
			repo := &guardianAffinityAccountRepo{schedulerGroupAwareOpenAIAccountRepo: schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}}}
			cache := &schedulerTestGatewayCache{}
			store := NewOpenAIWSStateStore(cache)
			groupRepo := guardianAffinityGroupRepo{
				group: &Group{
					ID: groupID, Name: "privacy-required", Platform: PlatformOpenAI,
					Status: StatusActive, RequirePrivacySet: true,
				},
				err: tc.groupErr,
			}
			cfg := newOpenAIWSV2TestConfig()
			svc := &OpenAIGatewayService{
				accountRepo:        repo,
				cache:              cache,
				cfg:                cfg,
				rateLimitService:   newGuardianSchedulerRateLimitService("true", ""),
				concurrencyService: NewConcurrencyService(&schedulerTestConcurrencyCache{}),
				openaiWSStateStore: store,
				schedulerSnapshot: &SchedulerSnapshotService{
					accountRepo: repo,
					groupRepo:   groupRepo,
				},
			}
			responseID := "resp_privacy_guard"
			require.NoError(t, store.BindResponseAccount(context.Background(), groupID, responseID, tc.boundAccount.ID, time.Hour))

			directSelection, directErr := svc.SelectAccountByPreviousResponseID(
				context.Background(), &groupID, responseID, codexAutoReviewModel, nil, false,
			)
			require.NoError(t, directErr)
			require.Nil(t, directSelection, "the previous-response helper must enforce fresh group/privacy state")

			selection, decision, err := svc.SelectAccountWithSchedulerForCapability(
				context.Background(), &groupID, responseID, "", codexAutoReviewModel,
				nil, OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityResponses,
				false, false, true,
			)
			if tc.groupErr == nil {
				require.NoError(t, err)
				require.NotNil(t, selection)
				require.Equal(t, fallback.ID, selection.Account.ID)
				require.NotEqual(t, openAIAccountScheduleLayerPreviousResponse, decision.Layer)
				if selection.ReleaseFunc != nil {
					selection.ReleaseFunc()
				}
			}
			require.Zero(t, repo.setErrorCalls)
			boundAccountID, getErr := store.GetResponseAccount(context.Background(), groupID, responseID)
			require.NoError(t, getErr)
			require.Equal(t, tc.boundAccount.ID, boundAccountID, "transient policy misses must preserve the response binding")
		})
	}
}

func TestOpenAIGatewayService_PreviousResponseSimpleModeIgnoresGroupMembership(t *testing.T) {
	groupID := int64(3905)
	bound := Account{
		ID: 39051, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Concurrency: 1,
		GroupIDs: []int64{groupID + 1},
		Extra:    map[string]any{"openai_apikey_responses_websockets_v2_enabled": true},
	}
	fallback := Account{
		ID: 39052, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 10,
		GroupIDs: []int64{groupID},
		Extra:    map[string]any{"openai_apikey_responses_websockets_v2_enabled": true},
	}
	accounts := []Account{bound, fallback}
	repo := &guardianAffinityAccountRepo{schedulerGroupAwareOpenAIAccountRepo: schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}}}
	cache := &schedulerTestGatewayCache{}
	store := NewOpenAIWSStateStore(cache)
	cfg := newOpenAIWSV2TestConfig()
	cfg.RunMode = config.RunModeSimple
	svc := &OpenAIGatewayService{
		accountRepo:        repo,
		cache:              cache,
		cfg:                cfg,
		rateLimitService:   newGuardianSchedulerRateLimitService("true", ""),
		concurrencyService: NewConcurrencyService(&schedulerTestConcurrencyCache{}),
		openaiWSStateStore: store,
		schedulerSnapshot: &SchedulerSnapshotService{
			accountRepo: repo,
			groupRepo: guardianAffinityGroupRepo{group: &Group{
				ID: groupID, Name: "simple-mode", Platform: PlatformOpenAI, Status: StatusActive,
			}},
		},
	}
	responseID := "resp_simple_mode_cross_group"
	require.NoError(t, store.BindResponseAccount(context.Background(), groupID, responseID, bound.ID, time.Hour))

	directSelection, err := svc.SelectAccountByPreviousResponseID(
		context.Background(), &groupID, responseID, codexAutoReviewModel, nil, false,
	)
	require.NoError(t, err)
	require.NotNil(t, directSelection)
	require.Equal(t, bound.ID, directSelection.Account.ID)
	if directSelection.ReleaseFunc != nil {
		directSelection.ReleaseFunc()
	}

	selection, decision, err := svc.SelectAccountWithSchedulerForCapability(
		context.Background(), &groupID, responseID, "", codexAutoReviewModel,
		nil, OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityResponses,
		false, false, true,
	)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, bound.ID, selection.Account.ID)
	require.Equal(t, openAIAccountScheduleLayerPreviousResponse, decision.Layer)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}

func TestWithOpenAIGuardianParentAffinity_T11_DuplicateConflictingHeadersFallbackToNormalSelection(t *testing.T) {
	parentID := "66666666-6666-4666-8666-666666666666"
	parentHash := DeriveSessionHashFromSeed(parentID)
	groupID := int64(102051)

	newTestGin := func(setup func(h http.Header)) *gin.Context {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
		setup(c.Request.Header)
		return c
	}

	// Duplicate identical headers remain unambiguous and accepted.
	t.Run("duplicate identical headers allowed", func(t *testing.T) {
		c := newTestGin(func(h http.Header) {
			h.Add(openAISubagentHeader, "guardian")
			h.Add(openAISubagentHeader, "GUARDIAN")
			h.Add(codexParentThreadIDHeader, parentID)
			h.Add(codexParentThreadIDHeader, parentID)
			h.Add(codexTurnMetadataHeader, `{"parent_thread_id":"`+parentID+`","subagent_kind":"guardian"}`)
			h.Add(codexTurnMetadataHeader, `{"subagent_kind":"GUARDIAN","parent_thread_id":"`+parentID+`"}`)
		})
		ctx := WithOpenAIGuardianParentAffinity(context.Background(), c, nil, codexAutoReviewModel)
		affinity, ok := openAIGuardianParentAffinityFromContext(ctx)
		require.True(t, ok)
		require.Equal(t, parentHash, affinity.currentSessionHash)
	})

	conflictCases := []struct {
		name  string
		setup func(h http.Header)
	}{
		{
			name: "duplicate conflicting subagent headers",
			setup: func(h http.Header) {
				h.Add(openAISubagentHeader, "guardian")
				h.Add(openAISubagentHeader, "collab_spawn")
				h.Set(codexParentThreadIDHeader, parentID)
			},
		},
		{
			name: "duplicate guardian and review subagent headers",
			setup: func(h http.Header) {
				h.Add(openAISubagentHeader, "guardian")
				h.Add(openAISubagentHeader, "review")
				h.Set(codexParentThreadIDHeader, parentID)
			},
		},
		{
			name: "duplicate conflicting parent thread headers",
			setup: func(h http.Header) {
				h.Set(openAISubagentHeader, "guardian")
				h.Add(codexParentThreadIDHeader, parentID)
				h.Add(codexParentThreadIDHeader, "other-parent-thread")
			},
		},
		{
			name: "duplicate parent header with blank second value",
			setup: func(h http.Header) {
				h.Set(openAISubagentHeader, "guardian")
				h.Add(codexParentThreadIDHeader, parentID)
				h.Add(codexParentThreadIDHeader, "")
			},
		},
		{
			name: "duplicate conflicting turn metadata headers",
			setup: func(h http.Header) {
				h.Set(openAISubagentHeader, "guardian")
				h.Add(codexTurnMetadataHeader, `{"parent_thread_id":"`+parentID+`","subagent_kind":"guardian"}`)
				h.Add(codexTurnMetadataHeader, `{"parent_thread_id":"other-parent-thread","subagent_kind":"guardian"}`)
			},
		},
		{
			name: "duplicate turn metadata headers with second malformed",
			setup: func(h http.Header) {
				h.Set(openAISubagentHeader, "guardian")
				h.Set(codexParentThreadIDHeader, parentID)
				h.Add(codexTurnMetadataHeader, `{"parent_thread_id":"`+parentID+`"}`)
				h.Add(codexTurnMetadataHeader, `{corrupt`)
			},
		},
	}

	for _, tc := range conflictCases {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestGin(tc.setup)
			ctx := WithOpenAIGuardianParentAffinity(context.Background(), c, nil, codexAutoReviewModel)
			_, ok := openAIGuardianParentAffinityFromContext(ctx)
			require.False(t, ok, "conflicting headers must abandon parent hint")

			// Verify end-to-end scheduler falls back to normal LB account (priority 0) instead of parent account (priority 10).
			accounts := []Account{
				{ID: 39061, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 10, GroupIDs: []int64{groupID}, Credentials: map[string]any{"plan_type": "team"}},
				{ID: 39062, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0, GroupIDs: []int64{groupID}, Credentials: map[string]any{"plan_type": "team"}},
			}
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + parentHash: 39061}}
			cfg := &config.Config{}
			cfg.Gateway.OpenAIWS.LBTopK = 1
			cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Priority = 1.0
			svc := &OpenAIGatewayService{
				accountRepo:        schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}},
				cache:              cache,
				cfg:                cfg,
				rateLimitService:   newGuardianSchedulerRateLimitService("true", ""),
				concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{39061: true, 39062: true}}),
			}
			selection, decision, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "child-t11", codexAutoReviewModel, nil, OpenAIUpstreamTransportAny, false)
			require.NoError(t, err)
			require.NotNil(t, selection)
			require.Equal(t, int64(39062), selection.Account.ID)
			require.Equal(t, openAIAccountScheduleLayerLoadBalance, decision.Layer)
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
		})
	}
}

func TestWithOpenAIGuardianParentAffinity_T12_MalformedMetadataAndNonStringFieldsFallbackToNormalSelection(t *testing.T) {
	parentID := "77777777-7777-4777-8777-777777777777"
	parentHash := DeriveSessionHashFromSeed(parentID)
	groupID := int64(102061)

	newCtx := func(subagent, parentHeader string, setHeaderMeta bool, headerMeta string, body []byte) context.Context {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
		if subagent != "" {
			c.Request.Header.Set(openAISubagentHeader, subagent)
		}
		if parentHeader != "" {
			c.Request.Header.Set(codexParentThreadIDHeader, parentHeader)
		}
		if setHeaderMeta {
			c.Request.Header.Set(codexTurnMetadataHeader, headerMeta)
		}
		return WithOpenAIGuardianParentAffinity(context.Background(), c, body, codexAutoReviewModel)
	}

	// Missing metadata (header absent + body without client_metadata) still succeeds with valid headers.
	t.Run("missing metadata accepted", func(t *testing.T) {
		ctx := newCtx("guardian", parentID, false, "", []byte(`{"model":"codex-auto-review","input":"check"}`))
		affinity, ok := openAIGuardianParentAffinityFromContext(ctx)
		require.True(t, ok)
		require.Equal(t, parentHash, affinity.currentSessionHash)
	})

	rejectCases := []struct {
		name          string
		subagent      string
		parentHeader  string
		setHeaderMeta bool
		headerMeta    string
		body          []byte
	}{
		{name: "header metadata corrupt JSON with valid headers", subagent: "guardian", parentHeader: parentID, setHeaderMeta: true, headerMeta: `{corrupt`},
		{name: "header metadata blank string", subagent: "guardian", parentHeader: parentID, setHeaderMeta: true, headerMeta: `   `},
		{name: "header metadata JSON null", subagent: "guardian", parentHeader: parentID, setHeaderMeta: true, headerMeta: `null`},
		{name: "header metadata JSON array", subagent: "guardian", parentHeader: parentID, setHeaderMeta: true, headerMeta: `[]`},
		{name: "header metadata duplicate JSON keys", subagent: "guardian", parentHeader: parentID, setHeaderMeta: true, headerMeta: `{"parent_thread_id":"` + parentID + `","parent_thread_id":"other"}`},
		{name: "header metadata numeric parent_thread_id", subagent: "guardian", setHeaderMeta: true, headerMeta: `{"parent_thread_id":12345,"subagent_kind":"guardian"}`},
		{name: "header metadata bool parent_thread_id", subagent: "guardian", setHeaderMeta: true, headerMeta: `{"parent_thread_id":true,"subagent_kind":"guardian"}`},
		{name: "header metadata null parent_thread_id", subagent: "guardian", parentHeader: parentID, setHeaderMeta: true, headerMeta: `{"parent_thread_id":null}`},
		{name: "header metadata array parent_thread_id", subagent: "guardian", setHeaderMeta: true, headerMeta: `{"parent_thread_id":["` + parentID + `"]}`},
		{name: "header metadata numeric subagent_kind", subagent: "guardian", parentHeader: parentID, setHeaderMeta: true, headerMeta: `{"parent_thread_id":"` + parentID + `","subagent_kind":1}`},
		{name: "header metadata array subagent_kind", parentHeader: parentID, setHeaderMeta: true, headerMeta: `{"parent_thread_id":"` + parentID + `","subagent_kind":["guardian"]}`},
		{name: "header metadata null subagent_kind", subagent: "guardian", parentHeader: parentID, setHeaderMeta: true, headerMeta: `{"parent_thread_id":"` + parentID + `","subagent_kind":null}`},
		{name: "body corrupt JSON", subagent: "guardian", parentHeader: parentID, body: []byte(`{corrupt`)},
		{name: "body client_metadata non-object", subagent: "guardian", parentHeader: parentID, body: []byte(`{"client_metadata":"bad"}`)},
		{name: "body turn metadata non-string number", subagent: "guardian", parentHeader: parentID, body: []byte(`{"client_metadata":{"x-codex-turn-metadata":123}}`)},
		{name: "body turn metadata corrupt JSON string", subagent: "guardian", parentHeader: parentID, body: []byte(`{"client_metadata":{"x-codex-turn-metadata":"{bad"}}`)},
		{name: "body turn metadata numeric parent_thread_id", subagent: "guardian", body: []byte(`{"client_metadata":{"x-codex-turn-metadata":"{\"parent_thread_id\":999,\"subagent_kind\":\"guardian\"}"}}`)},
		{name: "body turn metadata bool subagent_kind", parentHeader: parentID, body: []byte(`{"client_metadata":{"x-codex-turn-metadata":"{\"parent_thread_id\":\"` + parentID + `\",\"subagent_kind\":true}"}}`)},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := newCtx(tc.subagent, tc.parentHeader, tc.setHeaderMeta, tc.headerMeta, tc.body)
			_, ok := openAIGuardianParentAffinityFromContext(ctx)
			require.False(t, ok, "malformed or non-string metadata must abandon parent hint")

			accounts := []Account{
				{ID: 39071, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 10, GroupIDs: []int64{groupID}, Credentials: map[string]any{"plan_type": "team"}},
				{ID: 39072, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0, GroupIDs: []int64{groupID}, Credentials: map[string]any{"plan_type": "team"}},
			}
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + parentHash: 39071}}
			cfg := &config.Config{}
			cfg.Gateway.OpenAIWS.LBTopK = 1
			cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Priority = 1.0
			svc := &OpenAIGatewayService{
				accountRepo:        schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}},
				cache:              cache,
				cfg:                cfg,
				rateLimitService:   newGuardianSchedulerRateLimitService("true", ""),
				concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{39071: true, 39072: true}}),
			}
			selection, decision, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "child-t12", codexAutoReviewModel, nil, OpenAIUpstreamTransportAny, false)
			require.NoError(t, err)
			require.NotNil(t, selection)
			require.Equal(t, int64(39072), selection.Account.ID)
			require.Equal(t, openAIAccountScheduleLayerLoadBalance, decision.Layer)
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
		})
	}
}
