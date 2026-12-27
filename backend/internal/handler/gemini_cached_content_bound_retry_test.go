//go:build unit

package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const (
	boundRetryUpstream429 = `{"error":{"code":429,"message":"Resource exhausted. Please try again later.","status":"RESOURCE_EXHAUSTED"}}`
	boundRetryUpstream502 = `{"error":{"code":502,"message":"Upstream service temporarily unavailable","status":"UNAVAILABLE"}}`
)

// boundRetryUpstream 前 failures 次请求返回 failStatus（默认 429），之后返回成功的生成响应。
type boundRetryUpstream struct {
	service.HTTPUpstream
	mu         sync.Mutex
	failures   int
	failStatus int
	failBody   string
	bodies     []string
}

func (u *boundRetryUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	raw, _ := io.ReadAll(req.Body)
	u.mu.Lock()
	u.bodies = append(u.bodies, string(raw))
	n := len(u.bodies)
	u.mu.Unlock()
	header := http.Header{"Content-Type": []string{"application/json"}}
	if n <= u.failures {
		if u.failBody != "" {
			status := u.failStatus
			if status == 0 {
				status = http.StatusTooManyRequests
			}
			return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(u.failBody))}, nil
		}
		if u.failStatus == http.StatusBadGateway {
			return &http.Response{StatusCode: http.StatusBadGateway, Header: header, Body: io.NopCloser(strings.NewReader(boundRetryUpstream502))}, nil
		}
		return &http.Response{StatusCode: http.StatusTooManyRequests, Header: header, Body: io.NopCloser(strings.NewReader(boundRetryUpstream429))}, nil
	}
	body := `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],` +
		`"usageMetadata":{"promptTokenCount":10,"cachedContentTokenCount":8,"candidatesTokenCount":1,"totalTokenCount":11}}`
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (u *boundRetryUpstream) requestBodies() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.bodies...)
}

// newBoundRetryEnv 构造绑定在池模式上游网关账号 900 上的显式缓存，账号对 retryCodes 同账号重试 2 次。
func newBoundRetryEnv(t *testing.T, upstream *boundRetryUpstream, retryCodes ...int) *cachedBillingEnv {
	t.Helper()
	env := newCachedBillingEnv(t, 500, 900)
	creds := env.accounts[900].Credentials
	creds["base_url"] = "https://gw.example.com"
	creds[service.GeminiExplicitCacheUpstreamCredentialKey] = true
	creds["pool_mode"] = true
	creds["pool_mode_retry_count"] = float64(2)
	codes := make([]any, 0, len(retryCodes))
	for _, code := range retryCodes {
		codes = append(codes, float64(code))
	}
	creds["pool_mode_retry_status_codes"] = codes
	env.seed(time.Now().Add(time.Hour))

	env.h.geminiCompatService = service.NewGeminiMessagesCompatService(&cachedBillingAccountRepo{accounts: env.accounts},
		nil, nil, nil, nil, nil, upstream, nil, &config.Config{})
	return env
}

