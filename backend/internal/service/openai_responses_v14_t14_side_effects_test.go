package service

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type v14T14SideEffectAccountRepo struct {
	AccountRepository
	rateLimitCalls       atomic.Int32
	modelRateLimitCalls  atomic.Int32
	tempUnschedCalls     atomic.Int32
	setErrorCalls        atomic.Int32
	lastModelRateKey     string
}

func (r *v14T14SideEffectAccountRepo) SetRateLimited(_ context.Context, _ int64, _ time.Time) error {
	r.rateLimitCalls.Add(1)
	return nil
}

func (r *v14T14SideEffectAccountRepo) SetModelRateLimit(_ context.Context, _ int64, scope string, _ time.Time) error {
	r.modelRateLimitCalls.Add(1)
	r.lastModelRateKey = scope
	return nil
}

func (r *v14T14SideEffectAccountRepo) SetTempUnschedulable(_ context.Context, _ int64, _ time.Time, _ string) error {
	r.tempUnschedCalls.Add(1)
	return nil
}

func (r *v14T14SideEffectAccountRepo) SetError(_ context.Context, _ int64, _ string) error {
	r.setErrorCalls.Add(1)
	return nil
}

func (r *v14T14SideEffectAccountRepo) totalCalls() int32 {
	return r.rateLimitCalls.Load() + r.modelRateLimitCalls.Load() + r.tempUnschedCalls.Load() + r.setErrorCalls.Load()
}

