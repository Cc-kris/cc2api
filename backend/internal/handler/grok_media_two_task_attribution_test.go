package handler

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// twoTaskSeed is one synthetic video task with its own key, user, and upstream account.
type twoTaskSeed struct {
	taskID    string
	keyID     int64
	userID    int64
	accountID int64
	apiKey    string
	// videoBytes is the content body served for this task's download.
	videoBytes string
}

// twoTaskBindingRepo keeps one persisted binding per (key, user, group, task)
// tuple, so each status poll resolves only the binding for its own task.
type twoTaskBindingRepo struct {
	*streamBillingUsageLogRepo
	mu       sync.Mutex
	groupID  int64
	bindings map[string]*service.GrokVideoTaskBinding
	observed map[string]int
}

func twoTaskBindingKey(keyID, userID, groupID int64, taskID string) string {
	return fmt.Sprintf("%d/%d/%d/%s", keyID, userID, groupID, taskID)
}

func (r *twoTaskBindingRepo) CreateGrokVideoTaskWithBilling(context.Context, int64, int64, *int64, string, int64, service.GrokVideoBillingSnapshot) error {
	return nil
}

func (r *twoTaskBindingRepo) GetGrokVideoTaskBinding(_ context.Context, keyID, userID int64, groupID *int64, taskID string) (*service.GrokVideoTaskBinding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if groupID == nil {
		return nil, service.ErrUsageLogNotFound
	}
	b, ok := r.bindings[twoTaskBindingKey(keyID, userID, *groupID, taskID)]
	if !ok {
		return nil, service.ErrUsageLogNotFound
	}
	cp := *b
	if b.Billing != nil {
		snap := *b.Billing
		cp.Billing = &snap
	}
	return &cp, nil
}

func (r *twoTaskBindingRepo) ObserveGrokVideoTaskCompletion(_ context.Context, keyID, userID int64, groupID *int64, taskID string, _ int64, observed time.Time) (time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if groupID == nil {
		return time.Time{}, service.ErrUsageLogNotFound
	}
	k := twoTaskBindingKey(keyID, userID, *groupID, taskID)
	b, ok := r.bindings[k]
	if !ok {
		return time.Time{}, service.ErrUsageLogNotFound
	}
	r.observed[k]++
	if b.FirstCompletedAt.IsZero() {
		b.FirstCompletedAt = observed
	}
	return b.FirstCompletedAt, nil
}

type twoTaskUserRepo struct {
	service.UserRepository
	users map[int64]*service.User
}

func (r *twoTaskUserRepo) GetByID(_ context.Context, id int64) (*service.User, error) {
	u, ok := r.users[id]
	if !ok {
		return nil, service.ErrUserNotFound
	}
	cp := *u
	return &cp, nil
}

// twoTaskBillingRepo records every settlement command with its attribution.
// It dedupes on RequestID the way the database does.
type twoTaskBillingRepo struct {
	mu       sync.Mutex
	commands []service.UsageBillingCommand
	applied  map[string]bool
	// events counts applied results per RequestID; the dedupe keeps each at most 1.
	events map[string]int
}

func (r *twoTaskBillingRepo) Apply(_ context.Context, cmd *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commands = append(r.commands, *cmd)
	if r.applied == nil {
		r.applied = make(map[string]bool)
		r.events = make(map[string]int)
	}
	if r.applied[cmd.RequestID] {
		return &service.UsageBillingApplyResult{Applied: false}, nil
	}
	r.applied[cmd.RequestID] = true
	r.events[cmd.RequestID]++
	return &service.UsageBillingApplyResult{Applied: true}, nil
}

func (r *twoTaskBillingRepo) appliedEvents() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]int, len(r.events))
	for k, v := range r.events {
		out[k] = v
	}
	return out
}

func (r *twoTaskBillingRepo) snapshot() []service.UsageBillingCommand {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]service.UsageBillingCommand(nil), r.commands...)
}

