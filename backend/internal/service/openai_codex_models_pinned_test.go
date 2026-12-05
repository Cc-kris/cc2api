//go:build unit

package service

// V07-AC16: the real service paths behind a group-fixed Codex model manifest.
//
// The pinned-account scheduler branch of AC16 (GroupCodexModelsManifestConfig
// driving /models selection) is not wired in this fork: see the card report
// for file:line evidence. These tests therefore pin the semantics that do
// exist here: a fixed two-account group catalogue applies account alias
// mappings, the OAuth manifest request forwards the client's If-None-Match and
// returns the upstream ETag verbatim, and an invalid upstream manifest never
// replaces a previously cached manifest.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/stretchr/testify/require"
)

func TestCodexManifestPinnedGroupAliasesAndConditionalETag(t *testing.T) {
	t.Parallel()

	const groupID int64 = 7160
	svc := &OpenAIGatewayService{accountRepo: codexModelsVisibilityAccountRepo{
		byGroup: map[int64][]Account{
			groupID: {
				{
					ID:       1601,
					Platform: PlatformOpenAI,
					Type:     AccountTypeAPIKey,
					Credentials: map[string]any{
						"model_mapping": map[string]any{"pinned-alias-a": "gpt-5.5"},
					},
				},
				{
					ID:       1602,
					Platform: PlatformOpenAI,
					Type:     AccountTypeAPIKey,
					Credentials: map[string]any{
						"model_mapping": map[string]any{"pinned-alias-b": "gpt-5.6-sol"},
					},
				},
			},
		},
	}}
	group := &Group{ID: groupID, Platform: PlatformOpenAI}

	manifest, configured, err := svc.BuildGroupConfiguredCodexModelsManifest(context.Background(), group, "")
	require.NoError(t, err)
	require.True(t, configured)
	require.NotEmpty(t, manifest.ETag)
	require.Equal(t, codexModelsManifestBodyETag(manifest.Body), manifest.ETag)

	// The public slugs are the account aliases; the mapped upstream targets
	// must not leak into the catalogue.
	require.Equal(t, []string{"pinned-alias-a", "pinned-alias-b"}, codexManifestModelSlugs(t, manifest.Body))
	models := decodeCodexManifestModels(t, manifest.Body)
	for i, slug := range []string{"pinned-alias-a", "pinned-alias-b"} {
		require.Equal(t, slug, models[i]["slug"])
		require.Equal(t, slug, models[i]["display_name"])
	}

	// If-None-Match is answered locally against the final (post-alias) ETag,
	// including the weak validator form clients echo back.
	notModified, configured, err := svc.BuildGroupConfiguredCodexModelsManifest(
		context.Background(),
		group,
		`"stale", W/`+manifest.ETag,
	)
	require.NoError(t, err)
	require.True(t, configured)
	require.True(t, notModified.NotModified)
	require.Empty(t, notModified.Body)
	require.Equal(t, manifest.ETag, notModified.ETag)
}

func TestCodexManifestPinnedConditionalETagPassthrough(t *testing.T) {
	const (
		manifestBody  = `{"models":[{"slug":"gpt-5.6-sol","display_name":"GPT-5.6 Sol"}]}`
		manifestETag  = `W/"pinned-etag-v1"`
		clientVersion = "0.144.0"
	)

	var mu sync.Mutex
	var observed []map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record := map[string]string{
			"if_none_match":      r.Header.Get("If-None-Match"),
			"authorization":      r.Header.Get("Authorization"),
			"chatgpt_account_id": r.Header.Get("ChatGPT-Account-ID"),
			"originator":         r.Header.Get("Originator"),
			"version":            r.Header.Get("Version"),
			"user_agent":         r.Header.Get("User-Agent"),
			"client_version":     r.URL.Query().Get("client_version"),
			"host":               r.Host,
		}
		mu.Lock()
		observed = append(observed, record)
		mu.Unlock()

		w.Header().Set("ETag", manifestETag)
		if record["if_none_match"] == manifestETag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte(manifestBody))
	}))
	defer server.Close()
	restore := SetChatGPTCodexModelsURLForTest(server.URL)
	defer restore()

	account := newCodexModelsTestAccount()
	svc := &OpenAIGatewayService{}

	first, err := svc.FetchCodexModelsManifest(context.Background(), account, clientVersion, "")
	require.NoError(t, err)
	require.False(t, first.NotModified)
	require.Equal(t, manifestBody, string(first.Body))
	require.Equal(t, manifestETag, first.ETag)

	second, err := svc.FetchCodexModelsManifest(context.Background(), account, clientVersion, manifestETag)
	require.NoError(t, err)
	require.True(t, second.NotModified)
	require.Empty(t, second.Body)
	require.Equal(t, manifestETag, second.ETag)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, observed, 2)

	initial := observed[0]
	require.Empty(t, initial["if_none_match"], "first request must not send If-None-Match")
	require.Equal(t, "Bearer test-access-token", initial["authorization"])
	require.Equal(t, "acc-123", initial["chatgpt_account_id"])
	require.Equal(t, openai.CodexDefaultOriginator, initial["originator"])
	require.Equal(t, clientVersion, initial["version"])
	require.Equal(t, clientVersion, initial["client_version"])
	require.Equal(t, "chatgpt.com", initial["host"])
	require.NotEmpty(t, initial["user_agent"])

	// The client validator is forwarded verbatim on the conditional request.
	require.Equal(t, manifestETag, observed[1]["if_none_match"])
}

