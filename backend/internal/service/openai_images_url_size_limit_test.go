//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

type oversizeImageDownloadStub struct {
	calls int
}

func (s *oversizeImageDownloadStub) RoundTrip(req *http.Request) (*http.Response, error) {
	s.calls++
	body := io.MultiReader(
		bytes.NewReader([]byte("\x89PNG\r\n\x1a\n")),
		io.LimitReader(zeroFillReader{}, openAIImageMaxDownloadBytes),
	)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"image/png"}},
		Body:       io.NopCloser(body),
		Request:    req,
	}, nil
}

type zeroFillReader struct{}

func (zeroFillReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestNormalizeCodexImagesResponse_URLDownloadOver20MBRejectedWithoutB64(t *testing.T) {
	original := defaultCodexImageDownloadHTTPClient
	t.Cleanup(func() { defaultCodexImageDownloadHTTPClient = original })
	stub := &oversizeImageDownloadStub{}
	defaultCodexImageDownloadHTTPClient = &http.Client{Transport: stub}

	svc := &OpenAIGatewayService{}
	normalized, err := svc.normalizeCodexImagesResponse(
		context.Background(),
		[]byte(`{"data":[{"url":"https://93.184.216.34/generated.png"}]}`),
		1,
		"",
	)
	require.ErrorContains(t, err, "data item 0")
	require.ErrorContains(t, err, "image download exceeds")
	require.Nil(t, normalized)
	require.Equal(t, 1, stub.calls)
}
