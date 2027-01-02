package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type v14RealHTTPUpstream struct {
	service.HTTPUpstream
	client *http.Client
}

func (u *v14RealHTTPUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.client.Do(req)
}

func writeRawChunkedThenClose(w http.ResponseWriter, chunks ...string) error {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return fmt.Errorf("response writer does not support hijack")
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n"); err != nil {
		return err
	}
	for _, chunk := range chunks {
		if _, err := fmt.Fprintf(rw, "%x\r\n%s\r\n", len(chunk), chunk); err != nil {
			return err
		}
		if err := rw.Flush(); err != nil {
			return err
		}
	}
	return nil
}

func newV14ResponsesChunkedTestHarness(
	t *testing.T,
	passthrough bool,
	failoverOnAnyError bool,
	gatewayCfg config.GatewayConfig,
	accounts []service.Account,
) (*gin.Engine, *streamBillingUsageLogRepo, *streamBillingRepo) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	cfg := &config.Config{
		RunMode: config.RunModeSimple,
		Gateway: gatewayCfg,
	}
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	if cfg.Gateway.MaxAccountSwitches == 0 {
		cfg.Gateway.MaxAccountSwitches = 2
	}
	cfg.Gateway.FailoverOnAnyError = failoverOnAnyError

	for i := range accounts {
		if accounts[i].Extra == nil {
			accounts[i].Extra = map[string]any{}
		}
		accounts[i].Extra["openai_passthrough"] = passthrough
	}

	group := &service.Group{
		ID:                 14140,
		Hydrated:           true,
		Platform:           service.PlatformOpenAI,
		Status:             service.StatusActive,
		RateMultiplier:     1,
		FailoverOnAnyError: failoverOnAnyError,
	}
	user := &service.User{ID: 14141, Status: service.StatusActive, Concurrency: 2, Balance: 100}
	key := &service.APIKey{ID: 14142, UserID: user.ID, GroupID: &group.ID, Status: service.StatusActive, User: user, Group: group}

	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	usageRepo, billingRepo := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
	concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	})
	upstream := &v14RealHTTPUpstream{client: &http.Client{}}
	gateway := service.NewOpenAIGatewayService(
		&openAIWSSilentRetryAccountRepoStub{accounts: accounts},
		usageRepo, billingRepo, nil, nil, nil, nil, cfg, nil, concurrency,
		service.NewBillingService(cfg, nil), nil, billingCache, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(
		gateway, concurrency, billingCache,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg),
		nil, nil, nil, cfg,
	)

	router := gin.New()
	router.POST("/v1/responses", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 2})
		h.Responses(c)
	})
	return router, usageRepo, billingRepo
}

func makeV14LocalAPIKeyAccount(id int64, priority int, baseURL string) service.Account {
	return service.Account{
		ID:          id,
		Name:        fmt.Sprintf("v14-t14-acct-%d", id),
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 2,
		Priority:    priority,
		Credentials: map[string]any{
			"api_key":      "synthetic-v14-t14-key",
			"base_url":     baseURL,
			"api_protocol": "responses",
		},
		Extra: map[string]any{},
	}
}

func TestOpenAIResponsesHandler_V14T14_ChunkedStopNoBlankDiscardsUnclosedCompleted(t *testing.T) {
	const (
		created = "event: response.created\n" +
			`data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress","created_at":1794848626}}` + "\n\n"
		delta = "event: response.output_text.delta\n" +
			`data: {"type":"response.output_text.delta","delta":"partial-delta"}` + "\n\n"
		unclosedCompleted = "event: response.completed\n" +
			`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","created_at":1794848626,"output":[],"usage":{"input_tokens":40,"output_tokens":20,"total_tokens":60}}}`
	)

	for _, passthrough := range []bool{true, false} {
		for _, continuationEnabled := range []bool{false, true} {
			if passthrough && continuationEnabled {
				continue
			}
			for _, trailingLF := range []bool{false, true} {
				name := fmt.Sprintf("passthrough_%t/cont_%t/trailing_lf_%t", passthrough, continuationEnabled, trailingLF)
				t.Run(name, func(t *testing.T) {
					tail := unclosedCompleted
					if trailingLF {
						tail += "\n"
					}
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						require.NoError(t, writeRawChunkedThenClose(w, created, delta, tail))
					}))
					defer srv.Close()

					accounts := []service.Account{makeV14LocalAPIKeyAccount(141410, 0, srv.URL)}
					router, usageRepo, billingRepo := newV14ResponsesChunkedTestHarness(t, passthrough, continuationEnabled, config.GatewayConfig{}, accounts)

					req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5.4","stream":true,"instructions":"brief","input":"hi"}`))
					req.Header.Set("Content-Type", "application/json")
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, req)

					wire := rec.Body.String()
					require.Contains(t, wire, `"delta":"partial-delta"`)
					require.NotContains(t, wire, "event: response.completed")
					require.NotContains(t, wire, `"type":"response.completed"`)
					require.NotContains(t, wire, "[DONE]")
					if passthrough || continuationEnabled {
						require.Equal(t, 1, strings.Count(wire, `"type":"response.failed"`), wire)
					} else {
						require.Contains(t, wire, "event: error\n", wire)
					}
					// Discarded unclosed response.completed usage must not be billed as completed usage.
					require.Empty(t, usageRepo.snapshot())
					_, billed := billingRepo.snapshot()
					require.Zero(t, billed)
				})
			}
		}
	}
}

