//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type grokTestModesTransport struct {
	HTTPUpstream
	do func(*http.Request, string, int64) (*http.Response, error)
}

func (t grokTestModesTransport) Do(req *http.Request, proxy string, id int64, _ int) (*http.Response, error) {
	return t.do(req, proxy, id)
}

func grokTestModeReply(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
}

func grokTestModeContext(t *testing.T, ctx context.Context) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	r := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(r)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/admin/accounts/1/test", nil)
	return c, r
}

func grokTestModeAccount() *Account {
	return &Account{ID: 1, Platform: PlatformGrok, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"api_key": "fixture-account-secret", "model_mapping": map[string]any{"grok-imagine-image-quality": "mapped-image"},
	}}
}

func grokTestPNG(t *testing.T, size int) string {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, image.NewRGBA(image.Rect(0, 0, size, size))))
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

func TestAccountTestServiceGrokModesTextImageSearch(t *testing.T) {
	pngBase64 := grokTestPNG(t, 8)
	imageURL := "data:image/png;base64," + pngBase64
	for _, tc := range []struct {
		mode, path, payloadField, payloadWant, body, result string
		opts                                                AccountTestOptions
	}{
		{"text", "/v1/responses", "input", "synthetic test prompt", "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello fixture-account-\"}\n\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"secret\"}\n\ndata: {\"type\":\"response.completed\"}\n", "hello [redacted]", AccountTestOptions{}},
		{"image", "/v1/images/generations", "model", "mapped-image", `{"data":[{"b64_json":"` + pngBase64 + `","mime_type":"text/html"}]}`, imageURL, AccountTestOptions{}},
		{"image", "/v1/images/edits", "image.url", imageURL, `{"data":[{"b64_json":"` + pngBase64 + `"}]}`, imageURL, AccountTestOptions{ImageDataURL: imageURL}},
		{"search", "/v1/responses", "tools.0.type", "web_search", `{"status":"completed","error":null,"output":[{"type":"web_search_call","status":"completed"},{"type":"message","content":[{"type":"output_text","text":"search fixture result"}]}]}`, "search fixture result", AccountTestOptions{}},
	} {
		t.Run(tc.mode+tc.path, func(t *testing.T) {
			account := grokTestModeAccount()
			calls := 0
			s := &AccountTestService{httpUpstream: grokTestModesTransport{do: func(req *http.Request, proxy string, id int64) (*http.Response, error) {
				calls++
				require.Equal(t, account.ID, id)
				require.Equal(t, "api.x.ai", req.URL.Host)
				require.Equal(t, tc.path, req.URL.Path)
				require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
				_, deadline := req.Context().Deadline()
				require.True(t, deadline)
				require.Equal(t, "Bearer fixture-account-secret", req.Header.Get("Authorization"))
				payload, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				require.Equal(t, tc.payloadWant, gjson.GetBytes(payload, tc.payloadField).String())
				if tc.mode == "image" {
					require.Equal(t, "b64_json", gjson.GetBytes(payload, "response_format").String())
				}
				return grokTestModeReply(http.StatusOK, tc.body), nil
			}}}
			c, r := grokTestModeContext(t, context.Background())
			require.NoError(t, s.testGrokAccountMode(c, account, "", "synthetic test prompt", tc.mode, tc.opts))
			require.Equal(t, 1, calls)
			require.Contains(t, r.Body.String(), tc.result)
			require.Contains(t, r.Body.String(), `"type":"test_complete"`)
			require.NotContains(t, r.Body.String(), "fixture-account-secret")
			require.NotContains(t, r.Body.String(), "text/html")
			require.Equal(t, "no-store", r.Header().Get("Cache-Control"))
		})
	}
}

func TestAccountTestServiceGrokModesRejectsUnsupportedInputsBeforeTransport(t *testing.T) {
	s := &AccountTestService{httpUpstream: grokTestModesTransport{do: func(*http.Request, string, int64) (*http.Response, error) {
		t.Fatal("invalid input reached upstream")
		return nil, nil
	}}}
	for _, tc := range []struct {
		mode string
		opts AccountTestOptions
	}{
		{"tts", AccountTestOptions{}}, {"stt", AccountTestOptions{}}, {"realtime", AccountTestOptions{}},
		{"text", AccountTestOptions{AudioDataURL: "fixture"}},
		{"video", AccountTestOptions{VideoUploadURL: "https://upload.example.test/fixture"}},
		{"image", AccountTestOptions{ImageDataURL: "https://image.example.test/fixture"}},
		{"image", AccountTestOptions{ImageDataURL: "data:image/svg+xml;base64,PHN2Zy8+"}},
		{"image", AccountTestOptions{ImageDataURL: "data:image/png;base64," + grokTestPNG(t, 7)}},
		{"image", AccountTestOptions{ImageDataURL: "data:image/jpeg;base64," + grokTestPNG(t, 8)}},
		{"image", AccountTestOptions{ImageDataURL: "data:image/png;base64," + strings.Repeat("A", base64.StdEncoding.EncodedLen(grokTestImageLimit)+4)}},
	} {
		c, r := grokTestModeContext(t, context.Background())
		require.Error(t, s.testGrokAccountMode(c, grokTestModeAccount(), "", "", tc.mode, tc.opts))
		require.Contains(t, r.Body.String(), `"type":"error"`)
		require.NotContains(t, r.Body.String(), `"type":"test_complete"`)
		require.NotContains(t, r.Body.String(), "example.test")
	}
}

