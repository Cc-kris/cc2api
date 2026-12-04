package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/stretchr/testify/require"
)

func accountTestModelsUpstreamResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newAccountTestModelsAPIKeyService(upstream HTTPUpstream) *AccountTestService {
	return &AccountTestService{
		openaiGatewayService: &OpenAIGatewayService{},
		httpUpstream:         upstream,
		cfg: &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{
			Enabled: false,
		}}},
	}
}

// newAccountTestModelsOAuthServer serves the OAuth Codex manifest and points
// FetchCodexModelsManifest at it for the duration of the test.
func newAccountTestModelsOAuthServer(t *testing.T, body string, calls *atomic.Int32) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	original := chatgptCodexModelsURL
	chatgptCodexModelsURL = server.URL
	t.Cleanup(func() { chatgptCodexModelsURL = original })
}

func pickerModelIDs(models []openai.Model) []string {
	ids := make([]string, 0, len(models))
	for _, model := range models {
		ids = append(ids, model.ID)
	}
	return ids
}

func TestFetchOpenAIAccountModelsMappingTargetMustExist(t *testing.T) {
	var calls atomic.Int32
	svc := newAccountTestModelsAPIKeyService(&codexModelsHTTPUpstreamStub{do: func(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
		calls.Add(1)
		return accountTestModelsUpstreamResponse(`{"data":[{"id":"target","owned_by":"provider"}]}`), nil
	}})
	account := newCodexModelsAPIKeyTestAccount("https://models.example/v1")
	account.Credentials["model_mapping"] = map[string]any{"alias": "missing-target"}

	models, err := svc.FetchOpenAIAccountModels(context.Background(), account)
	require.NoError(t, err)
	require.Empty(t, models, "a mapping target absent from the upstream catalog must not be offered")
	require.EqualValues(t, 1, calls.Load())
}

func TestFetchOpenAIAccountModelsMappedTargetRetainsMetadata(t *testing.T) {
	svc := newAccountTestModelsAPIKeyService(&codexModelsHTTPUpstreamStub{do: func(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
		return accountTestModelsUpstreamResponse(`{"data":[{"id":"target","owned_by":"provider","created":123,"display_name":"Upstream Target"}]}`), nil
	}})
	account := newCodexModelsAPIKeyTestAccount("https://models.example/v1")
	account.Credentials["model_mapping"] = map[string]any{"alias": "target"}

	models, err := svc.FetchOpenAIAccountModels(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, []string{"alias"}, pickerModelIDs(models))
	require.Equal(t, "alias", models[0].DisplayName, "mapped public names are labelled by the public ID")
	require.Equal(t, "provider", models[0].OwnedBy)
	require.EqualValues(t, 123, models[0].Created)
	require.Equal(t, "model", models[0].Type)
}

func TestFetchOpenAIAccountModelsOAuthMappingTargetMustExist(t *testing.T) {
	newAccountTestModelsOAuthServer(t, `{"models":[
		{"slug":"gpt-6-astra","display_name":"Upstream Text Model"}
	]}`, nil)
	svc := &AccountTestService{openaiGatewayService: &OpenAIGatewayService{}}
	account := newCodexModelsTestAccount()
	account.Credentials["model_mapping"] = map[string]any{"configured-alias": "gpt-6-astra"}

	models, err := svc.FetchOpenAIAccountModels(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, []string{"configured-alias"}, pickerModelIDs(models))
	require.Equal(t, "configured-alias", models[0].DisplayName)
}

func TestFetchOpenAIAccountModelsOAuthPassthroughPreservesNativeImageChoices(t *testing.T) {
	newAccountTestModelsOAuthServer(t, `{"models":[{"slug":"gpt-6-astra"}]}`, nil)
	svc := &AccountTestService{openaiGatewayService: &OpenAIGatewayService{}}
	account := newCodexModelsTestAccount()
	account.Extra = map[string]any{"openai_passthrough": true}
	account.Credentials["model_mapping"] = map[string]any{
		"gpt-image-custom":    "text-target-missing",
		"gpt-image-2.5-flare": "text-target-missing",
		"paint":               "gpt-image-2.5-flare",
	}

	models, err := svc.FetchOpenAIAccountModels(context.Background(), account)
	require.NoError(t, err)
	ids := pickerModelIDs(models)
	require.Contains(t, ids, "gpt-6-astra", "passthrough preserves the upstream catalog")
	require.Contains(t, ids, "gpt-image-2.5-flare")
	require.Contains(t, ids, "gpt-image-2.5-sunburst")
	require.Contains(t, ids, "gpt-image-custom", "native image names survive passthrough")
	require.NotContains(t, ids, "paint", "passthrough must not revive a stored mapping alias")
}

func TestFetchOpenAIAccountModelsPreservesEmptyCatalog(t *testing.T) {
	svc := newAccountTestModelsAPIKeyService(&codexModelsHTTPUpstreamStub{do: func(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
		return accountTestModelsUpstreamResponse(`{"data":[]}`), nil
	}})
	account := newCodexModelsAPIKeyTestAccount("https://models.example/v1")

	models, err := svc.FetchOpenAIAccountModels(context.Background(), account)
	require.NoError(t, err)
	require.Empty(t, models, "an empty upstream catalog must not become a static model list")
}

