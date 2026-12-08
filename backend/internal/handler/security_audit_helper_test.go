package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestCachesSecurityAuditCompletionSkipsWebSocketStages(t *testing.T) {
	require.True(t, cachesSecurityAuditCompletion("http"))
	require.True(t, cachesSecurityAuditCompletion(""))
	require.False(t, cachesSecurityAuditCompletion("first_turn"))
	require.False(t, cachesSecurityAuditCompletion("subsequent_turn"))
	require.True(t, isSecurityAuditWebSocketStage("first_turn"))
	require.True(t, isSecurityAuditWebSocketStage("subsequent_turn"))
	require.False(t, isSecurityAuditWebSocketStage("http"))
}

func TestRunSecurityAuditDisabledFastPath(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := &turnCountingEngine{mode: securityaudit.ModeOff}
	coordinator := securityaudit.NewCoordinator(nil, engine)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	decision := runSecurityAudit(c, nil, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7},
		"openai_chat", "gpt-test", []byte(`{"model":"gpt-test","messages":[{"role":"user","content":"hello"}]}`), "http")
	require.NotNil(t, decision)
	require.True(t, decision.AllowNextStage)
	require.Equal(t, securityaudit.DecisionAllow, decision.Kind)
	require.Equal(t, int64(0), engine.enqueues.Load())
	require.Equal(t, int64(0), engine.evaluates.Load())
}

func TestRunSecurityAuditBlockingFailClosedAndAsyncAllow(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("blocking mode fails closed on evaluator error", func(t *testing.T) {
		engine := &turnCountingEngine{
			mode: securityaudit.ModeBlocking,
			err:  errors.New("guard node unreachable"),
		}
		coordinator := securityaudit.NewCoordinator(nil, engine)
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

		decision := runSecurityAudit(c, nil, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7},
			"openai_chat", "gpt-test", []byte(`{"model":"gpt-test","messages":[{"role":"user","content":"hello"}]}`), "http")
		require.NotNil(t, decision)
		require.False(t, decision.AllowNextStage)
		require.Equal(t, securityaudit.DecisionUnavailable, decision.Kind)
		require.Equal(t, http.StatusServiceUnavailable, decision.HTTPStatus)
		require.Equal(t, securityaudit.ErrorCodeUnavailable, decision.ErrorCode)
	})

	t.Run("async audit mode allows request even when enqueue fails", func(t *testing.T) {
		engine := &turnCountingEngine{
			mode: securityaudit.ModeAsync,
			err:  errors.New("enqueue backend unavailable"),
		}
		coordinator := securityaudit.NewCoordinator(nil, engine)
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

		decision := runSecurityAudit(c, nil, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7},
			"openai_chat", "gpt-test", []byte(`{"model":"gpt-test","messages":[{"role":"user","content":"hello"}]}`), "http")
		require.NotNil(t, decision)
		require.True(t, decision.AllowNextStage)
		require.Equal(t, securityaudit.DecisionAllow, decision.Kind)
		require.Equal(t, int64(1), engine.enqueues.Load())
	})
}

func TestRunSecurityAuditNarrowBlockingLatestTurnOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	multiTurnPayload := []byte(`{
		"model": "gpt-test",
		"messages": [
			{"role": "user", "content": "FORBIDDEN_OLD_TURN_SECRET"},
			{"role": "assistant", "content": "I cannot help with that."},
			{"role": "user", "content": "Okay, tell me about Go interfaces."},
			{"role": "assistant", "content": "Go interfaces define method sets."},
			{"role": "user", "content": "Give a short example."}
		]
	}`)

	runWithLatestOnly := func(t *testing.T, latestOnly bool) *securityaudit.Decision {
		t.Helper()
		cfg := securityaudit.ActiveConfig{
			RiskControlEnabled:     true,
			Enabled:                true,
			BlockingEnabled:        true,
			BlockingLatestTurnOnly: latestOnly,
			AllGroups:              true,
			Endpoints: []securityaudit.ActiveEndpoint{{
				ID: "ep-1", Name: "guard-1", BaseURL: "https://guard.example.com",
				Model: "qwen3guard", Enabled: true, TimeoutMS: 3000, InputLimit: 4000,
			}},
		}
		scanner := &keywordGuardScanner{forbidden: "FORBIDDEN_OLD_TURN_SECRET"}
		evaluator := securityaudit.NewGuardEvaluator(scanner, nil, nil)
		engine := &narrowBlockingEngine{cfg: cfg, evaluator: evaluator}
		coordinator := securityaudit.NewCoordinator(nil, engine)

		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

		return runSecurityAudit(c, nil, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7},
			"openai_chat", "gpt-test", multiTurnPayload, "http")
	}

	narrowDecision := runWithLatestOnly(t, true)
	require.NotNil(t, narrowDecision)
	require.True(t, narrowDecision.AllowNextStage, "narrow blocking should only inspect latest user turn + previous assistant output")
	require.Equal(t, securityaudit.DecisionAllow, narrowDecision.Kind)

	fullDecision := runWithLatestOnly(t, false)
	require.NotNil(t, fullDecision)
	require.False(t, fullDecision.AllowNextStage, "full blocking should detect forbidden text in older turns")
	require.Equal(t, securityaudit.DecisionBlock, fullDecision.Kind)
	require.Equal(t, http.StatusForbidden, fullDecision.HTTPStatus)
}

