package routes

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ac150IdleScript is one scripted upstream SSE response for one account. With
// stall set, the body yields its prefix and then blocks in Read until the gateway
// closes it, so only the stream data interval timer can end the read. Nothing
// here opens a socket.
type ac150IdleScript struct {
	body  string
	stall bool
}

type ac150IdleUpstream struct {
	service.HTTPUpstream
	mu      sync.Mutex
	scripts map[int64]ac150IdleScript
	calls   []int64
}

func (u *ac150IdleUpstream) Do(_ *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, accountID)
	script, ok := u.scripts[accountID]
	if !ok {
		return nil, io.ErrUnexpectedEOF
	}
	header := http.Header{"Content-Type": []string{"text/event-stream"}}
	var body io.ReadCloser = io.NopCloser(strings.NewReader(script.body))
	if script.stall {
		body = &ac150IdleStallBody{reader: strings.NewReader(script.body), release: make(chan struct{})}
	}
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: body}, nil
}

func (u *ac150IdleUpstream) dispatches() []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.calls...)
}

// ac150IdleStallBody yields its prefix and then blocks until Close.
type ac150IdleStallBody struct {
	reader  *strings.Reader
	release chan struct{}
	once    sync.Once
}

func (b *ac150IdleStallBody) Read(p []byte) (int, error) {
	if b.reader.Len() > 0 {
		return b.reader.Read(p)
	}
	<-b.release
	return 0, io.EOF
}

func (b *ac150IdleStallBody) Close() error {
	b.once.Do(func() { close(b.release) })
	return nil
}

const (
	ac150IdleFirstAccountID  int64 = 9711
	ac150IdleBackupAccountID int64 = 9712
	ac150IdleResponseID            = "resp_ac150_idle"
)

func ac150IdleDelta(seq int, text string) string {
	return ac150Frame(fmt.Sprintf(`{"type":"response.output_text.delta","sequence_number":%d,"delta":%q}`, seq, text))
}

func ac150IdleCompleted(id string, seq int) string {
	return ac150Frame(fmt.Sprintf(`{"type":"response.completed","sequence_number":%d,"response":{"id":%q,"object":"response","created_at":1794848626,"status":"completed","output":[],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`, seq, id))
}

// serveAC150IdleRoute sends a streaming Responses request through the real
// RegisterGatewayRoutes wiring. Stream data interval is 2 seconds and keepalive is
// 1 second, so an idle upstream first receives a heartbeat and then the idle timeout.
func serveAC150IdleRoute(t *testing.T, path string, scripts map[int64]ac150IdleScript, accountIDs []int64) (*httptest.ResponseRecorder, *ac150IdleUpstream) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var groupID int64 = 78
	group := &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, FailoverOnAnyError: true}
	accounts := make([]service.Account, 0, len(accountIDs))
	for i, id := range accountIDs {
		account := ac150IdleAccount(id, i)
		account.GroupIDs = []int64{groupID}
		accounts = append(accounts, account)
	}
	upstream := &ac150IdleUpstream{scripts: scripts}
	cfg := &config.Config{RunMode: config.RunModeSimple, Gateway: config.GatewayConfig{MaxBodySize: config.DefaultMaxRequestBodySize}}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.FailoverOnAnyError = true
	cfg.Gateway.MaxAccountSwitches = 2
	cfg.Gateway.StreamDataIntervalTimeout = 2
	cfg.Gateway.StreamKeepaliveInterval = 1
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	gatewayService := service.NewOpenAIGatewayService(
		&ac150AccountRepo{accounts: accounts},
		nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCache, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	openAIHandler := handler.NewOpenAIGatewayHandler(gatewayService, service.NewConcurrencyService(nil), billingCache,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, cfg)

	router := gin.New()
	RegisterGatewayRoutes(
		router,
		&handler.Handlers{Gateway: &handler.GatewayHandler{}, OpenAIGateway: openAIHandler},
		servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
			key := &service.APIKey{
				ID: 1911, UserID: 1911, GroupID: &groupID, Group: group,
				User: &service.User{ID: 1911, Status: service.StatusActive},
			}
			c.Set(string(servermiddleware.ContextKeyAPIKey), key)
			c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 1911})
			c.Next()
		}),
		nil, nil, nil, service.NewSettingService(gatewayRouteParitySettings{}, cfg),
		cfg,
	)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"gpt-5.5","stream":true,"input":"AC150 idle routes synthetic"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	return rec, upstream
}

