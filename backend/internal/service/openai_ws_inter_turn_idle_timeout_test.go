package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type interTurnIdleHTTPBridgeUpstream struct {
	turns atomic.Int32
}

func (u *interTurnIdleHTTPBridgeUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	_, _ = io.ReadAll(req.Body)
	_ = req.Body.Close()
	turn := u.turns.Add(1)
	respID := fmt.Sprintf("resp_bridge_idle_%d", turn)
	sse := fmt.Sprintf(
		"data: {\"type\":\"response.created\",\"response\":{\"id\":%q,\"status\":\"in_progress\"}}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":%q,\"status\":\"completed\",\"usage\":{\"input_tokens\":2,\"output_tokens\":1}}}\n\n",
		respID, respID,
	)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(sse)),
	}, nil
}

func (u *interTurnIdleHTTPBridgeUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func TestOpenAIWSHTTPBridge_InterTurnIdleTimeoutEnforcedAndDisabledWhenZero(t *testing.T) {
	gin.SetMode(gin.TestMode)

	runCase := func(t *testing.T, idleSeconds int) {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()

		cfg := &config.Config{}
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.OAuthEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
		cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeHTTPBridge
		cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = idleSeconds
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 5

		upstream := &interTurnIdleHTTPBridgeUpstream{}
		svc := &OpenAIGatewayService{
			cfg:                cfg,
			httpUpstream:       upstream,
			openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
			openaiWSStateStore: NewOpenAIWSStateStore(nil),
		}
		account := &Account{
			ID:          701,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Credentials: map[string]any{"access_token": "tok"},
			Extra:       map[string]any{"openai_oauth_responses_websockets_v2_mode": OpenAIWSIngressModeHTTPBridge},
			Concurrency: 1,
			Status:      StatusActive,
			Schedulable: true,
		}
		groupID := int64(71)

		serverErr := make(chan error, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				serverErr <- err
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, firstMsg, err := ReadOpenAIWSClientMessage(ctx, conn, 3*time.Second, coderws.StatusPolicyViolation, "missing")
			if err != nil {
				serverErr <- err
				return
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = r.Clone(ctx)
			c.Set("api_key", &APIKey{ID: 711, GroupID: &groupID})
			serverErr <- svc.ProxyResponsesWebSocketFromClient(ctx, c, conn, account, "tok", firstMsg, &OpenAIWSIngressHooks{})
		}))
		defer server.Close()

		clientConn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		require.NoError(t, clientConn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","input":"turn 1"}`)))
		_, created, err := clientConn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, "response.created", gjson.GetBytes(created, "type").String())
		_, completed, err := clientConn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(completed, "type").String())

		if idleSeconds > 0 {
			_, _, readErr := clientConn.Read(ctx)
			var wsClose coderws.CloseError
			require.ErrorAs(t, readErr, &wsClose)
			require.Equal(t, coderws.StatusNormalClosure, wsClose.Code)
			require.Equal(t, "websocket idle timeout", wsClose.Reason)

			var clientCloseErr *OpenAIWSClientCloseError
			err = <-serverErr
			require.ErrorAs(t, err, &clientCloseErr)
			require.Equal(t, coderws.StatusNormalClosure, clientCloseErr.StatusCode())
			require.Equal(t, "websocket idle timeout", clientCloseErr.Reason())
			return
		}

		// Disabled (<= 0): waiting past 1s must not close; Turn 2 succeeds cleanly.
		time.Sleep(1200 * time.Millisecond)
		require.NoError(t, clientConn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","input":"turn 2"}`)))
		_, created2, err := clientConn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, "response.created", gjson.GetBytes(created2, "type").String())
		_, completed2, err := clientConn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(completed2, "type").String())
		require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
		require.NoError(t, <-serverErr)
	}

	t.Run("enforced when positive", func(t *testing.T) { runCase(t, 1) })
	t.Run("disabled when zero", func(t *testing.T) { runCase(t, 0) })
}

