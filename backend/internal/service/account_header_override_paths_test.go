//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func headerOverridePathAccount(platform string) *Account {
	return headerOverrideTestAccount(platform, AccountTypeAPIKey, map[string]any{
		"api_key": "synthetic-key", "base_url": "https://upstream.example",
		credKeyHeaderOverrideEnabled: true,
		credKeyHeaderOverrides: map[string]any{
			"X-Custom": "configured", "User-Agent": "configured-agent", "originator": "configured-origin", "version": "1.2.3",
			// 模拟旧配置：保存路径会拒绝，出站路径仍须二次过滤。
			"Host": "blocked", "Authorization": "blocked", "Content-Type": "blocked", "x-api-key": "blocked",
		},
	})
}

func requireHeaderOverridePath(t *testing.T, h http.Header, apiKeyHeader bool) {
	t.Helper()
	require.Equal(t, "configured", getHeaderRaw(h, "x-custom"))
	require.Equal(t, "configured-agent", getHeaderRaw(h, "user-agent"))
	require.Equal(t, "configured-origin", getHeaderRaw(h, "originator"))
	require.Equal(t, "1.2.3", getHeaderRaw(h, "version"))
	require.Empty(t, getHeaderRaw(h, "host"))
	require.NotEqual(t, "blocked", getHeaderRaw(h, "content-type"))
	if apiKeyHeader {
		require.Equal(t, "synthetic-key", getHeaderRaw(h, "x-api-key"))
		require.Empty(t, getHeaderRaw(h, "authorization"))
	} else {
		require.Equal(t, "Bearer synthetic-key", getHeaderRaw(h, "authorization"))
		require.Empty(t, getHeaderRaw(h, "x-api-key"))
	}
}

func TestHeaderOverrideIdentityEligibility(t *testing.T) {
	for _, tc := range []struct {
		platform, kind string
		eligible       bool
	}{
		{PlatformAnthropic, AccountTypeSetupToken, false},
		{PlatformOpenAI, AccountTypeSetupToken, false},
		{PlatformAnthropic, AccountTypeOAuth, false},
		{PlatformOpenAI, AccountTypeOAuth, false},
		{PlatformAntigravity, AccountTypeAPIKey, false},
		{PlatformAnthropic, AccountTypeAPIKey, true},
		{PlatformOpenAI, AccountTypeAPIKey, true},
		{PlatformGrok, AccountTypeAPIKey, true},
		{PlatformGrok, AccountTypeOAuth, true},
		{PlatformKimi, AccountTypeAPIKey, true},
		{PlatformZhipu, AccountTypeAPIKey, true},
		{PlatformDeepSeek, AccountTypeAPIKey, true},
	} {
		t.Run(tc.platform+"/"+tc.kind, func(t *testing.T) {
			a := headerOverridePathAccount(tc.platform)
			a.Type = tc.kind
			h := http.Header{"User-Agent": {"original"}, "Authorization": {"Bearer synthetic-key"}, "Content-Type": {"application/json"}}
			before := h.Clone()
			require.Equal(t, tc.eligible, a.IsHeaderOverrideEligible())
			a.ApplyHeaderOverrides(h)
			if !tc.eligible {
				require.Equal(t, "original", getHeaderRaw(h, "user-agent"))
				require.Equal(t, before, h)
				return
			}
			requireHeaderOverridePath(t, h, false)
			require.Equal(t, "application/json", getHeaderRaw(h, "content-type"))
		})
	}
}

