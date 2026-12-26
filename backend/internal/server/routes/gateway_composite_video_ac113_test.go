package routes

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type compositeVideoTaskKey struct {
	apiKeyID int64
	userID   int64
	groupID  int64
	taskID   string
}

type compositeVideoTaskBindingReplay struct {
	service.UsageLogRepository
	mu       sync.Mutex
	bindings map[compositeVideoTaskKey]service.GrokVideoTaskBinding
}

func newCompositeVideoTaskBindingReplay() *compositeVideoTaskBindingReplay {
	return &compositeVideoTaskBindingReplay{bindings: make(map[compositeVideoTaskKey]service.GrokVideoTaskBinding)}
}

func compositeVideoTaskBindingReplayKey(apiKeyID, userID int64, groupID *int64, taskID string) compositeVideoTaskKey {
	key := compositeVideoTaskKey{apiKeyID: apiKeyID, userID: userID, taskID: taskID}
	if groupID != nil {
		key.groupID = *groupID
	}
	return key
}

func (r *compositeVideoTaskBindingReplay) CreateGrokVideoTaskWithBilling(_ context.Context, apiKeyID, userID int64, groupID *int64, taskID string, accountID int64, _ service.GrokVideoBillingSnapshot) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Leave Billing nil: this route probe tests task ownership and does not need
	// to launch the separate asynchronous usage-settlement workflow.
	r.bindings[compositeVideoTaskBindingReplayKey(apiKeyID, userID, groupID, taskID)] = service.GrokVideoTaskBinding{AccountID: accountID}
	return nil
}

func (r *compositeVideoTaskBindingReplay) GetGrokVideoTaskBinding(_ context.Context, apiKeyID, userID int64, groupID *int64, taskID string) (*service.GrokVideoTaskBinding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	binding, ok := r.bindings[compositeVideoTaskBindingReplayKey(apiKeyID, userID, groupID, taskID)]
	if !ok {
		return nil, service.ErrUsageLogNotFound
	}
	return &binding, nil
}

func (r *compositeVideoTaskBindingReplay) ObserveGrokVideoTaskCompletion(_ context.Context, apiKeyID, userID int64, groupID *int64, taskID string, accountID int64, observedAt time.Time) (time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := compositeVideoTaskBindingReplayKey(apiKeyID, userID, groupID, taskID)
	binding, ok := r.bindings[key]
	if !ok || binding.AccountID != accountID {
		return time.Time{}, service.ErrUsageLogNotFound
	}
	if binding.FirstCompletedAt.IsZero() {
		binding.FirstCompletedAt = observedAt
		r.bindings[key] = binding
	}
	return binding.FirstCompletedAt, nil
}

