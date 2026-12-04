package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type responsesProbeVerdictRepo struct {
	AccountRepository
	account *Account
	writes  int
}

func (r *responsesProbeVerdictRepo) GetByID(_ context.Context, _ int64) (*Account, error) {
	return r.account, nil
}

func (r *responsesProbeVerdictRepo) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	r.writes++
	for k, v := range updates {
		r.account.Extra[k] = v
	}
	return nil
}

type responsesProbeVerdictTransport struct {
	HTTPUpstream
	respond func(*http.Request) (*http.Response, error)
}

func (u responsesProbeVerdictTransport) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.respond(req)
}

func TestResponsesProbePersistsOnlyConclusiveVerdicts(t *testing.T) {
	const key = openai_compat.ExtraKeyResponsesSupported
	for _, tt := range []struct {
		name    string
		status  int
		body    string
		initial any
		want    any
		writes  int
	}{
		{"function call", 200, `{"output":[{"type":"function_call","name":"probe_ping"}]}`, false, true, 1},
		{"empty success", 200, "", true, false, 1},
		{"reasoning only", 200, `{"output":[{"type":"reasoning"}]}`, nil, false, 1},
		{"transport error", 0, "", true, true, 0},
		{"model missing preserves true", 404, `{"error":{"code":"model_not_found"}}`, true, true, 0},
		{"model invalid preserves false", 400, `{"response":{"error":{"type":"invalid_model"}}}`, false, false, 0},
		{"model availability message keeps unknown", 404, `{"error":{"message":"The model fake-model does not exist"}}`, nil, nil, 0},
		{"missing route", 404, `{"error":{"message":"Not found"}}`, true, false, 1},
		{"method not allowed", 405, "", true, false, 1},
		{"unrelated validation failure", 400, `{"error":{"message":"model output is not supported"}}`, false, true, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &responsesProbeVerdictRepo{account: &Account{
				ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Credentials: map[string]any{
					"api_key": "synthetic", "base_url": "https://upstream.example.invalid/v1",
					"model_mapping": map[string]any{"aux": "codex-auto-review", "image": "gpt-image-1", "text": "gpt-test-text"},
				},
				Extra: map[string]any{},
			}}
			if tt.initial != nil {
				repo.account.Extra[key] = tt.initial
			}
			calls := 0
			svc := &AccountTestService{accountRepo: repo, cfg: &config.Config{}, httpUpstream: responsesProbeVerdictTransport{
				respond: func(req *http.Request) (*http.Response, error) {
					calls++
					require.Equal(t, http.MethodPost, req.Method)
					require.Equal(t, "https://upstream.example.invalid/v1/responses", req.URL.String())
					_, hasDeadline := req.Context().Deadline()
					require.True(t, hasDeadline)
					body, err := io.ReadAll(req.Body)
					require.NoError(t, err)
					require.Equal(t, "gpt-test-text", gjson.GetBytes(body, "model").String())
					require.Equal(t, "probe_ping", gjson.GetBytes(body, "tools.0.name").String())
					require.Equal(t, "required", gjson.GetBytes(body, "tool_choice").String())
					require.Equal(t, gjson.False, gjson.GetBytes(body, "stream").Type)
					if tt.status == 0 {
						return nil, errors.New("synthetic transport failure")
					}
					return &http.Response{StatusCode: tt.status, Body: io.NopCloser(strings.NewReader(tt.body))}, nil
				},
			}}

			svc.ProbeOpenAIAPIKeyResponsesSupport(context.Background(), repo.account.ID)

			require.Equal(t, 1, calls)
			require.Equal(t, tt.writes, repo.writes)
			got, present := repo.account.Extra[key]
			require.Equal(t, tt.want != nil, present)
			require.Equal(t, tt.want, got)
		})
	}
}

