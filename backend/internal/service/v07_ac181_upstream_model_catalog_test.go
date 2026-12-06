//go:build unit

package service

// V07-AC181: upstream model catalog sync — response shapes, unsupported /
// malformed responses, and capability retention. Every case runs against an
// in-process httptest TLS server; no real provider is contacted.
//
// The fork has no models.dev enrichment or snapshot write layer
// (upstream_models.go:80,140; upstream_models_metadata.go:3-7), so this file
// exercises only the in-memory catalog built by syncNonGrokUpstreamModelCatalog.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

// ac181HTTPUpstream drives the catalog request through a real (TLS) HTTP client
// pointed at an httptest server. It is the production-shaped HTTPUpstream port
// without touching the repository implementation (which would import-cycle).
type ac181HTTPUpstream struct {
	client *http.Client
}

func (u *ac181HTTPUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.client.Do(req)
}

func (u *ac181HTTPUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.client.Do(req)
}

type ac181CapturedRequest struct {
	method        string
	path          string
	authorization string
	apiKey        string
}

type ac181Upstream struct {
	server   *httptest.Server
	mu       sync.Mutex
	requests []ac181CapturedRequest
}

func (u *ac181Upstream) baseURL() string { return u.server.URL + "/v1" }

func (u *ac181Upstream) captured() []ac181CapturedRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]ac181CapturedRequest(nil), u.requests...)
}

// newAC181Upstream serves exactly one status/body pair and records the request
// the catalog builder sends.
func newAC181Upstream(t *testing.T, status int, contentType, body string) (*ac181Upstream, *AccountTestService) {
	t.Helper()
	upstream := &ac181Upstream{}
	upstream.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.mu.Lock()
		upstream.requests = append(upstream.requests, ac181CapturedRequest{
			method:        r.Method,
			path:          r.URL.Path,
			authorization: r.Header.Get("Authorization"),
			apiKey:        r.Header.Get("x-api-key"),
		})
		upstream.mu.Unlock()
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(upstream.server.Close)
	svc := &AccountTestService{
		cfg:          upstreamModelSyncTestConfig(),
		httpUpstream: &ac181HTTPUpstream{client: upstream.server.Client()},
	}
	return upstream, svc
}

func ac181OpenAIAccount(baseURL string) *Account {
	return &Account{
		ID:       181,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "ac181-fixture-key",
			"base_url": baseURL,
		},
	}
}

// AC181 point 4 (response shapes): a direct listing, an ID-only top-level array
// and a `models` listing all parse into a stable, deduped, sorted catalog.
func TestAC181UpstreamModelCatalogDirectAndIDOnlyResponses(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "direct data entries",
			body: `{"object":"list","data":[{"id":"gpt-5.1","object":"model"},{"id":"gpt-5"},{"id":"gpt-5.1"}]}`,
			want: []string{"gpt-5", "gpt-5.1"},
		},
		{
			name: "id only top level array",
			body: `[{"id":"o4-mini"},{"id":"o3"}]`,
			want: []string{"o3", "o4-mini"},
		},
		{
			name: "models array",
			body: `{"models":[{"id":"gemini-3-pro"},{"id":"gemini-3-flash"}]}`,
			want: []string{"gemini-3-flash", "gemini-3-pro"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream, svc := newAC181Upstream(t, http.StatusOK, "application/json", tt.body)

			catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), ac181OpenAIAccount(upstream.baseURL()))
			require.NoError(t, err)
			require.Equal(t, tt.want, catalog.Models)
			// DiscoverySource is Grok-only provenance in this fork
			// (upstream_models.go:78-87,112-114); non-Grok catalogs leave it empty.
			require.Empty(t, catalog.DiscoverySource)
			require.Empty(t, catalog.Warnings)

			requests := upstream.captured()
			require.Len(t, requests, 1)
			require.Equal(t, http.MethodGet, requests[0].method)
			require.Equal(t, "/v1/models", requests[0].path)
		})
	}
}

