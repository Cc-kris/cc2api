package service

import (
	"io"
	"net/http"
)

const (
	defaultUpstreamErrorBodyReadLimit int64 = 512 << 10
	maxUpstreamErrorBodyReadLimit     int64 = 2 << 20
)

// readGatewayUpstreamErrorBody bounds memory consumed by an upstream error response.
// Operators may opt into a larger diagnostic capture, but the hard cap still applies.
func (s *GatewayService) readGatewayUpstreamErrorBody(resp *http.Response) ([]byte, error) {
	if resp == nil || resp.Body == nil {
		return nil, nil
	}
	limit := defaultUpstreamErrorBodyReadLimit
	if s != nil && s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody && s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes > int(limit) {
		limit = int64(s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes)
		if limit > maxUpstreamErrorBodyReadLimit {
			limit = maxUpstreamErrorBodyReadLimit
		}
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}