func TestOpenAIResponsesHandler_V14T14_PreOutputChunkedStopNoBlankFailsOverToBackup(t *testing.T) {
	const (
		created = "event: response.created\n" +
			`data: {"type":"response.created","response":{"id":"resp_primary","status":"in_progress","created_at":1794848626}}` + "\n\n"
		unclosedCompleted = "event: response.completed\n" +
			`data: {"type":"response.completed","response":{"id":"resp_primary","status":"completed","created_at":1794848626,"output":[],"usage":{"input_tokens":99,"output_tokens":55,"total_tokens":154}}}`
		backupBody = "event: response.created\n" +
			`data: {"type":"response.created","response":{"id":"resp_backup","status":"in_progress","created_at":1794848626}}` + "\n\n" +
			"event: response.output_text.delta\n" +
			`data: {"type":"response.output_text.delta","delta":"backup-ok"}` + "\n\n" +
			"event: response.completed\n" +
			`data: {"type":"response.completed","response":{"id":"resp_backup","status":"completed","created_at":1794848626,"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"backup-ok"}]}],"usage":{"input_tokens":5,"output_tokens":3,"total_tokens":8}}}` + "\n\n"
	)

	for _, passthrough := range []bool{true, false} {
		t.Run(fmt.Sprintf("passthrough_%t", passthrough), func(t *testing.T) {
			var primaryCalls, backupCalls atomic.Int32
			primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				primaryCalls.Add(1)
				require.NoError(t, writeRawChunkedThenClose(w, created, unclosedCompleted))
			}))
			defer primarySrv.Close()

			backupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				backupCalls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(backupBody))
			}))
			defer backupSrv.Close()

			accounts := []service.Account{
				makeV14LocalAPIKeyAccount(141420, 0, primarySrv.URL),
				makeV14LocalAPIKeyAccount(141421, 1, backupSrv.URL),
			}
			router, _, _ := newV14ResponsesChunkedTestHarness(t, passthrough, true, config.GatewayConfig{}, accounts)

			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5.4","stream":true,"instructions":"brief","input":"hi"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			require.GreaterOrEqual(t, primaryCalls.Load(), int32(1))
			require.Equal(t, int32(1), backupCalls.Load())
			wire := rec.Body.String()
			require.NotContains(t, wire, "resp_primary")
			require.Contains(t, wire, "resp_backup")
			require.Contains(t, wire, `"delta":"backup-ok"`)
			require.Equal(t, 1, strings.Count(wire, `"type":"response.completed"`))
		})
	}
}

func TestOpenAIResponsesHandler_V14T14_OverLinesDiscardsPartialEvent(t *testing.T) {
	const (
		created = "event: response.created\n" +
			`data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress","created_at":1794848626}}` + "\n\n"
		delta = "event: response.output_text.delta\n" +
			`data: {"type":"response.output_text.delta","delta":"partial-delta"}` + "\n\n"
	)
	var oversized strings.Builder
	for i := range 10 {
		if i == 0 {
			fmt.Fprintf(&oversized, "data: y%d\n", i)
		} else {
			fmt.Fprintf(&oversized, "y%d\n", i)
		}
	}
	oversized.WriteString("\n")

	for _, passthrough := range []bool{true, false} {
		t.Run(fmt.Sprintf("passthrough_%t", passthrough), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(created + delta + oversized.String()))
			}))
			defer srv.Close()

			accounts := []service.Account{makeV14LocalAPIKeyAccount(141430, 0, srv.URL)}
			router, _, _ := newV14ResponsesChunkedTestHarness(t, passthrough, false, config.GatewayConfig{SSEEventMaxLines: 5}, accounts)

			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5.4","stream":true,"instructions":"brief","input":"hi"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			wire := rec.Body.String()
			require.Contains(t, wire, `"delta":"partial-delta"`)
			for i := range 10 {
				require.NotContains(t, wire, fmt.Sprintf("y%d", i))
			}
			if passthrough {
				require.Equal(t, 1, strings.Count(wire, `"type":"response.failed"`), wire)
			} else {
				require.Contains(t, wire, "event: error\n", wire)
				require.Contains(t, wire, "response_too_large", wire)
			}
		})
	}
}