func TestHeaderOverrideAdminWrites(t *testing.T) {
	for _, tc := range []struct{ name, key, value string }{
		{"valid", " User-Agent ", " configured-agent "},
		{"host", "HOST", "blocked"},
		{"authorization", "Authorization", "blocked"},
		{"content-type", "Content-Type", "blocked"},
		{"invalid", "X-Test", "bad\r\nvalue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credentials := func() map[string]any {
				return map[string]any{credKeyHeaderOverrideEnabled: true, credKeyHeaderOverrides: map[string]any{
					" X-Custom ": " configured ", tc.key: tc.value, "Originator": "client", "Version": "1.2.3",
				}}
			}
			repo := &updateAccountOveragesRepoStub{account: &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "synthetic-key"}}}
			svc := &adminServiceImpl{accountRepo: repo}
			_, createErr := svc.CreateAccount(t.Context(), &CreateAccountInput{Platform: PlatformAnthropic, Type: AccountTypeAPIKey, SkipDefaultGroupBind: true, Credentials: credentials()})
			_, updateErr := svc.UpdateAccount(t.Context(), 1, &UpdateAccountInput{Credentials: credentials()})
			bulkRepo := &accountRepoStubForBulkUpdate{}
			bulkSvc := &adminServiceImpl{accountRepo: bulkRepo}
			_, bulkErr := bulkSvc.BulkUpdateAccounts(t.Context(), &BulkUpdateAccountsInput{AccountIDs: []int64{1, 2}, Credentials: credentials()})
			if tc.name != "valid" {
				for _, err := range []error{createErr, updateErr, bulkErr} {
					require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
					require.Equal(t, "INVALID_HEADER_OVERRIDE", infraerrors.Reason(err))
				}
				require.Nil(t, repo.created)
				require.Zero(t, repo.updateCalls)
				require.Empty(t, bulkRepo.bulkUpdateIDs)
				return
			}
			require.NoError(t, createErr)
			require.NoError(t, updateErr)
			require.NoError(t, bulkErr)
			require.NotNil(t, repo.created)
			require.Equal(t, 1, repo.updateCalls)
			require.Equal(t, "synthetic-key", repo.account.GetCredential("api_key"))
			require.Equal(t, []int64{1, 2}, bulkRepo.bulkUpdateIDs)
			for _, saved := range []map[string]any{repo.created.Credentials, repo.account.Credentials, bulkRepo.lastBulkUpdate.Credentials} {
				require.Equal(t, map[string]any{"x-custom": "configured", "user-agent": "configured-agent", "originator": "client", "version": "1.2.3"}, saved[credKeyHeaderOverrides])
			}
		})
	}
}

