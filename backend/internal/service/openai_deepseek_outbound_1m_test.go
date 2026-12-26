package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// deepSeekOutboundUpstream 是离线假 transport，只记录 Forward 发出的请求体。
type deepSeekOutboundUpstream struct {
	resp     *http.Response
	reqBody  []byte
	lastURL  *url.URL
	requests int
}

func (u *deepSeekOutboundUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.requests++
	u.lastURL = req.URL
	if req.Body != nil {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		u.reqBody = body
	}
	return u.resp, nil
}

func (u *deepSeekOutboundUpstream) DoWithTLS(_ *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return nil, fmt.Errorf("unexpected DoWithTLS call")
}

// TestDeepSeekOutboundModelStripsClaudeCodeLongContextSuffix 验证 DeepSeek 账号
// 在无 model_mapping 时，发给上游的 model 不再携带 Claude Code 的 [1m] 后缀。
func TestDeepSeekOutboundModelStripsClaudeCodeLongContextSuffix(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name      string
		model     string
		wantModel string
	}{
		{name: "single_suffix", model: "deepseek-flash[1m]", wantModel: "deepseek-flash"},
		{name: "repeated_suffix", model: "deepseek-v4-pro[1m][1m]", wantModel: "deepseek-v4-pro"},
		{name: "no_suffix_unchanged", model: "deepseek-flash", wantModel: "deepseek-flash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{
				ID:          602,
				Name:        "deepseek-outbound-1m",
				Platform:    PlatformDeepSeek,
				Type:        AccountTypeAPIKey,
				Status:      StatusActive,
				Schedulable: true,
				Concurrency: 1,
				Credentials: map[string]any{
					"api_key":      "sk-synthetic",
					"api_protocol": OpenAIAPIProtocolResponses,
					"api_base_urls": map[string]any{
						OpenAIAPIProtocolResponses: "https://api.deepseek.com",
					},
				},
				Extra: map[string]any{},
			}
			account.PrepareSharedSnapshot()

			upstream := &deepSeekOutboundUpstream{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(
					`{"id":"resp_fixture","object":"response","output":[],"usage":{"input_tokens":2,"output_tokens":1}}`,
				)),
			}}
			svc := &OpenAIGatewayService{httpUpstream: upstream, cfg: &config.Config{}}

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

			body := []byte(`{"model":"` + tc.model + `","input":"fixture","stream":false}`)
			result, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, 1, upstream.requests)
			require.Equal(t, tc.wantModel, gjson.GetBytes(upstream.reqBody, "model").String())
			require.NotContains(t, string(upstream.reqBody), "[1m]")
		})
	}
}