func TestGrokVideoTwoTaskStatusSettlementAttributionAndReplay(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		origin   = "https://video-two-task-fixture.invalid"
		groupID  = int64(9600)
		vidgenA  = "https://vidgen.x.ai/videos/two-task-a.mp4"
		vidgenB  = "https://vidgen.x.ai/videos/two-task-b.mp4"
		distract = int64(9603)
	)
	taskA := twoTaskSeed{taskID: "task-two-a-9601", keyID: 9611, userID: 9612, accountID: 9601, apiKey: "fixture-key-a"}
	taskB := twoTaskSeed{taskID: "task-two-b-9602", keyID: 9621, userID: 9622, accountID: 9602, apiKey: "fixture-key-b"}
	seeds := map[string]twoTaskSeed{taskA.taskID: taskA, taskB.taskID: taskB}
	snapshot := service.GrokVideoBillingSnapshot{
		Model: "grok-imagine-video", BillingModel: "grok-imagine-video",
		UpstreamModel: "grok-imagine-video", Resolution: "720p", Duration: 5,
	}
	createdAt := time.Now().Add(-20 * time.Second).UTC()

	bindingRepo := &twoTaskBindingRepo{
		streamBillingUsageLogRepo: &streamBillingUsageLogRepo{},
		groupID:                   groupID,
		bindings:                  map[string]*service.GrokVideoTaskBinding{},
		observed:                  map[string]int{},
	}
	for _, s := range []twoTaskSeed{taskA, taskB} {
		snap := snapshot
		bindingRepo.bindings[twoTaskBindingKey(s.keyID, s.userID, groupID, s.taskID)] = &service.GrokVideoTaskBinding{
			AccountID: s.accountID, CreatedAt: createdAt, Billing: &snap,
		}
	}
	billingRepo := &twoTaskBillingRepo{}
	userRepo := &twoTaskUserRepo{users: map[int64]*service.User{
		taskA.userID: {ID: taskA.userID, Status: service.StatusActive, Balance: 100},
		taskB.userID: {ID: taskB.userID, Status: service.StatusActive, Balance: 100},
	}}

	// The distractor has the highest priority; the persisted owner must still win.
	accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{
		{ID: distract, GroupIDs: []int64{groupID}, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 1,
			Credentials: map[string]any{"api_key": "fixture-key-distractor", "base_url": origin}},
		{ID: taskA.accountID, GroupIDs: []int64{groupID}, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 2,
			Credentials: map[string]any{"api_key": taskA.apiKey, "base_url": origin}},
		{ID: taskB.accountID, GroupIDs: []int64{groupID}, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 3,
			Credentials: map[string]any{"api_key": taskB.apiKey, "base_url": origin}},
	}}

	// Task B reports in_progress on its first poll, then done. Task A is done at once.
	var mu sync.Mutex
	bPolls := 0
	var dispatches []string
	upstream := ac57VideoUpstream(func(req *http.Request, _ string, account int64, _ int) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		taskID := strings.TrimPrefix(req.URL.Path, "/v1/videos/")
		seed, ok := seeds[taskID]
		require.True(t, ok, "unexpected upstream path %q", req.URL.Path)
		require.Equal(t, seed.accountID, account, "task %s must dispatch through its persisted owner", taskID)
		require.Equal(t, "Bearer "+seed.apiKey, req.Header.Get("Authorization"), "task %s must use its owner's credential", taskID)
		dispatches = append(dispatches, taskID+"@"+fmt.Sprint(account))

		body := ""
		switch taskID {
		case taskA.taskID:
			body = `{"id":"` + taskA.taskID + `","status":"done","model":"grok-imagine-video","progress":100,"video":{"url":"` + vidgenA + `"}}`
		case taskB.taskID:
			bPolls++
			if bPolls == 1 {
				body = `{"id":"` + taskB.taskID + `","status":"in_progress","progress":40}`
			} else {
				body = `{"id":"` + taskB.taskID + `","status":"done","model":"grok-imagine-video","progress":100,"video":{"url":"` + vidgenB + `"}}`
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(body))}, nil
	})

	cfg := &config.Config{RunMode: config.RunModeStandard}
	billing := service.NewBillingCacheService(nil, userRepo, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	cache := newTrackingGrokMediaConcurrencyCache()
	concurrency := service.NewConcurrencyService(cache)
	gateway := service.NewOpenAIGatewayService(
		accounts, bindingRepo, billingRepo, userRepo, nil, nil, nil, cfg, nil, concurrency,
		service.NewBillingService(cfg, nil), nil, billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

	poll := func(t *testing.T, s twoTaskSeed) (int, string) {
		t.Helper()
		gid := groupID
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Params = gin.Params{{Key: "request_id", Value: s.taskID}}
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/videos/"+s.taskID, nil)
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: s.keyID, GroupID: &gid,
			Group: &service.Group{ID: gid, Platform: service.PlatformGrok, Status: service.StatusActive, AllowImageGeneration: true, RateMultiplier: 1},
			User:  &service.User{ID: s.userID, Status: service.StatusActive, Balance: 100},
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: s.userID, Concurrency: 2})
		h.GrokVideoStatus(c)
		return rec.Code, rec.Body.String()
	}

	// Task A completes first and settles against its own key, user, and account.
	code, body := poll(t, taskA)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, "done", gjson.Get(body, "status").String())
	require.Equal(t, "/v1/videos/"+taskA.taskID+"/content", gjson.Get(body, "video.url").String())

	// Task B is still in progress, so its poll must not settle.
	code, body = poll(t, taskB)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, "in_progress", gjson.Get(body, "status").String())
	require.Len(t, billingRepo.snapshot(), 1, "in_progress must not create a settlement command")

	// Task B completes. Its settlement must carry B's attribution only.
	code, body = poll(t, taskB)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, "done", gjson.Get(body, "status").String())

	require.Eventually(t, func() bool { return len(billingRepo.snapshot()) == 2 }, 2*time.Second, 10*time.Millisecond)
	wantA := twoTaskSettlementKey(taskA, groupID)
	wantB := twoTaskSettlementKey(taskB, groupID)
	require.NotEqual(t, wantA, wantB, "two tasks must derive distinct settlement keys")
	attribution := map[string]service.UsageBillingCommand{}
	for _, cmd := range billingRepo.snapshot() {
		attribution[cmd.RequestID] = cmd
	}
	require.Len(t, attribution, 2)
	requireTaskSettlement(t, attribution[wantA], taskA)
	requireTaskSettlement(t, attribution[wantB], taskB)

	// Replaying a done poll for task A reuses its key and must not add a second applied debit.
	code, body = poll(t, taskA)
	require.Equal(t, http.StatusOK, code, body)
	require.Eventually(t, func() bool { return len(billingRepo.snapshot()) == 3 }, 2*time.Second, 10*time.Millisecond)
	replay := billingRepo.snapshot()[2]
	require.Equal(t, wantA, replay.RequestID, "replayed poll must reuse task A's settlement key")
	requireTaskSettlement(t, replay, taskA)
	billingRepo.mu.Lock()
	applied := len(billingRepo.applied)
	billingRepo.mu.Unlock()
	require.Equal(t, 2, applied, "replay must not create a third applied settlement")

	usage := bindingRepo.snapshot()
	require.Len(t, usage, 2, "replay must not write a third usage log")
	for i, s := range []twoTaskSeed{taskA, taskB} {
		require.Equal(t, twoTaskSettlementKey(s, groupID), usage[i].RequestID)
		require.Equal(t, s.keyID, usage[i].APIKeyID)
		require.Equal(t, s.userID, usage[i].UserID)
		require.Equal(t, s.accountID, usage[i].AccountID)
		require.Equal(t, 1, usage[i].VideoCount)
	}

	// Each task's owner is the only account that dispatched its upstream calls.
	mu.Lock()
	require.Equal(t, []string{
		taskA.taskID + "@" + fmt.Sprint(taskA.accountID),
		taskB.taskID + "@" + fmt.Sprint(taskB.accountID),
		taskB.taskID + "@" + fmt.Sprint(taskB.accountID),
		taskA.taskID + "@" + fmt.Sprint(taskA.accountID),
	}, dispatches)
	mu.Unlock()

	// Cross-principal lookups are denied before any upstream dispatch.
	code, _ = poll(t, twoTaskSeed{taskID: taskA.taskID, keyID: taskB.keyID, userID: taskB.userID, accountID: taskA.accountID})
	require.Equal(t, http.StatusNotFound, code)
	code, _ = poll(t, twoTaskSeed{taskID: taskB.taskID, keyID: taskA.keyID, userID: taskA.userID, accountID: taskB.accountID})
	require.Equal(t, http.StatusNotFound, code)
	mu.Lock()
	require.Len(t, dispatches, 4, "denied cross-task lookups must not reach upstream")
	mu.Unlock()

	acqA, relA := cache.counts(taskA.accountID)
	acqB, relB := cache.counts(taskB.accountID)
	require.Equal(t, relA, acqA, "task A account slots must all be released")
	require.Equal(t, relB, acqB, "task B account slots must all be released")
	acqD, _ := cache.counts(distract)
	require.Zero(t, acqD, "the unrelated distractor account must never be selected")
}

