package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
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
