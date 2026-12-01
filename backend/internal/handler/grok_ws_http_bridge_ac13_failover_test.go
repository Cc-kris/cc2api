package handler

import (
	"context"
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
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// AC13 regression: a Grok OAuth first turn bridged from Responses WebSocket to
// HTTP/SSE must enter account failover on a 429 instead of going terminal. The
// request-level OpenAIOAuth429FailoverState buys exactly one follow-up account,
// and any failure on that follow-up stops without a third attempt.
//
// Everything here is synthetic: the real Gin WebSocket handler is driven over an
// in-memory pipe and the bridge's HTTP turn is answered by a fake client. No
// socket ever leaves the process and no real credentials are read.

const grokWSBridgeAC13GroupID = int64(9710)

type grokWSBridgeAC13Upstream struct {
	t       *testing.T
	outcome func(id int64) (status int, body string)
	mu      sync.Mutex
	calls   []int64
}

func (u *grokWSBridgeAC13Upstream) Do(req *http.Request, proxy string, id int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.calls = append(u.calls, id)
	u.mu.Unlock()
	if proxy != "" {
		u.t.Errorf("unexpected proxy %q", proxy)
	}
	if want := "https://" + grokWSFirstTurnHost + "/v1/responses"; req.URL.String() != want {
		u.t.Errorf("unexpected upstream url %s", req.URL)
	}
	if want := "Bearer fixture-" + strconv.FormatInt(id, 10); req.Header.Get("Authorization") != want {
		// API-key accounts authenticate with their key instead of a bearer token.
		if got := req.Header.Get("Authorization"); got != "Bearer fixture-api-"+strconv.FormatInt(id, 10) {
			u.t.Errorf("unexpected authorization for account %d: %q", id, got)
		}
	}
	if _, err := io.Copy(io.Discard, req.Body); err != nil {
		u.t.Errorf("read upstream request body: %v", err)
	}
	_ = req.Body.Close()
	status, body := http.StatusOK, ""
	if u.outcome != nil {
		status, body = u.outcome(id)
	}
	header := http.Header{"Content-Type": {"application/json"}}
	if status == http.StatusOK {
		header.Set("Content-Type", "text/event-stream")
		if body == "" {
			body = grokWSBridgeAC13Wire(id)
		}
	}
	return &http.Response{StatusCode: status, Header: header, Body: &streamBillingBody{reader: strings.NewReader(body)}}, nil
}

func (u *grokWSBridgeAC13Upstream) DoWithTLS(req *http.Request, proxy string, id int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, 0)
}

func (u *grokWSBridgeAC13Upstream) callIDs() []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.calls...)
}

func grokWSBridgeAC13Wire(id int64) string {
	responseID := "resp_ac13_" + strconv.FormatInt(id, 10)
	return `data: {"type":"response.created","response":{"id":"` + responseID + `","model":"grok-4.5"}}` + "\n\n" +
		`data: {"type":"response.completed","response":{"id":"` + responseID + `","model":"grok-4.5","status":"completed","usage":{"input_tokens":11,"output_tokens":4}}}` + "\n\n" +
		"data: [DONE]\n\n"
}

func grokWSBridgeAC13Err(message string) string {
	return `{"error":{"message":"` + message + `","type":"fixture_error"}}`
}

func grokWSBridgeAC13APIKeyAccount(id int64, priority int, groupID int64) service.Account {
	account := grokWSFirstTurnAccount(id, priority, groupID)
	account.Type = service.AccountTypeAPIKey
	account.Credentials = map[string]any{
		"api_key":  "fixture-api-" + strconv.FormatInt(id, 10),
		"base_url": "https://" + grokWSFirstTurnHost,
	}
	return account
}

func newGrokWSBridgeAC13Router(t *testing.T, accounts []service.Account, upstream *grokWSBridgeAC13Upstream, maxSwitches int, anyError bool) *gin.Engine {
	t.Helper()
	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = maxSwitches
	cfg.Gateway.FailoverOnAnyError = anyError
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	accountRepo := &ac13GrokAccountRepo{}
	accountRepo.accounts = accounts
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)
	gatewaySvc := service.NewOpenAIGatewayService(
		accountRepo, &streamBillingUsageLogRepo{}, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCacheSvc, upstream, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil)
	gatewaySvc.SetGrokTokenProvider(service.NewGrokTokenProvider(accountRepo, nil))

	cache := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := &OpenAIGatewayHandler{
		gatewayService:      gatewaySvc,
		billingCacheService: billingCacheSvc,
		apiKeyService:       &service.APIKeyService{},
		concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second),
		cfg:                 cfg,
		maxAccountSwitches:  maxSwitches,
	}
	groupID := grokWSBridgeAC13GroupID
	apiKey := &service.APIKey{
		ID:      grokWSBridgeAC13GroupID + 2,
		GroupID: &groupID,
		Group:   &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive},
		User:    &service.User{ID: grokWSBridgeAC13GroupID + 3, Status: service.StatusActive},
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