func TestHeaderOverrideAccountTestPaths(t *testing.T) {
	const messageStop = "data: {\"type\":\"message_stop\"}\n\n"
	for _, tc := range []struct {
		name, platform, protocol, model, mode, path, response string
	}{
		{"claude", PlatformAnthropic, "", "", "", "/v1/messages", messageStop},
		{"responses", PlatformOpenAI, "", "gpt-5.4", "", "/v1/responses", "data: {\"type\":\"response.completed\"}\n\n"},
		{"chat", PlatformOpenAI, OpenAIAPIProtocolChat, "gpt-5.4", "", "/v1/chat/completions", "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"},
		{"anthropic", PlatformOpenAI, OpenAIAPIProtocolAnthropic, "gpt-5.4", "", "/v1/messages", messageStop},
		{"compact", PlatformOpenAI, "", "gpt-5.4", AccountTestModeCompact, "/v1/responses/compact", `{"status":"completed","output":[{"type":"compaction","encrypted_content":"test"}]}`},
		{"image", PlatformOpenAI, "", "gpt-image-1", "", "/v1/images/generations", `{"data":[{"b64_json":"aGVsbG8="}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestContext()
			a := headerOverridePathAccount(tc.platform)
			a.Credentials[openAIAPIProtocolCredential] = tc.protocol
			spy := &queuedHTTPUpstream{responses: []*http.Response{newJSONResponse(http.StatusOK, tc.response)}}
			if tc.mode == AccountTestModeCompact {
				spy.responses = append([]*http.Response{newJSONResponse(http.StatusNotFound, `{}`)}, spy.responses...)
			}
			svc := &AccountTestService{httpUpstream: spy, cfg: &config.Config{}}
			if tc.platform == PlatformAnthropic {
				require.NoError(t, svc.testClaudeAccountConnection(c, a, tc.model))
			} else {
				require.NoError(t, svc.testOpenAIAccountConnection(c, a, tc.model, "test", tc.mode))
			}
			if tc.mode == AccountTestModeCompact {
				require.Len(t, spy.requests, 2)
				require.Equal(t, "/v1/responses", spy.requests[0].URL.Path)
			} else {
				require.Len(t, spy.requests, 1)
			}
			require.Equal(t, tc.path, spy.requests[len(spy.requests)-1].URL.Path)
			for _, req := range spy.requests {
				requireHeaderOverridePath(t, req.Header, tc.path == "/v1/messages")
			}
		})
	}
}

func TestHeaderOverrideResponsesProbe(t *testing.T) {
	a := headerOverridePathAccount(PlatformOpenAI)
	a.ID = 1
	spy := &queuedHTTPUpstream{responses: []*http.Response{newJSONResponse(http.StatusOK, `{"status":"completed","output":[{"type":"function_call","name":"probe_ping"}]}`)}}
	repo := &snapshotUpdateAccountRepo{
		stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{*a}},
		updateExtraCalls:      make(chan map[string]any, 1),
	}
	svc := &AccountTestService{cfg: &config.Config{}, httpUpstream: spy, accountRepo: repo}
	svc.ProbeOpenAIAPIKeyResponsesSupport(t.Context(), a.ID)
	require.Len(t, spy.requests, 1)
	require.Equal(t, "/v1/responses", spy.requests[0].URL.Path)
	requireHeaderOverridePath(t, spy.requests[0].Header, false)
}

func TestHeaderOverrideRequestBuilders(t *testing.T) {
	ctx := t.Context()
	c, _ := newTestContext()
	c.Request.Header.Set("User-Agent", "incoming")
	cfg := &config.Config{}
	a := headerOverridePathAccount(PlatformOpenAI)
	gateway := &OpenAIGatewayService{cfg: cfg}
	h, _ := gateway.buildOpenAIWSHeaders(c, a, "synthetic-key", OpenAIWSProtocolDecision{}, false, "", "", "", "", "")
	requireHeaderOverridePath(t, h, false)
	body := []byte(`{"model":"gpt-5.4","input":"test"}`)
	req, err := gateway.buildUpstreamRequest(ctx, c, a, body, "synthetic-key", false, "", false)
	require.NoError(t, err)
	requireHeaderOverridePath(t, req.Header, false)
	req, err = gateway.buildUpstreamRequestOpenAIPassthrough(ctx, c, a, body, "synthetic-key")
	require.NoError(t, err)
	requireHeaderOverridePath(t, req.Header, false)
	models := &AccountTestService{cfg: cfg}
	req, err = models.buildOpenAIUpstreamModelsRequest(ctx, a)
	require.NoError(t, err)
	requireHeaderOverridePath(t, req.Header, false)
	a = headerOverridePathAccount(PlatformAnthropic)
	req, err = models.buildAnthropicUpstreamModelsRequest(ctx, a)
	require.NoError(t, err)
	requireHeaderOverridePath(t, req.Header, true)
}

func TestHeaderOverrideOpenAIWSModeHandshakeHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{OpenAIWSIngressModeCtxPool, OpenAIWSIngressModeDedicated, OpenAIWSIngressModePassthrough} {
		t.Run(mode, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Security.URLAllowlist.Enabled = false
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			cfg.Gateway.OpenAIWS.Enabled = true
			cfg.Gateway.OpenAIWS.OAuthEnabled = true
			cfg.Gateway.OpenAIWS.APIKeyEnabled = true
			cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
			cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
			cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool
			cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
			cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
			cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
			cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
			cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

			captureConn := &openAIWSCaptureConn{events: [][]byte{
				[]byte(`{"type":"response.completed","response":{"id":"resp_override_mode","model":"gpt-5.4","usage":{"input_tokens":1,"output_tokens":1}}}`),
			}}
			captureDialer := &openAIWSCaptureDialer{conn: captureConn}
			pool := newOpenAIWSConnPool(cfg)
			t.Cleanup(pool.Close)
			if mode != OpenAIWSIngressModePassthrough {
				pool.setClientDialerForTest(captureDialer)
			}
			svc := &OpenAIGatewayService{
				cfg:              cfg,
				httpUpstream:     &httpUpstreamRecorder{},
				cache:            &stubGatewayCache{},
				openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
				toolCorrector:    NewCodexToolCorrector(),
				openaiWSPool:     pool,
			}
			if mode == OpenAIWSIngressModePassthrough {
				svc.openaiWSPassthroughDialer = captureDialer
			}
			account := headerOverridePathAccount(PlatformOpenAI)
			account.ID = 902
			account.Status = StatusActive
			account.Schedulable = true
			account.Concurrency = 1
			account.Extra = map[string]any{"openai_apikey_responses_websockets_v2_mode": mode}

			serverErrCh := make(chan error, 1)
			wsClient := newWSSessionIngressClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
				if err != nil {
					serverErrCh <- err
					return
				}
				defer func() { _ = conn.CloseNow() }()
				rec := httptest.NewRecorder()
				ginCtx, _ := gin.CreateTestContext(rec)
				req := r.Clone(r.Context())
				req.Header = req.Header.Clone()
				ginCtx.Request = req
				readCtx, cancelRead := context.WithTimeout(r.Context(), 3*time.Second)
				_, firstMessage, readErr := conn.Read(readCtx)
				cancelRead()
				if readErr != nil {
					serverErrCh <- readErr
					return
				}
				serverErrCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "synthetic-key", firstMessage, nil)
			}))

			dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
			clientConn, _, err := coderws.Dial(dialCtx, wsSessionIngressURL, &coderws.DialOptions{HTTPClient: wsClient})
			cancelDial()
			require.NoError(t, err)
			defer func() { _ = clientConn.CloseNow() }()
			writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
			err = clientConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4","stream":false}`))
			cancelWrite()
			require.NoError(t, err)
			readCtx, cancelClientRead := context.WithTimeout(context.Background(), 3*time.Second)
			_, _, readErr := clientConn.Read(readCtx)
			cancelClientRead()
			require.NoError(t, readErr)
			_ = clientConn.Close(coderws.StatusNormalClosure, "done")
			select {
			case serverErr := <-serverErrCh:
				require.NoError(t, serverErr)
			case <-time.After(5 * time.Second):
				t.Fatal("wait for websocket ingress to finish timed out")
			}

			captureDialer.mu.Lock()
			headers := cloneHeader(captureDialer.lastHeaders)
			captureDialer.mu.Unlock()
			require.NotEmpty(t, headers)
			requireHeaderOverridePath(t, headers, false)
			for key, want := range map[string]string{
				"x-custom": "configured", "user-agent": "configured-agent", "originator": "configured-origin", "version": "1.2.3",
			} {
				var values []string
				for name, headerValues := range headers {
					if strings.EqualFold(name, key) {
						values = append(values, headerValues...)
					}
				}
				require.Equal(t, []string{want}, values, "mode %s header %s must be unique", mode, key)
			}
		})
	}
}

