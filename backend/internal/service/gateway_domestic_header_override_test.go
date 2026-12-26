package service

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestDomesticAnthropicBuildersApplyHeaderOverrides(t *testing.T) {
	builders := []struct {
		name  string
		build func(*GatewayService, *gin.Context, *Account) (*http.Request, error)
	}{
		{"messages", func(s *GatewayService, c *gin.Context, a *Account) (*http.Request, error) {
			return s.buildUpstreamRequest(context.Background(), c, a, []byte(w8BetaGatedBody), "synthetic-key", "apikey", "", false, false)
		}},
		{"messages passthrough", func(s *GatewayService, c *gin.Context, a *Account) (*http.Request, error) {
			return s.buildUpstreamRequestAnthropicAPIKeyPassthrough(context.Background(), c, a, []byte(w8BetaGatedBody), "synthetic-key")
		}},
		{"count tokens", func(s *GatewayService, c *gin.Context, a *Account) (*http.Request, error) {
			return s.buildCountTokensRequest(context.Background(), c, a, []byte(w8BetaGatedBody), "synthetic-key", "apikey", "", false)
		}},
		{"count tokens passthrough", func(s *GatewayService, c *gin.Context, a *Account) (*http.Request, error) {
			return s.buildCountTokensRequestAnthropicAPIKeyPassthrough(context.Background(), c, a, []byte(w8BetaGatedBody), "synthetic-key")
		}},
	}
	for _, platform := range []string{PlatformKimi, PlatformZhipu, PlatformDeepSeek} {
		for _, builder := range builders {
			for _, action := range []string{"allow", BetaPolicyActionFilter, BetaPolicyActionBlock} {
				t.Run(platform+"/"+builder.name+"/"+action, func(t *testing.T) {
					cfg := &config.Config{}
					svc := &GatewayService{cfg: cfg}
					if action != "allow" {
						raw, err := json.Marshal(BetaPolicySettings{Rules: []BetaPolicyRule{{
							BetaToken: claude.BetaContextManagement, Action: action, Scope: BetaPolicyScopeAPIKey,
						}}})
						require.NoError(t, err)
						svc.settingService = NewSettingService(&gatewayTTLSettingRepo{data: map[string]string{
							SettingKeyBetaPolicySettings: string(raw),
						}}, cfg)
					}
					account := &Account{Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{
						"api_key": "synthetic-key", "header_override_enabled": true,
						"header_overrides": map[string]any{
							"X-Custom": "configured-value", "anthropic-beta": claude.BetaContextManagement,
							"Authorization": "blocked", "x-api-key": "blocked", "session_id": "blocked",
						},
					}}
					req, err := builder.build(svc, w8BetaContext("/v1/messages", claude.BetaThinkingBindingControls), account)
					if action == BetaPolicyActionBlock {
						var blocked *BetaBlockedError
						require.ErrorAs(t, err, &blocked)
						require.Nil(t, req)
						return
					}
					require.NoError(t, err)
					require.Equal(t, "configured-value", getHeaderRaw(req.Header, "x-custom"))
					require.Equal(t, "synthetic-key", getHeaderRaw(req.Header, "x-api-key"))
					require.Empty(t, getHeaderRaw(req.Header, "authorization"))
					require.Empty(t, getHeaderRaw(req.Header, "session_id"))
					wantContext := action == "allow"
					body := readRequestBodyForTest(t, req)
					require.Equal(t, wantContext, gjson.GetBytes(body, "context_management").Exists())
					require.False(t, gjson.GetBytes(body, "thinking.block_binding").Exists())
					require.Equal(t, wantContext, containsBetaToken(getHeaderRaw(req.Header, "anthropic-beta"), claude.BetaContextManagement))
					require.NotContains(t, getHeaderRaw(req.Header, "anthropic-beta"), claude.BetaThinkingBindingControls)
					if action == BetaPolicyActionFilter {
						_, hasBetaHeader := req.Header["anthropic-beta"] //nolint:staticcheck // SA1008: the assertion proves the filtered beta header is absent from the raw wire-cased map, which getHeaderRaw also reads.
						require.False(t, hasBetaHeader, "filtered beta override must not produce an empty header")
					}
				})
			}
		}
	}
}
