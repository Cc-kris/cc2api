//go:build unit

package service

// AC80 (V06 T33): "空图 502 换号且不计费 …（e8606315、e01ce90d）"
//
// A 2xx image response that delivers no image is an upstream failure: the
// caller must receive a failover-eligible 502 for the account, and because no
// OpenAIForwardResult is produced nothing downstream can bill it.

import (
	"bytes"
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

func ac80EmptyImageService(t *testing.T, endpoint GrokMediaEndpoint, body string) (*OpenAIGatewayService, *Account, *gin.Context, *httpUpstreamRecorder) {
	t.Helper()
	t.Setenv(xai.EnvAllowUnsafeURLOverrides, "true")
	gin.SetMode(gin.TestMode)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	requestBody := []byte(`{"model":"grok-imagine","prompt":"draw a cat"}`)
	path := "/v1/images/generations"
	if endpoint == GrokMediaEndpointImagesEdits {
		path = "/v1/images/edits"
	}
	c.Request = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(requestBody))
	c.Request.Header.Set("Content-Type", "application/json")

	account := &Account{
		ID:          62,
		Name:        "grok-empty-image",
		Platform:    PlatformGrok,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "synthetic-api-key",
			"base_url": "https://xai.test/v1",
		},
	}
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":   []string{"application/json"},
			"Xai-Request-Id": []string{"xai-empty-image-req"},
		},
		Body: io.NopCloser(strings.NewReader(body)),
	}}
	return &OpenAIGatewayService{httpUpstream: upstream}, account, c, upstream
}

func TestGrokMediaAC80EmptyImageIsFailover502AndUnbilled(t *testing.T) {
	cases := []struct {
		name     string
		endpoint GrokMediaEndpoint
		body     string
	}{
		{name: "empty data array", endpoint: GrokMediaEndpointImagesGenerations, body: `{"data":[]}`},
		{name: "null data", endpoint: GrokMediaEndpointImagesGenerations, body: `{"data":null}`},
		{name: "missing data", endpoint: GrokMediaEndpointImagesGenerations, body: `{"created":1700000000}`},
		{name: "entries without delivered bytes", endpoint: GrokMediaEndpointImagesGenerations, body: `{"data":[null,{},{"size":"1024x1024"},{"url":" "},{"b64_json":123}]}`},
		{name: "edits empty data", endpoint: GrokMediaEndpointImagesEdits, body: `{"data":[]}`},
	}

	for _, tc := range cases {
		svc, account, c, upstream := ac80EmptyImageService(t, tc.endpoint, tc.body)
		t.Run(tc.name, func(t *testing.T) {
			result, err := svc.ForwardGrokMedia(context.Background(), c, account, tc.endpoint, "", []byte(`{"model":"grok-imagine","prompt":"draw a cat"}`), "application/json")

			require.Nil(t, result, "no forward result means nothing can be billed")
			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.Equal(t, http.StatusBadGateway, failover.StatusCode)
			require.JSONEq(t, tc.body, string(failover.ResponseBody), "failover carries the upstream body verbatim")
			require.Equal(t, "xai-empty-image-req", failover.ResponseHeaders.Get("Xai-Request-Id"))
			require.NotNil(t, upstream.lastReq, "the account's upstream must have been attempted exactly once")
			require.Len(t, upstream.requests, 1)
		})
	}
}

func TestGrokMediaAC80DeliveredImageStillSucceeds(t *testing.T) {
	svc, account, c, _ := ac80EmptyImageService(t, GrokMediaEndpointImagesGenerations, `{"data":[{"url":"https://images.test/delivered.png","size":"1024x1024"}]}`)

	result, err := svc.ForwardGrokMedia(context.Background(), c, account, GrokMediaEndpointImagesGenerations, "", []byte(`{"model":"grok-imagine","prompt":"draw a cat"}`), "application/json")

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, result.ImageCount)
}