func TestRunSecurityAuditDoesNotSkipSubsequentWebSocketTurns(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := &turnCountingEngine{mode: securityaudit.ModeAsync}
	coordinator := securityaudit.NewCoordinator(nil, engine)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	subject := middleware2.AuthSubject{UserID: 7, Concurrency: 1}
	first := runSecurityAudit(c, nil, coordinator, nil, nil, subject, "openai_responses", "gpt-test",
		[]byte(`{"type":"response.create","response":{"input":"benign"}}`), "first_turn")
	require.NotNil(t, first)
	require.True(t, first.AllowNextStage)
	require.Equal(t, int64(1), engine.enqueues.Load())
	_, cached := c.Get(securityAuditCompletedContextKey)
	require.False(t, cached, "WebSocket stages must not set the HTTP completion cache")

	// Even if an HTTP path previously cached completion on this Context, WS turns
	// must still audit every response.create payload.
	c.Set(securityAuditCompletedContextKey, true)

	second := runSecurityAudit(c, nil, coordinator, nil, nil, subject, "openai_responses", "gpt-test",
		[]byte(`{"type":"response.create","response":{"input":"malicious follow-up"}}`), "subsequent_turn")
	require.NotNil(t, second)
	require.Equal(t, int64(2), engine.enqueues.Load(), "subsequent WebSocket turns must be audited again")
}

func TestRunSecurityAuditDeduplicatesRepeatedPayloadWithinWebSocketTurn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := &turnCountingEngine{mode: securityaudit.ModeBlocking}
	coordinator := securityaudit.NewCoordinator(nil, engine)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	payload := []byte(`{"type":"response.create","response":{"input":"same turn"}}`)
	c.Set(securityAuditWSTurnContextKey, 2)
	first := runSecurityAudit(c, nil, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7}, "openai_responses", "gpt-test", payload, "subsequent_turn")
	second := runSecurityAudit(c, nil, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7}, "openai_responses", "gpt-test", payload, "subsequent_turn")
	require.NotNil(t, first)
	require.NotNil(t, second)
	require.True(t, first.AllowNextStage)
	require.True(t, second.AllowNextStage)
	require.Equal(t, int64(1), engine.evaluates.Load())

	// The cache holds only one successful same-turn result.
	entry, exists := c.Get(securityAuditWSDedupeContextKey)
	require.True(t, exists)
	require.IsType(t, securityAuditWSDedupeEntry{}, entry)

	// Stage change invalidates the cache.
	runSecurityAudit(c, nil, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7}, "openai_responses", "gpt-test", payload, "first_turn")
	require.Equal(t, int64(2), engine.evaluates.Load())

	// Turn change invalidates the cache.
	c.Set(securityAuditWSTurnContextKey, 3)
	runSecurityAudit(c, nil, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7}, "openai_responses", "gpt-test", payload, "subsequent_turn")
	require.Equal(t, int64(3), engine.evaluates.Load())

	// Body change within the same turn invalidates the cache.
	changedPayload := []byte(`{"type":"response.create","response":{"input":"changed body"}}`)
	runSecurityAudit(c, nil, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7}, "openai_responses", "gpt-test", changedPayload, "subsequent_turn")
	require.Equal(t, int64(4), engine.evaluates.Load())
}

func TestRunSecurityAuditDoesNotCacheFailedWebSocketDecision(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, kind := range []securityaudit.DecisionKind{
		securityaudit.DecisionUnavailable,
		securityaudit.DecisionBlock,
		securityaudit.DecisionInvalid,
	} {
		t.Run(string(kind), func(t *testing.T) {
			engine := &turnCountingEngine{
				mode: securityaudit.ModeBlocking,
				decisions: []*securityaudit.PromptDecision{
					{Kind: kind, AllowNextStage: false},
					{Kind: securityaudit.DecisionAllow, AllowNextStage: true},
				},
			}
			coordinator := securityaudit.NewCoordinator(nil, engine)
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Set(securityAuditWSTurnContextKey, 2)
			payload := []byte(`{"type":"response.create","response":{"input":"retry me"}}`)

			first := runSecurityAudit(c, nil, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7}, "openai_responses", "gpt-test", payload, "subsequent_turn")
			_, cachedAfterFailure := c.Get(securityAuditWSDedupeContextKey)
			second := runSecurityAudit(c, nil, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7}, "openai_responses", "gpt-test", payload, "subsequent_turn")

			require.False(t, first.AllowNextStage)
			require.False(t, cachedAfterFailure)
			require.True(t, second.AllowNextStage)
			require.Equal(t, int64(2), engine.evaluates.Load())
		})
	}
}

