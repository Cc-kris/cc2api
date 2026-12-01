package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	grokWSFirstTurnHost       = "grok-ws-first-turn-fixture.invalid"
	grokWSFirstTurnPrimaryID  = int64(9601)
	grokWSFirstTurnBackupID   = int64(9602)
	grokWSFirstTurnPrelude    = `data: {"type":"response.created","response":{"id":"resp_primary","model":"grok-4.5"}}` + "\n\n"
	grokWSFirstTurnBackupWire = `data: {"type":"response.created","response":{"id":"resp_backup","model":"grok-4.5"}}` + "\n\n" +
		`data: {"type":"response.completed","response":{"id":"resp_backup","model":"grok-4.5","status":"completed","usage":{"input_tokens":12,"output_tokens":3}}}` + "\n\n" +
		"data: [DONE]\n\n"
)

// grokWSFirstTurnUpstream answers the bridge's HTTP turn per account. The primary
// account gets the wire under test. By default the backup gets a complete Responses stream.
// No socket is opened; the bridge calls Do directly.
type grokWSFirstTurnUpstream struct {
	t           *testing.T
	primaryWire string
	primaryErr  error
	backupWire  string
	mu          sync.Mutex
	calls       []int64
}

func (u *grokWSFirstTurnUpstream) Do(req *http.Request, proxy string, id int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.calls = append(u.calls, id)
	u.mu.Unlock()
	if proxy != "" || req.Method != http.MethodPost || req.URL.String() != "https://"+grokWSFirstTurnHost+"/v1/responses" {
		u.t.Errorf("unexpected upstream request: proxy=%q %s %s", proxy, req.Method, req.URL)
		return nil, fmt.Errorf("unexpected upstream request")
	}
	if got, want := req.Header.Get("Authorization"), "Bearer fixture-"+strconv.FormatInt(id, 10); got != want {
		u.t.Errorf("unexpected authorization header for account %d: %q", id, got)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	_ = req.Body.Close()
	if model := gjson.GetBytes(body, "model").String(); model != "grok-4.5" {
		u.t.Errorf("unexpected upstream model: %q", model)
	}
	wire, readErr := grokWSFirstTurnBackupWire, error(nil)
	if id == grokWSFirstTurnPrimaryID {
		wire, readErr = u.primaryWire, u.primaryErr
	} else if u.backupWire != "" {
		wire = u.backupWire
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: &streamBillingBody{reader: strings.NewReader(wire), err: readErr}}, nil
}

func (u *grokWSFirstTurnUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func grokWSFirstTurnAccount(id int64, priority int, groupID int64) service.Account {
	return service.Account{
		ID:          id,
		Name:        "grok-ws-first-turn-" + strconv.FormatInt(id, 10),
		GroupIDs:    []int64{groupID},
		Platform:    service.PlatformGrok,
		Type:        service.AccountTypeOAuth,
		Status:      service.StatusActive,
		Schedulable: true,
		Priority:    priority,
		Concurrency: 1,
		Credentials: map[string]any{
			"access_token":  "fixture-" + strconv.FormatInt(id, 10),
			"refresh_token": "fixture-refresh",
			"expires_at":    time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
			"base_url":      "https://" + grokWSFirstTurnHost,
		},
	}
}

func (u *grokWSFirstTurnUpstream) callIDs() []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.calls...)
}

// newGrokWSFirstTurnRouter wires the real OpenAIGatewayHandler.ResponsesWebSocket
// with Grok accounts. The bridge's HTTP turns go through upstream.
func newGrokWSFirstTurnRouter(t *testing.T, accounts []service.Account, upstream *grokWSFirstTurnUpstream, usageRepo *openAIWSUsageHandlerUsageLogRepoStub, groupID int64) *gin.Engine {
	t.Helper()
	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	accountRepo := &openAIWSSilentRetryAccountRepoStub{accounts: accounts}
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)
	gatewaySvc := service.NewOpenAIGatewayServiceWithWSHTTPClient(
		accountRepo, usageRepo, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCacheSvc,
		upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		nil,
	)
	gatewaySvc.SetGrokTokenProvider(service.NewGrokTokenProvider(accountRepo, nil))

	cache := &concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) {
			return true, nil
		},
	}
	h := &OpenAIGatewayHandler{
		gatewayService:      gatewaySvc,
		billingCacheService: billingCacheSvc,
		apiKeyService:       &service.APIKeyService{},
		concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second),
	}
	apiKey := &service.APIKey{
		ID:      9611,
		GroupID: &groupID,
		Group:   &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive},
		User:    &service.User{ID: 9612, Status: service.StatusActive},
	}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 1})
		c.Next()
	})
	router.GET("/openai/v1/responses", h.ResponsesWebSocket)
	return router
}

