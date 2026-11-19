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

func TestGrokVideoStatusRejectsAmbiguousFields(t *testing.T) {
	for _, body := range []string{
		`{"id":12,"status":"done"}`,
		`{"request_id":"task-1","request_id":"task-1"}`,
		`{"id":"task-1","id":"task-1"}`,
		`{"status":"done","status":"done"}`,
		`{"video":[],"status":"done"}`,
		`{"video":{},"video":{}}`,
		`{"video":{"url":[],"caption":"fixture"}}`,
		`{"video":{"url":"","url":""}}`,
		`{"video":{}} {"video":{}}`,
	} {
		t.Run(body, func(t *testing.T) {
			for _, endpoint := range []GrokMediaEndpoint{GrokMediaEndpointVideoStatus, GrokMediaEndpointVideoContent} {
				upstream := &grokMediaContentUpstreamStub{responses: []*http.Response{grokMediaContentStatusResponse(body)}}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
				c, rec := grokMediaContentTestContext(http.MethodGet, "/v1/videos/task-1", nil)
				result, err := svc.ForwardGrokMedia(context.Background(), c, grokMediaContentTestAccount(), endpoint, "task-1", nil, "")
				require.ErrorIs(t, err, errGrokVideoContentURL)
				require.Nil(t, result)
				require.Empty(t, rec.Body.String())
				require.Len(t, upstream.requests, 1)
			}
		})
	}
}

func TestGrokVideoStatusRewritesEscapedLocatorWithoutChangingOtherBytes(t *testing.T) {
	body := []byte(`{ "video" : { "url" : "https://vidgen.x.ai/fixture.mp4", "size":9007199254740993 }, "status":"done" }`)
	out, err := rewriteGrokVideoLocator(body, "task-1", "/v1/videos/task-1/content")
	require.NoError(t, err)
	require.Equal(t, strings.ReplaceAll(string(body), "https://vidgen.x.ai/fixture.mp4", "/v1/videos/task-1/content"), string(out))
}

func TestGrokVideoLengthlessStagingRejectsOverLimit(t *testing.T) {
	file, size, _, err := stageGrokVideoContent(context.Background(), strings.NewReader("sample"), 3)
	require.ErrorIs(t, err, errGrokVideoContentTooLarge)
	require.Nil(t, file)
	require.Zero(t, size)
}

func TestGrokVideoLengthlessStagingIsBoundedAndCancellable(t *testing.T) {
	ctx := context.Background()
	for i := 0; i < cap(grokVideoStagingSlots); i++ {
		_, _, cleanup, err := stageGrokVideoContent(ctx, strings.NewReader("fixture"), 16)
		require.NoError(t, err)
		t.Cleanup(cleanup)
	}
	_, _, _, err := stageGrokVideoContent(ctx, strings.NewReader("fixture"), 16)
	require.ErrorIs(t, err, errGrokVideoStagingBusy)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, _, _, err = stageGrokVideoContent(cancelled, strings.NewReader("fixture"), 16)
	require.ErrorIs(t, err, context.Canceled)
}
