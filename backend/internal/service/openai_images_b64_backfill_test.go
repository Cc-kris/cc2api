package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// b64BackfillPNGBytes 的字节足以让嗅探判定为 image/png。
var b64BackfillPNGBytes = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}

type codexImageRedirectRoundTripperStub struct {
	location string
	calls    int
}

func (s *codexImageRedirectRoundTripperStub) RoundTrip(req *http.Request) (*http.Response, error) {
	s.calls++
	return &http.Response{
		StatusCode: http.StatusFound,
		Header:     http.Header{"Location": []string{s.location}},
		Body:       io.NopCloser(bytes.NewReader(nil)),
		Request:    req,
	}, nil
}

func b64BackfillAccount(enabled bool) *Account {
	account := &Account{
		ID:       7,
		Name:     "openai-apikey",
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": "https://relay.example.com/v1",
		},
	}
	if enabled {
		account.Extra = map[string]any{AccountExtraImagesURLToB64JSON: true}
	}
	return account
}

func TestImagesURLToB64JSONEnabled(t *testing.T) {
	require.False(t, ImagesURLToB64JSONEnabled(nil))
	require.False(t, ImagesURLToB64JSONEnabled(&Account{}))
	require.False(t, ImagesURLToB64JSONEnabled(&Account{Extra: map[string]any{AccountExtraImagesURLToB64JSON: "true"}}))
	require.False(t, ImagesURLToB64JSONEnabled(&Account{Extra: map[string]any{AccountExtraImagesURLToB64JSON: false}}))
	require.True(t, ImagesURLToB64JSONEnabled(&Account{Extra: map[string]any{AccountExtraImagesURLToB64JSON: true}}))
}

func TestBackfillOpenAIImagesB64JSON(t *testing.T) {
	wantB64 := base64.StdEncoding.EncodeToString(b64BackfillPNGBytes)
	downloadErr := context.DeadlineExceeded

	tests := []struct {
		name          string
		enabled       bool
		parsed        *OpenAIImagesRequest
		body          string
		downloadErr   error
		wantB64       []string
		wantDownloads int
	}{
		{
			name:          "开关关闭时原样返回",
			enabled:       false,
			body:          `{"created":1,"data":[{"url":"https://cdn.example.com/a.png"}]}`,
			wantB64:       []string{""},
			wantDownloads: 0,
		},
		{
			name:          "缺少 b64_json 且有 url 时下载回填并保留 url",
			enabled:       true,
			body:          `{"created":1,"data":[{"url":"https://cdn.example.com/a.png","revised_prompt":"a cat"}]}`,
			wantB64:       []string{wantB64},
			wantDownloads: 1,
		},
		{
			name:          "b64_json 为空串时同样回填",
			enabled:       true,
			body:          `{"created":1,"data":[{"b64_json":"","url":"https://cdn.example.com/a.png"}]}`,
			wantB64:       []string{wantB64},
			wantDownloads: 1,
		},
		{
			name:          "b64_json 已有值时不下载",
			enabled:       true,
			body:          `{"created":1,"data":[{"b64_json":"aW1n","url":"https://cdn.example.com/a.png"}]}`,
			wantB64:       []string{"aW1n"},
			wantDownloads: 0,
		},
		{
			name:          "多项混合时只回填缺失项",
			enabled:       true,
			body:          `{"created":1,"data":[{"b64_json":"aW1n"},{"url":"https://cdn.example.com/b.png"},{"revised_prompt":"none"}]}`,
			wantB64:       []string{"aW1n", wantB64, ""},
			wantDownloads: 1,
		},
		{
			name:          "data URL 直接取载荷不下载",
			enabled:       true,
			body:          `{"created":1,"data":[{"url":"data:image/png;base64,` + wantB64 + `"}]}`,
			wantB64:       []string{wantB64},
			wantDownloads: 0,
		},
		{
			name:          "客户端显式要求 url 时不回填",
			enabled:       true,
			parsed:        &OpenAIImagesRequest{ResponseFormat: "url"},
			body:          `{"created":1,"data":[{"url":"https://cdn.example.com/a.png"}]}`,
			wantB64:       []string{""},
			wantDownloads: 0,
		},
		{
			name:          "下载失败时保留原样",
			enabled:       true,
			body:          `{"created":1,"data":[{"url":"https://cdn.example.com/a.png"}]}`,
			downloadErr:   downloadErr,
			wantB64:       []string{""},
			wantDownloads: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			downloads := 0
			svc := &OpenAIGatewayService{
				cfg: &config.Config{},
				codexImageDownloader: func(_ context.Context, rawURL string) ([]byte, error) {
					downloads++
					require.True(t, strings.HasPrefix(rawURL, "https://cdn.example.com/"), "unexpected url=%s", rawURL)
					if tt.downloadErr != nil {
						return nil, tt.downloadErr
					}
					return b64BackfillPNGBytes, nil
				},
			}
			got := svc.backfillOpenAIImagesB64JSON(context.Background(), b64BackfillAccount(tt.enabled), tt.parsed, []byte(tt.body))
			require.True(t, gjson.ValidBytes(got))
			items := gjson.GetBytes(got, "data").Array()
			require.Len(t, items, len(tt.wantB64))
			for i, want := range tt.wantB64 {
				require.Equal(t, want, items[i].Get("b64_json").String(), "data.%d.b64_json", i)
			}
			require.Equal(t, tt.wantDownloads, downloads)
			// 除 b64_json 外的字段必须原样保留。
			original := gjson.Parse(tt.body)
			original.Get("data").ForEach(func(key, item gjson.Result) bool {
				item.ForEach(func(field, value gjson.Result) bool {
					if field.String() == "b64_json" {
						return true
					}
					require.Equal(t, value.Raw, gjson.GetBytes(got, "data."+key.String()+"."+field.String()).Raw)
					return true
				})
				return true
			})
			require.Equal(t, original.Get("created").Raw, gjson.GetBytes(got, "created").Raw)
		})
	}
}

