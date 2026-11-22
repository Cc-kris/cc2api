package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type wireOwnerBindingRepo struct {
	grokMediaCredentialBindingRepo
	keyID, userID, groupID, accountID int64
	taskID                            string
}

func (r *wireOwnerBindingRepo) GetGrokVideoTaskBinding(_ context.Context, keyID, userID int64, groupID *int64, taskID string) (*service.GrokVideoTaskBinding, error) {
	if keyID != r.keyID || userID != r.userID || groupID == nil || *groupID != r.groupID || taskID != r.taskID {
		return nil, service.ErrUsageLogNotFound
	}
	// A legacy binding without a deferred billing snapshot is read-only.
	return &service.GrokVideoTaskBinding{AccountID: r.accountID}, nil
}

func TestGrokVideoStatusAndContentWireRelayUsesPersistedOwner(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		origin      = "https://video-forward-fixture.invalid"
		taskID      = "task-owner-wire"
		groupID     = int64(5800)
		ownerID     = int64(2)
		keyID       = int64(5801)
		userID      = int64(5802)
		apiKey      = "fixture-video-key"
		content     = "fixture-video-bytes"
		statusPath  = "/v1/videos/" + taskID
		contentPath = statusPath + "/content"
		statusOK    = `{"id":"` + taskID + `","status":"done","model":"fixture-model","progress":100,"video":{"url":"` + origin + contentPath + `"}}`
	)
	newAccount := func(id int64, priority int) service.Account {
		return service.Account{
			ID: id, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}, Priority: priority,
			Credentials: map[string]any{"api_key": apiKey, "base_url": origin},
		}
	}
	// Account 1 has the highest priority and is an unrelated scheduler candidate.
	accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{
		newAccount(1, 1), newAccount(ownerID, 2), newAccount(3, 3),
	}}

	var dispatched []string
	upstream := ac57VideoUpstream(func(req *http.Request, proxy string, account int64, _ int) (*http.Response, error) {
		require.Equal(t, ownerID, account, "persisted owner must bypass unrelated scheduler candidates")
		require.Empty(t, proxy)
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, "Bearer "+apiKey, req.Header.Get("Authorization"))
		require.Empty(t, req.Header.Get("X-Forwarded-Host"))
		require.Empty(t, req.Header.Get("X-Forwarded-Proto"))
		require.Contains(t, []string{origin + statusPath, origin + contentPath}, req.URL.String())
		dispatched = append(dispatched, req.URL.Path)
		if req.URL.Path == contentPath {
			headers := http.Header{
				"Accept-Ranges": {"bytes"}, "Set-Cookie": {"fixture-private=upstream"},
			}
			switch rangeHeader := req.Header.Get("Range"); rangeHeader {
			case "bytes=0-18":
				headers.Set("Content-Type", "video/mp4")
				headers.Set("Content-Range", "bytes 0-18/100")
				return &http.Response{StatusCode: http.StatusPartialContent, Header: headers,
					Body: io.NopCloser(strings.NewReader(content))}, nil
			case "bytes=500-600":
				headers.Set("Content-Type", "text/plain")
				headers.Set("Content-Range", "bytes */100")
				return &http.Response{StatusCode: http.StatusRequestedRangeNotSatisfiable, Header: headers,
					Body: io.NopCloser(strings.NewReader("fixture-invalid-range"))}, nil
			default:
				t.Fatalf("unexpected content Range header: %q", rangeHeader)
			}
		}
		require.Empty(t, req.Header.Get("Range"), "the locator lookup is not a content request")
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(statusOK))}, nil
	})

	usage := &streamBillingUsageLogRepo{}
	repo := &wireOwnerBindingRepo{
		grokMediaCredentialBindingRepo: grokMediaCredentialBindingRepo{UsageLogRepository: usage},
		keyID:                          keyID, userID: userID, groupID: groupID, taskID: taskID, accountID: ownerID,
	}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	cache := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	concurrency := service.NewConcurrencyService(cache)
	gateway := service.NewOpenAIGatewayService(accounts, repo, nil, nil, nil, nil, nil, cfg, nil, concurrency,
		service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

	newRouter := func(callerKeyID, callerUserID, callerGroupID int64) *gin.Engine {
		group := &service.Group{ID: callerGroupID, Platform: service.PlatformGrok, Status: service.StatusActive, AllowImageGeneration: true}
		router := gin.New()
		router.Use(func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
				ID: callerKeyID, GroupID: &group.ID, Group: group,
				User: &service.User{ID: callerUserID, Status: service.StatusActive},
			})
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: callerUserID, Concurrency: 1})
			c.Next()
		})
		router.GET("/v1/videos/:request_id", h.GrokVideoStatus)
		router.GET("/v1/videos/:request_id/content", h.GrokVideoContent)
		return router
	}
	router := newRouter(keyID, userID, groupID)

	// Status: forged forwarded headers must not control the rewritten local URL.
	statusReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, statusPath, nil)
	statusReq.Header.Set("X-Forwarded-Host", "forwarded-fixture.invalid")
	statusReq.Header.Set("X-Forwarded-Proto", "http")
	statusRec := httptest.NewRecorder()
	router.ServeHTTP(statusRec, statusReq)
	require.Equal(t, http.StatusOK, statusRec.Code, statusRec.Body.String())
	require.Equal(t, "done", gjson.Get(statusRec.Body.String(), "status").String())
	require.Equal(t, "fixture-model", gjson.Get(statusRec.Body.String(), "model").String())
	require.Equal(t, contentPath, gjson.Get(statusRec.Body.String(), "video.url").String())

	// Both partial and unsatisfiable ranges go through the same persisted owner.
	for _, tc := range []struct {
		rangeHeader, contentRange, contentType, body string
		status                                       int
	}{
		{"bytes=0-18", "bytes 0-18/100", "video/mp4", content, http.StatusPartialContent},
		{"bytes=500-600", "bytes */100", "text/plain; charset=utf-8", "fixture-invalid-range", http.StatusRequestedRangeNotSatisfiable},
	} {
		contentReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, contentPath, nil)
		contentReq.Header.Set("Range", tc.rangeHeader)
		contentRec := httptest.NewRecorder()
		router.ServeHTTP(contentRec, contentReq)
		require.Equal(t, tc.status, contentRec.Code, contentRec.Body.String())
		require.Equal(t, tc.contentType, contentRec.Header().Get("Content-Type"))
		require.Equal(t, tc.contentRange, contentRec.Header().Get("Content-Range"))
		require.Equal(t, "bytes", contentRec.Header().Get("Accept-Ranges"))
		require.Empty(t, contentRec.Header().Get("Set-Cookie"))
		require.Equal(t, tc.body, contentRec.Body.String())
	}
	wantDispatches := []string{statusPath, statusPath, contentPath, statusPath, contentPath}
	require.Equal(t, wantDispatches, dispatched, "each content request re-reads status for the locator")
	require.Empty(t, usage.snapshot(), "legacy status and content reads must not record new usage")

	for _, tc := range []struct {
		name                   string
		keyID, userID, groupID int64
	}{
		{"other key", keyID + 1, userID, groupID},
		{"other user", keyID, userID + 1, groupID},
		{"other group", keyID, userID, groupID + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unauthorized := newRouter(tc.keyID, tc.userID, tc.groupID)
			for _, path := range []string{statusPath, contentPath} {
				rec := httptest.NewRecorder()
				unauthorized.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
				require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
			}
			require.Equal(t, wantDispatches, dispatched, "owner mismatch must be denied before upstream dispatch")
		})
	}
}
