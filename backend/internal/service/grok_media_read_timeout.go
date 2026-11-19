package service

import (
	"context"
	"fmt"
	"io"
	"time"
)

var errGrokMediaReadTimeout = fmt.Errorf("grok media body read timed out: %w", context.DeadlineExceeded)

func (s *OpenAIGatewayService) grokMediaReadInterval(endpoint GrokMediaEndpoint) time.Duration {
	if s.cfg == nil {
		return 0
	}
	if endpoint == GrokMediaEndpointImagesGenerations || endpoint == GrokMediaEndpointImagesEdits {
		return s.openAIImageStreamDataInterval()
	}
	return time.Duration(s.cfg.Gateway.StreamDataIntervalTimeout) * time.Second
}

// grokMediaReadBody bounds each blocked HTTP body read, not the time spent
// writing downstream. Canceling the actual request interrupts net/http reads.
func grokMediaReadBody(ctx context.Context, cancel context.CancelCauseFunc, body io.Reader, interval time.Duration) io.Reader {
	if interval <= 0 {
		return body
	}
	return &grokMediaIntervalReader{ctx: ctx, cancel: cancel, body: body, interval: interval}
}

type grokMediaIntervalReader struct {
	ctx      context.Context
	cancel   context.CancelCauseFunc
	body     io.Reader
	interval time.Duration
}

func (r *grokMediaIntervalReader) Read(p []byte) (int, error) {
	if err := context.Cause(r.ctx); err != nil {
		return 0, err
	}
	timer := time.AfterFunc(r.interval, func() { r.cancel(errGrokMediaReadTimeout) })
	n, err := r.body.Read(p)
	if !timer.Stop() {
		r.cancel(errGrokMediaReadTimeout)
	}
	if cause := context.Cause(r.ctx); cause != nil {
		return n, cause
	}
	return n, err
}

type grokMediaReadCloser struct {
	io.Reader
	io.Closer
}