// TestBackfillOpenAIImagesB64JSON_RejectsPrivateHosts 走真实的共享下载器（与 L10 同一个），
// 公网 IP 字面量避免 DNS 解析，Transport 换成桩，不发真实网络请求。
func TestBackfillOpenAIImagesB64JSON_RejectsPrivateHosts(t *testing.T) {
	original := defaultCodexImageDownloadHTTPClient
	t.Cleanup(func() { defaultCodexImageDownloadHTTPClient = original })

	stub := &codexImageDownloadRoundTripperStub{contentType: "image/png", body: b64BackfillPNGBytes}
	defaultCodexImageDownloadHTTPClient = &http.Client{Transport: stub}
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	account := b64BackfillAccount(true)

	for _, rawURL := range []string{
		"https://localhost:8080/api/v1/admin/accounts",
		"https://Foo.LocalHost/a.png",
		"https://127.0.0.1:8080/a.png",
		"https://[::1]:8080/a.png",
		"https://10.0.0.5/a.png",
		"https://172.16.0.9:9000/bucket/a.png",
		"https://192.168.1.10:9000/bucket/a.png",
		"https://169.254.169.254/latest/meta-data/",
		"https://0.0.0.0:8080/a.png",
		"https://[fe80::1]/a.png",
		"https://[::ffff:127.0.0.1]/a.png",
		"http://127.0.0.1:8080/a.png",
		"ftp://cdn.example.com/a.png",
	} {
		body := `{"created":1,"data":[{"url":"` + rawURL + `"}]}`
		got := svc.backfillOpenAIImagesB64JSON(context.Background(), account, nil, []byte(body))
		require.Equal(t, body, string(got), "url=%s", rawURL)
	}
	require.Zero(t, stub.calls, "private destinations must never be requested")

	// 同一配置下公网 IP 字面量照常下载，证明判定依据是目的地而非一律拒绝。
	got := svc.backfillOpenAIImagesB64JSON(context.Background(), account, nil, []byte(`{"created":1,"data":[{"url":"https://93.184.216.34/a.png"}]}`))
	require.Equal(t, base64.StdEncoding.EncodeToString(b64BackfillPNGBytes), gjson.GetBytes(got, "data.0.b64_json").String())
	require.Equal(t, 1, stub.calls)
}