func TestOpenAIResponsesV14T14_UnclosedFailedAndErrorDeferSideEffectsUntilCommit(t *testing.T) {
	const (
		created = "event: response.created\n" +
			`data: {"type":"response.created","response":{"id":"resp_se","model":"gpt-5.4-created","status":"in_progress","created_at":1}}` + "\n\n"
		delta = "event: response.output_text.delta\n" +
			`data: {"type":"response.output_text.delta","delta":"partial-delta"}` + "\n\n"
		cyberFailed = "event: response.failed\n" +
			`data: {"type":"response.failed","response":{"id":"resp_se","model":"gpt-5.4-failed","status":"failed","created_at":1,"error":{"code":"cyber_policy","message":"blocked by cyber policy"},"usage":{"input_tokens":17,"output_tokens":4}}}`
		cyberBareError = "event: error\n" +
			`data: {"type":"error","error":{"code":"cyber_policy","message":"bare cyber policy"},"usage":{"input_tokens":11,"output_tokens":3}}`
		ruleFailed = "event: response.failed\n" +
			`data: {"type":"response.failed","response":{"id":"resp_se","status":"failed","created_at":1,"error":{"type":"invalid_request_error","code":"v14_rule_code","message":"fixture invalid request"}}}`
		rateLimitFailed = "event: response.failed\n" +
			`data: {"type":"response.failed","response":{"id":"resp_se","status":"failed","created_at":1,"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"rate limit hit"}}}`
		completedOtherModel = "event: response.completed\n" +
			`data: {"type":"response.completed","response":{"id":"resp_se","model":"gpt-5.4-unclosed-poison","status":"completed","created_at":1,"output":[],"usage":{"input_tokens":9,"output_tokens":2}}}`
	)

	type streamMode struct {
		name        string
		passthrough bool
		intervalSec int
	}
	modes := []streamMode{
		{name: "passthrough", passthrough: true},
		{name: "ordinary_sync", passthrough: false, intervalSec: 0},
		{name: "ordinary_async", passthrough: false, intervalSec: 30},
	}

	buildOverLines := func(prefixEvent string) string {
		var sb strings.Builder
		sb.WriteString(prefixEvent)
		if !strings.HasSuffix(prefixEvent, "\n") {
			sb.WriteByte('\n')
		}
		for i := range 8 {
			fmt.Fprintf(&sb, "y%d\n", i)
		}
		sb.WriteString("\n")
		return sb.String()
	}

	t.Run("cyber_policy_not_marked_on_unclosed_read_error_or_over_lines", func(t *testing.T) {
		for _, mode := range modes {
			for _, ev := range []struct {
				name  string
				frame string
			}{
				{name: "response_failed", frame: cyberFailed},
				{name: "bare_error", frame: cyberBareError},
			} {
				t.Run(mode.name+"/"+ev.name+"/unexpected_eof", func(t *testing.T) {
					gin.SetMode(gin.TestMode)
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					svc := &OpenAIGatewayService{
						cfg:           &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: mode.intervalSec}},
						toolCorrector: NewCodexToolCorrector(),
					}
					resp := &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"text/event-stream"}},
						Body:       &passthroughFlushTestErrorBody{payload: []byte(created + delta + ev.frame), err: io.ErrUnexpectedEOF},
					}
					acct := &Account{ID: 14141, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
					var err error
					if mode.passthrough {
						_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
					} else {
						_, err = svc.handleStreamingResponse(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
					}
					require.ErrorIs(t, err, io.ErrUnexpectedEOF)
					require.Nil(t, GetOpsCyberPolicy(c), "rolled-back unclosed frame must not mark cyber_policy")
					require.False(t, ResponsesTerminalEventWritten(c))
					require.Equal(t, "gpt-5.4-created", ObservedUpstreamResponseModel(c))
					require.NotContains(t, rec.Body.String(), "cyber_policy")
				})

				t.Run(mode.name+"/"+ev.name+"/over_lines", func(t *testing.T) {
					gin.SetMode(gin.TestMode)
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					svc := &OpenAIGatewayService{
						cfg:           &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: mode.intervalSec, SSEEventMaxLines: 5}},
						toolCorrector: NewCodexToolCorrector(),
					}
					resp := &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"text/event-stream"}},
						Body:       io.NopCloser(strings.NewReader(created + delta + buildOverLines(ev.frame))),
					}
					acct := &Account{ID: 14142, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
					var err error
					if mode.passthrough {
						_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
					} else {
						_, err = svc.handleStreamingResponse(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
					}
					require.ErrorIs(t, err, errSSETransportLimit)
					require.ErrorIs(t, err, bufio.ErrTooLong)
					require.Nil(t, GetOpsCyberPolicy(c), "over-limit unclosed frame must not mark cyber_policy")
					require.False(t, ResponsesTerminalEventWritten(c))
					require.Equal(t, "gpt-5.4-created", ObservedUpstreamResponseModel(c))
					require.NotContains(t, rec.Body.String(), "cyber_policy")
				})
			}
		}
	})

	t.Run("cyber_policy_commits_on_blank_line_clean_eof_and_idle_timeout", func(t *testing.T) {
		for _, mode := range []streamMode{
			{name: "passthrough", passthrough: true},
			{name: "ordinary_sync", passthrough: false},
		} {
			for _, tc := range []struct {
				name   string
				suffix string
			}{
				{name: "closed_blank_line", suffix: "\n\n"},
				{name: "clean_eof_no_blank", suffix: "\n"},
			} {
				t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
					gin.SetMode(gin.TestMode)
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					svc := &OpenAIGatewayService{cfg: &config.Config{}, toolCorrector: NewCodexToolCorrector()}
					resp := &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"text/event-stream"}},
						Body:       io.NopCloser(strings.NewReader(created + delta + cyberFailed + tc.suffix)),
					}
					acct := &Account{ID: 14143, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
					var err error
					if mode.passthrough {
						_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
					} else {
						_, err = svc.handleStreamingResponse(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
					}
					require.ErrorContains(t, err, "blocked by cyber policy")
					mark := GetOpsCyberPolicy(c)
					require.NotNil(t, mark)
					require.Equal(t, "cyber_policy", mark.Code)
					require.Equal(t, 17, mark.UpstreamInTok)
					require.Equal(t, 4, mark.UpstreamOutTok)
					require.True(t, ResponsesTerminalEventWritten(c))
				})
			}
		}

		t.Run("ordinary_idle_timeout_commits_cyber_policy", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				r, w := io.Pipe()
				defer r.Close()
				defer w.Close()
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: r}
				svc := &OpenAIGatewayService{
					cfg:           &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 1}},
					toolCorrector: NewCodexToolCorrector(),
				}
				done := make(chan error, 1)
				go func() {
					_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, &Account{ID: 14144, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, time.Now(), "gpt-5.4", "gpt-5.4")
					done <- err
				}()
				_, err := io.WriteString(w, created+delta+cyberFailed+"\n")
				require.NoError(t, err)
				synctest.Wait()
				time.Sleep(2*time.Second + time.Millisecond)
				synctest.Wait()
				require.ErrorContains(t, <-done, "blocked by cyber policy")
				mark := GetOpsCyberPolicy(c)
				require.NotNil(t, mark)
				require.Equal(t, 17, mark.UpstreamInTok)
				require.Equal(t, 4, mark.UpstreamOutTok)
			})
		})
	})

	t.Run("failed_rule_not_written_on_unclosed_read_error_and_written_on_commit", func(t *testing.T) {
		bindRule := func(c *gin.Context) {
			custom := "mapped-v14-rule-error"
			rule := &model.ErrorPassthroughRule{
				Enabled:         true,
				Platforms:       []string{PlatformOpenAI},
				ErrorCodes:      []int{http.StatusBadRequest},
				Keywords:        []string{"v14_rule_code"},
				MatchMode:       model.MatchModeAll,
				PassthroughCode: true,
				CustomMessage:   &custom,
			}
			rules := &ErrorPassthroughService{}
			rules.setLocalCache([]*model.ErrorPassthroughRule{rule})
			BindErrorPassthroughService(c, rules)
		}

		for _, passthrough := range []bool{true, false} {
			modeName := "ordinary"
			if passthrough {
				modeName = "passthrough"
			}
			t.Run(modeName+"/unclosed_unexpected_eof_skips_rule_and_fails_over", func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				bindRule(c)
				svc := &OpenAIGatewayService{cfg: &config.Config{}, toolCorrector: NewCodexToolCorrector()}
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}},
					Body:       &passthroughFlushTestErrorBody{payload: []byte(created + ruleFailed), err: io.ErrUnexpectedEOF},
				}
				acct := &Account{ID: 14145, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
				var err error
				if passthrough {
					_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
				} else {
					_, err = svc.handleStreamingResponse(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
				}
				var failoverErr *UpstreamFailoverError
				require.ErrorAs(t, err, &failoverErr)
				require.False(t, IsResponseCommitted(c), "unclosed response.failed must not write or commit failed rule")
				require.Empty(t, rec.Body.String())
			})

			for _, tc := range []struct {
				name   string
				suffix string
			}{
				{name: "closed_blank_line", suffix: "\n\n"},
				{name: "clean_eof_no_blank", suffix: "\n"},
			} {
				t.Run(modeName+"/"+tc.name+"_commits_rule_without_sse_leak", func(t *testing.T) {
					gin.SetMode(gin.TestMode)
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					bindRule(c)
					svc := &OpenAIGatewayService{cfg: &config.Config{}, toolCorrector: NewCodexToolCorrector()}
					resp := &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"text/event-stream"}},
						Body:       io.NopCloser(strings.NewReader(created + ruleFailed + tc.suffix)),
					}
					acct := &Account{ID: 14146, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
					var err error
					if passthrough {
						_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
					} else {
						_, err = svc.handleStreamingResponse(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
					}
					require.ErrorContains(t, err, "mapped-v14-rule-error")
					require.True(t, IsResponseCommitted(c))
					require.Equal(t, http.StatusBadRequest, rec.Code)
					require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
					require.Equal(t, "mapped-v14-rule-error", gjson.Get(rec.Body.String(), "error.message").String())
					require.NotContains(t, rec.Body.String(), "event: response.failed")
					require.NotContains(t, rec.Body.String(), "event: response.created")
				})
			}
		}
	})

	t.Run("account_health_side_effects_deferred_until_commit", func(t *testing.T) {
		headers := http.Header{
			"Content-Type":                       {"text/event-stream"},
			"x-codex-primary-used-percent":       {"100"},
			"x-codex-primary-reset-after-seconds": {"3600"},
			"x-codex-primary-window-minutes":     {"300"},
		}
		for _, passthrough := range []bool{true, false} {
			modeName := "ordinary"
			if passthrough {
				modeName = "passthrough"
			}
			for _, tc := range []struct {
				name            string
				body            io.ReadCloser
				maxLines        int
				wantModelLimits int32
			}{
				{
					name:            "unclosed_unexpected_eof_zero_side_effects",
					body:            &passthroughFlushTestErrorBody{payload: []byte(created + delta + rateLimitFailed), err: io.ErrUnexpectedEOF},
					wantModelLimits: 0,
				},
				{
					name:            "over_lines_zero_side_effects",
					body:            io.NopCloser(strings.NewReader(created + delta + buildOverLines(rateLimitFailed))),
					maxLines:        5,
					wantModelLimits: 0,
				},
				{
					name:            "closed_blank_line_executes_side_effects",
					body:            io.NopCloser(strings.NewReader(created + delta + rateLimitFailed + "\n\n")),
					wantModelLimits: 1,
				},
				{
					name:            "clean_eof_executes_side_effects",
					body:            io.NopCloser(strings.NewReader(created + delta + rateLimitFailed + "\n")),
					wantModelLimits: 1,
				},
			} {
				t.Run(modeName+"/"+tc.name, func(t *testing.T) {
					gin.SetMode(gin.TestMode)
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					repo := &v14T14SideEffectAccountRepo{}
					cfg := &config.Config{Gateway: config.GatewayConfig{SSEEventMaxLines: tc.maxLines}}
					rl := NewRateLimitService(repo, nil, cfg, nil, nil)
					svc := &OpenAIGatewayService{cfg: cfg, rateLimitService: rl, toolCorrector: NewCodexToolCorrector()}
					rl.SetAccountRuntimeBlocker(svc)
					resp := &http.Response{StatusCode: http.StatusOK, Header: headers.Clone(), Body: tc.body}
					acct := &Account{ID: 14147, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
					var err error
					if passthrough {
						_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, acct, time.Now(), "gpt-5.3-codex-spark", "gpt-5.3-codex-spark")
					} else {
						_, err = svc.handleStreamingResponse(context.Background(), resp, c, acct, time.Now(), "gpt-5.3-codex-spark", "gpt-5.3-codex-spark")
					}
					require.Error(t, err)
					require.Equal(t, tc.wantModelLimits, repo.modelRateLimitCalls.Load())
					if tc.wantModelLimits == 0 {
						require.Zero(t, repo.totalCalls())
					}
				})
			}
		}
	})

	t.Run("observed_response_model_rolls_back_on_unclosed_completed", func(t *testing.T) {
		for _, passthrough := range []bool{true, false} {
			modeName := "ordinary"
			if passthrough {
				modeName = "passthrough"
			}
			t.Run(modeName, func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				svc := &OpenAIGatewayService{cfg: &config.Config{}, toolCorrector: NewCodexToolCorrector()}
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}},
					Body:       &passthroughFlushTestErrorBody{payload: []byte(created + delta + completedOtherModel), err: io.ErrUnexpectedEOF},
				}
				acct := &Account{ID: 14148, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
				var err error
				if passthrough {
					_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
				} else {
					_, err = svc.handleStreamingResponse(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
				}
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
				require.Equal(t, "gpt-5.4-created", ObservedUpstreamResponseModel(c))
			})
		}
	})
}

