package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestOpenAIGatewayServiceForward_AllowedGroupStripsGPTImage2InputFidelity checks
// that an allowed group's Responses request with a gpt-image-2 image_generation
// tool carrying input_fidelity reaches the upstream without that field. The tool
// model and the image permission gate are unchanged. The upstream is in-memory.
func TestOpenAIGatewayServiceForward_AllowedGroupStripsGPTImage2InputFidelity(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstream := &httpUpstreamRecorder{
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"id":"resp_fidelity","model":"gpt-5.4","usage":{"input_tokens":3,"output_tokens":2}}`)),
		},
	}
	svc := newOpenAIImageGenerationControlTestService(upstream)
	c, recorder := newOpenAIImageGenerationControlTestContext(true, "unit-test-agent/1.0")
	account := newOpenAIImageGenerationControlTestAccount()

	body := []byte(`{"model":"gpt-5.4","input":"draw","stream":false,"tools":[{"type":"image_generation","model":"gpt-image-2","input_fidelity":"high"}]}`)
	result, err := svc.Forward(context.Background(), c, account, body)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.NotNil(t, upstream.lastReq)
	require.False(t, gjson.GetBytes(upstream.lastBody, "tools.0.input_fidelity").Exists(), "gpt-image-2 input_fidelity must not reach upstream")
	require.Equal(t, "image_generation", gjson.GetBytes(upstream.lastBody, "tools.0.type").String())
	require.Equal(t, "gpt-image-2", gjson.GetBytes(upstream.lastBody, "tools.0.model").String(), "image tool model must be preserved")
}
