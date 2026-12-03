package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type codexModelsHTTPUpstreamStub struct {
	request  *http.Request
	response *http.Response
	err      error
	// do lets a test vary the response per call (e.g. direct endpoint 404 then
	// Responses fallback). When nil the fixed response/err fields are used.
	do func(req *http.Request, proxyURL string, accountID int64, accountConcurrency int) (*http.Response, error)
}

func (s *codexModelsHTTPUpstreamStub) Do(req *http.Request, proxyURL string, accountID int64, accountConcurrency int) (*http.Response, error) {
	s.request = req
	if s.do != nil {
		return s.do(req, proxyURL, accountID, accountConcurrency)
	}
	return s.response, s.err
}

func (s *codexModelsHTTPUpstreamStub) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	s.request = req
	if s.do != nil {
		return s.do(req, "", 0, 0)
	}
	return s.response, s.err
}

func TestFetchCodexModelsManifestConvertsStandardOpenAIList(t *testing.T) {
	upstream := &codexModelsHTTPUpstreamStub{response: codexModelsTestResponse(http.StatusOK, `{
		"object":"list",
		"data":[{"id":"gpt-5.6"},{"id":"gpt-image-2"}]
	}`)}
	service := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 11, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://upstream.example/v1"},
	}

	manifest, err := service.FetchCodexModelsManifest(context.Background(), account, "0.137.0", "")

	require.NoError(t, err)
	require.NotNil(t, manifest)
	require.Equal(t, "gpt-5.6", gjson.GetBytes(manifest.Body, "models.0.slug").String())
	require.Equal(t, "gpt-image-2", gjson.GetBytes(manifest.Body, "models.1.slug").String())
	require.Equal(t, "gpt-5.6", gjson.GetBytes(manifest.Body, "models.0.display_name").String())
	require.Equal(t, "shell_command", gjson.GetBytes(manifest.Body, "models.0.shell_type").String())
	require.Equal(t, "list", gjson.GetBytes(manifest.Body, "models.0.visibility").String())
	require.Equal(t, "bytes", gjson.GetBytes(manifest.Body, "models.0.truncation_policy.mode").String())
	require.Equal(t, int64(10_000), gjson.GetBytes(manifest.Body, "models.0.truncation_policy.limit").Int())
	require.Equal(t, "image", gjson.GetBytes(manifest.Body, "models.0.input_modalities.1").String())
	require.Equal(t, "https://upstream.example/v1/models?client_version=0.137.0", upstream.request.URL.String())
	require.Equal(t, "Bearer sk-test", upstream.request.Header.Get("Authorization"))
}

func TestFetchCodexModelsManifestSupportsOpenAICompatibleGrokUpstream(t *testing.T) {
	upstream := &codexModelsHTTPUpstreamStub{response: codexModelsTestResponse(http.StatusOK, `{
		"object":"list",
		"data":[{"id":"grok-4.5"},{"id":"grok-code-fast-1"}]
	}`)}
	service := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 18, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-openai-compatible", "base_url": "https://grok-compatible.example/v1"},
	}

	manifest, err := service.FetchCodexModelsManifest(context.Background(), account, "0.137.0", "")

	require.NoError(t, err)
	require.NotNil(t, manifest)
	require.Equal(t, "grok-4.5", gjson.GetBytes(manifest.Body, "models.0.slug").String())
	require.Equal(t, "grok-code-fast-1", gjson.GetBytes(manifest.Body, "models.1.slug").String())
	require.Equal(t, "https://grok-compatible.example/v1/models?client_version=0.137.0", upstream.request.URL.String())
	require.Equal(t, "Bearer sk-openai-compatible", upstream.request.Header.Get("Authorization"))
}

func TestFetchCodexModelsManifestSupportsGrokAPIKeyAccount(t *testing.T) {
	upstream := &codexModelsHTTPUpstreamStub{response: codexModelsTestResponse(http.StatusOK, `{
		"object":"list",
		"data":[{"id":"grok-4.5"}]
	}`)}
	service := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 13, Platform: PlatformGrok, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "xai-test", "base_url": "https://api.x.ai/v1"},
	}

	manifest, err := service.FetchCodexModelsManifest(context.Background(), account, "0.137.0", "")

	require.NoError(t, err)
	require.Equal(t, "grok-4.5", gjson.GetBytes(manifest.Body, "models.0.slug").String())
	require.Equal(t, "https://api.x.ai/v1/models?client_version=0.137.0", upstream.request.URL.String())
	require.Equal(t, "Bearer xai-test", upstream.request.Header.Get("Authorization"))
}

func TestFetchCodexModelsManifestPreservesNativeManifest(t *testing.T) {
	native := codexModelsNativeTestManifest("gpt-5.6")
	upstream := &codexModelsHTTPUpstreamStub{response: codexModelsTestResponse(http.StatusOK, native)}
	service := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 12, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://upstream.example/v1"},
	}

	manifest, err := service.FetchCodexModelsManifest(context.Background(), account, "0.137.0", "")

	require.NoError(t, err)
	require.JSONEq(t, native, string(manifest.Body))
}

