package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestModelsListAC151ConfiguredResponseLimit(t *testing.T) {
	const body = `{"data":[{"id":"gpt-5"}]}`
	cfg := upstreamModelSyncTestConfig()
	cfg.Gateway.ModelsListReadMaxBytes = int64(len(body))
	account := &Account{
		ID: 11, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "fixture-only", "base_url": "https://upstream.fixture.invalid/v1"},
	}

	for _, tc := range []struct {
		name, suffix string
	}{
		{name: "at_limit"},
		{name: "over_limit", suffix: "\n "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newResponse := func() (*http.Response, *strings.Reader) {
				t.Helper()
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "application/json")
				rec.WriteHeader(http.StatusOK)
				resp := rec.Result()
				_ = resp.Body.Close()
				reader := strings.NewReader(body + tc.suffix)
				resp.Body = io.NopCloser(reader)
				return resp, reader
			}

			t.Run("codex_manifest", func(t *testing.T) {
				resp, reader := newResponse()
				upstream := &codexModelsHTTPUpstreamStub{response: resp}
				svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
				manifest, err := svc.FetchCodexModelsManifest(context.Background(), account, "0.137.0", "")
				if tc.suffix == "" {
					require.NoError(t, err)
					require.NotNil(t, manifest)
					require.Equal(t, "gpt-5", gjson.GetBytes(manifest.Body, "models.0.slug").String())
					require.Zero(t, reader.Len())
					return
				}
				require.Nil(t, manifest)
				require.ErrorContains(t, err, "codex models manifest response exceeds 25 bytes")
				require.Equal(t, http.StatusBadGateway, infraerrors.Code(err))
				require.Equal(t, "OPENAI_CODEX_MODELS_UPSTREAM_FAILED", infraerrors.Reason(err))
				require.True(t, IsRetryableCodexModelsManifestError(err))
				require.Equal(t, 1, reader.Len(), "read only one byte beyond the limit")
			})

			t.Run("account_model_sync", func(t *testing.T) {
				resp, reader := newResponse()
				upstream := &httpUpstreamRecorder{resp: resp}
				svc := &AccountTestService{cfg: cfg, httpUpstream: upstream}
				models, err := svc.FetchUpstreamSupportedModels(context.Background(), account)
				if tc.suffix == "" {
					require.NoError(t, err)
					require.Equal(t, []string{"gpt-5"}, models)
					require.Zero(t, reader.Len())
					return
				}
				require.Nil(t, models)
				require.ErrorIs(t, err, ErrUpstreamResponseBodyTooLarge)
				var syncErr *UpstreamModelSyncError
				require.ErrorAs(t, err, &syncErr)
				require.Equal(t, UpstreamModelSyncErrorUpstream, syncErr.Kind)
				require.EqualError(t, syncErr, "Upstream model list response is too large")
				require.Equal(t, 1, reader.Len(), "read only one byte beyond the limit")
			})
		})
	}
}
