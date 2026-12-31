//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type hangingOpenAISSEBody struct {
	payload   []byte
	sent      bool
	release   chan struct{}
	closeOnce sync.Once
}

func (r *hangingOpenAISSEBody) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, r.payload), nil
	}
	<-r.release
	return 0, io.EOF
}

func (r *hangingOpenAISSEBody) Close() error {
	r.closeOnce.Do(func() { close(r.release) })
	return nil
}

func TestKeepalive_PassthroughPreOutputEmitsBeatWithoutFlippingClientOutput(t *testing.T) {
	t.Run("startOpenAISSEKeepalive_works_without_compact_marker_and_keeps_failover_open", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

			// Gate-protected compact entrypoint is no-op without compact marker.
			stopNoop := StartOpenAICompactSSEKeepalive(c, 500*time.Millisecond)
			time.Sleep(1200 * time.Millisecond)
			synctest.Wait()
			stopNoop()
			require.Zero(t, rec.Body.Len())

			// Gate-free passthrough entrypoint emits `: keepalive\n\n` without flipping clientOutputStarted.
			rec = httptest.NewRecorder()
			c, _ = gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			stop := startOpenAISSEKeepalive(c, 500*time.Millisecond)
			defer stop()
			time.Sleep(1200 * time.Millisecond)
			synctest.Wait()

			require.True(t, StopOpenAICompactSSEKeepaliveCommitted(c))
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
			require.Contains(t, rec.Body.String(), ": keepalive\n\n")
			require.False(t, openAIStreamClientOutputStarted(c, false), "keepalive comments must not count as client semantic output")
			require.Equal(t, -1, OpenAICompactKeepaliveAdjustedWrittenSize(c))

			// Real semantic output flips clientOutputStarted and stays after keepalive without interleaving.
			stop()
			_, err := c.Writer.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n"))
			require.NoError(t, err)
			require.True(t, openAIStreamClientOutputStarted(c, false))
			require.True(t, strings.HasSuffix(rec.Body.String(), "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n"))
		})
	})

	t.Run("passthrough_stream_completes_cleanly_with_keepalive_enabled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			pr, pw := io.Pipe()
			defer pr.Close()
			defer pw.Close()

			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       pr,
			}
			svc := &OpenAIGatewayService{
				cfg: &config.Config{Gateway: config.GatewayConfig{StreamKeepaliveInterval: 1}},
			}
			account := &Account{ID: 701, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			done := make(chan error, 1)
			go func() {
				_, err := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "gpt-5.4")
				done <- err
			}()

			// Preamble event while upstream is thinking triggers heartbeat, then real output completes cleanly.
			_, err := io.WriteString(pw, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_ka\"}}\n\n")
			require.NoError(t, err)
			synctest.Wait()
			time.Sleep(1500 * time.Millisecond)
			synctest.Wait()

			_, err = io.WriteString(pw, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ka\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":4,\"output_tokens\":2}}}\n\n")
			require.NoError(t, err)
			require.NoError(t, pw.Close())
			require.NoError(t, <-done)
			require.True(t, strings.Contains(rec.Body.String(), ":\n\n") || strings.Contains(rec.Body.String(), ": keepalive\n\n"))
			require.Contains(t, rec.Body.String(), `"delta":"hi"`)
			require.Contains(t, rec.Body.String(), `"type":"response.completed"`)
		})
	})
}