// twoTaskSettlementKey mirrors the deterministic grok-video settlement key in
// service.RecordGrokVideoCompletionUsage, so the test can assert the exact key.
func twoTaskSettlementKey(s twoTaskSeed, groupID int64) string {
	scope := fmt.Sprintf("grok-video:v1:%d:%d:%d:%s", s.keyID, s.userID, groupID, strings.TrimSpace(s.taskID))
	hash := sha256.Sum256([]byte(scope))
	return "grok-video:" + base64.RawURLEncoding.EncodeToString(hash[:])
}

func requireTaskSettlement(t *testing.T, cmd service.UsageBillingCommand, s twoTaskSeed) {
	t.Helper()
	require.True(t, strings.HasPrefix(cmd.RequestID, "grok-video:"), cmd.RequestID)
	require.Equal(t, s.keyID, cmd.APIKeyID, "settlement must bill task %s to its own key", s.taskID)
	require.Equal(t, s.userID, cmd.UserID, "settlement must bill task %s to its own user", s.taskID)
	require.Equal(t, s.accountID, cmd.AccountID, "settlement must attribute task %s to its own account", s.taskID)
}

// TestGrokVideoTwoTaskContentFirstCompletionAndReplayAttribution completes task A
// through GrokVideoContent, then replays status and content for both tasks.
func TestGrokVideoTwoTaskContentFirstCompletionAndReplayAttribution(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		origin   = "https://video-two-task-fixture.invalid"
		groupID  = int64(9700)
		distract = int64(9703)
	)
	taskA := twoTaskSeed{taskID: "task-two-content-a-9701", keyID: 9711, userID: 9712, accountID: 9701,
		apiKey: "fixture-key-content-a", videoBytes: "fixture-content-a-bytes"}
	taskB := twoTaskSeed{taskID: "task-two-content-b-9702", keyID: 9721, userID: 9722, accountID: 9702,
		apiKey: "fixture-key-content-b", videoBytes: "fixture-content-b-bytes"}
	seeds := map[string]twoTaskSeed{taskA.taskID: taskA, taskB.taskID: taskB}
	// Task A's locator is a relative relay marker. Task B's is an absolute URL on the same origin.
	locators := map[string]string{
		taskA.taskID: "/v1/videos/" + taskA.taskID + "/content",
		taskB.taskID: origin + "/v1/videos/" + taskB.taskID + "/content",
	}
	snapshot := service.GrokVideoBillingSnapshot{
		Model: "grok-imagine-video", BillingModel: "grok-imagine-video",
		UpstreamModel: "grok-imagine-video", Resolution: "720p", Duration: 5,
	}
	createdAt := time.Now().Add(-20 * time.Second).UTC()

	bindingRepo := &twoTaskBindingRepo{
		streamBillingUsageLogRepo: &streamBillingUsageLogRepo{},
		groupID:                   groupID,
		bindings:                  map[string]*service.GrokVideoTaskBinding{},
		observed:                  map[string]int{},
	}
	for _, s := range []twoTaskSeed{taskA, taskB} {
		snap := snapshot
		bindingRepo.bindings[twoTaskBindingKey(s.keyID, s.userID, groupID, s.taskID)] = &service.GrokVideoTaskBinding{
			AccountID: s.accountID, CreatedAt: createdAt, Billing: &snap,
		}
	}
	billingRepo := &twoTaskBillingRepo{}
	userRepo := &twoTaskUserRepo{users: map[int64]*service.User{
		taskA.userID: {ID: taskA.userID, Status: service.StatusActive, Balance: 100},
		taskB.userID: {ID: taskB.userID, Status: service.StatusActive, Balance: 100},
	}}
	accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{
		{ID: distract, GroupIDs: []int64{groupID}, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 1,
			Credentials: map[string]any{"api_key": "fixture-key-distractor", "base_url": origin}},
		{ID: taskA.accountID, GroupIDs: []int64{groupID}, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 2,
			Credentials: map[string]any{"api_key": taskA.apiKey, "base_url": origin}},
		{ID: taskB.accountID, GroupIDs: []int64{groupID}, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: 3,
			Credentials: map[string]any{"api_key": taskB.apiKey, "base_url": origin}},
	}}
	// Task B reports in_progress on its first status poll, then done. Task A is done at once.
	var mu sync.Mutex
	bStatusPolls := 0
	var dispatches []string
	statusBody := func(id, status, locator string) string {
		if locator == "" {
			return `{"id":"` + id + `","status":"` + status + `","progress":40}`
		}
		return `{"id":"` + id + `","status":"` + status + `","model":"grok-imagine-video","progress":100,"video":{"url":"` + locator + `"}}`
	}
	upstream := ac57VideoUpstream(func(req *http.Request, _ string, account int64, _ int) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		rest := strings.TrimPrefix(req.URL.Path, "/v1/videos/")
		taskID := strings.TrimSuffix(rest, "/content")
		kind := "status"
		if taskID != rest {
			kind = "content"
		}
		seed, ok := seeds[taskID]
		require.True(t, ok, "unexpected upstream path %q", req.URL.Path)
		require.Equal(t, seed.accountID, account, "task %s must dispatch through its persisted owner", taskID)
		require.Equal(t, "Bearer "+seed.apiKey, req.Header.Get("Authorization"), "task %s must use its owner's credential", taskID)
		require.Empty(t, req.Header.Get("Range"), "these fixtures request whole content")
		dispatches = append(dispatches, kind+":"+taskID+"@"+fmt.Sprint(account))

		if kind == "content" {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"video/mp4"}},
				Body: io.NopCloser(strings.NewReader(seed.videoBytes))}, nil
		}
		body := ""
		switch taskID {
		case taskA.taskID:
			body = statusBody(taskA.taskID, "done", locators[taskA.taskID])
		case taskB.taskID:
			bStatusPolls++
			if bStatusPolls == 1 {
				body = statusBody(taskB.taskID, "in_progress", "")
			} else {
				body = statusBody(taskB.taskID, "done", locators[taskB.taskID])
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	cfg := &config.Config{RunMode: config.RunModeStandard}
	billing := service.NewBillingCacheService(nil, userRepo, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	cache := newTrackingGrokMediaConcurrencyCache()
	concurrency := service.NewConcurrencyService(cache)
	gateway := service.NewOpenAIGatewayService(
		accounts, bindingRepo, billingRepo, userRepo, nil, nil, nil, cfg, nil, concurrency,
		service.NewBillingService(cfg, nil), nil, billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

	// call sends a status or content request as the given principal.
	call := func(t *testing.T, s twoTaskSeed, content bool) (int, string, http.Header) {
		t.Helper()
		gid := groupID
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Params = gin.Params{{Key: "request_id", Value: s.taskID}}
		path := "/v1/videos/" + s.taskID
		if content {
			path += "/content"
		}
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: s.keyID, GroupID: &gid,
			Group: &service.Group{ID: gid, Platform: service.PlatformGrok, Status: service.StatusActive, AllowImageGeneration: true, RateMultiplier: 1},
			User:  &service.User{ID: s.userID, Status: service.StatusActive, Balance: 100},
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: s.userID, Concurrency: 2})
		if content {
			h.GrokVideoContent(c)
		} else {
			h.GrokVideoStatus(c)
		}
		return rec.Code, rec.Body.String(), rec.Header()
	}
	// Task A's first completion arrives through content: a status re-read, then bytes from its relay.
	code, body, hdr := call(t, taskA, true)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, taskA.videoBytes, body)
	require.Equal(t, "video/mp4", hdr.Get("Content-Type"))
	require.Eventually(t, func() bool { return len(billingRepo.snapshot()) == 1 }, 2*time.Second, 10*time.Millisecond)

	// Task B is in progress on its first status poll, so that poll must not settle.
	code, body, _ = call(t, taskB, false)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, "in_progress", gjson.Get(body, "status").String())
	require.Len(t, billingRepo.snapshot(), 1, "in_progress must not create a settlement command")

	// Task B's first completion arrives through status and settles against B's own attribution.
	code, body, _ = call(t, taskB, false)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, "done", gjson.Get(body, "status").String())
	require.Eventually(t, func() bool { return len(billingRepo.snapshot()) == 2 }, 2*time.Second, 10*time.Millisecond)

	// Replays alternate status and content for both tasks. Each done poll submits a
	// settlement command, and the database dedupes it against the first applied one.
	replays := []struct {
		s       twoTaskSeed
		content bool
	}{
		{taskA, true}, {taskA, false}, {taskB, true}, {taskB, false},
	}
	for i, r := range replays {
		code, body, _ = call(t, r.s, r.content)
		require.Equal(t, http.StatusOK, code, body)
		if r.content {
			require.Equal(t, r.s.videoBytes, body)
		} else {
			require.Equal(t, "done", gjson.Get(body, "status").String())
		}
		want := 3 + i
		require.Eventually(t, func() bool { return len(billingRepo.snapshot()) == want }, 2*time.Second, 10*time.Millisecond)
	}
	// Every settlement command carries its own task's key, user, key ID, and account.
	keyA, keyB := twoTaskSettlementKey(taskA, groupID), twoTaskSettlementKey(taskB, groupID)
	require.NotEqual(t, keyA, keyB, "two tasks must derive distinct settlement keys")
	owners := map[string]twoTaskSeed{keyA: taskA, keyB: taskB}
	commands := billingRepo.snapshot()
	require.Len(t, commands, 6, "one command per done poll: content A, status B, and four replays")
	for _, cmd := range commands {
		s, ok := owners[cmd.RequestID]
		require.True(t, ok, "unexpected settlement key %q", cmd.RequestID)
		requireTaskSettlement(t, cmd, s)
	}

	// Each task applies exactly one billing event, and replays only dedupe against it.
	require.Equal(t, map[string]int{keyA: 1, keyB: 1}, billingRepo.appliedEvents())

	// Each task records exactly one first-completion observation.
	bindingRepo.mu.Lock()
	require.Equal(t, 1, bindingRepo.observed[twoTaskBindingKey(taskA.keyID, taskA.userID, groupID, taskA.taskID)])
	require.Equal(t, 1, bindingRepo.observed[twoTaskBindingKey(taskB.keyID, taskB.userID, groupID, taskB.taskID)])
	bindingRepo.mu.Unlock()

	// Each task writes exactly one usage log. The replays write none.
	require.Eventually(t, func() bool { return len(bindingRepo.snapshot()) == 2 }, 2*time.Second, 10*time.Millisecond)
	usage := bindingRepo.snapshot()
	require.Len(t, usage, 2, "replays must not write additional usage logs")
	usageByKey := map[string]*service.UsageLog{}
	for _, u := range usage {
		usageByKey[u.RequestID] = u
	}
	for _, s := range []twoTaskSeed{taskA, taskB} {
		u := usageByKey[twoTaskSettlementKey(s, groupID)]
		require.NotNil(t, u, "task %s needs exactly one usage log", s.taskID)
		require.Equal(t, s.keyID, u.APIKeyID)
		require.Equal(t, s.userID, u.UserID)
		require.Equal(t, s.accountID, u.AccountID)
		require.Equal(t, 1, u.VideoCount)
	}

	// Each dispatch goes through the task's persisted owner, and the replays re-read status before content.
	d := func(kind string, s twoTaskSeed) string { return kind + ":" + s.taskID + "@" + fmt.Sprint(s.accountID) }
	mu.Lock()
	require.Equal(t, []string{
		d("status", taskA), d("content", taskA),
		d("status", taskB),
		d("status", taskB),
		d("status", taskA), d("content", taskA),
		d("status", taskA),
		d("status", taskB), d("content", taskB),
		d("status", taskB),
	}, dispatches)
	mu.Unlock()

	// Cross-principal lookups are denied before any upstream dispatch, on both paths.
	for _, content := range []bool{false, true} {
		code, _, _ = call(t, twoTaskSeed{taskID: taskA.taskID, keyID: taskB.keyID, userID: taskB.userID, accountID: taskA.accountID}, content)
		require.Equal(t, http.StatusNotFound, code)
		code, _, _ = call(t, twoTaskSeed{taskID: taskB.taskID, keyID: taskA.keyID, userID: taskA.userID, accountID: taskB.accountID}, content)
		require.Equal(t, http.StatusNotFound, code)
	}
	mu.Lock()
	require.Len(t, dispatches, 10, "denied cross-task lookups must not reach upstream")
	mu.Unlock()

	acqA, relA := cache.counts(taskA.accountID)
	acqB, relB := cache.counts(taskB.accountID)
	require.Equal(t, relA, acqA, "task A account slots must all be released")
	require.Equal(t, relB, acqB, "task B account slots must all be released")
	acqD, _ := cache.counts(distract)
	require.Zero(t, acqD, "the unrelated distractor account must never be selected")
}