func (e *cachedBillingEnv) generateWithCache() *httptest.ResponseRecorder {
	return e.serve(http.MethodPost, "/v1beta/models/gemini-2.5-pro:generateContent",
		`{"cachedContent":"cachedContents/abc","contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		gin.Params{{Key: "modelAction", Value: "/gemini-2.5-pro:generateContent"}}, e.h.GeminiV1BetaModels)
}

func TestGeminiV1BetaModels_BoundCachePoolModeRetriesUpstream429(t *testing.T) {
	upstream := &boundRetryUpstream{failures: 1}
	env := newBoundRetryEnv(t, upstream, 429)

	rec := env.generateWithCache()

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	bodies := upstream.requestBodies()
	require.Len(t, bodies, 2, "429 后在持有缓存的账号上重试一次")
	for _, body := range bodies {
		require.Contains(t, body, `"cachedContents/up1"`, "每次重试都引用上游缓存名")
	}
}

func TestGeminiV1BetaModels_BoundCacheRetryExhaustedPassesThroughUpstream429(t *testing.T) {
	upstream := &boundRetryUpstream{failures: 10}
	env := newBoundRetryEnv(t, upstream, 429)

	rec := env.generateWithCache()

	require.Len(t, upstream.requestBodies(), 3, "首发 + pool_mode_retry_count 次同账号重试")
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.JSONEq(t, boundRetryUpstream429, rec.Body.String(), "重试用尽后原样回写上游网关的响应")
}

// 502 在池模式重试状态码内时同样同账号重试；用尽后原样回写，不按空响应临时封禁本账号。
func TestGeminiV1BetaModels_BoundCacheRetryExhaustedOn502KeepsAccountSchedulable(t *testing.T) {
	upstream := &boundRetryUpstream{failures: 10, failStatus: http.StatusBadGateway}
	env := newBoundRetryEnv(t, upstream, 429, 502)

	rec := env.generateWithCache()

	require.Len(t, upstream.requestBodies(), 3)
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.JSONEq(t, boundRetryUpstream502, rec.Body.String())
}

// V11-AC17：缓存所在账号被删除或不在可调度列表时，返回明确 503 且绝不触发 V04 故障转移换到其他账号。
func TestGeminiV1BetaModels_BoundCacheDeletedAccountDoesNotFailover(t *testing.T) {
	upstream := &boundRetryUpstream{}
	env := newCachedBillingEnv(t, 500, 901) // 分组内只有账号 901，而缓存绑定在已删除的账号 900
	env.seed(time.Now().Add(time.Hour))     // AccountID = 900
	env.h.maxAccountSwitchesGemini = 3
	env.h.geminiCompatService = service.NewGeminiMessagesCompatService(&cachedBillingAccountRepo{accounts: env.accounts},
		nil, nil, nil, nil, nil, upstream, nil, &config.Config{})

	rec := env.generateWithCache()

	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), geminiCachedContentUnavailableMessage)
	require.Empty(t, upstream.requestBodies(), "绑定账号不存在时绝不换号发往其他账号")
}

// P1-06: 绑定显式缓存的 countTokens 重试耗尽时必须返回对应错误语义，绝不静默降级为本地估算 200。
func TestGeminiV1BetaModels_BoundCacheCountTokensExhaustedDoesNotFallbackToLocalEstimate(t *testing.T) {
	upstream := &boundRetryUpstream{failures: 10, failStatus: http.StatusBadGateway}
	env := newBoundRetryEnv(t, upstream, 429, 502)

	rec := env.serve(http.MethodPost, "/v1beta/models/gemini-2.5-pro:countTokens",
		`{"generateContentRequest":{"cachedContent":"cachedContents/abc","contents":[{"role":"user","parts":[{"text":"hi"}]}]}}`,
		gin.Params{{Key: "modelAction", Value: "/gemini-2.5-pro:countTokens"}}, env.h.GeminiV1BetaModels)

	require.Equal(t, http.StatusBadGateway, rec.Code, "绑定缓存的 countTokens 失败不得返回本地估算 200")
	require.NotContains(t, rec.Body.String(), `"totalTokens"`)
}

// P1-04: 自定义上游网关透传 429/5xx 时，响应体中若包含上游缓存资源名必须替换为网关 public_name。
func TestGeminiV1BetaModels_BoundCachePassthroughRedactsUpstreamName(t *testing.T) {
	upstream := &boundRetryUpstream{
		failures:   10,
		failStatus: http.StatusTooManyRequests,
		failBody:   `{"error":{"code":429,"message":"rate limited on cachedContents/up1","status":"RESOURCE_EXHAUSTED"}}`,
	}
	env := newBoundRetryEnv(t, upstream, 429)

	rec := env.generateWithCache()

	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Contains(t, rec.Body.String(), "cachedContents/abc")
	require.NotContains(t, rec.Body.String(), "cachedContents/up1", "绝不对外泄露上游资源名")
}

// P1-06: 绑定缓存的官方账号即使开启 pool_mode 且重试状态列表不含 401/403，
// 收到 401/403 凭据错误也绝不走 writeGeminiNativeUpstreamError 透传原始 401/403，必须统一映射为 502 脱敏错误；
// 同时 403 CachedContent not found 仍精确直通 403。
func TestGeminiV1BetaModels_BoundCacheOfficialPoolMode401And403MapTo502(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body       string
		wantStatus int
		forbidSub  string
	}{
		{
			name:       "official pool mode 401 maps to 502",
			status:     http.StatusUnauthorized,
			body:       `{"error":{"code":401,"message":"API key invalid secret-token","status":"UNAUTHENTICATED"}}`,
			wantStatus: http.StatusBadGateway,
			forbidSub:  "secret-token",
		},
		{
			name:       "official pool mode 403 account error maps to 502",
			status:     http.StatusForbidden,
			body:       `{"error":{"code":403,"message":"Your project 12345 has been suspended","status":"PERMISSION_DENIED"}}`,
			wantStatus: http.StatusBadGateway,
			forbidSub:  "12345",
		},
		{
			name:       "official pool mode 403 CachedContent not found still returns 403",
			status:     http.StatusForbidden,
			body:       `{"error":{"code":403,"message":"CachedContent not found (or permission denied)","status":"PERMISSION_DENIED"}}`,
			wantStatus: http.StatusForbidden,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &boundRetryUpstream{failures: 10, failStatus: tc.status, failBody: tc.body}
			env := newCachedBillingEnv(t, 500, 900)
			// 官方 AI Studio 账号（不设置 explicit_cache_upstream），开启 pool_mode 且重试列表仅含 429/503（不含 401/403）
			env.accounts[900].Credentials["pool_mode"] = true
			env.accounts[900].Credentials["pool_mode_retry_count"] = float64(2)
			env.accounts[900].Credentials["pool_mode_retry_status_codes"] = []any{float64(429), float64(503)}
			env.seed(time.Now().Add(time.Hour))
			env.h.geminiCompatService = service.NewGeminiMessagesCompatService(
				&cachedBillingAccountRepo{accounts: env.accounts},
				nil, nil, nil, nil,
				service.NewRateLimitService(&cachedBillingAccountRepo{accounts: env.accounts}, nil, &config.Config{}, nil, nil),
				upstream, nil, &config.Config{},
			)

			rec := env.generateWithCache()
			require.Equal(t, tc.wantStatus, rec.Code, rec.Body.String())
			if tc.forbidSub != "" {
				require.NotContains(t, rec.Body.String(), tc.forbidSub)
			}
		})
	}
}