// grokWSBridgeAC13Drain writes one response.create turn and collects every frame
// the client sees until the socket closes.
func grokWSBridgeAC13Drain(t *testing.T, router *gin.Engine, upstream *grokWSBridgeAC13Upstream) [][]byte {
	t.Helper()
	handlerDone := make(chan struct{})
	server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		router.ServeHTTP(w, r)
	}))
	conn := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
	defer conn.CloseNow()
	writeOpenAIWSTestPayload(t, conn, `{"type":"response.create","model":"grok-4.5","input":"fixture ac13 bridge","stream":true}`)
	var frames [][]byte
	for {
		_, frame, err := readOpenAIWSTestMessage(t, conn)
		if err != nil {
			break
		}
		frames = append(frames, frame)
	}
	waitForGrokWSFirstTurnHandler(t, handlerDone)
	return frames
}

func TestOpenAIResponsesWebSocket_GrokBridgeOAuth429EntersAccountFailover(t *testing.T) {
	const thirdID = int64(9713)
	cases := []struct {
		name           string
		accounts       []service.Account
		maxSwitches    int
		outcome        func(id int64) (int, string)
		wantCalls      []int64
		wantFrames     int
		wantResponseID string
	}{
		{
			name: "429 then 429 stops after one follow-up",
			accounts: []service.Account{
				grokWSFirstTurnAccount(grokWSFirstTurnPrimaryID, 0, grokWSBridgeAC13GroupID),
				grokWSFirstTurnAccount(grokWSFirstTurnBackupID, 1, grokWSBridgeAC13GroupID),
				grokWSFirstTurnAccount(thirdID, 2, grokWSBridgeAC13GroupID),
			},
			maxSwitches: 3,
			outcome: func(id int64) (int, string) {
				return http.StatusTooManyRequests, grokWSBridgeAC13Err("fixture-only oauth 429")
			},
			wantCalls:  []int64{grokWSFirstTurnPrimaryID, grokWSFirstTurnBackupID},
			wantFrames: 0,
		},
		{
			name: "429 then 500 stops after one follow-up",
			accounts: []service.Account{
				grokWSFirstTurnAccount(grokWSFirstTurnPrimaryID, 0, grokWSBridgeAC13GroupID),
				grokWSFirstTurnAccount(grokWSFirstTurnBackupID, 1, grokWSBridgeAC13GroupID),
				grokWSFirstTurnAccount(thirdID, 2, grokWSBridgeAC13GroupID),
			},
			maxSwitches: 3,
			outcome: func(id int64) (int, string) {
				if id == grokWSFirstTurnPrimaryID {
					return http.StatusTooManyRequests, grokWSBridgeAC13Err("fixture-only oauth 429")
				}
				return http.StatusInternalServerError, grokWSBridgeAC13Err("fixture-only follow-up 500")
			},
			wantCalls:  []int64{grokWSFirstTurnPrimaryID, grokWSFirstTurnBackupID},
			wantFrames: 0,
		},
		{
			name: "429 then API-key failure shares the same budget",
			accounts: []service.Account{
				grokWSFirstTurnAccount(grokWSFirstTurnPrimaryID, 0, grokWSBridgeAC13GroupID),
				grokWSBridgeAC13APIKeyAccount(grokWSFirstTurnBackupID, 1, grokWSBridgeAC13GroupID),
				grokWSFirstTurnAccount(thirdID, 2, grokWSBridgeAC13GroupID),
			},
			maxSwitches: 3,
			outcome: func(id int64) (int, string) {
				if id == grokWSFirstTurnPrimaryID {
					return http.StatusTooManyRequests, grokWSBridgeAC13Err("fixture-only oauth 429")
				}
				return http.StatusInternalServerError, grokWSBridgeAC13Err("fixture-only api-key failure")
			},
			wantCalls:  []int64{grokWSFirstTurnPrimaryID, grokWSFirstTurnBackupID},
			wantFrames: 0,
		},
		{
			name: "429 then missing terminal stops after one follow-up",
			accounts: []service.Account{
				grokWSFirstTurnAccount(grokWSFirstTurnPrimaryID, 0, grokWSBridgeAC13GroupID),
				grokWSFirstTurnAccount(grokWSFirstTurnBackupID, 1, grokWSBridgeAC13GroupID),
				grokWSFirstTurnAccount(thirdID, 2, grokWSBridgeAC13GroupID),
			},
			maxSwitches: 3,
			outcome: func(id int64) (int, string) {
				if id == grokWSFirstTurnPrimaryID {
					return http.StatusTooManyRequests, grokWSBridgeAC13Err("fixture-only oauth 429")
				}
				if id == grokWSFirstTurnBackupID {
					return http.StatusOK, `data: {"type":"response.created","response":{"id":"resp_missing","model":"grok-4.5"}}` + "\n\n"
				}
				return http.StatusOK, ""
			},
			wantCalls: []int64{grokWSFirstTurnPrimaryID, grokWSFirstTurnBackupID},
		},
		{
			name: "429 then backup succeeds",
			accounts: []service.Account{
				grokWSFirstTurnAccount(grokWSFirstTurnPrimaryID, 0, grokWSBridgeAC13GroupID),
				grokWSFirstTurnAccount(grokWSFirstTurnBackupID, 1, grokWSBridgeAC13GroupID),
			},
			maxSwitches: 3,
			outcome: func(id int64) (int, string) {
				if id == grokWSFirstTurnPrimaryID {
					return http.StatusTooManyRequests, grokWSBridgeAC13Err("fixture-only oauth 429")
				}
				return http.StatusOK, ""
			},
			wantCalls:      []int64{grokWSFirstTurnPrimaryID, grokWSFirstTurnBackupID},
			wantFrames:     2,
			wantResponseID: "resp_ac13_" + strconv.FormatInt(grokWSFirstTurnBackupID, 10),
		},
		{
			name: "500 then 429 keeps the single follow-up",
			accounts: []service.Account{
				grokWSFirstTurnAccount(grokWSFirstTurnPrimaryID, 0, grokWSBridgeAC13GroupID),
				grokWSFirstTurnAccount(grokWSFirstTurnBackupID, 1, grokWSBridgeAC13GroupID),
				grokWSFirstTurnAccount(thirdID, 2, grokWSBridgeAC13GroupID),
			},
			maxSwitches: 3,
			outcome: func(id int64) (int, string) {
				if id == grokWSFirstTurnPrimaryID {
					return http.StatusInternalServerError, grokWSBridgeAC13Err("fixture-only earlier 500")
				}
				if id == grokWSFirstTurnBackupID {
					return http.StatusTooManyRequests, grokWSBridgeAC13Err("fixture-only oauth 429")
				}
				return http.StatusOK, ""
			},
			wantCalls:      []int64{grokWSFirstTurnPrimaryID, grokWSFirstTurnBackupID, thirdID},
			wantFrames:     2,
			wantResponseID: "resp_ac13_" + strconv.FormatInt(thirdID, 10),
		},
		{
			name: "switch budget bounds repeated 429s",
			accounts: []service.Account{
				grokWSFirstTurnAccount(grokWSFirstTurnPrimaryID, 0, grokWSBridgeAC13GroupID),
				grokWSFirstTurnAccount(grokWSFirstTurnBackupID, 1, grokWSBridgeAC13GroupID),
				grokWSFirstTurnAccount(thirdID, 2, grokWSBridgeAC13GroupID),
			},
			maxSwitches: 1,
			outcome: func(id int64) (int, string) {
				return http.StatusTooManyRequests, grokWSBridgeAC13Err("fixture-only oauth 429")
			},
			wantCalls:  []int64{grokWSFirstTurnPrimaryID, grokWSFirstTurnBackupID},
			wantFrames: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, anyError := range []bool{false, true} {
				t.Run("any_error="+strconv.FormatBool(anyError), func(t *testing.T) {
					upstream := &grokWSBridgeAC13Upstream{t: t, outcome: tc.outcome}
					router := newGrokWSBridgeAC13Router(t, tc.accounts, upstream, tc.maxSwitches, anyError)
					frames := grokWSBridgeAC13Drain(t, router, upstream)

					require.Equal(t, tc.wantCalls, upstream.callIDs())
					require.Len(t, frames, tc.wantFrames)
					if tc.wantResponseID != "" {
						require.Equal(t, "response.completed", gjson.GetBytes(frames[1], "type").String())
						require.Equal(t, tc.wantResponseID, gjson.GetBytes(frames[1], "response.id").String())
					}
					for _, frame := range frames {
						require.NotContains(t, string(frame), "fixture-only", "upstream error text must not leak to the client")
					}
				})
			}
		})
	}
}