// V07-AC58: 强制路由模式下 ResolveResponsesSupport 优先读 mode，探测不会改变路由，
// 因此探测不得发出任何上游请求。
func TestResponsesProbeSkipsForcedModes(t *testing.T) {
	for _, mode := range []string{"force_responses", "force_chat_completions"} {
		t.Run(mode, func(t *testing.T) {
			repo := &responsesProbeVerdictRepo{account: &Account{
				ID: 43, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Credentials: map[string]any{
					"api_key": "synthetic", "base_url": "https://upstream.example.invalid/v1",
				},
				Extra: map[string]any{openai_compat.ExtraKeyResponsesMode: mode},
			}}
			calls := 0
			svc := &AccountTestService{accountRepo: repo, cfg: &config.Config{}, httpUpstream: responsesProbeVerdictTransport{
				respond: func(*http.Request) (*http.Response, error) {
					calls++
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"output":[{"type":"function_call"}]}`))}, nil
				},
			}}

			svc.ProbeOpenAIAPIKeyResponsesSupport(context.Background(), repo.account.ID)

			require.Equal(t, 0, calls)
			require.Equal(t, 0, repo.writes)
			_, present := repo.account.Extra[openai_compat.ExtraKeyResponsesSupported]
			require.False(t, present)
		})
	}
}

// V07-T68 / AC155 / AC156 --------------------------------------------------

// 探测日志里绝不允许出现的内容：上游 API Key 与响应体片段。
const (
	probeTestSecretToken = "sk-v07-t68-secret-token"
	probeTestBodyCanary  = "V07_T68_BODY_CANARY"
)

func newResponsesProbeVerdictAccount(id int64) Account {
	return Account{
		ID:          id,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Name:        "compat-upstream",
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  probeTestSecretToken,
			"base_url": "https://compat-upstream.example/v1",
		},
	}
}

// runResponsesProbeVerdict 跑一次探测，返回落库的 extra 更新；未落库时返回 nil。
func runResponsesProbeVerdict(t *testing.T, status int, body string) map[string]any {
	t.Helper()
	account := newResponsesProbeVerdictAccount(4200)
	// 带缓冲且不阻塞：探测决定不落标时通道应保持为空。
	updateCalls := make(chan map[string]any, 1)
	repo := &snapshotUpdateAccountRepo{
		stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{account}},
		updateExtraCalls:      updateCalls,
	}
	svc := &AccountTestService{
		accountRepo: repo,
		httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: status,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
		}},
		cfg: &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}},
	}

	svc.ProbeOpenAIAPIKeyResponsesSupport(context.Background(), account.ID)

	select {
	case updates := <-updateCalls:
		return updates
	default:
		return nil
	}
}

// AC155：判据不成立的响应必须保持 unknown，既不改写标记也不发起 UpdateExtra。
func TestProbeOpenAIAPIKeyResponsesSupport_InconclusiveResponseKeepsUnknown(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			// 探测请求自带 openaiResponsesProbeMaxOutputTokens 预算，推理型模型可能
			// 把预算烧在 reasoning 上就被截断——没有 function_call 是预算不足所致。
			name: "incomplete_max_output_tokens",
			body: `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},` +
				`"output":[{"type":"reasoning","summary":[]}]}`,
		},
		{
			// HTTP 200 携带的失败响应是上游瞬时故障，不构成工具能力证据。
			name: "failed_status_on_http_200",
			body: `{"status":"failed","error":{"code":"server_error","message":"upstream hiccup"},"output":[]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Nil(t, runResponsesProbeVerdict(t, http.StatusOK, tc.body),
				"判据不成立时必须保持 unknown，不得落标")
		})
	}
}

// AC155 对照不变式：能下结论的响应仍要落标，否则「不落标」写宽了就等于把整个探测废掉。
func TestProbeOpenAIAPIKeyResponsesSupport_ConclusiveResponsesStillPersist(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{
			name:   "completed_with_function_call",
			status: http.StatusOK,
			body:   `{"status":"completed","output":[{"type":"function_call","name":"probe_ping"}]}`,
			want:   true,
		},
		{
			// 火山方舟 coding/v3 × kimi-k2.6：端点在、跑完了、就是不产出 function_call。
			// 这正是探测要抓的目标，必须继续落标为不支持。
			name:   "completed_reasoning_only",
			status: http.StatusOK,
			body:   `{"status":"completed","output":[{"type":"reasoning"}]}`,
			want:   false,
		},
		{
			// 非 max_output_tokens 的截断（如内容过滤）不在放行范围内，维持原判定。
			name:   "incomplete_other_reason",
			status: http.StatusOK,
			body:   `{"status":"incomplete","incomplete_details":{"reason":"content_filter"},"output":[]}`,
			want:   false,
		},
		{
			// 响应体没有 status 字段（第三方兼容上游常见）时维持既有行为。
			name:   "no_status_field",
			status: http.StatusOK,
			body:   `{"output":[{"type":"function_call","name":"probe_ping"}]}`,
			want:   true,
		},
		{
			name:   "endpoint_absent_404",
			status: http.StatusNotFound,
			body:   `{"error":{"message":"Not Found"}}`,
			want:   false,
		},
		{
			// 非 2xx 的结论只看状态码：body 里的 status=failed 不该让它变成"不下结论"。
			name:   "server_error_stays_conservative_true",
			status: http.StatusInternalServerError,
			body:   `{"status":"failed"}`,
			want:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			updates := runResponsesProbeVerdict(t, tc.status, tc.body)
			require.NotNil(t, updates, "能下结论的响应必须落标")
			require.Equal(t, tc.want, updates[openai_compat.ExtraKeyResponsesSupported])
		})
	}
}

func TestResponsesProbeVerdictIsConclusive(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"200_completed", 200, `{"status":"completed","output":[]}`, true},
		{"200_incomplete_max_output_tokens", 200,
			`{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}`, false},
		{"200_incomplete_content_filter", 200,
			`{"status":"incomplete","incomplete_details":{"reason":"content_filter"}}`, true},
		{"200_incomplete_without_reason", 200, `{"status":"incomplete"}`, true},
		{"200_failed", 200, `{"status":"failed"}`, false},
		{"200_no_status_field", 200, `{"output":[]}`, true},
		{"200_non_json", 200, `not-json`, true},
		{"200_empty_body", 200, ``, true},
		// 非 2xx 只看状态码，不读 body。
		{"404_ignores_body_status", 404, `{"status":"failed"}`, true},
		{"500_ignores_body_status", 500, `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}`, true},
		// 前后空白不应影响判定。
		{"200_status_with_spaces", 200, `{"status":"  failed  "}`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, responsesProbeVerdictIsConclusive(tc.status, []byte(tc.body)))
		})
	}
}