func TestAccountTestServiceGrokModesVideoApprovedPreview(t *testing.T) {
	const mp4 = "\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"
	require.Equal(t, "video/mp4", http.DetectContentType([]byte(mp4)))
	for _, tc := range []struct {
		name, locator, host, path, auth string
	}{
		{"signed", "https://vidgen.x.ai/fixture.mp4?sig=opaque-secret", "vidgen.x.ai", "/fixture.mp4", ""},
		{"relay", "/v1/videos/task-1/content", "api.x.ai", "/v1/videos/task-1/content", "Bearer fixture-account-secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := grokTestModeAccount()
			var calls int
			s := &AccountTestService{httpUpstream: grokTestModesTransport{do: func(req *http.Request, proxy string, id int64) (*http.Response, error) {
				calls++
				require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
				require.Equal(t, account.ID, id)
				if calls < 4 {
					require.Equal(t, "api.x.ai", req.URL.Host)
					require.Equal(t, "Bearer fixture-account-secret", req.Header.Get("Authorization"))
				}
				switch calls {
				case 1:
					require.Equal(t, http.MethodPost, req.Method)
					require.Equal(t, "/v1/videos/generations", req.URL.Path)
					return grokTestModeReply(http.StatusAccepted, `{"request_id":"task-1"}`), nil
				case 2:
					require.Equal(t, "/v1/videos/task-1", req.URL.Path)
					return grokTestModeReply(http.StatusOK, `{"status":"pending"}`), nil
				case 3:
					require.Equal(t, "/v1/videos/task-1", req.URL.Path)
					response, err := json.Marshal(map[string]any{"status": "done", "video": map[string]string{"url": tc.locator}})
					require.NoError(t, err)
					return grokTestModeReply(http.StatusOK, string(response)), nil
				case 4:
					require.Equal(t, tc.host, req.URL.Host)
					require.Equal(t, tc.path, req.URL.Path)
					require.Equal(t, tc.auth, req.Header.Get("Authorization"))
					return grokTestModeReply(http.StatusOK, mp4), nil
				default:
					t.Fatal("unexpected extra request")
					return nil, nil
				}
			}}}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			c, r := grokTestModeContext(t, ctx)
			require.NoError(t, s.runGrokTestVideo(c, ctx, account, "fixture-account-secret", "", "", "", 0))
			require.Equal(t, 4, calls)
			require.Contains(t, r.Body.String(), `"status":"pending"`)
			require.Contains(t, r.Body.String(), `"video_url":"data:video/mp4;base64,`+base64.StdEncoding.EncodeToString([]byte(mp4))+`"`)
			require.NotContains(t, r.Body.String(), "opaque-secret")
			require.NotContains(t, r.Body.String(), "vidgen.x.ai")
		})
	}
}

func TestAccountTestServiceGrokModesVideoPollLimitAndUnsafeResult(t *testing.T) {
	for _, tc := range []struct {
		name  string
		body  string
		want  string
		polls int
	}{
		{"bounded", `{"status":"pending"}`, "poll limit", grokTestPollLimit},
		{"wrong origin", `{"status":"done","video":{"url":"https://media.example.test/fixture.mp4"}}`, "unsupported preview", 1},
		{"ambiguous locator", `{"status":"done","video":{"url":"","url":""}}`, "unsupported preview", 1},
		{"missing locator", `{"status":"done","video":{}}`, "did not return a preview", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := &AccountTestService{httpUpstream: grokTestModesTransport{do: func(req *http.Request, _ string, id int64) (*http.Response, error) {
				calls++
				if req.Method == http.MethodPost {
					return grokTestModeReply(http.StatusAccepted, `{"request_id":"task-1"}`), nil
				}
				require.Equal(t, "api.x.ai", req.URL.Host)
				require.Equal(t, "/v1/videos/task-1", req.URL.Path)
				return grokTestModeReply(http.StatusOK, tc.body), nil
			}}}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			c, r := grokTestModeContext(t, ctx)
			require.ErrorContains(t, s.runGrokTestVideo(c, ctx, grokTestModeAccount(), "fixture", "", "", "", 0), tc.want)
			require.Equal(t, tc.polls+1, calls)
			require.NotContains(t, r.Body.String(), "example.test")
			require.NotContains(t, r.Body.String(), "video_url")
		})
	}
}
