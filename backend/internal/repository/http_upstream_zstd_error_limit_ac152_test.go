//go:build unit

package repository

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

type ac152ZstdErrorSourceBody struct {
	*bytes.Reader
	closed int
}

func (b *ac152ZstdErrorSourceBody) Close() error {
	b.closed++
	return nil
}

// installAC152OpenAIClient mirrors installGrokIdentityTestClient for the OpenAI
// HTTP profile that OpenAIGatewayService.Forward attaches to upstream requests.
func installAC152OpenAIClient(t *testing.T, accountID int64, rt roundTripFunc) *httpUpstreamService {
	t.Helper()
	upstream := NewHTTPUpstream(nil)
	svc, ok := upstream.(*httpUpstreamService)
	require.True(t, ok)

	isolation := svc.getIsolationMode()
	profile := service.HTTPUpstreamProfileOpenAI
	proxyKey := directProxyKey
	protocolMode := svc.resolveProtocolMode(profile, proxyKey, nil)
	settings := svc.resolvePoolSettings(isolation, 1)
	settings = svc.applyProfilePoolSettings(settings, profile)
	cacheKey := buildCacheKey(isolation, proxyKey, accountID, protocolMode)
	svc.clients[cacheKey] = &upstreamClientEntry{
		client:       &http.Client{Transport: rt},
		proxyKey:     proxyKey,
		poolKey:      buildPoolKey(settings, protocolMode),
		protocolMode: protocolMode,
	}
	return svc
}

func ac152EncodeZstd(t *testing.T, plain string) []byte {
	t.Helper()
	var encoded bytes.Buffer
	enc, err := zstd.NewWriter(&encoded)
	require.NoError(t, err)
	_, err = io.WriteString(enc, plain)
	require.NoError(t, err)
	require.NoError(t, enc.Close())
	return encoded.Bytes()
}

// runAC152OpenAIForwardError drives Forward and HTTPUpstream.Do with an
// injected 400 response, without opening sockets.
func runAC152OpenAIForwardError(t *testing.T, wire []byte, encoding string) (code int, body string, sourceClosed int, forwardErr error) {
	t.Helper()
	const accountID = 152
	source := &ac152ZstdErrorSourceBody{Reader: bytes.NewReader(wire)}
	upstream := installAC152OpenAIClient(t, accountID, func(req *http.Request) (*http.Response, error) {
		header := http.Header{"Content-Length": {strconv.Itoa(len(wire))}, "Content-Type": {"application/json"}}
		if encoding != "" {
			header.Set("Content-Encoding", encoding)
		}
		return &http.Response{
			StatusCode:    http.StatusBadRequest,
			Header:        header,
			ContentLength: int64(len(wire)),
			Body:          source,
			Request:       req,
		}, nil
	})
	svc := service.NewOpenAIGatewayService(nil, nil, nil, nil, nil, nil, nil, &config.Config{}, nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil)
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	reqBody := []byte(`{"model":"gpt-4o","stream":false,"input":"say okay"}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
	c.Request.Header.Set("Content-Type", "application/json")
	account := &service.Account{ID: accountID, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 1, Credentials: map[string]any{"api_key": "test-only-key"}, Extra: map[string]any{"openai_responses_mode": "force_responses"}}
	result, err := svc.Forward(t.Context(), c, account, reqBody)
	require.Nil(t, result)
	return recorder.Code, recorder.Body.String(), source.closed, err
}

// TestAC152ZstdOpenAIForwardErrorReadLimit contrasts two zstd-encoded 400 bodies
// through the real Forward path. Under the 512 KiB OpenAI error read limit, the
// marker in the error message reaches the client. Just over the limit, the same
// marker sits past the cut, the JSON is truncated, and the marker must not reach
// the client. In both cases the source body must be closed.
func TestAC152ZstdOpenAIForwardErrorReadLimit(t *testing.T) {
	const (
		readLimit = 512 << 10 // OpenAI default upstream error read limit (service package).
		prefix    = `{"error":{"type":"invalid_request_error","code":"bad_value","param":"input","message":"`
		suffix    = `"}}`
	)
	t.Run("under_limit_control_surfaces_marker", func(t *testing.T) {
		const marker = "PUBLIC_MARKER_AC152_ZSTD_UNDER"
		decoded := prefix + "short-control " + marker + suffix
		code, body, closed, err := runAC152OpenAIForwardError(t, ac152EncodeZstd(t, decoded), "zstd")
		require.Error(t, err)
		require.Equal(t, http.StatusBadRequest, code)
		require.Contains(t, body, marker)
		require.Equal(t, 1, closed)
	})
	t.Run("over_limit_drops_marker", func(t *testing.T) {
		const marker = "PRIVATE_MARKER_AC152_ZSTD_OVER"
		decoded := prefix + strings.Repeat("x", readLimit+1024) + " " + marker + suffix
		code, body, closed, err := runAC152OpenAIForwardError(t, ac152EncodeZstd(t, decoded), "zstd")
		require.Error(t, err)
		require.Equal(t, http.StatusBadRequest, code)
		require.NotContains(t, body, marker)
		require.Equal(t, 1, closed)
	})
}

func TestAC152ZstdOpenAIForwardInvalidMagicKeepsErrorBody(t *testing.T) {
	const marker = "PUBLIC_MARKER_AC152_INVALID_ZSTD"
	wire := []byte(`{"error":{"type":"invalid_request_error","code":"bad_value","param":"input","message":"` + marker + `"}}`)

	controlCode, controlBody, controlClosed, controlErr := runAC152OpenAIForwardError(t, wire, "")
	require.Error(t, controlErr)
	require.Equal(t, http.StatusBadRequest, controlCode)
	require.Contains(t, controlBody, marker)
	require.Equal(t, 1, controlClosed)

	code, body, closed, err := runAC152OpenAIForwardError(t, wire, "zstd")
	require.Error(t, err)
	require.Equal(t, controlCode, code)
	require.JSONEq(t, controlBody, body)
	require.Equal(t, 1, closed)
}
