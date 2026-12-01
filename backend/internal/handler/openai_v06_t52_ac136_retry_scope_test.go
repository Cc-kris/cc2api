package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// v06T52RetryScopeFixture drives several independent Grok Responses requests
// against one gateway using only synthetic in-memory accounts and a fake
// upstream. It exists so the per-request OAuth-429 follow-up budget can be
// observed across request boundaries; no network, no real credentials.
type v06T52RetryScopeFixture struct {
	group   *service.Group
	calls   []int64
	usage   *streamBillingUsageLogRepo
	gateway *service.OpenAIGatewayService
	handler *OpenAIGatewayHandler
	outcome func(id int64) (int, string)
	stream  func(id int64) io.ReadCloser
}

func newV06T52RetryScopeFixture(t *testing.T, groupID int64, ids ...int64) *v06T52RetryScopeFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	const origin = "https://grok-v06-t52-scope.invalid"
	group := &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive}
	repo := &ac13GrokAccountRepo{}
	for priority, id := range ids {
		repo.accounts = append(repo.accounts, service.Account{
			ID: id, GroupIDs: []int64{group.ID}, Priority: priority, Platform: service.PlatformGrok,
			Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
			Credentials: map[string]any{
				"base_url": origin, "access_token": "fixture-v06t52-" + strconv.FormatInt(id, 10),
				"refresh_token": "fixture-v06t52-unused", "expires_at": time.Now().Add(24 * time.Hour).Format(time.RFC3339),
			},
		})
	}

	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 3
	cfg.Gateway.StreamDataIntervalTimeout = 1
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)

	f := &v06T52RetryScopeFixture{
		group: group, usage: &streamBillingUsageLogRepo{},
		outcome: func(int64) (int, string) {
			t.Fatalf("upstream outcome not configured")
			return 0, ""
		},
	}
	upstream := ac57VideoUpstream(func(req *http.Request, proxy string, id int64, _ int) (*http.Response, error) {
		f.calls = append(f.calls, id)
		require.Empty(t, proxy)
		require.Equal(t, origin+"/v1/responses", req.URL.String())
		require.Equal(t, "Bearer fixture-v06t52-"+strconv.FormatInt(id, 10), req.Header.Get("Authorization"))
		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.NoError(t, req.Body.Close())
		require.NotEmpty(t, body)
		if f.stream != nil {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       f.stream(id),
			}, nil
		}
		status, payload := f.outcome(id)
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(payload)),
		}, nil
	})
	f.gateway = service.NewOpenAIGatewayService(repo, f.usage, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	f.gateway.SetGrokTokenProvider(service.NewGrokTokenProvider(repo, nil))
	f.handler = NewOpenAIGatewayHandler(f.gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
	return f
}

func (f *v06T52RetryScopeFixture) postResponses(t *testing.T, prompt string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/responses",
		strings.NewReader(fmt.Sprintf(`{"model":"grok-4.5","input":%q,"stream":%t}`, prompt, f.stream != nil)))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		ID: f.group.ID + 1, GroupID: &f.group.ID, Group: f.group, User: &service.User{ID: f.group.ID + 2, Status: service.StatusActive},
	})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: f.group.ID + 2})
	f.handler.Responses(c)
	return rec
}

func TestV06T52GrokPreOutputIdleSwitchesAccountWithoutReplay(t *testing.T) {
	const firstID, secondID, thirdID int64 = 13631, 13632, 13633
	f := newV06T52RetryScopeFixture(t, 13630, firstID, secondID, thirdID)
	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	t.Cleanup(func() { _ = reader.Close() })
	// Give a broken watchdog a bounded way to leave the test without passing it.
	var fallbackTimerFired atomic.Bool
	timer := time.AfterFunc(5*time.Second, func() {
		fallbackTimerFired.Store(true)
		_ = writer.CloseWithError(context.DeadlineExceeded)
	})
	defer timer.Stop()
	f.stream = func(id int64) io.ReadCloser {
		if id == firstID {
			return reader
		}
		const terminal = `data: {"type":"response.completed","response":{"id":"resp_idle_recovered","model":"grok-4.5","status":"completed","output":[],"usage":{"input_tokens":7,"output_tokens":2}}}`
		return io.NopCloser(strings.NewReader(terminal + "\n\n"))
	}
	rec := f.postResponses(t, "fixture idle fallback")
	require.Equal(t, []int64{firstID, secondID}, f.calls)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "resp_idle_recovered")
	require.NotContains(t, rec.Body.String(), "stream_timeout")
	logs := f.usage.snapshot()
	require.Len(t, logs, 1)
	require.Equal(t, secondID, logs[0].AccountID)
	require.Equal(t, 7, logs[0].InputTokens)
	require.Equal(t, 2, logs[0].OutputTokens)
	require.False(t, fallbackTimerFired.Load(), "the gateway must enforce the idle deadline")
}

func v06T52Response(status int, payload string) (int, string) { return status, payload }

func v06T52OKPayload(id int64) string {
	return fmt.Sprintf(`{"id":"resp_v06t52_%d","object":"response","status":"completed","model":"grok-4.5","output":[],"usage":{"input_tokens":7,"output_tokens":2}}`, id)
}

