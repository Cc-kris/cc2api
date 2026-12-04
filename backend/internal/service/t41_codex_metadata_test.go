package service

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06AC118ModelInstructions(t *testing.T) {
	for _, tt := range []struct{ model, prefix string }{
		{"gpt-5.2", "You are GPT-5.2 running in the Codex CLI"},
		{"gpt-5.1", "You are GPT-5.1 running in the Codex CLI"},
		{"gpt-5.3-codex", "You are Codex, based on GPT-5"},
	} {
		t.Run(tt.model, func(t *testing.T) {
			require.Contains(t, defaultCodexSynthInstructions(tt.model), tt.prefix)
		})
	}
	require.NotEmpty(t, openai.DefaultInstructions)
	// Empty and unknown models fall back to the latest maintained prompt
	// (GPT-5.5), still selected through the model-aware selector.
	latest := openai.CodexBaseInstructionsForModel("gpt-5.5")
	require.NotEmpty(t, latest)
	require.Equal(t, latest, openai.CodexBaseInstructionsForModel(""))
	require.Equal(t, latest, openai.CodexBaseInstructionsForModel("fixture-unknown"))
}

func TestV06AC118InstallationMetadataOnOAuthWire(t *testing.T) {
	const field = "client_metadata.x-codex-installation-id"
	for _, tt := range []struct{ name, path, device, existing, want string }{
		{"configured missing field", "/v1/responses", "installation-fixture", "", "installation-fixture"},
		{"preserve client value", "/v1/responses", "installation-fixture", `,"x-codex-installation-id":"client-fixture"`, "client-fixture"},
		{"no configured device", "/v1/responses", "", "", ""},
		{"compact skips injection", "/v1/responses/compact", "installation-fixture", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			account := instructionsEchoOAuthAccount(true)
			account.Extra["openai_device_id"] = tt.device
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, tt.path, nil)
			SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
			upstream := instructionsEchoUpstream(`null`)
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			body := []byte(`{"model":"gpt-5.4","stream":false,"input":[],"client_metadata":{"fixture":"keep"` + tt.existing + `}}`)
			_, err := svc.Forward(c.Request.Context(), c, account, body)
			require.Len(t, upstream.requests, 1)
			if tt.path == "/v1/responses" {
				require.NoError(t, err)
				require.Equal(t, "keep", gjson.GetBytes(upstream.lastBody, "client_metadata.fixture").String())
			}
			got := gjson.GetBytes(upstream.lastBody, field)
			if tt.want == "" {
				require.False(t, got.Exists())
			} else {
				require.Equal(t, tt.want, got.String())
			}
		})
	}
}