func TestCodexManifestPinnedInvalidUpstreamKeepsCache(t *testing.T) {
	t.Run("stale refresh failure keeps previous manifest", func(t *testing.T) {
		const (
			validBody    = `{"models":[{"slug":"gpt-5.6"}]}`
			upstreamETag = `W/"pinned-cache-v1"`
		)
		var calls atomic.Int32
		var gotIfNoneMatch string
		bodyClosed := make(chan struct{})
		var closeOnce sync.Once
		upstream := &codexModelsHTTPUpstreamStub{do: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
			if calls.Add(1) == 1 {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Etag": []string{upstreamETag}},
					Body:       io.NopCloser(strings.NewReader(validBody)),
				}, nil
			}
			gotIfNoneMatch = req.Header.Get("If-None-Match")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Etag": []string{upstreamETag}},
				Body: &ac16SignalBody{
					Reader: strings.NewReader(`{"models":{}}`),
					once:   &closeOnce,
					closed: bodyClosed,
				},
			}, nil
		}}

		svc := newCodexModelsAPIKeyTestService(upstream)
		account := newCodexModelsAPIKeyTestAccount("https://upstream.example")

		first, err := svc.FetchCodexModelsManifest(context.Background(), account, "0.144.0", "")
		require.NoError(t, err)
		require.Equal(t, validBody, string(first.Body))

		// Expire the fresh window but keep the stale window so the next read
		// serves the cached body and revalidates in the background.
		svc.codexModelsManifestCache.mu.Lock()
		require.Len(t, svc.codexModelsManifestCache.entries, 1)
		for key, entry := range svc.codexModelsManifestCache.entries {
			entry.expiresAt = time.Now().Add(-time.Second)
			entry.staleUntil = time.Now().Add(time.Minute)
			svc.codexModelsManifestCache.entries[key] = entry
		}
		svc.codexModelsManifestCache.mu.Unlock()

		served, err := svc.FetchCodexModelsManifest(context.Background(), account, "0.144.0", "")
		require.NoError(t, err)
		require.Equal(t, validBody, string(served.Body))

		select {
		case <-bodyClosed:
		case <-time.After(2 * time.Second):
			t.Fatal("stale refresh did not finish")
		}
		// The background revalidation carries the cached upstream validator.
		require.Equal(t, upstreamETag, gotIfNoneMatch)

		svc.codexModelsManifestCache.mu.Lock()
		defer svc.codexModelsManifestCache.mu.Unlock()
		require.Len(t, svc.codexModelsManifestCache.entries, 1)
		for _, entry := range svc.codexModelsManifestCache.entries {
			require.Equal(t, validBody, string(entry.manifest.Body))
		}
		require.EqualValues(t, 2, calls.Load())
	})

	t.Run("cold invalid fetch is never cached", func(t *testing.T) {
		var calls atomic.Int32
		upstream := &codexModelsHTTPUpstreamStub{do: func(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
			calls.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"models":{}}`)),
			}, nil
		}}

		svc := newCodexModelsAPIKeyTestService(upstream)
		account := newCodexModelsAPIKeyTestAccount("https://upstream.example")
		for i := 0; i < 2; i++ {
			_, err := svc.FetchCodexModelsManifest(context.Background(), account, "0.144.0", "")
			require.Error(t, err)
			require.Equal(t, "OPENAI_CODEX_MODELS_UPSTREAM_INVALID_MANIFEST", infraerrors.Reason(err))
		}
		require.EqualValues(t, 2, calls.Load(), "invalid manifest must not be cached")

		svc.codexModelsManifestCache.mu.Lock()
		defer svc.codexModelsManifestCache.mu.Unlock()
		require.Empty(t, svc.codexModelsManifestCache.entries)
	})
}

// ac16SignalBody closes a channel when the manifest reader is closed, letting
// the test wait for a background singleflight refresh without sleeping.
type ac16SignalBody struct {
	*strings.Reader
	once   *sync.Once
	closed chan struct{}
}

func (b *ac16SignalBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}
