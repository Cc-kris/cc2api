package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type grokMediaFixtureReadFunc func([]byte) (int, error)

func (f grokMediaFixtureReadFunc) Read(p []byte) (int, error) { return f(p) }

func TestGrokT33MediaReadIntervalUsesEndpointConfig(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{
		StreamDataIntervalTimeout: 30, ImageStreamDataIntervalTimeout: 60,
	}}}
	require.Equal(t, 60*time.Second, svc.grokMediaReadInterval(GrokMediaEndpointImagesGenerations))
	require.Equal(t, 60*time.Second, svc.grokMediaReadInterval(GrokMediaEndpointImagesEdits))
	require.Equal(t, 30*time.Second, svc.grokMediaReadInterval(GrokMediaEndpointVideoStatus))
	require.Equal(t, 30*time.Second, svc.grokMediaReadInterval(GrokMediaEndpointVideoContent))
	var disabled OpenAIGatewayService
	require.Zero(t, disabled.grokMediaReadInterval(GrokMediaEndpointVideoContent))
}

func TestGrokT33VideoReadTimeoutDoesNotCommitEmptySuccess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		length int64
		first  string
		commit bool
	}{
		{"known length stalls before first byte", 5, "", false},
		{"unknown length stalls while staging", -1, "a", false},
		{"known length stalls after first chunk", 5, "a", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, stop := context.WithTimeout(context.Background(), 2*time.Second)
			defer stop()
			ctx, cancel := context.WithCancelCause(parent)
			defer cancel(nil)
			body := grokMediaFixtureReadFunc(func([]byte) (int, error) {
				<-ctx.Done()
				return 0, ctx.Err()
			})
			reader := grokMediaReadBody(ctx, cancel, io.MultiReader(strings.NewReader(tc.first), body), 25*time.Millisecond)
			c, rec := grokMediaContentTestContext(http.MethodGet, "/v1/videos/task-fixture/content", nil)
			written, err := writeGrokMediaContentResponse(ctx, c, &http.Response{StatusCode: http.StatusOK, ContentLength: tc.length, Body: io.NopCloser(reader)})
			require.Error(t, err)
			require.ErrorIs(t, context.Cause(ctx), errGrokMediaReadTimeout)
			require.Equal(t, tc.commit, IsResponseCommitted(c))
			if tc.commit {
				require.EqualValues(t, len(tc.first), written)
				require.Equal(t, tc.first, rec.Body.String())
			} else {
				require.Zero(t, written)
				require.Empty(t, rec.Body.String())
			}
		})
	}
}

type grokMediaReadTimeoutUpstream struct {
	grokMediaContentUpstreamStub
	readContext context.Context
}

func (s *grokMediaReadTimeoutUpstream) Do(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	resp, err := s.grokMediaContentUpstreamStub.Do(req, proxy, accountID, concurrency)
	if len(s.requests) == 2 {
		s.readContext = req.Context()
		resp.Body = io.NopCloser(grokMediaFixtureReadFunc(func([]byte) (int, error) {
			<-req.Context().Done()
			return 0, req.Context().Err()
		}))
	}
	return resp, err
}

func TestGrokT33SignedContentEnforcesConfiguredReadTimeout(t *testing.T) {
	upstream := &grokMediaReadTimeoutUpstream{grokMediaContentUpstreamStub: grokMediaContentUpstreamStub{responses: []*http.Response{
		grokMediaContentStatusResponse(`{"status":"done","video":{"url":"https://vidgen.x.ai/fixture.mp4"}}`),
		{StatusCode: http.StatusOK, ContentLength: 5, Header: http.Header{"Content-Type": {"video/mp4"}}},
	}}}
	// Use a shorter interval than production clients allow to keep this fixture bounded.
	svc := &OpenAIGatewayService{httpUpstream: upstream, cfg: &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 1}}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, rec := grokMediaContentTestContext(http.MethodGet, "/v1/videos/task-fixture/content", nil)
	result, err := svc.ForwardGrokMedia(ctx, c, grokMediaContentTestAccount(), GrokMediaEndpointVideoContent, "task-fixture", nil, "")
	require.EqualError(t, err, "grok video download failed")
	require.Nil(t, result)
	require.False(t, IsResponseCommitted(c))
	require.Empty(t, rec.Body.String())
	require.Len(t, upstream.requests, 2)
	require.ErrorIs(t, context.Cause(upstream.readContext), errGrokMediaReadTimeout)
	require.NotEmpty(t, upstream.requests[0].Header.Get("Authorization"))
	require.Empty(t, upstream.requests[1].Header.Get("Authorization"))
	for _, req := range upstream.requests {
		require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
	}
}

func TestGrokT33VideoContentEmptyBodyRejectedBeforeCommit(t *testing.T) {
	for _, length := range []int64{-1, 0, 5} {
		c, rec := grokMediaContentTestContext(http.MethodGet, "/v1/videos/task-fixture/content", nil)
		written, err := writeGrokMediaContentResponse(context.Background(), c, &http.Response{StatusCode: http.StatusOK, ContentLength: length, Body: http.NoBody})
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Zero(t, written)
		require.False(t, IsResponseCommitted(c))
		require.Empty(t, rec.Body.String())
	}
}