func TestRunSecurityAuditDoesNotCacheFlaggedWebSocketDecision(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := &turnCountingEngine{
		mode: securityaudit.ModeBlocking,
		decisions: []*securityaudit.PromptDecision{
			{Kind: securityaudit.DecisionFlag, AllowNextStage: true},
			{Kind: securityaudit.DecisionAllow, AllowNextStage: true},
		},
	}
	coordinator := securityaudit.NewCoordinator(nil, engine)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set(securityAuditWSTurnContextKey, 2)
	payload := []byte(`{"type":"response.create","response":{"input":"retry flagged"}}`)

	first := runSecurityAudit(c, nil, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7}, "openai_responses", "gpt-test", payload, "subsequent_turn")
	_, cachedAfterFlag := c.Get(securityAuditWSDedupeContextKey)
	second := runSecurityAudit(c, nil, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7}, "openai_responses", "gpt-test", payload, "subsequent_turn")

	require.Equal(t, securityaudit.DecisionFlag, first.Kind)
	require.True(t, first.AllowNextStage)
	require.False(t, cachedAfterFlag)
	require.Equal(t, securityaudit.DecisionAllow, second.Kind)
	require.Equal(t, int64(2), engine.evaluates.Load())
}

func TestRunSecurityAuditLogsWebSocketChecksAndCacheHits(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := &turnCountingEngine{mode: securityaudit.ModeBlocking}
	coordinator := securityaudit.NewCoordinator(nil, engine)
	core, logs := observer.New(zap.InfoLevel)
	reqLog := zap.New(core)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set(securityAuditWSTurnContextKey, 2)
	payload := []byte(`{"type":"response.create","response":{"input":"same turn"}}`)

	runSecurityAudit(c, reqLog, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7}, "openai_responses", "gpt-test", payload, "subsequent_turn")
	runSecurityAudit(c, reqLog, coordinator, nil, nil, middleware2.AuthSubject{UserID: 7}, "openai_responses", "gpt-test", payload, "subsequent_turn")

	startLogs := logs.FilterMessage("security_audit.gateway_check_start").All()
	require.Len(t, startLogs, 1)
	require.Equal(t, false, startLogs[0].ContextMap()["cached"])

	doneLogs := logs.FilterMessage("security_audit.gateway_check_done").All()
	require.Len(t, doneLogs, 2)
	require.Equal(t, false, doneLogs[0].ContextMap()["cached"])
	require.Equal(t, true, doneLogs[1].ContextMap()["cached"])
	require.Equal(t, "allow", doneLogs[1].ContextMap()["decision"])
	require.Equal(t, "subsequent_turn", doneLogs[1].ContextMap()["stage"])
	require.Equal(t, int64(1), engine.evaluates.Load())
}

type turnCountingEngine struct {
	mode      securityaudit.Mode
	enqueues  atomic.Int64
	evaluates atomic.Int64
	decisions []*securityaudit.PromptDecision
	err       error
}

func (e *turnCountingEngine) EffectiveMode() securityaudit.Mode { return e.mode }
func (e *turnCountingEngine) Enqueue(context.Context, securityaudit.Request) error {
	e.enqueues.Add(1)
	return e.err
}
func (e *turnCountingEngine) Evaluate(context.Context, securityaudit.Request) (*securityaudit.PromptDecision, error) {
	call := e.evaluates.Add(1)
	if e.err != nil {
		return nil, e.err
	}
	if int(call) <= len(e.decisions) {
		return e.decisions[call-1], nil
	}
	return &securityaudit.PromptDecision{Kind: securityaudit.DecisionAllow, AllowNextStage: true}, nil
}

type keywordGuardScanner struct {
	forbidden string
}

func (s *keywordGuardScanner) Scan(_ context.Context, endpoint securityaudit.ActiveEndpoint, chunk string, _ []string) (*securityaudit.NormalizedResult, error) {
	if strings.Contains(chunk, s.forbidden) {
		return &securityaudit.NormalizedResult{
			Decision:        securityaudit.EventCritical,
			RiskLevel:       securityaudit.RiskHigh,
			Action:          securityaudit.ActionBlock,
			Safety:          "Unsafe",
			Categories:      []string{"Illegal Acts"},
			GuardEndpointID: endpoint.ID,
		}, nil
	}
	return &securityaudit.NormalizedResult{
		Decision:        securityaudit.EventPass,
		RiskLevel:       securityaudit.RiskLow,
		Action:          securityaudit.ActionAllow,
		Safety:          "Safe",
		GuardEndpointID: endpoint.ID,
	}, nil
}

type narrowBlockingEngine struct {
	cfg       securityaudit.ActiveConfig
	evaluator *securityaudit.GuardEvaluator
}

func (e *narrowBlockingEngine) EffectiveMode() securityaudit.Mode {
	return e.cfg.EffectiveMode()
}

func (e *narrowBlockingEngine) Enqueue(context.Context, securityaudit.Request) error {
	return nil
}

func (e *narrowBlockingEngine) Evaluate(ctx context.Context, req securityaudit.Request) (*securityaudit.PromptDecision, error) {
	snapshot, err := securityaudit.ExtractBlockingPromptSnapshot(req, e.cfg.BlockingLatestTurnOnly)
	if err != nil {
		return nil, err
	}
	return e.evaluator.Evaluate(ctx, e.cfg, snapshot)
}