func TestBackfillOpenAIImagesB64JSON_RejectsNonImageContentAndOversize(t *testing.T) {
	original := defaultCodexImageDownloadHTTPClient
	t.Cleanup(func() { defaultCodexImageDownloadHTTPClient = original })

	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	account := b64BackfillAccount(true)
	const imageURL = "https://93.184.216.34/generated.png"

	for name, body := range map[string][]byte{
		"html": []byte("<!doctype html><html><body>login required</body></html>"),
		"svg":  []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`),
		"json": []byte(`{"error":"unauthorized"}`),
	} {
		t.Run("reject_"+name, func(t *testing.T) {
			stub := &codexImageDownloadRoundTripperStub{contentType: "image/png", body: body}
			defaultCodexImageDownloadHTTPClient = &http.Client{Transport: stub}
			requestBody := `{"created":1,"data":[{"url":"` + imageURL + `"}]}`
			got := svc.backfillOpenAIImagesB64JSON(context.Background(), account, nil, []byte(requestBody))
			require.Equal(t, requestBody, string(got))
			require.Equal(t, 1, stub.calls)
		})
	}

	t.Run("reject_oversize", func(t *testing.T) {
		stub := &codexImageDownloadRoundTripperStub{
			contentType: "image/png",
			body:        append(append([]byte(nil), b64BackfillPNGBytes...), make([]byte, 30<<20)...),
		}
		defaultCodexImageDownloadHTTPClient = &http.Client{Transport: stub}
		requestBody := `{"created":1,"data":[{"url":"` + imageURL + `"}]}`
		got := svc.backfillOpenAIImagesB64JSON(context.Background(), account, nil, []byte(requestBody))
		require.Equal(t, requestBody, string(got))
		require.Equal(t, 1, stub.calls)
	})
}

func TestBackfillOpenAIImagesB64JSON_ValidatesRedirectHops(t *testing.T) {
	original := defaultCodexImageDownloadHTTPClient
	t.Cleanup(func() { defaultCodexImageDownloadHTTPClient = original })

	stub := &codexImageRedirectRoundTripperStub{location: "https://127.0.0.1/private.png"}
	defaultCodexImageDownloadHTTPClient = &http.Client{
		Transport:     stub,
		CheckRedirect: checkCodexImageDownloadRedirect,
	}
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	account := b64BackfillAccount(true)

	requestBody := `{"created":1,"data":[{"url":"https://93.184.216.34/redirect.png"}]}`
	got := svc.backfillOpenAIImagesB64JSON(context.Background(), account, nil, []byte(requestBody))
	require.Equal(t, requestBody, string(got))
	require.Equal(t, 1, stub.calls, "redirect target must not be requested")
}

func TestBackfillOpenAIImagesB64JSON_NonObjectBodies(t *testing.T) {
	svc := &OpenAIGatewayService{
		cfg: &config.Config{},
		codexImageDownloader: func(context.Context, string) ([]byte, error) {
			t.Fatal("must not download for malformed bodies")
			return nil, nil
		},
	}
	account := b64BackfillAccount(true)

	for _, body := range []string{``, `not json`, `{"created":1}`, `{"created":1,"data":{}}`, `{"created":1,"data":[]}`, `{"created":1,"data":["x"]}`} {
		got := svc.backfillOpenAIImagesB64JSON(context.Background(), account, nil, []byte(body))
		require.Equal(t, body, string(got), "body=%q", body)
	}
}

func TestOpenAIGatewayServiceForwardImages_APIKeyBackfillsB64JSONFromURL(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"gpt-image-2","prompt":"draw a cat","size":"1024x1024"}`)

	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	c.Set("api_key", &APIKey{ID: 42})

	upstream := &httpUpstreamRecorder{
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Type": []string{"application/json"},
				"X-Request-Id": []string{"req_img_url"},
			},
			Body: io.NopCloser(strings.NewReader(
				`{"created":1710000000,"data":[{"url":"https://cdn.example.com/cat.png","revised_prompt":"a cat"}],"usage":{"input_tokens":10,"output_tokens":20}}`,
			)),
		},
	}
	downloads := 0
	svc := &OpenAIGatewayService{
		cfg:          &config.Config{},
		httpUpstream: upstream,
		codexImageDownloader: func(_ context.Context, rawURL string) ([]byte, error) {
			downloads++
			require.Equal(t, "https://cdn.example.com/cat.png", rawURL)
			return b64BackfillPNGBytes, nil
		},
	}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)

	result, err := svc.ForwardImages(context.Background(), c, b64BackfillAccount(true), body, parsed, "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, result.ImageCount)
	require.False(t, result.Stream)

	require.Len(t, upstream.requests, 1)
	require.Equal(t, http.MethodPost, upstream.requests[0].Method)
	require.Equal(t, "https://relay.example.com/v1/images/generations", upstream.requests[0].URL.String())
	require.Equal(t, 1, downloads)

	require.Equal(t, http.StatusOK, rec.Code)
	wantB64 := base64.StdEncoding.EncodeToString(b64BackfillPNGBytes)
	require.Equal(t, wantB64, gjson.Get(rec.Body.String(), "data.0.b64_json").String())
	// 回填只补 b64_json，url 与其余字段原样保留。
	require.Equal(t, "https://cdn.example.com/cat.png", gjson.Get(rec.Body.String(), "data.0.url").String())
	require.Equal(t, "a cat", gjson.Get(rec.Body.String(), "data.0.revised_prompt").String())
	require.Equal(t, int64(1710000000), gjson.Get(rec.Body.String(), "created").Int())
}

