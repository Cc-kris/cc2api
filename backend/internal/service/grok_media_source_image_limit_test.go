package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// multipartSourceImageBody builds an images/edits multipart body. Each name in
// imageFields becomes a file part with that form field name, and maskField (when
// non-empty) adds the mask file part.
func multipartSourceImageBody(t *testing.T, imageFields []string, maskField string) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	require.NoError(t, w.WriteField("model", "grok-imagine-image"))
	require.NoError(t, w.WriteField("prompt", "edit"))
	part := func(field, name string) {
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, field, name))
		h.Set("Content-Type", "image/png")
		pw, err := w.CreatePart(h)
		require.NoError(t, err)
		_, err = pw.Write([]byte("\x89PNG-fixture"))
		require.NoError(t, err)
	}
	for i, field := range imageFields {
		part(field, fmt.Sprintf("src-%d.png", i))
	}
	if maskField != "" {
		part(maskField, "mask.png")
	}
	require.NoError(t, w.Close())
	return w.FormDataContentType(), buf.Bytes()
}

func TestValidateGrokMediaSourceImageLimit(t *testing.T) {
	tests := []struct {
		name     string
		endpoint GrokMediaEndpoint
		body     func(t *testing.T) (string, []byte)
		wantErr  bool
		wantN    int
	}{
		{
			name:     "json three images accepted",
			endpoint: GrokMediaEndpointImagesEdits,
			body: func(*testing.T) (string, []byte) {
				return "application/json", []byte(`{"model":"grok-imagine-image","prompt":"e","images":[{"url":"https://example.com/1.png"},{"url":"https://example.com/2.png"},{"url":"https://example.com/3.png"}]}`)
			},
		},
		{
			name:     "json four images rejected",
			endpoint: GrokMediaEndpointImagesEdits,
			body: func(*testing.T) (string, []byte) {
				return "application/json", []byte(`{"model":"grok-imagine-image","prompt":"e","images":[{"url":"https://example.com/1.png"},{"url":"https://example.com/2.png"},{"url":"https://example.com/3.png"},{"url":"https://example.com/4.png"}]}`)
			},
			wantErr: true,
			wantN:   4,
		},
		{
			name:     "json three images plus mask accepted",
			endpoint: GrokMediaEndpointImagesEdits,
			body: func(*testing.T) (string, []byte) {
				return "application/json", []byte(`{"model":"grok-imagine-image","prompt":"e","images":[{"url":"https://example.com/1.png"},{"url":"https://example.com/2.png"},{"url":"https://example.com/3.png"}],"mask":{"url":"https://example.com/mask.png"}}`)
			},
		},
		{
			name:     "multipart three uploads plus mask accepted",
			endpoint: GrokMediaEndpointImagesEdits,
			body: func(t *testing.T) (string, []byte) {
				return multipartSourceImageBody(t, []string{"image[]", "image[]", "image[]"}, "mask")
			},
		},
		{
			name:     "multipart four uploads rejected",
			endpoint: GrokMediaEndpointImagesEdits,
			body: func(t *testing.T) (string, []byte) {
				return multipartSourceImageBody(t, []string{"image[]", "image[]", "image[]", "image[]"}, "")
			},
			wantErr: true,
			wantN:   4,
		},
		{
			name:     "multipart four uploads plus mask rejected",
			endpoint: GrokMediaEndpointImagesEdits,
			body: func(t *testing.T) (string, []byte) {
				return multipartSourceImageBody(t, []string{"image[]", "image[]", "image[]", "image[]"}, "mask")
			},
			wantErr: true,
			wantN:   4,
		},
		{
			name:     "mixed url and upload totaling four rejected",
			endpoint: GrokMediaEndpointImagesEdits,
			body: func(t *testing.T) (string, []byte) {
				// Two URL sources as text fields plus two uploads totals four source images.
				var buf bytes.Buffer
				w := multipart.NewWriter(&buf)
				require.NoError(t, w.SetBoundary("mixedfixtureboundary"))
				require.NoError(t, w.WriteField("model", "grok-imagine-image"))
				require.NoError(t, w.WriteField("prompt", "edit"))
				require.NoError(t, w.WriteField("image", "https://example.com/url-1.png"))
				require.NoError(t, w.WriteField("image", "https://example.com/url-2.png"))
				for i := 0; i < 2; i++ {
					h := make(textproto.MIMEHeader)
					h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="image[]"; filename="up-%d.png"`, i))
					h.Set("Content-Type", "image/png")
					pw, err := w.CreatePart(h)
					require.NoError(t, err)
					_, err = pw.Write([]byte("\x89PNG-fixture"))
					require.NoError(t, err)
				}
				require.NoError(t, w.Close())
				return "multipart/form-data; boundary=mixedfixtureboundary", buf.Bytes()
			},
			wantErr: true,
			wantN:   4,
		},
		{
			name:     "generations endpoint ignores count",
			endpoint: GrokMediaEndpointImagesGenerations,
			body: func(*testing.T) (string, []byte) {
				return "application/json", []byte(`{"model":"grok-imagine-image","prompt":"g","images":["https://example.com/1.png","https://example.com/2.png","https://example.com/3.png","https://example.com/4.png"]}`)
			},
		},
		{
			name:     "video endpoint ignores count",
			endpoint: GrokMediaEndpointVideosGenerations,
			body: func(*testing.T) (string, []byte) {
				return "application/json", []byte(`{"model":"grok-imagine-video","prompt":"v","reference_images":["https://example.com/1.png","https://example.com/2.png","https://example.com/3.png","https://example.com/4.png"]}`)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ct, body := tt.body(t)
			info := ParseGrokMediaRequest(ct, body)
			err := ValidateGrokMediaSourceImageLimit(tt.endpoint, info)
			if !tt.wantErr {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.True(t, errors.Is(err, ErrGrokMediaTooManySourceImages))
			require.Contains(t, err.Error(), fmt.Sprintf("count=%d limit=3", tt.wantN))
		})
	}
}

func TestForwardGrokMediaImageEditRejectsFourSourceImagesBeforeUpstream(t *testing.T) {
	t.Setenv(xai.EnvAllowUnsafeURLOverrides, "true")
	gin.SetMode(gin.TestMode)

	account := &Account{
		ID: 81, Name: "grok", Platform: PlatformGrok, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "api-key", "base_url": "https://xai.test/v1"},
	}
	jsonBody := []byte(`{"model":"grok-imagine-image","prompt":"e","images":[{"url":"https://example.com/1.png"},{"url":"https://example.com/2.png"},{"url":"https://example.com/3.png"},{"url":"https://example.com/4.png"}]}`)
	multipartCT, multipartBody := multipartSourceImageBody(t, []string{"image[]", "image[]", "image[]", "image[]"}, "mask")

	for _, tt := range []struct {
		name, contentType string
		body              []byte
	}{
		{"json four images", "application/json", jsonBody},
		{"multipart four uploads plus mask", multipartCT, multipartBody},
	} {
		t.Run(tt.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewReader(tt.body))
			c.Request.Header.Set("Content-Type", tt.contentType)

			// Synthetic in-process upstream: the recorder is never a listener and makes no connection.
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"data":[]}`)),
			}}
			svc := &OpenAIGatewayService{httpUpstream: upstream}

			result, err := svc.ForwardGrokMedia(context.Background(), c, account, GrokMediaEndpointImagesEdits, "", tt.body, tt.contentType)
			require.Nil(t, result)
			require.Error(t, err)
			require.True(t, errors.Is(err, ErrGrokMediaTooManySourceImages))
			require.Empty(t, upstream.requests, "a rejected edit must not reach the upstream")
			require.Nil(t, upstream.lastReq)
		})
	}
}

