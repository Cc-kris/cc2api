package handler

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestOpenAIResponsesWebSocket_HTTPFallbackUsageSnapshotAtSubmit verifies that the
// WS-to-HTTP fallback usage record is built from request values captured when the
// task is submitted. The usage worker is held so the task stays queued while the
// original request's User-Agent and client address are mutated.
func TestOpenAIResponsesWebSocket_HTTPFallbackUsageSnapshotAtSubmit(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const originalUA = "fallback-snapshot-ua/1.0"
	const originalIP = "192.0.2.42"
	const mutatedUA = "mutated-after-submit/9.9"
	const mutatedIP = "203.0.113.77"
	const firstPayload = `{"type":"response.create","model":"gpt-5.4","stream":true,"input":"snapshot probe"}`

	upstreamServer := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isOpenAIWSUpgradeRequest(r) {
			// Reject the upgrade so the handler takes the HTTP fallback path.
			w.WriteHeader(http.StatusUpgradeRequired)
			return
		}
		if r.Method != http.MethodPost || r.Host != "in-memory.invalid" || r.URL.RequestURI() != "/v1/responses" {
			t.Errorf("unexpected fallback fixture request: %s %s%s", r.Method, r.Host, r.URL.RequestURI())
			http.Error(w, "unexpected fixture request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_snapshot\",\"model\":\"gpt-5.4\",\"usage\":{\"input_tokens\":2,\"output_tokens\":1}}}\n\n"))
	}))

	groupID := int64(4301)
	account := service.Account{
		ID: 9301, Name: "openai-ws-fallback-snapshot", Platform: service.PlatformOpenAI,
		Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": upstreamServer.URL},
		Extra: map[string]any{
			"openai_apikey_responses_websockets_v2_enabled": false,
			"openai_apikey_responses_websockets_v2_mode":    service.OpenAIWSIngressModeOff,
		},
	}
	accountRepo := &openAIWSUsageHandlerAccountRepoStub{account: account}
	usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 1)}

	cfg := &config.Config{}
	cfg.RunMode = config.RunModeStandard
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	billingCacheSvc := service.NewBillingCacheService(nil, snapshotBalanceUserRepo{}, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)
	billingRepo := &snapshotUsageBillingRepo{applied: make(chan service.UsageBillingCommand, 1)}
	dialUpstream := upstreamServer.Client.Transport.(*http.Transport).DialContext
	gatewaySvc := service.NewOpenAIGatewayServiceWithWSHTTPClient(
		accountRepo, usageRepo, billingRepo, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCacheSvc,
		repository.NewHTTPUpstreamWithDirectDialContext(cfg, dialUpstream), &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		upstreamServer.Client,
	)

	// One worker, held by a gate task, so the fallback usage task stays queued.
	pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
		WorkerCount:    1,
		QueueSize:      8,
		TaskTimeout:    time.Minute,
		OverflowPolicy: config.UsageRecordOverflowPolicyDrop,
	})
	t.Cleanup(pool.Stop)
	gateStarted := make(chan struct{})
	gateRelease := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gateRelease) }) }
	t.Cleanup(release)
	require.Equal(t, service.UsageRecordSubmitModeEnqueued, pool.Submit(func(ctx context.Context) {
		close(gateStarted)
		<-gateRelease
	}))
	<-gateStarted

	cache := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := &OpenAIGatewayHandler{
		gatewayService:        gatewaySvc,
		billingCacheService:   billingCacheSvc,
		apiKeyService:         &service.APIKeyService{},
		concurrencyHelper:     NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second),
		usageRecordWorkerPool: pool,
	}
	apiKey := &service.APIKey{
		ID:      1901,
		GroupID: &groupID,
		Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive},
		User:    &service.User{ID: 1902, Status: service.StatusActive},
	}

	var snapOnce sync.Once
	var submitIP string
	snapshotted := make(chan struct{})
	router := gin.New()
	router.Use(func(c *gin.Context) {
		// The in-memory HTTP connection has no IP address. Give the request a
		// synthetic peer so the production snapshot still exercises IP parsing.
		c.Request.RemoteAddr = "192.0.2.14:5555"
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.User.ID, Concurrency: 1})
		c.Next()
		// The handler has returned; the usage task is queued behind the held worker.
		// Mutate the original request now. A task that reads the gin context at run
		// time would record these values instead of the submission-time ones.
		c.Request.Header.Set("User-Agent", mutatedUA)
		c.Request.RemoteAddr = "203.0.113.77:4444"
		snapOnce.Do(func() { close(snapshotted) })
	})
	router.GET("/openai/v1/responses", func(c *gin.Context) {
		submitIP = ip.GetClientIP(c)
		h.ResponsesWebSocket(c)
	})
	handlerServer := newInMemoryHTTPServerHandle(t, router)

	headers := http.Header{}
	headers.Set("User-Agent", originalUA)
	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(
		dialCtx,
		handlerServer.URL+"/openai/v1/responses",
		&coderws.DialOptions{HTTPHeader: headers, HTTPClient: handlerServer.Client, CompressionMode: coderws.CompressionContextTakeover},
	)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
	require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(firstPayload)))
	cancelWrite()

	// Read until the server closes the connection. The close handshake needs the
	// client to read, and the handler does not return to the middleware before it.
	for range 8 {
		readCtx, cancelRead := context.WithTimeout(context.Background(), 5*time.Second)
		_, _, readErr := clientConn.Read(readCtx)
		cancelRead()
		if readErr != nil {
			break
		}
	}

	select {
	case <-snapshotted:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not return")
	}
	release()

	select {
	case log := <-usageRepo.created:
		select {
		case cmd := <-billingRepo.applied:
			require.Equal(t, apiKey.ID, cmd.APIKeyID)
			require.Equal(t, account.ID, cmd.AccountID)
			require.Equal(t, service.HashUsageRequestPayload([]byte(firstPayload)), cmd.RequestPayloadHash)
		default:
			t.Fatal("usage was recorded without a billing command")
		}
		require.NotNil(t, log.UserAgent)
		require.NotNil(t, log.IPAddress)
		require.Equal(t, originalUA, *log.UserAgent, "UA must be the submission-time value")
		require.Equal(t, submitIP, *log.IPAddress, "IP must be the submission-time value")
		require.NotEqual(t, mutatedUA, *log.UserAgent)
	case <-time.After(5 * time.Second):
		t.Fatal("fallback usage record was not written")
	}
}

type snapshotBalanceUserRepo struct{ service.UserRepository }

func (snapshotBalanceUserRepo) GetByID(_ context.Context, id int64) (*service.User, error) {
	return &service.User{ID: id, Balance: 10}, nil
}

// The in-memory repository captures the command; it does not debit a balance.
type snapshotUsageBillingRepo struct {
	applied chan service.UsageBillingCommand
}

func (r *snapshotUsageBillingRepo) Apply(_ context.Context, cmd *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	r.applied <- *cmd
	return &service.UsageBillingApplyResult{Applied: true}, nil
}