func TestHeaderOverrideCountTokensPassthroughRawHeadersAreUnique(t *testing.T) {
	c, _ := newTestContext()
	c.Request.Header = http.Header{
		"content-type":      {"application/x-client"},
		"anthropic-version": {"client-version"},
		"authorization":     {"client-auth"},
		"x-api-key":         {"client-key"},
		"cookie":            {"synthetic-cookie"},
	}
	account := headerOverridePathAccount(PlatformAnthropic)
	overrides := account.Credentials[credKeyHeaderOverrides].(map[string]any)
	overrides["user-agent"] = "" // an empty placeholder must not change defaults

	req, err := (&GatewayService{cfg: &config.Config{}}).buildCountTokensRequestAnthropicAPIKeyPassthrough(
		t.Context(), c, account, []byte(`{"model":"claude-test","messages":[]}`), "synthetic-key",
	)
	require.NoError(t, err)
	for key, want := range map[string]string{
		"content-type": "application/x-client", "anthropic-version": "client-version", "x-api-key": "synthetic-key",
	} {
		var values []string
		for name, headerValues := range req.Header {
			if strings.EqualFold(name, key) {
				values = append(values, headerValues...)
			}
		}
		require.Equal(t, []string{want}, values, "header %s must have exactly one EqualFold value", key)
	}
	for _, key := range []string{"authorization", "cookie"} {
		for name := range req.Header {
			require.False(t, strings.EqualFold(name, key), "client %s must not be forwarded", key)
		}
	}
}