func TestCompositeVideoTaskRoutesBackToCreateAccountAC113(t *testing.T) {
	// Both accounts are schedulable. The public route model belongs only to 81,
	// while 82 has the better priority and would win an unpinned lookup.
	createAccount := compositeRouteAccount(81, compositeTestGroup, service.PlatformGrok, service.AccountTypeAPIKey, "upstream-video", "upstream-video")
	createAccount.Priority = 5
	decoyAccount := compositeRouteAccount(82, compositeTestGroup, service.PlatformGrok, service.AccountTypeAPIKey, "decoy-video", "decoy-video")
	decoyAccount.Priority = 1
	accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{createAccount, decoyAccount}}}
	rule := compositeRouteRow(1, "public-video", service.CompositeRouteMatchExact, service.PlatformGrok, "upstream-video")
	usageRepo := newCompositeVideoTaskBindingReplay()
	router, upstream, slots := compositeRouteRouterWithUsageRepo(t, service.PlatformComposite, &compositeRouteFixture{routes: []service.CompositeModelRoute{rule}}, accounts, false, true, nil, usageRepo)
	upstream.byPath = map[string]compositeReply{
		"/v1/videos/generations":                {status: http.StatusOK, body: `{"request_id":"fixture-video-task","status":"pending"}`},
		"/v1/videos/fixture-video-task":         {status: http.StatusOK, body: `{"id":"fixture-video-task","status":"done","video":{"url":"/v1/videos/fixture-video-task/content"}}`},
		"/v1/videos/fixture-video-task/content": {status: http.StatusOK, body: "synthetic video bytes"},
	}
	upstream.contentType = "video/mp4"

	created := compositeRouteRequest(router, http.MethodPost, "/v1/videos/generations", `{"model":"public-video","prompt":"test","resolution":"720p","duration":6}`)
	require.Equal(t, http.StatusOK, created.Code, created.Body.String())
	require.Equal(t, "fixture-video-task", gjson.GetBytes(created.Body.Bytes(), "request_id").String())
	require.Equal(t, []string{"upstream-video"}, upstream.outboundModel)
	require.Equal(t, []int64{81}, upstream.accountIDs)
	require.Equal(t, []int64{81}, slots.selected)

	status := compositeRouteRequest(router, http.MethodGet, "/v1/videos/fixture-video-task", "")
	require.Equal(t, http.StatusOK, status.Code, status.Body.String())
	require.Equal(t, "done", gjson.GetBytes(status.Body.Bytes(), "status").String())
	content := compositeRouteRequest(router, http.MethodGet, "/v1/videos/fixture-video-task/content", "")
	require.Equal(t, http.StatusOK, content.Code, content.Body.String())
	require.Equal(t, "synthetic video bytes", content.Body.String())

	// The content handler performs one status fetch and one content download,
	// therefore the complete create/status/content probe makes four HTTP calls.
	require.Equal(t, []int64{81, 81, 81, 81}, upstream.accountIDs)
	require.Equal(t, []int64{81, 81, 81}, slots.selected)
	require.NotContains(t, upstream.accountIDs, int64(82))

	callCount, selectedCount := upstream.calls.Load(), len(slots.selected)
	for _, path := range []string{"/v1/videos/unknown-task", "/v1/videos/unknown-task/content"} {
		missing := compositeRouteRequest(router, http.MethodGet, path, "")
		require.Equal(t, http.StatusNotFound, missing.Code, path+": "+missing.Body.String())
		require.Equal(t, "Video request not found", gjson.GetBytes(missing.Body.Bytes(), "error.message").String(), path)
	}
	require.Equal(t, callCount, upstream.calls.Load(), "unknown task lookups do not call upstream")
	require.Len(t, slots.selected, selectedCount, "unknown task lookups do not select an account")
}