// ac150IdleTerminals returns the terminal frames in a body. An error frame counts as
// a failure terminal, so the writer contract is one completed or failed terminal.
func ac150IdleTerminals(payloads []string) []string {
	var out []string
	for _, payload := range payloads {
		switch gjson.Get(payload, "type").String() {
		case "response.completed", "response.failed", "response.incomplete", "error":
			out = append(out, payload)
		}
	}
	return out
}

// ac150IdleRequireWellFormedSSE checks that every non-comment line is a complete
// data frame. A raw JSON document or a second body mixed into the stream fails.
func ac150IdleRequireWellFormedSSE(t *testing.T, body string) {
	t.Helper()
	require.NotContains(t, body, "\n{", "stream must not mix raw JSON lines: %s", body)
	require.True(t, strings.HasSuffix(body, "\n\n"), "stream must end on a complete frame: %q", body)
	for _, block := range strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n") {
		if strings.HasPrefix(block, ":") {
			for _, line := range strings.Split(block, "\n") {
				require.True(t, strings.HasPrefix(line, ":"), "comment frame must not hide non-comment bytes: %q", block)
			}
			continue
		}
		var event string
		if strings.HasPrefix(block, "event: ") {
			line, rest, found := strings.Cut(block, "\n")
			require.True(t, found, "event frame lacks data line: %q", block)
			event = strings.TrimPrefix(line, "event: ")
			block = rest
		}
		data, ok := strings.CutPrefix(block, "data: ")
		require.True(t, ok && !strings.Contains(data, "\n"), "frame must contain exactly one data line: %q", block)
		require.True(t, gjson.Valid(data), "frame data must be JSON: %q", data)
		if event != "" {
			require.Equal(t, event, gjson.Get(data, "type").String(), "event/data type mismatch")
		}
	}
}

func ac150IdleRequireSingleTerminal(t *testing.T, rec *httptest.ResponseRecorder, wantType string) []string {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream", rec.Body.String())
	ac150IdleRequireWellFormedSSE(t, rec.Body.String())
	payloads := ac150Payloads(rec.Body.String())
	terminals := ac150IdleTerminals(payloads)
	require.Len(t, terminals, 1, rec.Body.String())
	require.Equal(t, wantType, gjson.Get(terminals[0], "type").String(), rec.Body.String())
	return payloads
}

// ac150IdleAccount is a non-passthrough OpenAI API-key account. Passthrough streams
// (openai_passthrough) have no data-interval watchdog, so idle cases must not use them.
func ac150IdleAccount(id int64, priority int) service.Account {
	return service.Account{
		ID: id, Name: "ac150-idle-acct", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Priority: priority,
		Credentials: map[string]any{"api_key": "sk-synthetic", "base_url": "https://api.example.test"},
	}
}

var ac150IdlePaths = []string{"/v1/responses", "/responses"}

// Characterize pre-output idle independently of AC150's explicit response.failed
// classification contract. The current Responses timeout path emits one failure
// and does not dispatch the backup; this passing test alone does not establish
// that all pre-output failover requirements are satisfied.
func TestAC150RoutesResponsesPreFrameIdleSingleFailedNoBackup(t *testing.T) {
	for _, path := range ac150IdlePaths {
		t.Run(path, func(t *testing.T) {
			scripts := map[int64]ac150IdleScript{
				ac150IdleFirstAccountID:  {stall: true},
				ac150IdleBackupAccountID: {body: ac150Created(ac150IdleResponseID, 60) + ac150IdleDelta(61, "ok") + ac150IdleCompleted(ac150IdleResponseID, 62)},
			}
			rec, upstream := serveAC150IdleRoute(t, path, scripts, []int64{ac150IdleFirstAccountID, ac150IdleBackupAccountID})
			require.Equal(t, []int64{ac150IdleFirstAccountID}, upstream.dispatches())
			ac150IdleRequireSingleTerminal(t, rec, "response.failed")
		})
	}
}

