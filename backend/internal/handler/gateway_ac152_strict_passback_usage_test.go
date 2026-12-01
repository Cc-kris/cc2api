package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ac152StrictSettingRepo is an in-memory service.SettingRepository. Missing keys report ErrSettingNotFound.
type ac152StrictSettingRepo struct {
	data map[string]string
}

func (r *ac152StrictSettingRepo) Get(context.Context, string) (*service.Setting, error) {
	return nil, service.ErrSettingNotFound
}

func (r *ac152StrictSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	v, ok := r.data[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return v, nil
}

func (r *ac152StrictSettingRepo) Set(_ context.Context, key, value string) error {
	r.data[key] = value
	return nil
}

func (r *ac152StrictSettingRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := r.data[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (r *ac152StrictSettingRepo) SetMultiple(_ context.Context, settings map[string]string) error {
	for k, v := range settings {
		r.data[k] = v
	}
	return nil
}

func (r *ac152StrictSettingRepo) GetAll(context.Context) (map[string]string, error) {
	out := make(map[string]string, len(r.data))
	for k, v := range r.data {
		out[k] = v
	}
	return out, nil
}

func (r *ac152StrictSettingRepo) Delete(_ context.Context, key string) error {
	delete(r.data, key)
	return nil
}

func TestGatewayMessages_AC152StrictRetryDoesNotLeakIntoPassbackUsage(t *testing.T) {
	const (
		primaryID, backupID = 7621, 7622
		requestedModel      = "claude-opus-4-6"
		strictModel         = "claude-sonnet-4-5-20250929"
		backupModel         = "deepseek-v4-pro"
		strictError         = "Invalid signature in thinking block"
		repeatedError       = "Still invalid thinking signature"
		reasoning           = "fixture reasoning / 保留"
		signedThinking      = `{"type":"thinking","thinking":"fixture reasoning \/ 保留","signature":"fixture-provider-signature"}`
		redacted            = `{"type":"redacted_thinking","data":"fixture-redacted-history"}`
		text                = `{"type":"text","text":"prior answer"}`
		body                = `{"model":"` + requestedModel + `","max_tokens":2048,"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[` + signedThinking + `,` + redacted + `,` + text + `]},{"role":"user","content":"continue"}]}`
		success             = `{"id":"msg_ac152_passback","type":"message","role":"assistant","model":"` + backupModel + `","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":17,"output_tokens":5}}`
	)
	apiError := func(msg string) string {
		return `{"type":"error","error":{"type":"invalid_request_error","message":"` + msg + `"}}`
	}

	primary := newStreamBillingAccount(primaryID, 0, 0)
	primary.Credentials["base_url"] = "https://strict-primary.fixture.invalid"
	primary.Credentials["model_mapping"] = map[string]any{requestedModel: strictModel}
	primary.Extra["anthropic_passthrough"] = false
	backup := newStreamBillingAccount(backupID, 0, 1)
	backup.Credentials["base_url"] = "https://passback-backup.fixture.invalid"
	backup.Credentials["model_mapping"] = map[string]any{requestedModel: backupModel}
	backup.Extra["anthropic_passthrough"] = false

	h := newStreamBillingHarness(t, false, []*service.Account{primary, backup}, map[int64][]streamBillingUpstreamStep{
		primaryID: {
			{status: http.StatusBadRequest, body: apiError(strictError)},
			{status: http.StatusBadRequest, body: apiError(repeatedError)},
		},
		backupID: {{body: success}},
	})
	t.Cleanup(h.cleanup)

	// The harness leaves SettingService nil, so the strict rectifier would be unreachable. Rebuild the
	// same GatewayService with a real SettingService backed by the in-memory repo.
	cfg := h.handler.cfg
	settings := &ac152StrictSettingRepo{data: map[string]string{
		service.SettingKeyRectifierSettings: `{"enabled":true,"apikey_signature_enabled":true}`,
	}}
	h.handler.gatewayService = service.NewGatewayService(
		nil, &streamBillingGroupRepo{group: h.group}, h.usage, h.billing,
		nil, nil, nil, nil, cfg,
		service.NewSchedulerSnapshotService(&streamBillingSchedulerCache{accounts: h.accounts}, nil, nil, nil, nil),
		nil, service.NewBillingService(cfg, nil), &service.RateLimitService{}, h.handler.billingCacheService,
		nil, h.upstream, &service.DeferredService{}, nil, nil, nil, nil,
		service.NewSettingService(settings, cfg), nil, nil, nil, nil, nil,
	)
	pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 2})
	t.Cleanup(pool.Stop)
	h.handler.usageRecordWorkerPool = pool

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, h.group))
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	h.handler.Messages(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "msg_ac152_passback", gjson.GetBytes(rec.Body.Bytes(), "id").String())
	require.NotContains(t, rec.Body.String(), "Invalid signature")

	// Three upstream calls: primary original, primary strict retry (then repeated 400), passback backup.
	require.Len(t, h.upstream.requests, 3)
	original, retry, passback := h.upstream.requests[0], h.upstream.requests[1], h.upstream.requests[2]

	require.EqualValues(t, primaryID, original.accountID)
	require.JSONEq(t, strings.Replace(strings.Replace(body, requestedModel, strictModel, 1), ","+redacted, "", 1), string(original.body))

	require.EqualValues(t, primaryID, retry.accountID)
	require.Equal(t, strictModel, gjson.GetBytes(retry.body, "model").String())
	require.False(t, gjson.GetBytes(retry.body, "thinking").Exists())
	require.JSONEq(t, `[{"type":"text","text":"`+reasoning+`"},`+text+`]`, gjson.GetBytes(retry.body, "messages.1.content").Raw)

	// The backup must see the untouched client history: signature and redacted block intact.
	require.EqualValues(t, backupID, passback.accountID)
	require.Equal(t, "/v1/messages", passback.path)
	require.Equal(t, strings.Replace(body, requestedModel, backupModel, 1), string(passback.body))

	pool.Stop()
	require.EqualValues(t, 1, pool.Stats().SuccessfulTasks)
	usage := h.usage.snapshot()
	require.Len(t, usage, 1)
	require.EqualValues(t, backupID, usage[0].AccountID)
	require.Equal(t, 17, usage[0].InputTokens)
	require.Equal(t, 5, usage[0].OutputTokens)
	applied, calls := h.billing.snapshot()
	require.Equal(t, 1, calls)
	require.Len(t, applied, 1)
	require.EqualValues(t, backupID, applied[0].AccountID)
}