func TestCompact_GlobalModelFallbackAndPreCommitFailoverVsReadError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("global_openai_compact_model_retries_once_and_closes_old_body", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact", nil)
		firstBody := &compactFallbackFixtureBody{Reader: strings.NewReader(`{"error":{"code":"model_not_found","message":"The model gpt-5.5 does not exist"}}`)}
		secondBody := &compactFallbackFixtureBody{Reader: strings.NewReader(`{"id":"cmp_ok","object":"response.compaction","usage":{"input_tokens":5,"output_tokens":3}}`)}
		upstream := &httpUpstreamRecorder{responses: []*http.Response{
			{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: firstBody},
			{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: secondBody},
		}}
		svc := &OpenAIGatewayService{
			cfg:          &config.Config{Gateway: config.GatewayConfig{OpenAICompactModel: "gpt-5.4"}},
			httpUpstream: upstream,
		}
		account := &Account{
			ID: 711, Name: "compact-oauth", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
			Credentials: map[string]any{"access_token": "tok", "chatgpt_account_id": "acc"},
			Extra:       map[string]any{"openai_passthrough": true},
		}
		res, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.5","input":[{"type":"text","text":"compact me"}]}`))
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Len(t, upstream.bodies, 2)
		require.Equal(t, 1, firstBody.closed)
		require.Equal(t, 1, secondBody.closed)
		require.Equal(t, "gpt-5.4", gjson.GetBytes(upstream.bodies[1], "model").String())
	})

	t.Run("compact_precommit_502_and_request_error_failover_while_read_error_returns_raw", func(t *testing.T) {
		account := &Account{
			ID: 712, Name: "compact-net", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
			Credentials: map[string]any{"access_token": "tok", "chatgpt_account_id": "acc"},
			Extra:       map[string]any{"openai_passthrough": true},
		}
		body := []byte(`{"model":"gpt-5.4","input":[{"type":"text","text":"compact me"}]}`)

		// Pre-commit 502 on compact triggers failover.
		rec502 := httptest.NewRecorder()
		c502, _ := gin.CreateTestContext(rec502)
		c502.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact", nil)
		svc502 := &OpenAIGatewayService{
			cfg: &config.Config{},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusBadGateway, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"error":{"message":"bad gateway"}}`)),
			}},
		}
		_, err := svc502.Forward(context.Background(), c502, account, body)
		var fo *UpstreamFailoverError
		require.ErrorAs(t, err, &fo)
		require.Equal(t, http.StatusBadGateway, fo.StatusCode)
		require.False(t, c502.Writer.Written())

		// Transport request_error on compact triggers failover.
		recReq := httptest.NewRecorder()
		cReq, _ := gin.CreateTestContext(recReq)
		cReq.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact", nil)
		svcReq := &OpenAIGatewayService{
			cfg:          &config.Config{},
			httpUpstream: &httpUpstreamRecorder{err: errors.New("stream disconnected before completion")},
		}
		_, err = svcReq.Forward(context.Background(), cReq, account, body)
		require.ErrorAs(t, err, &fo)
		require.Equal(t, http.StatusBadGateway, fo.StatusCode)
		require.False(t, cReq.Writer.Written())

		// Response body read_error returns raw io.ErrUnexpectedEOF without failover or client write (71c16b7230).
		recRead := httptest.NewRecorder()
		cRead, _ := gin.CreateTestContext(recRead)
		cRead.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact", nil)
		svcRead := &OpenAIGatewayService{
			cfg: &config.Config{},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       &openAIChatStreamReadErrorCloser{err: io.ErrUnexpectedEOF},
			}},
		}
		_, err = svcRead.Forward(context.Background(), cRead, account, body)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.False(t, errors.As(err, &fo))
		require.False(t, cRead.Writer.Written())
	})
}

func TestCompact_TerminalEventEndsStreamWithoutWaitingForEOF(t *testing.T) {
	gin.SetMode(gin.TestMode)
	payload := "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_hang\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":7,\"output_tokens\":5}}}\n\n"

	for _, mode := range []string{"sync", "async", "passthrough"} {
		t.Run(mode, func(t *testing.T) {
			reader := &hangingOpenAISSEBody{payload: []byte(payload), release: make(chan struct{})}
			t.Cleanup(func() { _ = reader.Close() })
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}
			cfg := &config.Config{}
			if mode == "async" {
				cfg.Gateway.StreamKeepaliveInterval = 1
				cfg.Gateway.StreamDataIntervalTimeout = 30
			}
			svc := &OpenAIGatewayService{cfg: cfg, toolCorrector: NewCodexToolCorrector()}
			account := &Account{ID: 720, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

			errCh := make(chan error, 1)
			go func() {
				if mode == "passthrough" {
					_, err := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "gpt-5.4")
					errCh <- err
					return
				}
				_, err := svc.handleStreamingResponse(context.Background(), resp, c, account, time.Now(), "gpt-5.4", "gpt-5.4")
				errCh <- err
			}()

			select {
			case err := <-errCh:
				require.NoError(t, err)
			case <-time.After(2 * time.Second):
				t.Fatalf("%s stream hung waiting for upstream EOF after terminal event", mode)
			}
			require.Contains(t, rec.Body.String(), `"type":"response.completed"`)
		})
	}
}

func TestTransient_ModelScopedCooldownSelectAccountForTokenCountAndFeatureGates(t *testing.T) {
	t.Run("model_transient_isolates_by_mapped_model_and_clears_on_success", func(t *testing.T) {
		repo := &capacityShedModelRuleRepoStub{}
		svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
		acc := &Account{
			ID: 731, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Credentials: map[string]any{"model_mapping": map[string]any{"alias": "gpt-5.4"}},
		}
		err503 := []byte(`{"error":{"type":"server_error","message":"backend unavailable"}}`)
		svc.handleOpenAIAccountUpstreamError(context.Background(), acc, http.StatusServiceUnavailable, http.Header{}, err503, "gpt-5.4")
		require.False(t, svc.isOpenAIAccountRequestRuntimeBlocked(acc, "alias"))
		svc.handleOpenAIAccountUpstreamError(context.Background(), acc, http.StatusServiceUnavailable, http.Header{}, err503, "gpt-5.4")
		require.True(t, svc.isOpenAIAccountRequestRuntimeBlocked(acc, "alias"))
		require.False(t, svc.isOpenAIAccountRequestRuntimeBlocked(acc, "gpt-5.2"), "other models stay schedulable")

		svc.ReportOpenAIAccountScheduleResultWithModel(acc.ID, "gpt-5.4", true, nil)
		require.False(t, svc.isOpenAIAccountRequestRuntimeBlocked(acc, "alias"))

		require.True(t, (&OpenAIForwardResult{UpstreamTerminalEvent: "response.completed"}).SucceededForScheduling())
		require.False(t, (&OpenAIForwardResult{UpstreamTerminalEvent: "response.failed"}).SucceededForScheduling())
		require.False(t, (&OpenAIForwardResult{UpstreamTerminalEvent: "error"}).SucceededForScheduling())
	})

	t.Run("select_account_for_token_count_does_not_acquire_slot", func(t *testing.T) {
		acc := Account{ID: 732, Name: "tok-count", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1}
		repo := &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{acc.ID: &acc}, accounts: []Account{acc}}
		svc := &OpenAIGatewayService{accountRepo: repo}
		selected, err := svc.SelectAccountForTokenCount(context.Background(), nil, "", "gpt-5.4", "", PlatformOpenAI)
		require.NoError(t, err)
		require.NotNil(t, selected)
		require.Equal(t, acc.ID, selected.ID)
	})

	t.Run("local_feature_gates_mark_ops_business_limited", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Request.Header.Set("User-Agent", "curl/8.0")
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		account := &Account{
			ID: 733, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
			Extra: map[string]any{"codex_cli_only": true},
		}
		_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","input":"hi"}`))
		require.Error(t, err)
		require.True(t, HasOpsClientBusinessLimited(c))

		// Disabled image generation on group marks LocalFeatureGate.
		rec2 := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(rec2)
		c2.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c2.Set("api_key", &APIKey{ID: 1, Group: &Group{ID: 1, Platform: PlatformOpenAI, AllowImageGeneration: false}})
		account2 := &Account{ID: 734, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "sk-test"}}
		_, err2 := svc.Forward(context.Background(), c2, account2, []byte(`{"model":"gpt-image-1","input":"draw a cat"}`))
		require.Error(t, err2)
		require.True(t, HasOpsClientBusinessLimited(c2))
	})
}