func TestOpenAIResponsesV14T14_GrokSearchCounterRollsBackOnUnclosedTerminal(t *testing.T) {
	t.Run("snapshot_restore_reverts_alias_merges_and_new_items", func(t *testing.T) {
		counter := newGrokSearchCounter(nil)
		counter.observeEvent(`{"type":"response.output_item.done","output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"completed"}}`, "response.output_item.done")
		require.Equal(t, 1, counter.count)

		snap := counter.snapshot()
		counter.observeEvent(`{"type":"response.completed","response":{"status":"completed","output":[{"id":"ws_1","call_id":"call_1","type":"web_search_call","status":"completed"},{"id":"ws_2","type":"x_search_call","status":"completed"}]}}`, "response.completed")
		require.Equal(t, 2, counter.count)

		counter.restore(snap)
		require.Equal(t, 1, counter.count)
		// Prior closed item ws_1 still deduplicates, while rolled-back ws_2 was forgotten.
		counter.observeEvent(`{"type":"response.output_item.done","output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"completed"}}`, "response.output_item.done")
		require.Equal(t, 1, counter.count)
		counter.observeEvent(`{"type":"response.output_item.done","output_index":1,"item":{"id":"ws_2","type":"x_search_call","status":"completed"}}`, "response.output_item.done")
		require.Equal(t, 2, counter.count)
	})

	const (
		created = "event: response.created\n" +
			`data: {"type":"response.created","response":{"id":"resp_grok","status":"in_progress","created_at":1}}` + "\n\n"
		closedSearchItem = "event: response.output_item.done\n" +
			`data: {"type":"response.output_item.done","output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"completed"}}` + "\n\n"
		delta = "event: response.output_text.delta\n" +
			`data: {"type":"response.output_text.delta","delta":"search-answer"}` + "\n\n"
		unclosedCompletedTwoSearches = "event: response.completed\n" +
			`data: {"type":"response.completed","response":{"id":"resp_grok","status":"completed","created_at":1,"output":[{"id":"ws_1","type":"web_search_call","status":"completed"},{"id":"ws_2","type":"x_search_call","status":"completed"}]}}`
		closedBackupCompletedOneSearch = "event: response.completed\n" +
			`data: {"type":"response.completed","response":{"id":"resp_grok_backup","status":"completed","created_at":1,"output":[{"id":"ws_backup","type":"web_search_call","status":"completed"}]}}` + "\n\n"
	)

	t.Run("pre_output_unclosed_completed_does_not_pollute_shared_counter_across_failover", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		counter := newGrokSearchCounter(nil)
		c.Set(grokSearchCounterKey, counter)
		svc := &OpenAIGatewayService{cfg: &config.Config{}, toolCorrector: NewCodexToolCorrector()}
		acct := &Account{ID: 14150, Platform: PlatformGrok, Type: AccountTypeAPIKey}

		resp1 := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       &passthroughFlushTestErrorBody{payload: []byte(created + unclosedCompletedTwoSearches), err: io.ErrUnexpectedEOF},
		}
		_, err := svc.handleStreamingResponse(context.Background(), resp1, c, acct, time.Now(), "grok-4", "grok-4")
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Empty(t, rec.Body.String())
		require.Zero(t, counter.count, "rolled-back unclosed response.completed must restore grokSearch count to 0")

		// Subsequent failover attempt sharing the same request-scoped counter counts only its own search.
		resp2 := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(created + delta + closedBackupCompletedOneSearch)),
		}
		_, err = svc.handleStreamingResponse(context.Background(), resp2, c, acct, time.Now(), "grok-4", "grok-4")
		require.NoError(t, err)
		require.Equal(t, 1, counter.count)
	})

	t.Run("post_output_unclosed_completed_preserves_prior_closed_search_count", func(t *testing.T) {
		for _, intervalSec := range []int{0, 30} {
			name := fmt.Sprintf("interval_%d", intervalSec)
			t.Run(name+"/unexpected_eof", func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				counter := newGrokSearchCounter(nil)
				c.Set(grokSearchCounterKey, counter)
				svc := &OpenAIGatewayService{
					cfg:           &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: intervalSec}},
					toolCorrector: NewCodexToolCorrector(),
				}
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}},
					Body:       &passthroughFlushTestErrorBody{payload: []byte(created + closedSearchItem + delta + unclosedCompletedTwoSearches), err: io.ErrUnexpectedEOF},
				}
				_, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 14151, Platform: PlatformGrok, Type: AccountTypeAPIKey}, time.Now(), "grok-4", "grok-4")
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
				require.Equal(t, 1, counter.count, "must keep prior closed search item count and roll back unclosed terminal addition")
			})

			t.Run(name+"/over_lines", func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				counter := newGrokSearchCounter(nil)
				c.Set(grokSearchCounterKey, counter)
				svc := &OpenAIGatewayService{
					cfg:           &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: intervalSec, SSEEventMaxLines: 5}},
					toolCorrector: NewCodexToolCorrector(),
				}
				var oversized strings.Builder
				oversized.WriteString(unclosedCompletedTwoSearches)
				oversized.WriteByte('\n')
				for i := range 8 {
					fmt.Fprintf(&oversized, "y%d\n", i)
				}
				oversized.WriteByte('\n')
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(created + closedSearchItem + delta + oversized.String())),
				}
				_, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 14152, Platform: PlatformGrok, Type: AccountTypeAPIKey}, time.Now(), "grok-4", "grok-4")
				require.ErrorIs(t, err, errSSETransportLimit)
				require.Equal(t, 1, counter.count, "over-limit unclosed terminal must roll back grokSearch count")
			})
		}
	})
}

