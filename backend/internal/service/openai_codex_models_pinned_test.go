//go:build unit

package service

// V07-AC16: the real service paths behind a group-fixed Codex model manifest.
//
// These tests pin the semantics of the pinned-account branch of AC16
// (GroupCodexModelsManifestConfig driving /models selection) alongside the
// pre-existing group catalogue behaviour: account alias mappings apply, the
// OAuth manifest request forwards the client's If-None-Match and returns the
// upstream ETag verbatim, and an invalid upstream manifest never replaces a
// previously cached manifest.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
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

// --- pinned-accounts manifest branch (upstream 1e28ef594) ---

func pinnedCodexTestAccount(id int64) Account {
	return Account{
		ID:          id,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  fmt.Sprintf("sk-pinned-%d", id),
			"base_url": fmt.Sprintf("https://pinned-%d.example/v1", id),
		},
	}
}

// pinnedCodexUpstream serves a per-account body and records which accounts were
// dialed, letting tests prove the scheduler was bypassed.
func pinnedCodexUpstream(bodies map[int64]string, calls *[]int64, mu *sync.Mutex) *codexModelsHTTPUpstreamStub {
	return &codexModelsHTTPUpstreamStub{do: func(_ *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
		mu.Lock()
		*calls = append(*calls, accountID)
		mu.Unlock()
		body, ok := bodies[accountID]
		if !ok {
			body = `{"models":[]}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	}}
}

func TestMergeCodexModelsManifestBodiesUnionAndOrder(t *testing.T) {
	first := `{"object":"codex.manifest","models":[{"slug":"model-a","display_name":"A from first"},{"slug":"model-b"}]}`
	second := `{"object":"codex.manifest","models":[{"slug":"model-a","display_name":"A from second"},{"slug":"model-c"}]}`

	merged, err := mergeCodexModelsManifestBodies([][]byte{[]byte(first), []byte(second)})
	require.NoError(t, err)

	var envelope map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(merged, &envelope))
	var objectField string
	require.NoError(t, json.Unmarshal(envelope["object"], &objectField))
	require.Equal(t, "codex.manifest", objectField)

	var models []map[string]any
	require.NoError(t, json.Unmarshal(envelope["models"], &models))
	require.Len(t, models, 3)
	require.Equal(t, "model-a", models[0]["slug"])
	require.Equal(t, "A from first", models[0]["display_name"], "重复 slug 必须取配置顺序靠前账号的条目")
	require.Equal(t, "model-b", models[1]["slug"])
	require.Equal(t, "model-c", models[2]["slug"])
}

func TestMergeCodexModelsManifestBodiesEnvelopeFromFirstBody(t *testing.T) {
	first := `{"object":"codex.manifest","extra_field":"from-first","models":[{"slug":"model-a"}]}`
	second := `{"object":"other","extra_field":"from-second","another":"only-in-second","models":[]}`

	merged, err := mergeCodexModelsManifestBodies([][]byte{[]byte(first), []byte(second)})
	require.NoError(t, err)

	var envelope map[string]any
	require.NoError(t, json.Unmarshal(merged, &envelope))
	require.Equal(t, "codex.manifest", envelope["object"])
	require.Equal(t, "from-first", envelope["extra_field"], "顶层字段以第一个信封为基底")
	require.NotContains(t, envelope, "another")
}

func TestMergeCodexModelsManifestBodiesHandlesSluglessEntries(t *testing.T) {
	first := `{"models":[{"slug":"model-a"},{"display_name":"no slug one"}]}`
	second := `{"models":[{"display_name":"no slug one"},{"display_name":"no slug two"},{"slug":"model-a"}]}`

	merged, err := mergeCodexModelsManifestBodies([][]byte{[]byte(first), []byte(second)})
	require.NoError(t, err)

	var envelope struct {
		Models []map[string]any `json:"models"`
	}
	require.NoError(t, json.Unmarshal(merged, &envelope))
	require.Len(t, envelope.Models, 3)
	require.Equal(t, "model-a", envelope.Models[0]["slug"])
	require.Equal(t, "no slug one", envelope.Models[1]["display_name"], "无 slug 条目按出现顺序保留一次")
	require.Equal(t, "no slug two", envelope.Models[2]["display_name"])
}

func TestMergeCodexModelsManifestBodiesSingleBody(t *testing.T) {
	body := `{ "unknown": true, "models": [ { "slug": "model-a" } ] }`

	merged, err := mergeCodexModelsManifestBodies([][]byte{[]byte(body)})
	require.NoError(t, err)
	require.Equal(t, body, string(merged))
}

func TestMergeCodexModelsManifestBodiesSingleBodyDeduplicates(t *testing.T) {
	merged, err := mergeCodexModelsManifestBodies([][]byte{[]byte(`{"models":[{"slug":"a"},{"slug":"a","extra":true}]}`)})
	require.NoError(t, err)
	require.JSONEq(t, `{"models":[{"slug":"a"}]}`, string(merged))
}

func TestCodexPinnedSingleAccountPreservesUnchangedETag(t *testing.T) {
	const groupID int64 = 95
	body := `{ "unknown": true, "models": [ { "slug": "gpt-5.4" } ] }`
	const upstreamETag = `W/"pinned-single-etag"`

	oauth := Account{
		ID:          11,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"access_token":       "test-token",
			"chatgpt_account_id": "acc-single",
		},
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", upstreamETag)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	restore := SetChatGPTCodexModelsURLForTest(server.URL)
	defer restore()

	svc := &OpenAIGatewayService{
		accountRepo: codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{groupID: {oauth}}},
	}
	group := &Group{
		ID:       groupID,
		Platform: PlatformOpenAI,
		CodexModelsManifestConfig: GroupCodexModelsManifestConfig{
			Enabled:    true,
			AccountIDs: []int64{11},
		},
	}

	manifest, account, err := svc.FetchPinnedCodexModelsManifest(context.Background(), group, "0.144.0")
	require.NoError(t, err)
	require.NotNil(t, account)
	require.Equal(t, int64(11), account.ID)
	require.Equal(t, body, string(manifest.Body))
	require.Equal(t, upstreamETag, manifest.ETag)
}

func TestCodexWildcardMappingFilterPreservesUnchangedBodyAndETag(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		t.Run(fmt.Sprint(pinned), func(t *testing.T) {
			account := pinnedCodexTestAccount(21)
			account.Credentials["model_mapping"] = map[string]any{"gpt-*": "gpt-5.4"}
			body := []byte(`{ "unknown": { "keep": true }, "models": [ { "slug": "gpt-5.4", "custom": 123 } ] }`)
			manifest := &CodexModelsManifest{Body: body, ETag: `W/"upstream-validator"`}
			group := &Group{
				Platform:                  PlatformOpenAI,
				CodexModelsManifestConfig: GroupCodexModelsManifestConfig{Enabled: pinned},
			}
			svc := &OpenAIGatewayService{}
			require.NoError(t, svc.FilterRemoteCodexModelsManifestByAccountMapping(manifest, &account, group))
			require.Equal(t, body, manifest.Body)
			require.Equal(t, `W/"upstream-validator"`, manifest.ETag)
		})
	}
}

func TestMergeCodexModelsManifestBodiesRejectsInvalidInput(t *testing.T) {
	_, err := mergeCodexModelsManifestBodies(nil)
	require.Error(t, err)

	_, err = mergeCodexModelsManifestBodies([][]byte{[]byte(`{`)})
	require.Error(t, err)

	_, err = mergeCodexModelsManifestBodies([][]byte{[]byte(`{}`), []byte(`{"models":{}`)})
	require.Error(t, err, "models 非数组必须报错")
}

func TestFetchPinnedCodexModelsManifestUsesOnlyPinnedAccounts(t *testing.T) {
	const groupID int64 = 91
	accounts := []Account{
		pinnedCodexTestAccount(1),
		pinnedCodexTestAccount(2),
		pinnedCodexTestAccount(3),
	}
	var mu sync.Mutex
	var calls []int64
	svc := newCodexModelsAPIKeyTestService(pinnedCodexUpstream(map[int64]string{
		1: `{"models":[{"slug":"scheduler-only"}]}`,
		2: `{"models":[{"slug":"model-a"}]}`,
		3: `{"models":[{"slug":"model-a"},{"slug":"model-c"}]}`,
	}, &calls, &mu))
	svc.accountRepo = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{groupID: accounts}}
	group := &Group{
		ID:       groupID,
		Platform: PlatformOpenAI,
		CodexModelsManifestConfig: GroupCodexModelsManifestConfig{
			Enabled:    true,
			AccountIDs: []int64{2, 3},
		},
	}

	manifest, account, err := svc.FetchPinnedCodexModelsManifest(context.Background(), group, "0.144.0")
	require.NoError(t, err)
	require.NotNil(t, account)
	require.Equal(t, int64(2), account.ID, "按配置顺序返回首个成功账号用于 ops 归因")
	require.Equal(t, []string{"model-a", "model-c"}, codexManifestModelSlugs(t, manifest.Body))
	require.Equal(t, codexModelsManifestBodyETag(manifest.Body), manifest.ETag)

	mu.Lock()
	got := append([]int64(nil), calls...)
	mu.Unlock()
	sort.Slice(got, func(i, j int) bool { return got[i] < got[j] })
	require.Equal(t, []int64{2, 3}, got, "固定账号模式不得调用调度器或非固定账号")
}

func TestFetchPinnedCodexModelsManifestSkipsUnusableButKeepsRateLimited(t *testing.T) {
	const groupID int64 = 92
	rateLimited := pinnedCodexTestAccount(2)
	reset := time.Now().Add(10 * time.Minute)
	rateLimited.RateLimitResetAt = &reset
	unschedulable := pinnedCodexTestAccount(3)
	unschedulable.Schedulable = false
	disabled := pinnedCodexTestAccount(4)
	disabled.Status = StatusDisabled
	normal := pinnedCodexTestAccount(5)

	var mu sync.Mutex
	var calls []int64
	svc := newCodexModelsAPIKeyTestService(pinnedCodexUpstream(map[int64]string{
		2: `{"models":[{"slug":"from-rate-limited"}]}`,
		5: `{"models":[{"slug":"model-five"}]}`,
	}, &calls, &mu))
	svc.accountRepo = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{
		groupID: {rateLimited, unschedulable, disabled, normal},
	}}
	group := &Group{
		ID:       groupID,
		Platform: PlatformOpenAI,
		CodexModelsManifestConfig: GroupCodexModelsManifestConfig{
			Enabled:    true,
			AccountIDs: []int64{2, 3, 4, 5, 99}, // 99 不在分组：跳过
		},
	}

	manifest, _, err := svc.FetchPinnedCodexModelsManifest(context.Background(), group, "0.144.0")
	require.NoError(t, err)
	require.Equal(t, []string{"from-rate-limited", "model-five"}, codexManifestModelSlugs(t, manifest.Body))

	mu.Lock()
	got := append([]int64(nil), calls...)
	mu.Unlock()
	sort.Slice(got, func(i, j int) bool { return got[i] < got[j] })
	require.Equal(t, []int64{2, 5}, got)
}

func TestFetchPinnedCodexModelsManifestNoUsableAccounts(t *testing.T) {
	const groupID int64 = 93
	unschedulable := pinnedCodexTestAccount(2)
	unschedulable.Schedulable = false
	var mu sync.Mutex
	var calls []int64
	svc := newCodexModelsAPIKeyTestService(pinnedCodexUpstream(nil, &calls, &mu))
	svc.accountRepo = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{groupID: {unschedulable}}}
	group := &Group{
		ID:       groupID,
		Platform: PlatformOpenAI,
		CodexModelsManifestConfig: GroupCodexModelsManifestConfig{
			Enabled:    true,
			AccountIDs: []int64{2},
		},
	}

	_, _, err := svc.FetchPinnedCodexModelsManifest(context.Background(), group, "0.144.0")
	require.ErrorIs(t, err, ErrNoPinnedCodexModelsAccounts)
	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, calls)
}

func TestFetchPinnedCodexModelsManifestAppliesGroupAliases(t *testing.T) {
	const groupID int64 = 94
	pinned := pinnedCodexTestAccount(2)
	pinned.Credentials["model_mapping"] = map[string]any{"pinned-alias-a": "gpt-5.5"}
	var mu sync.Mutex
	var calls []int64
	svc := newCodexModelsAPIKeyTestService(pinnedCodexUpstream(map[int64]string{
		2: `{"models":[{"slug":"gpt-5.5"}]}`,
	}, &calls, &mu))
	svc.accountRepo = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{groupID: {pinned}}}
	group := &Group{
		ID:       groupID,
		Platform: PlatformOpenAI,
		CodexModelsManifestConfig: GroupCodexModelsManifestConfig{
			Enabled:    true,
			AccountIDs: []int64{2},
		},
	}

	manifest, _, err := svc.FetchPinnedCodexModelsManifest(context.Background(), group, "0.144.0")
	require.NoError(t, err)
	require.NoError(t, svc.MergeGroupConfiguredCodexModels(context.Background(), group, manifest, ""))

	require.Equal(t, []string{"gpt-5.5", "pinned-alias-a"}, codexManifestModelSlugs(t, manifest.Body),
		"组内账号别名映射必须追加到固定账号清单")
	require.Equal(t, codexModelsManifestBodyETag(manifest.Body), manifest.ETag)
}