// AC156：判为不支持时 slog.Warn 必须触发，且日志字段只含约定的标识，
// 不得带出 API Key 或响应体。
func TestProbeOpenAIAPIKeyResponsesSupport_UnsupportedVerdictWarns(t *testing.T) {
	sink, cleanup := captureStructuredLog(t)
	defer cleanup()

	body := `{"status":"completed","output":[{"type":"reasoning"}],` +
		`"echo":"` + probeTestBodyCanary + `"}`
	updates := runResponsesProbeVerdict(t, http.StatusOK, body)
	require.NotNil(t, updates, "completed reasoning-only 仍按原逻辑落标")
	require.Equal(t, false, updates[openai_compat.ExtraKeyResponsesSupported])

	events := probeEventSnapshot(sink)
	ev := findProbeLogEvent(events, "openai_responses_probe_marked_unsupported")
	require.NotNil(t, ev, "判为不支持时必须打告警")
	require.Equal(t, "warn", strings.ToLower(strings.TrimSpace(ev.Level)))
	require.Equal(t, "4200", fmt.Sprint(ev.Fields["account_id"]))
	require.Equal(t, "compat-upstream", fmt.Sprint(ev.Fields["account_name"]))
	require.Equal(t, "https://compat-upstream.example/v1", fmt.Sprint(ev.Fields["base_url"]))
	require.Equal(t, "gpt-5.4", fmt.Sprint(ev.Fields["probe_model"]))
	require.Equal(t, "200", fmt.Sprint(ev.Fields["upstream_status"]))
	// 字段仅限约定标识；logger 自身附加的 service/env 之外不得有别的键
	// （尤其不能把请求头、token 或响应体带进来）。
	allowed := map[string]bool{
		"account_id": true, "account_name": true, "base_url": true,
		"probe_model": true, "upstream_status": true,
		"service": true, "env": true,
	}
	for k := range ev.Fields {
		require.True(t, allowed[k], "告警日志出现约定外的字段 %q", k)
	}
	assertProbeLogsDoNotLeak(t, events)
}

// AC156：不具结论的 guard 日志同样只含脱敏有界字段。
func TestProbeOpenAIAPIKeyResponsesSupport_InconclusiveLogIsSanitized(t *testing.T) {
	cases := []struct {
		name         string
		body         string
		wantContains []string
	}{
		{
			name:         "failed",
			body:         `{"status":"failed","error":{"message":"` + probeTestBodyCanary + `"},"output":[]}`,
			wantContains: []string{"response_status=failed"},
		},
		{
			name: "incomplete_max_output_tokens",
			body: `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},` +
				`"echo":"` + probeTestBodyCanary + `","output":[]}`,
			wantContains: []string{"response_status=incomplete", "reason=max_output_tokens"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sink, cleanup := captureStructuredLog(t)
			defer cleanup()

			require.Nil(t, runResponsesProbeVerdict(t, http.StatusOK, tc.body))

			events := probeEventSnapshot(sink)
			ev := findProbeLogEvent(events, "probe_inconclusive_keep_unknown")
			require.NotNil(t, ev, "不具结论时必须留下保持 unknown 的日志")
			require.Contains(t, ev.Message, "account_id=4200")
			require.Contains(t, ev.Message, "base_url=https://compat-upstream.example/v1")
			require.Contains(t, ev.Message, "probe_model=gpt-5.4")
			require.Contains(t, ev.Message, "status=200")
			for _, want := range tc.wantContains {
				require.Contains(t, ev.Message, want)
			}
			assertProbeLogsDoNotLeak(t, events)
		})
	}
}

func probeEventSnapshot(sink *inMemoryLogSink) []*logger.LogEvent {
	sink.mu.Lock()
	defer sink.mu.Unlock()
	events := make([]*logger.LogEvent, len(sink.events))
	copy(events, sink.events)
	return events
}

func findProbeLogEvent(events []*logger.LogEvent, message string) *logger.LogEvent {
	for _, ev := range events {
		if ev != nil && strings.Contains(ev.Message, message) {
			return ev
		}
	}
	return nil
}

func assertProbeLogsDoNotLeak(t *testing.T, events []*logger.LogEvent) {
	t.Helper()
	for _, ev := range events {
		if ev == nil {
			continue
		}
		haystacks := []string{ev.Message}
		for k, v := range ev.Fields {
			haystacks = append(haystacks, k, fmt.Sprint(v))
		}
		for _, h := range haystacks {
			require.NotContains(t, h, probeTestSecretToken, "探测日志不得包含 API Key")
			require.NotContains(t, h, probeTestBodyCanary, "探测日志不得包含响应体")
		}
	}
}