func TestOpenAIResponsesV14T14_MultiDataSameEventPreservesFirstLatchedDecision(t *testing.T) {
	const (
		created = "event: response.created\n" +
			`data: {"type":"response.created","response":{"id":"resp_multi","model":"gpt-5.4-created","status":"in_progress","created_at":1}}` + "\n\n"
		retryableBareErrorLine = `data: {"type":"error","error":{"type":"server_error","code":"server_error","message":"transient upstream failure"}}`
		cyberFailedLine        = `data: {"type":"response.failed","response":{"id":"resp_multi","status":"failed","created_at":1,"error":{"code":"cyber_policy","message":"should not clobber failover"},"usage":{"input_tokens":13,"output_tokens":5}}}`
		contentPolicyFailed    = `data: {"type":"response.failed","response":{"id":"resp_multi","status":"failed","created_at":1,"error":{"code":"content_policy","message":"blocked by policy"},"usage":{"input_tokens":6,"output_tokens":1}}}`
		completedLine          = `data: {"type":"response.completed","response":{"id":"resp_multi","status":"completed","created_at":1,"output":[],"usage":{"input_tokens":12,"output_tokens":5}}}`
	)

	type modeCase struct {
		name        string
		passthrough bool
		intervalSec int
	}
	modes := []modeCase{
		{name: "passthrough", passthrough: true},
		{name: "ordinary_sync", passthrough: false, intervalSec: 0},
		{name: "ordinary_async", passthrough: false, intervalSec: 30},
	}

	t.Run("retryable_error_latches_over_second_data_line_in_same_event", func(t *testing.T) {
		secondLines := []struct {
			name string
			line string
		}{
			{name: "followed_by_response_failed", line: cyberFailedLine},
			{name: "followed_by_response_completed", line: completedLine},
		}
		for _, mode := range modes {
			for _, second := range secondLines {
				t.Run(mode.name+"/"+second.name+"/closed_commits_first_failover", func(t *testing.T) {
					gin.SetMode(gin.TestMode)
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					svc := &OpenAIGatewayService{
						cfg:           &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: mode.intervalSec}},
						toolCorrector: NewCodexToolCorrector(),
					}
					wire := created + retryableBareErrorLine + "\n" + second.line + "\n\n"
					resp := &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"text/event-stream"}},
						Body:       io.NopCloser(strings.NewReader(wire)),
					}
					acct := &Account{ID: 14160, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
					var err error
					var inTok, outTok int
					if mode.passthrough {
						res, runErr := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
						err = runErr
						if res != nil && res.usage != nil {
							inTok, outTok = res.usage.InputTokens, res.usage.OutputTokens
						}
					} else {
						res, runErr := svc.handleStreamingResponse(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
						err = runErr
						if res != nil && res.usage != nil {
							inTok, outTok = res.usage.InputTokens, res.usage.OutputTokens
						}
					}
					var failoverErr *UpstreamFailoverError
					require.ErrorAs(t, err, &failoverErr)
					require.Contains(t, string(failoverErr.ResponseBody), "transient upstream failure")
					require.Empty(t, rec.Body.String(), "latched pre-output failover must emit zero client bytes")
					require.Nil(t, GetOpsCyberPolicy(c))
					require.Zero(t, inTok)
					require.Zero(t, outTok)
				})

				t.Run(mode.name+"/"+second.name+"/unclosed_unexpected_eof_rolls_back", func(t *testing.T) {
					gin.SetMode(gin.TestMode)
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					svc := &OpenAIGatewayService{
						cfg:           &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: mode.intervalSec}},
						toolCorrector: NewCodexToolCorrector(),
					}
					wire := created + retryableBareErrorLine + "\n" + second.line
					resp := &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"text/event-stream"}},
						Body:       &passthroughFlushTestErrorBody{payload: []byte(wire), err: io.ErrUnexpectedEOF},
					}
					acct := &Account{ID: 14161, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
					var err error
					var inTok, outTok int
					if mode.passthrough {
						res, runErr := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
						err = runErr
						if res != nil && res.usage != nil {
							inTok, outTok = res.usage.InputTokens, res.usage.OutputTokens
						}
					} else {
						res, runErr := svc.handleStreamingResponse(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
						err = runErr
						if res != nil && res.usage != nil {
							inTok, outTok = res.usage.InputTokens, res.usage.OutputTokens
						}
					}
					var failoverErr *UpstreamFailoverError
					require.ErrorAs(t, err, &failoverErr)
					require.NotContains(t, string(failoverErr.ResponseBody), "transient upstream failure")
					require.Empty(t, rec.Body.String())
					require.Nil(t, GetOpsCyberPolicy(c))
					require.Zero(t, inTok)
					require.Zero(t, outTok)
				})
			}
		}
	})

	t.Run("non_retryable_response_failed_latches_over_trailing_completed_in_same_event", func(t *testing.T) {
		for _, mode := range modes {
			t.Run(mode.name, func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				svc := &OpenAIGatewayService{
					cfg:           &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: mode.intervalSec}},
					toolCorrector: NewCodexToolCorrector(),
				}
				wire := created + contentPolicyFailed + "\n" + completedLine + "\n\n"
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(wire)),
				}
				acct := &Account{ID: 14162, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
				var err error
				if mode.passthrough {
					_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
				} else {
					_, err = svc.handleStreamingResponse(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
				}
				require.ErrorContains(t, err, "blocked by policy")
				require.Contains(t, rec.Body.String(), `"type":"response.failed"`)
				require.NotContains(t, rec.Body.String(), `"type":"response.completed"`)
			})
		}
	})

	t.Run("post_output_continuation_retryable_error_latches_over_completed_in_same_event", func(t *testing.T) {
		const (
			itemAdded = `data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}` + "\n\n"
			partAdded = `data: {"type":"response.content_part.added","sequence_number":2,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":""}}` + "\n\n"
			textDelta = `data: {"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"hello"}` + "\n\n"
		)
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		sc := AttachStreamContinuation(c)
		svc := &OpenAIGatewayService{cfg: &config.Config{}, toolCorrector: NewCodexToolCorrector()}
		wire := created + itemAdded + partAdded + textDelta + retryableBareErrorLine + "\n" + completedLine + "\n\n"
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(wire)),
		}
		_, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 14163, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, time.Now(), "gpt-5.4", "gpt-5.4")
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, GatewayFailureReasonStreamInterrupted, failoverErr.Reason)
		require.True(t, sc.Active())
		require.True(t, sc.Recoverable())
		require.NotContains(t, rec.Body.String(), `"type":"response.completed"`)
	})

	t.Run("post_output_continuation_async_retryable_error_latches_over_completed", func(t *testing.T) {
		const (
			itemAdded = `data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}` + "\n\n"
			partAdded = `data: {"type":"response.content_part.added","sequence_number":2,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","text":""}}` + "\n\n"
			textDelta = `data: {"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"hello"}` + "\n\n"
		)
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		sc := AttachStreamContinuation(c)
		svc := &OpenAIGatewayService{
			cfg:           &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 30}},
			toolCorrector: NewCodexToolCorrector(),
		}
		wire := created + itemAdded + partAdded + textDelta + retryableBareErrorLine + "\n" + completedLine + "\n\n"
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(wire)),
		}
		_, err := svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 14164, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, time.Now(), "gpt-5.4", "gpt-5.4")
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, GatewayFailureReasonStreamInterrupted, failoverErr.Reason)
		require.True(t, sc.Active())
		require.True(t, sc.Recoverable())
		require.NotContains(t, rec.Body.String(), `"type":"response.completed"`)
	})

	t.Run("latched_decision_with_extra_lines_clean_eof_idle_and_over_lines", func(t *testing.T) {
		for _, mode := range []modeCase{
			{name: "passthrough", passthrough: true},
			{name: "ordinary_sync", passthrough: false},
		} {
			t.Run(mode.name+"/clean_eof_commits_latched_failover", func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				svc := &OpenAIGatewayService{cfg: &config.Config{}, toolCorrector: NewCodexToolCorrector()}
				wire := created + retryableBareErrorLine + "\n" + completedLine + "\n"
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(wire)),
				}
				acct := &Account{ID: 14165, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
				var err error
				if mode.passthrough {
					_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
				} else {
					_, err = svc.handleStreamingResponse(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
				}
				var failoverErr *UpstreamFailoverError
				require.ErrorAs(t, err, &failoverErr)
				require.Contains(t, string(failoverErr.ResponseBody), "transient upstream failure")
				require.Empty(t, rec.Body.String())
			})

			t.Run(mode.name+"/over_lines_rolls_back_latched_event", func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				svc := &OpenAIGatewayService{
					cfg:           &config.Config{Gateway: config.GatewayConfig{SSEEventMaxLines: 5}},
					toolCorrector: NewCodexToolCorrector(),
				}
				wire := created + cyberFailedLine + "\ny1\ny2\ny3\ny4\ny5\ny6\n\n"
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(wire)),
				}
				acct := &Account{ID: 14166, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
				var err error
				if mode.passthrough {
					_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
				} else {
					_, err = svc.handleStreamingResponse(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
				}
				require.ErrorIs(t, err, errSSETransportLimit)
				require.Nil(t, GetOpsCyberPolicy(c))
				require.NotContains(t, rec.Body.String(), "cyber_policy")
			})
		}

		t.Run("ordinary_idle_timeout_commits_latched_failover", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				r, w := io.Pipe()
				defer r.Close()
				defer w.Close()
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: r}
				svc := &OpenAIGatewayService{
					cfg:           &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 1}},
					toolCorrector: NewCodexToolCorrector(),
				}
				done := make(chan error, 1)
				go func() {
					_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, &Account{ID: 14167, Platform: PlatformOpenAI, Type: AccountTypeOAuth}, time.Now(), "gpt-5.4", "gpt-5.4")
					done <- err
				}()
				_, err := io.WriteString(w, created+retryableBareErrorLine+"\n"+completedLine+"\n")
				require.NoError(t, err)
				synctest.Wait()
				time.Sleep(2*time.Second + time.Millisecond)
				synctest.Wait()
				var failoverErr *UpstreamFailoverError
				require.ErrorAs(t, <-done, &failoverErr)
				require.Contains(t, string(failoverErr.ResponseBody), "transient upstream failure")
				require.Empty(t, rec.Body.String())
			})
		})
	})

	t.Run("latched_response_failed_ignores_second_different_response_failed_in_same_event", func(t *testing.T) {
		for _, mode := range modes {
			t.Run(mode.name, func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				svc := &OpenAIGatewayService{
					cfg:           &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: mode.intervalSec}},
					toolCorrector: NewCodexToolCorrector(),
				}
				wire := created + contentPolicyFailed + "\n" + cyberFailedLine + "\n\n"
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(wire)),
				}
				acct := &Account{ID: 14168, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
				var err error
				if mode.passthrough {
					_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
				} else {
					_, err = svc.handleStreamingResponse(context.Background(), resp, c, acct, time.Now(), "gpt-5.4", "gpt-5.4")
				}
				require.ErrorContains(t, err, "blocked by policy")
				require.Nil(t, GetOpsCyberPolicy(c), "second response.failed in same event must not mark cyber_policy")
				require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"response.failed"`))
				require.Contains(t, rec.Body.String(), "blocked by policy")
				require.NotContains(t, rec.Body.String(), "should not clobber failover")
			})
		}
	})
}

func TestOpenAIResponsesV14T14_PassthroughLongPreambleCheckpointZeroQuadraticAlloc(t *testing.T) {
	const (
		created = "event: response.created\n" +
			`data: {"type":"response.created","response":{"id":"resp_long_preamble","status":"in_progress","created_at":1}}` + "\n\n"
		delta = "event: response.output_text.delta\n" +
			`data: {"type":"response.output_text.delta","delta":"ready"}` + "\n\n"
		completed = "event: response.completed\n" +
			`data: {"type":"response.completed","response":{"id":"resp_long_preamble","status":"completed","created_at":1,"output":[],"usage":{"input_tokens":4,"output_tokens":2}}}`
		cyberFailed = "event: response.failed\n" +
			`data: {"type":"response.failed","response":{"id":"resp_long_preamble","status":"failed","created_at":1,"error":{"code":"cyber_policy","message":"blocked"}}}`
	)

	buildPreamble := func(keepalives int) string {
		var sb strings.Builder
		sb.Grow(len(created) + keepalives*len(": keepalive\n\n"))
		sb.WriteString(created)
		for range keepalives {
			sb.WriteString(": keepalive\n\n")
		}
		return sb.String()
	}

	runPassthrough := func(t *testing.T, body io.ReadCloser) (*httptest.ResponseRecorder, *gin.Context, error) {
		t.Helper()
		gin.SetMode(gin.TestMode)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       body,
		}
		_, err := svc.handleStreamingResponsePassthrough(
			context.Background(),
			resp,
			c,
			&Account{ID: 14170, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
			time.Now(),
			"gpt-5.4",
			"gpt-5.4",
		)
		return rec, c, err
	}

	t.Run("long_preamble_followed_by_delta_and_completed_flushes_all", func(t *testing.T) {
		wire := buildPreamble(500) + delta + completed + "\n\n"
		rec, c, err := runPassthrough(t, io.NopCloser(strings.NewReader(wire)))
		require.NoError(t, err)
		require.True(t, ResponsesTerminalEventWritten(c))
		require.Equal(t, 500, strings.Count(rec.Body.String(), ": keepalive\n\n"))
		require.Contains(t, rec.Body.String(), `"delta":"ready"`)
		require.Contains(t, rec.Body.String(), `"type":"response.completed"`)
	})

	t.Run("long_preamble_followed_by_unclosed_terminal_or_failed_rolls_back_for_failover", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			tail string
		}{
			{name: "unclosed_completed", tail: completed},
			{name: "unclosed_cyber_failed", tail: cyberFailed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				wire := buildPreamble(500) + tc.tail
				rec, c, err := runPassthrough(t, &passthroughFlushTestErrorBody{
					payload: []byte(wire),
					err:     io.ErrUnexpectedEOF,
				})
				var failoverErr *UpstreamFailoverError
				require.ErrorAs(t, err, &failoverErr)
				require.Empty(t, rec.Body.String())
				require.Nil(t, GetOpsCyberPolicy(c))
				require.False(t, ResponsesTerminalEventWritten(c))
			})
		}
	})

	t.Run("allocation_bytes_scale_linearly_not_quadratically", func(t *testing.T) {
		wire500 := buildPreamble(500) + completed
		wire2000 := buildPreamble(2000) + completed

		measureBytes := func(wire string) uint64 {
			// Warm up once before measuring.
			_, _, err := runPassthrough(t, &passthroughFlushTestErrorBody{payload: []byte(wire), err: io.ErrUnexpectedEOF})
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)

			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, _, err = runPassthrough(t, &passthroughFlushTestErrorBody{payload: []byte(wire), err: io.ErrUnexpectedEOF})
			runtime.ReadMemStats(&after)
			require.ErrorAs(t, err, &failoverErr)
			return after.TotalAlloc - before.TotalAlloc
		}

		bytes500 := measureBytes(wire500)
		bytes2000 := measureBytes(wire2000)
		require.Positive(t, bytes500)
		// 4x preamble events must grow linearly (~4x), not quadratically (~16x).
		require.Less(t, bytes2000, bytes500*7, "bytes500=%d bytes2000=%d (ratio=%.2fx)", bytes500, bytes2000, float64(bytes2000)/float64(bytes500))
	})
}
