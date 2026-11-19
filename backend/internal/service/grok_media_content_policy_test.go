package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestGrokVideoContentStopsOnRedirectOrOversize(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		length  int64
		message string
	}{
		{"redirect", http.StatusFound, 0, "redirect is not allowed"},
		{"oversize", http.StatusOK, grokVideoContentMaxBytes + 1, "exceeds the download limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &grokMediaContentUpstreamStub{responses: []*http.Response{
				grokMediaContentStatusResponse(`{"status":"done","video":{"url":"https://vidgen.x.ai/fixture.mp4"}}`),
				{StatusCode: tc.status, ContentLength: tc.length, Header: http.Header{"Location": {"https://vidgen.x.ai/other-fixture.mp4"}}, Body: io.NopCloser(strings.NewReader("fixture"))},
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			c, rec := grokMediaContentTestContext(http.MethodGet, "/v1/videos/task-1/content", nil)
			result, err := svc.ForwardGrokMedia(context.Background(), c, grokMediaContentTestAccount(), GrokMediaEndpointVideoContent, "task-1", nil, "")
			require.ErrorContains(t, err, tc.message)
			require.Nil(t, result)
			require.Empty(t, rec.Body.String())
			require.Len(t, upstream.requests, 2)
			for _, req := range upstream.requests {
				_, deadline := req.Context().Deadline()
				require.True(t, deadline)
				require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
			}
		})
	}
}
