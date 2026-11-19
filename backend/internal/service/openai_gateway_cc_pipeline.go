package service

import (
	"bytes"
	"io"
	"net/http"
	"strings"
)

func (s *OpenAIGatewayService) readOpenAIUpstreamError(resp *http.Response) ([]byte, string) {
	body := s.readUpstreamErrorBody(resp)
	if resp != nil {
		resp.Body = io.NopCloser(bytes.NewReader(body))
	}
	return body, strings.TrimSpace(extractUpstreamErrorMessage(body))
}