func TestOpenAIResponsesWebSocket_GrokFirstTurnHTTPFallbackUsesBackupOnly(t *testing.T) {
	const content = grokWSFirstTurnPrelude + `data: {"type":"response.output_text.delta","delta":"primary content","output_index":0,"content_index":0}` + "\n\n"
	for _, tc := range []struct {
		name, primaryWire string
		primaryErr        error
		committed         bool
	}{
		{name: "done only", primaryWire: "data: [DONE]\n\n"},
		{name: "prelude truncated", primaryWire: grokWSFirstTurnPrelude},
		{name: "unexpected EOF before output", primaryWire: grokWSFirstTurnPrelude, primaryErr: io.ErrUnexpectedEOF},
		{name: "truncated after content", primaryWire: content, committed: true},
		{name: "done without terminal after content", primaryWire: content + "data: [DONE]\n\n", committed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const groupID = int64(9610)
			accounts := []service.Account{
				grokWSFirstTurnAccount(grokWSFirstTurnPrimaryID, 0, groupID),
				grokWSFirstTurnAccount(grokWSFirstTurnBackupID, 1, groupID),
			}
			upstream := &grokWSFirstTurnUpstream{t: t, primaryWire: tc.primaryWire, primaryErr: tc.primaryErr}
			usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 2)}
			router := newGrokWSFirstTurnRouter(t, accounts, upstream, usageRepo, groupID)
			handlerDone := make(chan struct{})
			server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(handlerDone)
				router.ServeHTTP(w, r)
			}))
			conn := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
			defer conn.CloseNow()
			writeOpenAIWSTestPayload(t, conn, `{"type":"response.create","model":"grok-4.5","input":"fixture hello","stream":true}`)

			if tc.committed {
				var output []byte
				for {
					_, event, err := readOpenAIWSTestMessage(t, conn)
					if err != nil {
						require.Equal(t, coderws.StatusInternalError, coderws.CloseStatus(err))
						break
					}
					output = append(output, event...)
				}
				waitForGrokWSFirstTurnHandler(t, handlerDone)
				require.Contains(t, string(output), "primary content")
				require.NotContains(t, string(output), "response.completed")
				require.Equal(t, []int64{grokWSFirstTurnPrimaryID}, upstream.callIDs())
				require.Empty(t, usageRepo.created)
				return
			}
			var frames [][]byte
			for range 2 {
				kind, event, err := readOpenAIWSTestMessage(t, conn)
				require.NoError(t, err)
				require.Equal(t, coderws.MessageText, kind)
				frames = append(frames, event)
			}

			require.Equal(t, "response.created", gjson.GetBytes(frames[0], "type").String())
			require.Equal(t, []int64{grokWSFirstTurnPrimaryID, grokWSFirstTurnBackupID}, upstream.callIDs())
			require.Equal(t, "response.completed", gjson.GetBytes(frames[1], "type").String())
			for _, frame := range frames {
				require.NotContains(t, string(frame), "resp_primary", "no primary frame may reach the client")
			}
			require.Equal(t, "resp_backup", gjson.GetBytes(frames[1], "response.id").String())

			conn.CloseNow()
			waitForGrokWSFirstTurnHandler(t, handlerDone)
			require.Len(t, usageRepo.created, 1, "usage writes are synchronous without a worker pool")
			entry := <-usageRepo.created
			require.Equal(t, grokWSFirstTurnBackupID, entry.AccountID)
			require.Equal(t, 12, entry.InputTokens)
			require.Equal(t, 3, entry.OutputTokens)
		})
	}
}

func waitForGrokWSFirstTurnHandler(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("WebSocket handler did not finish")
	}
}
