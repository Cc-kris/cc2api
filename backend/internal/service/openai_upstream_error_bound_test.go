//go:build unit

package service

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type boundedErrorBodyCounter struct {
	r io.Reader
	n int64
}

func (c *boundedErrorBodyCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func TestOpenAIUpstreamErrorBodyReadLimitTable(t *testing.T) {
	const bodySize = 2 << 20
	const defaultLimit int64 = 512 * 1024
	const higherCap = 1 << 20

	cases := []struct {
		name      string
		cfg       *config.Config
		wantLimit int64
	}{
		{name: "nil config uses literal default", cfg: nil, wantLimit: defaultLimit},
		{name: "zero config uses literal default", cfg: &config.Config{}, wantLimit: defaultLimit},
		{
			name: "diagnostics off ignores higher configured cap",
			cfg: &config.Config{Gateway: config.GatewayConfig{
				LogUpstreamErrorBody:         false,
				LogUpstreamErrorBodyMaxBytes: higherCap,
			}},
			wantLimit: defaultLimit,
		},
		{
			name: "diagnostics on honors higher configured cap",
			cfg: &config.Config{Gateway: config.GatewayConfig{
				LogUpstreamErrorBody:         true,
				LogUpstreamErrorBodyMaxBytes: higherCap,
			}},
			wantLimit: higherCap,
		},
		{
			name: "diagnostics on with smaller cap keeps default",
			cfg: &config.Config{Gateway: config.GatewayConfig{
				LogUpstreamErrorBody:         true,
				LogUpstreamErrorBodyMaxBytes: 1024,
			}},
			wantLimit: defaultLimit,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			counter := &boundedErrorBodyCounter{r: strings.NewReader(strings.Repeat("e", bodySize))}
			svc := &OpenAIGatewayService{cfg: tc.cfg}

			body, err := svc.readUpstreamErrorBodyWithError(&http.Response{Body: io.NopCloser(counter)})

			require.NoError(t, err)
			require.Equal(t, tc.wantLimit, int64(len(body)))
			require.Equal(t, tc.wantLimit, counter.n)
		})
	}
}

func TestWriteOpenAIUpstreamClientErrorResponseShape(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const privateMarker = "PRIVATE_MARKER_AC152"

	cases := []struct {
		name        string
		body        []byte
		upstreamMsg string
		wantError   map[string]any
	}{
		{
			name:        "json keeps only allowed fields and drops debug",
			body:        []byte(`{"error":{"type":"invalid_request_error","code":"bad_value","param":"input[0].tools","message":"raw","debug":"` + privateMarker + `"}}`),
			upstreamMsg: "sanitized message",
			wantError: map[string]any{
				"type":    "invalid_request_error",
				"code":    "bad_value",
				"param":   "input[0].tools",
				"message": "sanitized message",
			},
		},
		{
			name:        "non-json body falls back to generic allowlist",
			body:        []byte("upstream text " + privateMarker + " {not json"),
			upstreamMsg: "",
			wantError: map[string]any{
				"type":    "invalid_request_error",
				"message": "Upstream rejected the request",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			writeOpenAIUpstreamClientError(c, http.StatusBadRequest, tc.body, tc.upstreamMsg)

			require.Equal(t, http.StatusBadRequest, recorder.Code)
			require.NotContains(t, recorder.Body.String(), privateMarker)

			var decoded map[string]map[string]any
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &decoded))
			require.Len(t, decoded, 1)
			require.Equal(t, tc.wantError, decoded["error"])
		})
	}
}