func TestFetchOpenAIAccountModelsMappingChangesReuseRawCache(t *testing.T) {
	var calls atomic.Int32
	svc := newAccountTestModelsAPIKeyService(&codexModelsHTTPUpstreamStub{do: func(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
		calls.Add(1)
		return accountTestModelsUpstreamResponse(`{"data":[
			{"id":"target","owned_by":"provider","created":123},
			{"id":"gpt-a"},
			{"id":"gpt-special"},
			{"id":"other","owned_by":"other-provider","created":456}
		]}`), nil
	}})
	account := newCodexModelsAPIKeyTestAccount("https://models.example/v1")
	account.Credentials["model_mapping"] = map[string]any{"gpt-*": "target", "gpt-special": "other"}
	ctx := context.Background()

	first, err := svc.FetchOpenAIAccountModels(ctx, account)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"gpt-a", "gpt-special"}, pickerModelIDs(first))
	for _, model := range first {
		switch model.ID {
		case "gpt-a":
			require.EqualValues(t, 123, model.Created)
			require.Equal(t, "provider", model.OwnedBy)
		case "gpt-special":
			require.EqualValues(t, 456, model.Created, "exact mapping takes priority over the wildcard")
			require.Equal(t, "other-provider", model.OwnedBy)
		}
	}

	rawBefore, err := svc.openAIAccountModelsRawCatalog(ctx, account)
	require.NoError(t, err)

	account.Credentials["model_mapping"] = map[string]any{"second": "other"}
	second, err := svc.FetchOpenAIAccountModels(ctx, account)
	require.NoError(t, err)
	require.Equal(t, []string{"second"}, pickerModelIDs(second), "mapping changes re-project without refreshing discovery")

	rawAfter, err := svc.openAIAccountModelsRawCatalog(ctx, account)
	require.NoError(t, err)
	require.Equal(t, rawBefore, rawAfter, "projection must not rewrite the cached raw catalog")
	require.EqualValues(t, 1, calls.Load(), "both mappings must reuse the same raw discovery cache")
}

func TestFetchOpenAIAccountModelsOAuthImageLookalikes(t *testing.T) {
	serverBody := `{"models":[{"slug":"gpt-6-astra","display_name":"Upstream Text Model"}]}`
	tests := []struct {
		name     string
		publicID string
		target   string
		wantIDs  []string
	}{
		{
			name:     "lookalike with missing text target is dropped",
			publicID: "gpt-image-2.5-lookalike",
			target:   "text-target-missing",
			wantIDs:  []string{},
		},
		{
			name:     "local image name with missing text target is dropped",
			publicID: "gpt-image-2.5-flare",
			target:   "text-target-missing",
			wantIDs:  []string{},
		},
		{
			name:     "lookalike mapped to a real text target keeps the projected label",
			publicID: "gpt-image-2.5-lookalike",
			target:   "gpt-6-astra",
			wantIDs:  []string{"gpt-image-2.5-lookalike"},
		},
		{
			name:     "local image name mapped to a real text target keeps the projected label",
			publicID: "gpt-image-2.5-flare",
			target:   "gpt-6-astra",
			wantIDs:  []string{"gpt-image-2.5-flare"},
		},
		{
			name:     "alias mapped to a local image model is offered",
			publicID: "paint",
			target:   "gpt-image-2.5-flare",
			wantIDs:  []string{"paint"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			newAccountTestModelsOAuthServer(t, serverBody, nil)
			svc := &AccountTestService{openaiGatewayService: &OpenAIGatewayService{}}
			account := newCodexModelsTestAccount()
			account.Credentials["model_mapping"] = map[string]any{tt.publicID: tt.target}

			models, err := svc.FetchOpenAIAccountModels(context.Background(), account)
			require.NoError(t, err)
			require.Equal(t, tt.wantIDs, pickerModelIDs(models))
			if len(tt.wantIDs) > 0 {
				require.Equal(t, tt.wantIDs[0], models[0].DisplayName)
			}
		})
	}
}

func TestFetchOpenAIAccountModelsOAuthReusesRawCacheAcrossMappingEdits(t *testing.T) {
	var calls atomic.Int32
	newAccountTestModelsOAuthServer(t, `{"models":[{"slug":"gpt-6-astra"}]}`, &calls)
	svc := &AccountTestService{openaiGatewayService: &OpenAIGatewayService{}}
	account := newCodexModelsTestAccount()
	account.Credentials["model_mapping"] = map[string]any{"first": "gpt-6-astra"}
	ctx := context.Background()

	first, err := svc.FetchOpenAIAccountModels(ctx, account)
	require.NoError(t, err)
	require.Equal(t, []string{"first"}, pickerModelIDs(first))

	account.Credentials["model_mapping"] = map[string]any{"second": "gpt-6-astra"}
	second, err := svc.FetchOpenAIAccountModels(ctx, account)
	require.NoError(t, err)
	require.Equal(t, []string{"second"}, pickerModelIDs(second))
	require.EqualValues(t, 1, calls.Load(), "the OAuth manifest must be fetched once per account dimension")
}