func TestHeaderOverrideResponsesLiteBridgeHeaderWinsUniquely(t *testing.T) {
	c, _ := newTestContext()
	account := headerOverridePathAccount(PlatformOpenAI)
	overrides := account.Credentials[credKeyHeaderOverrides].(map[string]any)
	overrides[strings.ToLower(responsesLiteHeader)] = "false"
	upstream := &httpUpstreamRecorder{resp: newJSONResponse(http.StatusBadRequest, `{"error":{"message":"synthetic bridge response"}}`)}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	payload := []byte(`{"type":"response.create","model":"gpt-5.4","input":"test","client_metadata":{"ws_request_header_x_openai_internal_codex_responses_lite":"true"}}`)
	_, _ = svc.proxyOpenAIWSHTTPBridgeTurn(
		t.Context(), c, account, "synthetic-key", payload, len(payload), "gpt-5.4", "", "", "", "", 1,
		func([]byte) error { return nil },
	)
	require.NotNil(t, upstream.lastReq)
	var values []string
	for name, headerValues := range upstream.lastReq.Header {
		if strings.EqualFold(name, responsesLiteHeader) {
			values = append(values, headerValues...)
		}
	}
	require.Equal(t, []string{"true"}, values)
}

func TestHeaderLogRedactsIdentifiersAndUnknownHeaders(t *testing.T) {
	customSecret := "synthetic-custom-admission-secret"
	sessionSecret := "synthetic-session-id-secret"
	require.NotContains(t, safeHeaderValueForLog("x-relay-admission", customSecret), customSecret)
	require.NotContains(t, safeHeaderValueForLog("x-claude-code-session-id", sessionSecret), sessionSecret)
	require.Equal(t, "synthetic-agent", safeHeaderValueForLog("user-agent", "synthetic-agent"))
	require.Equal(t, "client-version", safeHeaderValueForLog("anthropic-version", "client-version"))

	file, err := os.CreateTemp(t.TempDir(), "gateway-debug-*.log")
	require.NoError(t, err)
	defer func() { _ = file.Close() }()
	svc := &GatewayService{}
	svc.debugGatewayBodyFile.Store(file)
	headers := http.Header{
		"X-Relay-Admission":        {customSecret},
		"X-Claude-Code-Session-Id": {sessionSecret},
		"session_id":               {"synthetic-session-identifier"},
		"conversation_id":          {"synthetic-conversation-identifier"},
		"previous_response_id":     {"synthetic-previous-response"},
		"x-client-request-id":      {"synthetic-client-request"},
		"x-request-id":             {"synthetic-request-id"},
		"x-grok-conv-id":           {"synthetic-grok-conversation"},
		"User-Agent":               {"synthetic-agent"},
		"anthropic-version":        {"client-version"},
	}
	svc.debugLogGatewaySnapshot("UPSTREAM_FORWARD", headers, nil, nil)
	require.NoError(t, file.Sync())
	output, err := os.ReadFile(file.Name())
	require.NoError(t, err)
	for _, secret := range []string{
		customSecret, sessionSecret, "synthetic-session-identifier", "synthetic-conversation-identifier",
		"synthetic-previous-response", "synthetic-client-request", "synthetic-request-id", "synthetic-grok-conversation",
	} {
		require.NotContains(t, string(output), secret)
	}
	require.Contains(t, string(output), "X-Relay-Admission: [redacted")
	require.Contains(t, string(output), "User-Agent: synthetic-agent")
	require.Contains(t, string(output), "anthropic-version: client-version")

	for key, value := range map[string]string{
		"session_id": "synthetic-session-id", "conversation_id": "synthetic-conversation-id",
		"previous_response_id": "synthetic-previous-id", "x-request-id": "synthetic-request-id",
	} {
		got := openAIWSHeaderValueForLog(http.Header{key: {value}}, key)
		require.NotContains(t, got, value)
		require.Contains(t, got, "redacted")
	}
	require.Equal(t, "-", openAIWSHeaderValueForLog(http.Header{"session_id": {" "}}, "session_id"))
}