// Idle after a business frame: the client already has output, so any continuation
// must keep the original response ID and must not reset the sequence number.
func TestAC150RoutesResponsesPostFrameIdleSingleTerminalNoReset(t *testing.T) {
	for _, path := range ac150IdlePaths {
		t.Run(path, func(t *testing.T) {
			scripts := map[int64]ac150IdleScript{
				ac150IdleFirstAccountID:  {body: ac150Created(ac150IdleResponseID, 60) + ac150IdleDelta(61, "partial"), stall: true},
				ac150IdleBackupAccountID: {body: ac150IdleDelta(62, " rest") + ac150IdleCompleted(ac150IdleResponseID, 63)},
			}
			rec, upstream := serveAC150IdleRoute(t, path, scripts, []int64{ac150IdleFirstAccountID, ac150IdleBackupAccountID})
			require.Equal(t, []int64{ac150IdleFirstAccountID, ac150IdleBackupAccountID}, upstream.dispatches())
			payloads := ac150IdleRequireSingleTerminal(t, rec, "response.completed")
			require.Contains(t, rec.Body.String(), `"delta":"partial"`)
			lastSeq := int64(-1)
			for _, payload := range payloads {
				if gjson.Get(payload, "type").String() == "error" {
					continue
				}
				if seq := gjson.Get(payload, "sequence_number"); seq.Exists() {
					require.Greater(t, seq.Int(), lastSeq, "sequence must not reset: %s", rec.Body.String())
					lastSeq = seq.Int()
				}
				if id := gjson.Get(payload, "response.id"); id.Exists() {
					require.Equal(t, ac150IdleResponseID, id.String(), rec.Body.String())
				}
			}
		})
	}
}

// Heartbeat then idle before any business frame: the keepalive comment reaches the
// client but does not count as output. Like the pre-frame characterization, the
// current timeout path emits one failure without dispatching the backup.
func TestAC150RoutesResponsesHeartbeatThenIdleSingleFailedNoBackup(t *testing.T) {
	for _, path := range ac150IdlePaths {
		t.Run(path, func(t *testing.T) {
			scripts := map[int64]ac150IdleScript{
				ac150IdleFirstAccountID:  {body: ac150Created(ac150IdleResponseID, 60), stall: true},
				ac150IdleBackupAccountID: {body: ac150Created(ac150IdleResponseID, 60) + ac150IdleDelta(61, "ok") + ac150IdleCompleted(ac150IdleResponseID, 62)},
			}
			rec, upstream := serveAC150IdleRoute(t, path, scripts, []int64{ac150IdleFirstAccountID, ac150IdleBackupAccountID})
			require.Equal(t, []int64{ac150IdleFirstAccountID}, upstream.dispatches())
			require.Contains(t, rec.Body.String(), ":\n\n", "keepalive heartbeat must reach the client before idle")
			ac150IdleRequireSingleTerminal(t, rec, "response.failed")
		})
	}
}

// Adjacent normal completion on the same route: one upstream dispatch and one
// completed terminal, so the failure cases leave no residue in later requests.
func TestAC150RoutesResponsesAdjacentNormalCompletionSingleTerminal(t *testing.T) {
	for _, path := range ac150IdlePaths {
		t.Run(path, func(t *testing.T) {
			scripts := map[int64]ac150IdleScript{
				ac150IdleFirstAccountID: {body: ac150Created(ac150IdleResponseID, 60) + ac150IdleDelta(61, "ok") + ac150IdleCompleted(ac150IdleResponseID, 62)},
			}
			rec, upstream := serveAC150IdleRoute(t, path, scripts, []int64{ac150IdleFirstAccountID})
			require.Equal(t, []int64{ac150IdleFirstAccountID}, upstream.dispatches())
			payloads := ac150IdleRequireSingleTerminal(t, rec, "response.completed")
			require.Equal(t, ac150IdleResponseID, gjson.Get(payloads[len(payloads)-1], "response.id").String())
		})
	}
}