func TestCompositeVideoRoutesZeroGrokCallsNegativeMatrixAC113(t *testing.T) {
	videoRequests := []struct{ path, body string }{
		{"/v1/videos/generations", `{"model":"public-video","prompt":"test","resolution":"720p","duration":6}`},
		{"/v1/videos", `{"model":"public-video","prompt":"test","resolution":"720p","duration":6}`},
		{"/v1/videos/edits", `{"model":"public-video","prompt":"test","resolution":"720p","duration":6,"video":{"url":"https://fixture.invalid/video.mp4"}}`},
		{"/v1/videos/extensions", `{"model":"public-video","prompt":"test","resolution":"720p","duration":6,"video":{"url":"https://fixture.invalid/video.mp4"}}`},
	}
	for _, target := range []struct {
		platform  string
		accountID int64
	}{{service.PlatformOpenAI, 91}, {service.PlatformAnthropic, 92}} {
		for _, request := range videoRequests {
			t.Run("composite "+target.platform+" "+request.path, func(t *testing.T) {
				accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
					compositeRouteAccount(target.accountID, compositeTestGroup, target.platform, service.AccountTypeAPIKey, "", ""),
				}}}
				rule := compositeRouteRow(1, "public-video", service.CompositeRouteMatchExact, target.platform, "upstream-video")
				router, upstream, slots := compositeRouteRouterWithImageGeneration(t, service.PlatformComposite, &compositeRouteFixture{routes: []service.CompositeModelRoute{rule}}, accounts, false, true)
				resp := compositeRouteRequest(router, http.MethodPost, request.path, request.body)
				require.Equal(t, http.StatusNotFound, resp.Code, resp.Body.String())
				require.Equal(t, "Videos API is not supported for this platform", gjson.GetBytes(resp.Body.Bytes(), "error.message").String())
				require.True(t, slots.businessLimited[len(slots.businessLimited)-1])
				require.Equal(t, service.OpsClientBusinessLimitedReasonLocalFeatureGate, slots.businessLimitedReason[len(slots.businessLimitedReason)-1])
				require.Zero(t, upstream.calls.Load())
				require.Empty(t, slots.selected)
			})
		}
	}

	t.Run("composite opaque model and unknown tasks", func(t *testing.T) {
		router, upstream, slots := compositeRouteRouterWithImageGeneration(t, service.PlatformComposite, &compositeRouteFixture{}, &compositeAccounts{}, false, true)
		create := compositeRouteRequest(router, http.MethodPost, "/v1/videos/generations", `{"model":"opaque-video-model","prompt":"test","resolution":"720p","duration":6}`)
		require.Equal(t, http.StatusBadRequest, create.Code, create.Body.String())
		require.Equal(t, "COMPOSITE_ROUTE_REQUIRED", gjson.GetBytes(create.Body.Bytes(), "error.code").String())
		for _, path := range []string{"/v1/videos/some-task", "/v1/videos/some-task/content"} {
			missing := compositeRouteRequest(router, http.MethodGet, path, "")
			require.Equal(t, http.StatusNotFound, missing.Code, path+": "+missing.Body.String())
			require.Equal(t, "Video request not found", gjson.GetBytes(missing.Body.Bytes(), "error.message").String(), path)
		}
		require.Zero(t, upstream.calls.Load())
		require.Empty(t, slots.selected)
	})

	for _, platform := range []string{service.PlatformOpenAI, service.PlatformAnthropic} {
		t.Run("ordinary "+platform, func(t *testing.T) {
			accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
				compositeRouteAccount(91, compositeTestGroup, platform, service.AccountTypeAPIKey, "", ""),
			}}}
			router, upstream, slots := compositeRouteRouterWithImageGeneration(t, platform, nil, accounts, false, true)
			resp := compositeRouteRequest(router, http.MethodPost, "/v1/videos/generations", `{"model":"public-video","prompt":"test","resolution":"720p","duration":6}`)
			require.Equal(t, http.StatusNotFound, resp.Code, resp.Body.String())
			require.Equal(t, "Videos API is not supported for this platform", gjson.GetBytes(resp.Body.Bytes(), "error.message").String())
			require.True(t, slots.businessLimited[len(slots.businessLimited)-1])
			require.Equal(t, service.OpsClientBusinessLimitedReasonLocalFeatureGate, slots.businessLimitedReason[len(slots.businessLimitedReason)-1])
			require.Zero(t, upstream.calls.Load())
			require.Empty(t, slots.selected)
		})
	}

	t.Run("singular Seedance route remains outside Grok", func(t *testing.T) {
		rule := compositeRouteRow(1, "public-video", service.CompositeRouteMatchExact, service.PlatformGrok, "upstream-video")
		accounts := &compositeAccounts{ac150AccountRepo: ac150AccountRepo{accounts: []service.Account{
			compositeRouteAccount(81, compositeTestGroup, service.PlatformGrok, service.AccountTypeAPIKey, "upstream-video", "upstream-video"),
		}}}
		router, upstream, slots := compositeRouteRouterWithImageGeneration(t, service.PlatformComposite, &compositeRouteFixture{routes: []service.CompositeModelRoute{rule}}, accounts, false, true)
		resp := compositeRouteRequest(router, http.MethodPost, "/v1/video/generations", `{"model":"public-video","prompt":"test","resolution":"720p","duration":6}`)
		require.Equal(t, http.StatusNotFound, resp.Code, resp.Body.String())
		require.Equal(t, "Video API is not supported for this platform", gjson.GetBytes(resp.Body.Bytes(), "error.message").String())
		require.True(t, slots.businessLimited[len(slots.businessLimited)-1])
		require.Equal(t, service.OpsClientBusinessLimitedReasonLocalFeatureGate, slots.businessLimitedReason[len(slots.businessLimitedReason)-1])
		require.Zero(t, upstream.calls.Load())
		require.Empty(t, slots.selected)
	})
}
