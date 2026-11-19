package service

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Use the actual Forward method, but keep the upstream in-process and drain
// into io.Discard so the benchmark does not count a test recorder's body copy.
type openAIV06RawPatchUpstream struct{}

func (openAIV06RawPatchUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if _, err := io.Copy(io.Discard, req.Body); err != nil {
		return nil, err
	}
	_ = req.Body.Close()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"id":"resp_local","model":"test-text","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)),
	}, nil
}

func (u openAIV06RawPatchUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func BenchmarkOpenAIV06ForwardRawPatch2MiB(b *testing.B) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: openAIV06RawPatchUpstream{}}
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test"}}
	for _, tc := range []struct{ name, extra string }{
		{"Noop", ""},
		{"Patch", `,"reasoning":{"effort":"minimal"}`},
		{"DecodedFallback", `,"reasoning":{"effort":"low","effort":"minimal"}`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			body := []byte(`{"model":"test-text","input":"` + strings.Repeat("x", 2<<20) + `","metadata":{"fixture":9007199254740993}` + tc.extra + `}`)
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(nil))
				_, err := svc.Forward(c.Request.Context(), c, account, body)
				require.NoError(b, err)
			}
		})
	}
}
