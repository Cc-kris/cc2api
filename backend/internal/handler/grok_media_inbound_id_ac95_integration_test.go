//go:build integration

package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ac95InboundRoute is one Grok video lookup route exactly as registered in
// internal/server/routes/gateway.go. pattern is the gin route, inbound builds
// the caller-facing path for one task ID.
type ac95InboundRoute struct {
	name    string
	kind    string // "status" or "content"
	pattern string
	inbound func(id string) string
}

// TestGrokVideoInboundEscapedRequestIDAC95 checks the routing and persistent
// owner lookup for a literal percent escape and a separate slash task.
func TestGrokVideoInboundEscapedRequestIDAC95(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := ac95OpenSocketDB(t)
	ctx := t.Context()
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	deps := ac95SQLDeps{
		ctx: ctx, db: db,
		users:    repository.NewUserRepository(client, db),
		keys:     repository.NewAPIKeyRepository(client, db),
		accounts: repository.NewAccountRepository(client, db, nil),
		groups:   repository.NewGroupRepository(client, db),
		logs:     repository.NewUsageLogRepository(client, db),
		billing:  &ac95CountingBilling{UsageBillingRepository: repository.NewUsageBillingRepository(client, db)},
	}

	suffix := uuid.NewString()
	price := ac95PerVideoPriceUSD
	group := &service.Group{
		Name: "ac95-inbound-" + suffix, Platform: service.PlatformGrok, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1,
		AllowImageGeneration: true, VideoPrice480P: &price,
	}
	require.NoError(t, deps.groups.Create(ctx, group))
	groupID := group.ID

	// The lower-priority number wins only if the persisted binding is ignored, so a
	// cross-task fallback is visible as a dispatch to the wrong account.
	distractor := ac95CreateAccount(t, deps, groupID, "ac95-inbound-distractor-"+suffix, 1)
	ownerA := ac95CreateAccount(t, deps, groupID, "ac95-inbound-owner-a-"+suffix, 2)
	ownerB := ac95CreateAccount(t, deps, groupID, "ac95-inbound-owner-b-"+suffix, 3)
	principal := ac95CreatePrincipal(t, deps, groupID, "inbound", ownerA, "ac95-inbound-owner-a-"+suffix)
	require.NotEqual(t, ownerA, distractor)

	// literalID carries the sequence `%2F`; slashID carries a real slash.
	// PathEscape(slashID) is exactly literalID, so a client that sends the escaped
	// form once can only hit the literal task by way of a decoded-slash route.
	literalID := "ac95%2Finbound-" + suffix
	slashID := "ac95/inbound-" + suffix
	controlID := "ac95-control-" + suffix
	require.Equal(t, literalID, url.PathEscape(slashID))

	store, ok := deps.logs.(ac95BindingStore)
	require.True(t, ok, "usage log repository must expose the grok video binding writes")
	snapshot := service.GrokVideoBillingSnapshot{
		Model: "grok-imagine-video-1.5", BillingModel: "grok-imagine-video-1.5",
		UpstreamModel: "grok-imagine-video-1.5", Resolution: "480p", Duration: 1,
	}
	bind := func(taskID string, accountID int64) {
		require.NoError(t, store.CreateGrokVideoTaskWithBilling(ctx, principal.keyID, principal.userID, &groupID, taskID, accountID, snapshot))
	}
	bind(literalID, ownerA)
	bind(slashID, ownerB)
	bind(controlID, ownerB)

	var mu sync.Mutex
	type dispatch struct {
		kind    string
		path    string
		account int64
	}
	var dispatches []dispatch
	videoBytes := "fixture-inbound-video-bytes"
	upstream := ac57VideoUpstream(func(req *http.Request, proxy string, account int64, _ int) (*http.Response, error) {
		require.Empty(t, proxy)
		mu.Lock()
		defer mu.Unlock()
		path := req.URL.EscapedPath()
		kind := "status"
		if strings.HasSuffix(path, "/content") {
			kind = "content"
		}
		dispatches = append(dispatches, dispatch{kind: kind, path: path, account: account})
		if kind == "content" {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"video/mp4"}},
				Body:       io.NopCloser(strings.NewReader(videoBytes)),
			}, nil
		}
		escaped := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/videos/"), "/content")
		// The service compares the status payload's id against the decoded
		// request ID the handler holds, so unescape the outbound path segment.
		taskID, err := url.PathUnescape(escaped)
		require.NoError(t, err)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(
				`{"id":"` + taskID + `","status":"done","model":"grok-imagine-video-1.5","progress":100,"video":{"url":"/v1/videos/` + escaped + `/content"}}`,
			)),
		}, nil
	})

	cfg := &config.Config{RunMode: config.RunModeStandard}
	billing := service.NewBillingCacheService(nil, deps.users, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	cache := newTrackingGrokMediaConcurrencyCache()
	concurrency := service.NewConcurrencyService(cache)
	gateway := service.NewOpenAIGatewayService(
		deps.accounts, deps.logs, deps.billing, deps.users, nil, nil, nil, cfg, nil, concurrency,
		service.NewBillingService(cfg, nil), nil, billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

	// These are the Grok lookup routes from internal/server/routes/gateway.go:
	// both status and content exist with and without the /v1 prefix, and the
	// `generations` / `edits` aliases exist only under /v1.
	versioned := []ac95InboundRoute{
		{name: "versioned/status", kind: "status", pattern: "/v1/videos/:request_id",
			inbound: func(id string) string { return "/v1/videos/" + id }},
		{name: "versioned/status-alias", kind: "status", pattern: "/v1/videos/generations/:request_id",
			inbound: func(id string) string { return "/v1/videos/generations/" + id }},
		{name: "versioned/content", kind: "content", pattern: "/v1/videos/:request_id/content",
			inbound: func(id string) string { return "/v1/videos/" + id + "/content" }},
		{name: "versioned/content-alias", kind: "content", pattern: "/v1/videos/edits/:request_id/content",
			inbound: func(id string) string { return "/v1/videos/edits/" + id + "/content" }},
	}
	unversioned := []ac95InboundRoute{
		{name: "unversioned/status", kind: "status", pattern: "/videos/:request_id",
			inbound: func(id string) string { return "/videos/" + id }},
		{name: "unversioned/content", kind: "content", pattern: "/videos/:request_id/content",
			inbound: func(id string) string { return "/videos/" + id + "/content" }},
	}

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
			ID: principal.keyID, UserID: principal.userID, GroupID: &groupID, Status: service.StatusActive,
			Group: group,
			User:  &service.User{ID: principal.userID, Status: service.StatusActive, Balance: 100},
		})
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: principal.userID, Concurrency: 2})
		c.Next()
	})
	for _, route := range append(slices.Clone(versioned), unversioned...) {
		handlerFunc := h.GrokVideoStatus
		if route.kind == "content" {
			handlerFunc = h.GrokVideoContent
		}
		router.GET(route.pattern, handlerFunc)
	}

	call := func(target string) (int, string) {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://gateway.fixture.invalid"+target, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	dispatchSnapshot := func() []dispatch {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(dispatches)
	}

	const upstreamBase = "/v1/videos/"
	// literalEscaped is the double-encoded form of a slash task: one decode in
	// net/url leaves the literal `%2F` segment the handler and database store.
	literalEscaped := url.PathEscape(literalID)
	require.Contains(t, literalEscaped, "%252F")

	// runRoute asserts one registered lookup route against every encoding shape.
	// Owner preservation is the load-bearing part: the literal task must always
	// dispatch through ownerA and the control task through ownerB, on status and
	// content alike, with a status poll preceding each content fetch.
	runRoute := func(t *testing.T, route ac95InboundRoute) {
		t.Helper()
		expectOwned := func(t *testing.T, target, id string, owner int64) {
			t.Helper()
			before := len(dispatchSnapshot())
			code, body := call(target)
			require.Equal(t, http.StatusOK, code, target)
			expected := []dispatch{{kind: "status", path: upstreamBase + url.PathEscape(id), account: owner}}
			if route.kind == "content" {
				require.Equal(t, videoBytes, body, target)
				expected = append(expected, dispatch{kind: "content", path: upstreamBase + url.PathEscape(id) + "/content", account: owner})
			} else {
				require.Equal(t, "done", gjson.Get(body, "status").String(), target)
			}
			require.Equal(t, expected, dispatchSnapshot()[before:], "owner must be preserved on %s", target)
		}

		// A plain task ID bound to ownerB.
		expectOwned(t, route.inbound(controlID), controlID, ownerB)
		// The double-encoded literal task bound to ownerA, not the higher-priority
		// distractor and not the slash task owner.
		expectOwned(t, route.inbound(literalEscaped), literalID, ownerA)

		// One decode deeper lands on `%252F`, which matches no binding. The route
		// matches, so the handler answers with its own not-found body and still
		// dispatches nothing upstream.
		deeper := strings.Replace(literalEscaped, "%252F", "%25252F", 1)
		before := len(dispatchSnapshot())
		code, body := call(route.inbound(deeper))
		require.Equal(t, http.StatusNotFound, code, route.inbound(deeper))
		require.Equal(t, "Video request not found", gjson.Get(body, "error.message").String(), route.inbound(deeper))
		require.Len(t, dispatchSnapshot(), before, "unbound encoded ID must not reach upstream")

		// Shapes that cannot be a single path segment never reach the handler:
		// the once-encoded form decodes to a real slash, the lowercase form is a
		// distinct literal string with no binding, and the raw slash adds a segment.
		for _, id := range []string{literalID, strings.Replace(literalID, "%2F", "%2f", 1), slashID} {
			target := route.inbound(id)
			before = len(dispatchSnapshot())
			code, body = call(target)
			require.Equal(t, http.StatusNotFound, code, target)
			require.Contains(t, body, "404 page not found", target)
			require.Len(t, dispatchSnapshot(), before, "no upstream dispatch for %s", target)
		}
	}

	for _, route := range versioned {
		t.Run(route.name, func(t *testing.T) { runRoute(t, route) })
	}
	for _, route := range unversioned {
		t.Run(route.name, func(t *testing.T) { runRoute(t, route) })
	}

	// The generations/edits aliases are registered only under /v1. Without the
	// prefix they stay unrouted, so no lookup can silently bypass the route table.
	for _, target := range []string{
		"/videos/generations/" + controlID,
		"/videos/edits/" + controlID + "/content",
	} {
		before := len(dispatchSnapshot())
		code, body := call(target)
		require.Equal(t, http.StatusNotFound, code, target)
		require.Contains(t, body, "404 page not found", target)
		require.Len(t, dispatchSnapshot(), before, "prefix-less alias %s must not dispatch upstream", target)
	}

	// The database holds each task ID as its exact caller-facing string.
	rows, err := db.QueryContext(ctx, `
		SELECT task_id, account_id FROM grok_video_task_bindings
		WHERE api_key_id = $1 AND user_id = $2 AND task_id IN ($3, $4, $5)
		ORDER BY task_id
	`, principal.keyID, principal.userID, literalID, slashID, controlID)
	require.NoError(t, err)
	defer rows.Close()
	stored := map[string]int64{}
	for rows.Next() {
		var taskID string
		var accountID int64
		require.NoError(t, rows.Scan(&taskID, &accountID))
		stored[taskID] = accountID
	}
	require.NoError(t, rows.Err())
	require.Equal(t, map[string]int64{literalID: ownerA, slashID: ownerB, controlID: ownerB}, stored)
}