func TestOpenAIGatewayServiceForwardImages_APIKeyLeavesURLOnlyResponseWhenDisabled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"gpt-image-2","prompt":"draw a cat","size":"1024x1024"}`)

	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	c.Set("api_key", &APIKey{ID: 42})

	upstreamBody := `{"created":1710000000,"data":[{"url":"https://cdn.example.com/cat.png"}]}`
	upstream := &httpUpstreamRecorder{
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(upstreamBody)),
		},
	}
	svc := &OpenAIGatewayService{
		cfg:          &config.Config{},
		httpUpstream: upstream,
		codexImageDownloader: func(context.Context, string) ([]byte, error) {
			t.Fatal("must not download when the account switch is off")
			return nil, nil
		},
	}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)

	result, err := svc.ForwardImages(context.Background(), c, b64BackfillAccount(false), body, parsed, "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, result.ImageCount)

	require.Len(t, upstream.requests, 1)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, upstreamBody, rec.Body.String())
}

// TestOpenAIGatewayServiceForwardImages_BackfillAndCodexShareSingleDownload 锁定
// “回填与 L10 共用下载器”：Codex 客户端 + 开关同时生效时，同一个 url 只下载一次，
// 回填的结果被 L10 规范化直接复用。
func TestOpenAIGatewayServiceForwardImages_BackfillAndCodexShareSingleDownload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"gpt-image-2","prompt":"draw a cat"}`)

	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Codex Desktop/0.144.2")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	SetCodexImageResponseAdapterEnabled(c, true)

	upstream := &httpUpstreamRecorder{
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"data":[{"url":"https://cdn.example.com/cat.png"}]}`)),
		},
	}
	downloads := 0
	svc := &OpenAIGatewayService{
		cfg:          &config.Config{},
		httpUpstream: upstream,
		codexImageDownloader: func(_ context.Context, rawURL string) ([]byte, error) {
			downloads++
			require.Equal(t, "https://cdn.example.com/cat.png", rawURL)
			return b64BackfillPNGBytes, nil
		},
	}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)

	result, err := svc.ForwardImages(context.Background(), c, b64BackfillAccount(true), body, parsed, "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, result.ImageCount)
	require.Equal(t, 1, downloads, "the shared downloader must be used exactly once")

	require.NotEmpty(t, gjson.Get(rec.Body.String(), "data.0.b64_json").String())
	require.False(t, gjson.Get(rec.Body.String(), "data.0.url").Exists())
}