func TestOpenAIWSV2PassthroughRelayStartLogSummarizesPreviousResponseID(t *testing.T) {
	const previousResponseID = "resp_plain_123"
	line := openAIWSV2PassthroughRelayStartLogMessage(7, "gpt-5.4", previousResponseID, []byte(`{"type":"response.create"}`))
	require.NotContains(t, line, previousResponseID)
	require.Contains(t, line, "previous_response_id=[redacted sha256:")
}

func TestHeaderOverrideAnthropicBuilders(t *testing.T) {
	svc := &GatewayService{cfg: &config.Config{}}
	a := headerOverridePathAccount(PlatformAnthropic)
	overrides, ok := a.Credentials[credKeyHeaderOverrides].(map[string]any)
	require.True(t, ok)
	overrides["anthropic-version"] = "configured-version"
	ctx := t.Context()
	c := w8BetaContext("/v1/messages", "")
	body := []byte(w8BetaGatedBody)
	check := func(req *http.Request, err error) {
		t.Helper()
		require.NoError(t, err)
		requireHeaderOverridePath(t, req.Header, true)
		// 默认版本不能在小写 wire key 之外再追加一个 canonical key。
		var versions []string
		for name, values := range req.Header {
			if strings.EqualFold(name, "anthropic-version") {
				versions = append(versions, values...)
			}
		}
		require.Equal(t, []string{"configured-version"}, versions)
	}
	check(svc.buildUpstreamRequest(ctx, c, a, body, "synthetic-key", "apikey", "", false, false))
	check(svc.buildUpstreamRequestAnthropicAPIKeyPassthrough(ctx, c, a, body, "synthetic-key"))
	check(svc.buildCountTokensRequest(ctx, c, a, body, "synthetic-key", "apikey", "", false))
	check(svc.buildCountTokensRequestAnthropicAPIKeyPassthrough(ctx, c, a, body, "synthetic-key"))
}

func TestHeaderOverrideOpenAIForwarders(t *testing.T) {
	for _, path := range []string{"embeddings", "chat", "responses-fallback"} {
		t.Run(path, func(t *testing.T) {
			c, _ := newTestContext()
			a := headerOverridePathAccount(PlatformOpenAI)
			spy := &httpUpstreamRecorder{resp: newJSONResponse(http.StatusOK, `{"id":"test","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: spy}
			var err error
			switch path {
			case "embeddings":
				spy.resp = newJSONResponse(http.StatusOK, `{"data":[{"embedding":[0.1]}]}`)
				_, err = svc.ForwardEmbeddings(t.Context(), c, a, []byte(`{"model":"text-embedding-3-small","input":"test"}`), "")
			case "chat":
				_, err = svc.forwardAsRawChatCompletions(t.Context(), c, a, []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"test"}]}`), "")
			case "responses-fallback":
				_, err = svc.forwardResponsesViaRawChatCompletions(t.Context(), c, a, []byte(`{"model":"gpt-5.4","input":"test"}`))
			}
			require.NoError(t, err)
			require.Len(t, spy.requests, 1)
			requireHeaderOverridePath(t, spy.lastReq.Header, false)
		})
	}
}