func TestForwardGrokMediaImageEditThreeImagesPlusMaskForwardsOnce(t *testing.T) {
	t.Setenv(xai.EnvAllowUnsafeURLOverrides, "true")
	gin.SetMode(gin.TestMode)

	account := &Account{
		ID: 82, Name: "grok", Platform: PlatformGrok, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "api-key", "base_url": "https://xai.test/v1"},
	}
	body := []byte(`{"model":"grok-imagine-image","prompt":"e","images":[{"url":"https://example.com/1.png"},{"url":"https://example.com/2.png"},{"url":"https://example.com/3.png"}],"mask":{"url":"https://example.com/mask.png"}}`)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"data":[{"url":"https://images.test/fixture.png","size":"1024x1024"}]}`)),
	}}
	svc := &OpenAIGatewayService{httpUpstream: upstream}

	_, err := svc.ForwardGrokMedia(context.Background(), c, account, GrokMediaEndpointImagesEdits, "", body, "application/json")
	require.NoError(t, err)
	require.Len(t, upstream.requests, 1, "exactly one upstream request")
	require.Equal(t, "https://xai.test/v1/images/edits", upstream.lastReq.URL.String())
	require.Equal(t, int64(3), gjson.GetBytes(upstream.lastBody, "images.#").Int())
	require.True(t, gjson.GetBytes(upstream.lastBody, "mask").Exists(), "mask must still be forwarded")
}