func TestOpenAIWSNative_InterTurnIdleTimeoutEnforcedAndReleasesCleanLease(t *testing.T) {
	gin.SetMode(gin.TestMode)

	runCase := func(t *testing.T, idleSeconds int) {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()

		var (
			upstreamMu    sync.Mutex
			upstreamConns int
			upstreamTurns int
		)
		upstreamServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			upstreamMu.Lock()
			upstreamConns++
			upstreamMu.Unlock()
			for {
				_, _, err := conn.Read(ctx)
				if err != nil {
					return
				}
				upstreamMu.Lock()
				upstreamTurns++
				turnNo := upstreamTurns
				upstreamMu.Unlock()
				respID := fmt.Sprintf("resp_native_idle_%d", turnNo)
				_ = conn.Write(ctx, coderws.MessageText, []byte(fmt.Sprintf(`{"type":"response.created","response":{"id":%q}}`, respID)))
				_ = conn.Write(ctx, coderws.MessageText, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"usage":{"input_tokens":2,"output_tokens":1}}}`, respID)))
			}
		}))
		defer upstreamServer.Close()

		cfg := &config.Config{}
		cfg.Security.URLAllowlist.Enabled = false
		cfg.Security.URLAllowlist.AllowInsecureHTTP = true
		cfg.Gateway.OpenAIWS.Enabled = true
		cfg.Gateway.OpenAIWS.APIKeyEnabled = true
		cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
		cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
		cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool
		cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = idleSeconds
		cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 2
		cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 2
		cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
		cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
		cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 5

		pool := newOpenAIWSConnPool(cfg)
		defer pool.Close()

		svc := &OpenAIGatewayService{
			cfg:                cfg,
			openaiWSResolver:   NewOpenAIWSProtocolResolver(cfg),
			openaiWSPool:       pool,
			openaiWSStateStore: NewOpenAIWSStateStore(nil),
		}
		account := &Account{
			ID:       702,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":  "sk-test",
				"base_url": upstreamServer.URL,
			},
			Extra: map[string]any{
				"openai_apikey_responses_websockets_v2_enabled": true,
				"openai_apikey_responses_websockets_v2_mode":    OpenAIWSIngressModeCtxPool,
			},
			Concurrency: 2,
			Status:      StatusActive,
			Schedulable: true,
		}
		groupID := int64(72)

		serverErr := make(chan error, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				serverErr <- err
				return
			}
			defer func() { _ = conn.CloseNow() }()
			_, firstMsg, err := ReadOpenAIWSClientMessage(ctx, conn, 3*time.Second, coderws.StatusPolicyViolation, "missing")
			if err != nil {
				serverErr <- err
				return
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = r.Clone(ctx)
			c.Set("api_key", &APIKey{ID: 721, GroupID: &groupID})
			serverErr <- svc.ProxyResponsesWebSocketFromClient(ctx, c, conn, account, "sk-test", firstMsg, &OpenAIWSIngressHooks{})
		}))
		defer server.Close()

		clientConn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
		require.NoError(t, err)
		defer func() { _ = clientConn.CloseNow() }()

		require.NoError(t, clientConn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","input":"turn 1"}`)))
		_, created, err := clientConn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, "response.created", gjson.GetBytes(created, "type").String())
		_, completed, err := clientConn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(completed, "type").String())

		if idleSeconds > 0 {
			_, _, readErr := clientConn.Read(ctx)
			var wsClose coderws.CloseError
			require.ErrorAs(t, readErr, &wsClose)
			require.Equal(t, coderws.StatusNormalClosure, wsClose.Code)
			require.Equal(t, "websocket idle timeout", wsClose.Reason)

			var clientCloseErr *OpenAIWSClientCloseError
			err = <-serverErr
			require.ErrorAs(t, err, &clientCloseErr)
			require.Equal(t, coderws.StatusNormalClosure, clientCloseErr.StatusCode())
			require.Equal(t, "websocket idle timeout", clientCloseErr.Reason())

			// Upstream lease must have been released cleanly back to pool (0 inflight, 1 reusable idle conn).
			inflight, waiters, conns := pool.AccountPoolLoad(account.ID)
			require.Equal(t, 0, inflight)
			require.Equal(t, 0, waiters)
			require.Equal(t, 1, conns, "healthy upstream lease must return to pool on inter-turn idle exit")
			return
		}

		// Disabled (<= 0): waiting past 1s must not close; Turn 2 succeeds cleanly.
		time.Sleep(1200 * time.Millisecond)
		require.NoError(t, clientConn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","input":"turn 2"}`)))
		_, created2, err := clientConn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, "response.created", gjson.GetBytes(created2, "type").String())
		_, completed2, err := clientConn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(completed2, "type").String())
		require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
		require.NoError(t, <-serverErr)
	}

	t.Run("enforced when positive", func(t *testing.T) { runCase(t, 1) })
	t.Run("disabled when zero", func(t *testing.T) { runCase(t, 0) })
}