func TestFetchCodexModelsManifestUsesOfficialOpenAIBaseURLByDefault(t *testing.T) {
	upstream := &codexModelsHTTPUpstreamStub{response: codexModelsTestResponse(http.StatusOK, `{
		"object":"list",
		"data":[{"id":"gpt-5.6"}]
	}`)}
	service := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 16, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test"},
	}

	manifest, err := service.FetchCodexModelsManifest(context.Background(), account, "0.137.0", "")

	require.NoError(t, err)
	require.Equal(t, "gpt-5.6", gjson.GetBytes(manifest.Body, "models.0.slug").String())
	require.Equal(t, "https://api.openai.com/v1/models?client_version=0.137.0", upstream.request.URL.String())
}

func TestFetchCodexModelsManifestRejectsInvalidEnvelope(t *testing.T) {
	upstream := &codexModelsHTTPUpstreamStub{response: codexModelsTestResponse(http.StatusOK, `{"data":[]}`)}
	service := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 13, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://upstream.example/v1"},
	}

	manifest, err := service.FetchCodexModelsManifest(context.Background(), account, "0.137.0", "")

	require.Nil(t, manifest)
	require.ErrorContains(t, err, "missing top-level models array")
	require.True(t, IsRetryableCodexModelsManifestError(err))
}

func TestFetchCodexModelsManifestConvertsSlugOnlyModelList(t *testing.T) {
	upstream := &codexModelsHTTPUpstreamStub{response: codexModelsTestResponse(http.StatusOK, `{
		"models":[{"slug":"grok-4.5"},{"slug":"grok-build"},{"slug":"grok-search"}]
	}`)}
	service := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 15, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://upstream.example/v1"},
	}

	manifest, err := service.FetchCodexModelsManifest(context.Background(), account, "0.137.0", "")

	require.NoError(t, err)
	require.NotNil(t, manifest)
	require.Equal(t, "grok-4.5", gjson.GetBytes(manifest.Body, "models.0.slug").String())
	require.Equal(t, "grok-4.5", gjson.GetBytes(manifest.Body, "models.0.display_name").String())
	require.Equal(t, "grok-build", gjson.GetBytes(manifest.Body, "models.1.slug").String())
	require.Equal(t, "grok-search", gjson.GetBytes(manifest.Body, "models.2.slug").String())
	require.Equal(t, "shell_command", gjson.GetBytes(manifest.Body, "models.0.shell_type").String())
}

func TestFetchCodexModelsManifestRejectsModelEntryWithoutIdentifier(t *testing.T) {
	upstream := &codexModelsHTTPUpstreamStub{response: codexModelsTestResponse(http.StatusOK, `{"models":[{"name":"gpt-5.6"}]}`)}
	service := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 17, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://upstream.example/v1"},
	}

	manifest, err := service.FetchCodexModelsManifest(context.Background(), account, "0.137.0", "")

	require.Nil(t, manifest)
	require.ErrorContains(t, err, "missing required field")
	require.ErrorContains(t, err, "slug")
	require.True(t, IsRetryableCodexModelsManifestError(err))
}

func TestFetchCodexModelsManifestOAuthUsesChatGPTEndpoint(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		require.NoError(t, req.Context().Err())
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, "https://chatgpt.com/backend-api/codex/models?client_version=0.137.0", req.URL.String())
		require.Equal(t, "chatgpt.com", req.Host)
		require.Nil(t, req.Body)
		require.Equal(t, "application/json", req.Header.Get("Accept"))
		require.Equal(t, "Bearer oauth-token", req.Header.Get("Authorization"))
		require.Equal(t, "chatgpt-account", req.Header.Get("ChatGPT-Account-ID"))
		require.Equal(t, "codex_cli_rs", req.Header.Get("Originator"))
		// client_version 查询参数按客户端原值透传；version 头低于上游门槛 0.144.0 时回退规范版本。
		require.Equal(t, codexCLIVersion, req.Header.Get("Version"))
		require.Equal(t, codexCLIUserAgent, req.Header.Get("User-Agent"))
		resp := codexModelsTestResponse(http.StatusOK, codexModelsNativeTestManifest("gpt-5.6"))
		resp.Header.Set("ETag", `"manifest-v1"`)
		return resp, nil
	})}

	service := &OpenAIGatewayService{}
	account := &Account{
		ID: 14, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":       "oauth-token",
			"chatgpt_account_id": "chatgpt-account",
		},
	}

	manifest, err := service.fetchCodexModelsManifest(context.Background(), account, "0.137.0", "", client)

	require.NoError(t, err)
	require.Equal(t, 1, calls)
	require.NotNil(t, manifest)
	require.Equal(t, `"manifest-v1"`, manifest.ETag)
	require.Equal(t, "gpt-5.6", gjson.GetBytes(manifest.Body, "models.0.slug").String())
}

func codexModelsNativeTestManifest(slug string) string {
	return `{"models":[{` +
		`"slug":"` + slug + `",` +
		`"display_name":"` + slug + `",` +
		`"description":null,` +
		`"default_reasoning_level":"low",` +
		`"supported_reasoning_levels":[{"effort":"low","description":"Fast"}],` +
		`"shell_type":"shell_command",` +
		`"visibility":"list",` +
		`"supported_in_api":true,` +
		`"priority":1,` +
		`"availability_nux":null,` +
		`"upgrade":null,` +
		`"base_instructions":"You are Codex.",` +
		`"support_verbosity":false,` +
		`"default_verbosity":null,` +
		`"apply_patch_tool_type":null,` +
		`"truncation_policy":{"mode":"bytes","limit":10000},` +
		`"supports_parallel_tool_calls":true,` +
		`"experimental_supported_tools":[],` +
		`"input_modalities":["text","image"]` +
		`}]}`
}

func codexModelsTestResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}
