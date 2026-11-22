//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Four official/legacy conflicts reach the upstream body unchanged in shape:
// official url wins, legacy image_url is dropped, and legacy-only entries are promoted to url.
func TestGrokT25OutboundOfficialURLWinsOverLegacyAcrossMediaFields(t *testing.T) {
	t.Setenv(xai.EnvAllowUnsafeURLOverrides, "true")
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name     string
		path     string
		endpoint GrokMediaEndpoint
		body     string
		wantBody string
		response string
	}{
		{
			name:     "images edits: image, images[0], and mask conflicts",
			path:     "/v1/images/edits",
			endpoint: GrokMediaEndpointImagesEdits,
			body: `{"model":"grok-imagine","prompt":"edit",` +
				`"image":{"url":"https://official.test/one","image_url":"https://legacy.test/one"},` +
				`"images":[{"url":"https://official.test/two","image_url":"https://legacy.test/two"}],` +
				`"mask":{"url":"https://official.test/mask","image_url":"https://legacy.test/mask"}}`,
			wantBody: `{"model":"grok-imagine-image-quality","prompt":"edit",` +
				`"image":{"url":"https://official.test/one"},` +
				`"images":[{"url":"https://official.test/two"}],` +
				`"mask":{"url":"https://official.test/mask"}}`,
			response: `{"data":[{"url":"https://images.test/out.png"}]}`,
		},
		{
			name:     "videos generations: reference_images[0] conflict",
			path:     "/v1/videos/generations",
			endpoint: GrokMediaEndpointVideosGenerations,
			body: `{"model":"grok-imagine-video-1.5","prompt":"animate",` +
				`"reference_images":[{"url":"https://official.test/ref","image_url":"https://legacy.test/ref"}]}`,
			wantBody: `{"model":"grok-imagine-video-1.5","prompt":"animate",` +
				`"reference_images":[{"url":"https://official.test/ref"}]}`,
			response: `{"request_id":"video-conflict-request"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
			c.Request.Header.Set("Content-Type", "application/json")

			account := &Account{
				ID:          67,
				Name:        "grok-t25-outbound",
				Platform:    PlatformGrok,
				Type:        AccountTypeAPIKey,
				Concurrency: 1,
				Credentials: map[string]any{
					"api_key":  "api-key",
					"base_url": "https://xai.test/v1",
				},
			}
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(tt.response)),
			}}
			svc := &OpenAIGatewayService{httpUpstream: upstream}

			_, err := svc.ForwardGrokMedia(context.Background(), c, account, tt.endpoint, "", []byte(tt.body), "application/json")
			require.NoError(t, err)
			require.NotNil(t, upstream.lastReq)
			require.JSONEq(t, tt.wantBody, string(upstream.lastBody))
		})
	}
}