func v06T52ErrorPayload(message string) string {
	return fmt.Sprintf(`{"error":{"message":%q}}`, message)
}

// TestV06T52AC136OAuth429FollowupBudgetIsPerRequest pins the tech-design rule
// that the Grok OAuth 429 follow-up budget lives on the request, never on the
// account or the gateway. Request 1 burns the budget (429, then a 500 on the
// one allowed follow-up). Request 2 runs against the same gateway after the
// first account's 429 cooldown is cleared and must arm a fresh budget.
func TestV06T52AC136OAuth429FollowupBudgetIsPerRequest(t *testing.T) {
	const firstID, secondID, thirdID int64 = 13601, 13602, 13603
	f := newV06T52RetryScopeFixture(t, 13600, firstID, secondID, thirdID)

	f.outcome = func(id int64) (int, string) {
		switch id {
		case firstID:
			return v06T52Response(http.StatusTooManyRequests, v06T52ErrorPayload("fixture-only oauth 429"))
		case secondID:
			return v06T52Response(http.StatusInternalServerError, v06T52ErrorPayload("fixture-only followup 500"))
		}
		return v06T52Response(http.StatusInternalServerError, v06T52ErrorPayload("fixture-only unexpected account"))
	}

	rec1 := f.postResponses(t, "v06-t52-scope request 1")
	require.Equal(t, []int64{firstID, secondID}, f.calls, "request 1: exactly one follow-up")
	require.Equal(t, http.StatusBadGateway, rec1.Code, rec1.Body.String())
	require.Empty(t, f.usage.snapshot(), "request 1 wrote no usage")

	// The 429 installed a real Grok cooldown on the first account; clearing it
	// models that cooldown expiring before the next, independent request.
	f.gateway.ClearAccountSchedulingBlock(firstID)
	f.calls = nil

	// Request 2: the same first account answers 429 again. Shared/global budget
	// state would stop this request after one call; request-scoped state lets it
	// take one follow-up. The second account is still cooling from its 500, so
	// the follow-up lands on the third.
	f.outcome = func(id int64) (int, string) {
		switch id {
		case firstID:
			return v06T52Response(http.StatusTooManyRequests, v06T52ErrorPayload("fixture-only oauth 429 again"))
		case thirdID:
			return v06T52Response(http.StatusOK, v06T52OKPayload(thirdID))
		}
		return v06T52Response(http.StatusInternalServerError, v06T52ErrorPayload("fixture-only unexpected account"))
	}
	rec2 := f.postResponses(t, "v06-t52-scope request 2")
	require.Equal(t, []int64{firstID, thirdID}, f.calls,
		"request 2: a 429 on the same account must arm a new follow-up budget")
	require.Equal(t, http.StatusOK, rec2.Code, rec2.Body.String())
	require.Contains(t, rec2.Body.String(), fmt.Sprintf("resp_v06t52_%d", thirdID))
	require.Len(t, f.usage.snapshot(), 1, "only the successful request writes usage")
}

// TestV06T52AC136OAuth429ArmsAfterEarlierFailure pins the second half of the
// rule: an earlier non-429 failure must not consume the follow-up budget, so a
// later 429 still arms it. The failing follow-up subtest proves the budget was
// actually armed rather than ignored.
func TestV06T52AC136OAuth429ArmsAfterEarlierFailure(t *testing.T) {
	const firstID, secondID, thirdID int64 = 13611, 13612, 13613

	t.Run("500 then 429 then 200 succeeds", func(t *testing.T) {
		f := newV06T52RetryScopeFixture(t, 13610, firstID, secondID, thirdID)
		f.outcome = func(id int64) (int, string) {
			switch id {
			case firstID:
				return v06T52Response(http.StatusInternalServerError, v06T52ErrorPayload("fixture-only 500"))
			case secondID:
				return v06T52Response(http.StatusTooManyRequests, v06T52ErrorPayload("fixture-only later 429"))
			case thirdID:
				return v06T52Response(http.StatusOK, v06T52OKPayload(thirdID))
			}
			return v06T52Response(http.StatusInternalServerError, v06T52ErrorPayload("fixture-only unexpected account"))
		}
		rec := f.postResponses(t, "500 then 429")
		require.Equal(t, []int64{firstID, secondID, thirdID}, f.calls)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Len(t, f.usage.snapshot(), 1)
	})

	t.Run("later 429 arms and a failing follow-up stops", func(t *testing.T) {
		f := newV06T52RetryScopeFixture(t, 13620, firstID, secondID, thirdID)
		f.outcome = func(id int64) (int, string) {
			switch id {
			case firstID:
				return v06T52Response(http.StatusInternalServerError, v06T52ErrorPayload("fixture-only 500"))
			case secondID:
				return v06T52Response(http.StatusTooManyRequests, v06T52ErrorPayload("fixture-only later 429"))
			}
			return v06T52Response(http.StatusInternalServerError, v06T52ErrorPayload("fixture-only follow-up 500"))
		}
		rec := f.postResponses(t, "500 then 429 then 500")
		require.Equal(t, []int64{firstID, secondID, thirdID}, f.calls)
		require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
		require.Empty(t, f.usage.snapshot())
	})
}