// AC181 point 4 (unsupported / malformed responses): 404/405 and non-JSON bodies
// yield stable errors or a configured fallback warning — never a panic.
func TestAC181UpstreamModelCatalogUnsupportedAndMalformedResponses(t *testing.T) {
	t.Run("404 without configured models returns stable upstream error", func(t *testing.T) {
		upstream, svc := newAC181Upstream(t, http.StatusNotFound, "application/json", `{"error":"not found"}`)
		account := ac181OpenAIAccount(upstream.baseURL())
		account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{
			"old-model": {ID: "old-model", ContextWindow: 128000},
		}})

		catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), account)

		var syncErr *UpstreamModelSyncError
		require.ErrorAs(t, err, &syncErr)
		require.Equal(t, UpstreamModelSyncErrorUpstream, syncErr.Kind)
		require.Equal(t, http.StatusNotFound, syncErr.StatusCode)
		require.EqualError(t, err, "Upstream model list request failed with HTTP 404")
		require.NotNil(t, catalog)
		require.Empty(t, catalog.Models)
		require.Empty(t, catalog.Warnings)
		require.Contains(t, catalog.Metadata, "old-model",
			"an unsupported endpoint is not evidence of removal")
	})

	t.Run("405 with configured mapping falls back with one stable warning", func(t *testing.T) {
		upstream, svc := newAC181Upstream(t, http.StatusMethodNotAllowed, "application/json", `{"error":"method not allowed"}`)
		account := ac181OpenAIAccount(upstream.baseURL())
		account.Credentials["model_mapping"] = map[string]any{"public-model": "configured-model"}
		account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{
			"old-live-model": {ID: "old-live-model", ContextWindow: 256000},
		}})

		catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), account)

		require.NoError(t, err)
		require.Equal(t, []string{"configured-model"}, catalog.Models)
		require.Equal(t, "configured_fallback", catalog.DiscoverySource)
		require.Len(t, catalog.Warnings, 1)
		require.Equal(t, upstreamModelCatalogConfiguredFallbackCode, catalog.Warnings[0].Code)
		require.NotEmpty(t, catalog.Warnings[0].Message)
		require.Contains(t, catalog.Metadata, "old-live-model")
	})

	t.Run("non json 200 body returns stable upstream error", func(t *testing.T) {
		upstream, svc := newAC181Upstream(t, http.StatusOK, "text/plain", `not-json-at-all`)
		account := ac181OpenAIAccount(upstream.baseURL())
		account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{
			"old-model": {ID: "old-model", ContextWindow: 64000},
		}})

		catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), account)

		var syncErr *UpstreamModelSyncError
		require.ErrorAs(t, err, &syncErr)
		require.Equal(t, UpstreamModelSyncErrorUpstream, syncErr.Kind)
		require.EqualError(t, err, "Upstream model list response was not valid JSON")
		require.NotNil(t, catalog)
		require.Empty(t, catalog.Warnings)
		require.Contains(t, catalog.Metadata, "old-model",
			"a malformed listing is not evidence of removal")
	})
}

// AC181 point 3 (retention): a complete listing restricts metadata to the live
// capability set, while an empty listing keeps the previous entries. The fork
// has no snapshot write path, so the account's stored snapshot is untouched.
func TestAC181UpstreamModelCatalogCompleteListingReplacesAndEmptyListingRetains(t *testing.T) {
	t.Run("complete listing replaces previous metadata", func(t *testing.T) {
		upstream, svc := newAC181Upstream(t, http.StatusOK, "application/json",
			`{"data":[{"id":"kept-model"},{"id":"new-model","context_window":300000,"max_output_tokens":4096}]}`)
		account := ac181OpenAIAccount(upstream.baseURL())
		account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{
			"kept-model":    {ID: "kept-model", ContextWindow: 200000},
			"removed-model": {ID: "removed-model", ContextWindow: 64000},
		}})

		catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), account)

		require.NoError(t, err)
		require.Equal(t, []string{"kept-model", "new-model"}, catalog.Models)
		require.Contains(t, catalog.Metadata, "kept-model")
		require.Equal(t, int64(200000), catalog.Metadata["kept-model"].ContextWindow,
			"metadata for a model still in the listing is retained")
		require.Contains(t, catalog.Metadata, "new-model")
		require.Equal(t, int64(300000), catalog.Metadata["new-model"].ContextWindow)
		require.NotContains(t, catalog.Metadata, "removed-model",
			"a complete listing that omits a model is an explicit removal")

		// No snapshot write layer exists in this fork; sync must not mutate it.
		stored := account.GetUpstreamModelMetadataSnapshot()
		require.NotNil(t, stored)
		require.Contains(t, stored.Models, "removed-model")
	})

	t.Run("empty listing retains previous metadata", func(t *testing.T) {
		upstream, svc := newAC181Upstream(t, http.StatusOK, "application/json", `{"data":[]}`)
		account := ac181OpenAIAccount(upstream.baseURL())
		account.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{
			"old-model": {ID: "old-model", ContextWindow: 128000},
		}})

		catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), account)

		var syncErr *UpstreamModelSyncError
		require.ErrorAs(t, err, &syncErr)
		require.Equal(t, UpstreamModelSyncErrorUpstream, syncErr.Kind)
		require.EqualError(t, err, "Upstream returned no supported models")
		require.ErrorIs(t, err, errGrokCatalogEmpty)
		require.NotNil(t, catalog)
		require.Empty(t, catalog.Models)
		require.Contains(t, catalog.Metadata, "old-model",
			"an empty listing cannot prove an explicit removal")
	})
}