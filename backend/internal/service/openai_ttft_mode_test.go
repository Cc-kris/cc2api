package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const ttftPreamble = "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_ttft\",\"object\":\"response\"}}\n\n"
const ttftSemanticAnnounced = "data: {\"type\":\"response.output_item.added\",\"item\":{\"id\":\"fc_ttft\",\"type\":\"function_call\",\"call_id\":\"call_ttft\",\"name\":\"lookup\",\"arguments\":\"\"}}\n\n"
const ttftVisibleDelta = "data: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_ttft\",\"output_index\":0,\"content_index\":0,\"delta\":\"ok\"}\n\n"
const ttftCompleted = "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ttft\",\"object\":\"response\",\"status\":\"completed\",\"output\":[]}}\n\ndata: [DONE]\n\n"

func setTTFTModeCache(t *testing.T, mode string) {
	t.Helper()
	gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{openAITTFTMode: mode, expiresAt: time.Now().Add(time.Minute).UnixNano()})
	t.Cleanup(func() {
		gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{openAITTFTMode: OpenAITTFTModeSemantic, expiresAt: time.Now().Add(time.Minute).UnixNano()})
	})
}

func runSyntheticTTFTStream(t *testing.T, passthrough bool, mode string, reasoningDelay time.Duration) *int {
	t.Helper()
	gin.SetMode(gin.TestMode)
	setTTFTModeCache(t, mode)

	reader, writer := io.Pipe()
	go func() {
		defer writer.Close()
		_, _ = io.WriteString(writer, ttftPreamble+ttftSemanticAnnounced)
		time.Sleep(reasoningDelay)
		_, _ = io.WriteString(writer, ttftVisibleDelta+ttftCompleted)
	}()

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}, toolCorrector: NewCodexToolCorrector()}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       reader,
	}
	account := &Account{ID: 9131, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	started := time.Now()
	if passthrough {
		result, err := svc.handleStreamingResponsePassthrough(context.Background(), resp, c, account, started, "gpt-5.5", "gpt-5.5")
		require.NoError(t, err)
		return result.firstTokenMs
	}
	result, err := svc.handleStreamingResponse(context.Background(), resp, c, account, started, "gpt-5.5", "gpt-5.5")
	require.NoError(t, err)
	return result.firstTokenMs
}

func TestOpenAIResponsesTTFTFollowsConfiguredMode(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		name := "native"
		if passthrough {
			name = "passthrough"
		}
		t.Run(name, func(t *testing.T) {
			const delay = 120 * time.Millisecond
			semantic := runSyntheticTTFTStream(t, passthrough, OpenAITTFTModeSemantic, delay)
			require.NotNil(t, semantic)
			require.Less(t, *semantic, int(delay.Milliseconds()), "semantic records the first non-metadata event")

			visible := runSyntheticTTFTStream(t, passthrough, OpenAITTFTModeVisible, delay)
			require.NotNil(t, visible)
			require.GreaterOrEqual(t, *visible, int(delay.Milliseconds())-10, "visible waits for non-empty output")
		})
	}
}

func TestOpenAIResponsesTTFTDefaultsToSemanticForMissingOrInvalidMode(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		name := "native"
		if passthrough {
			name = "passthrough"
		}
		t.Run(name, func(t *testing.T) {
			for _, mode := range []string{"", "unexpected", "SEMANTIC"} {
				const delay = 120 * time.Millisecond
				firstToken := runSyntheticTTFTStream(t, passthrough, mode, delay)
				require.NotNil(t, firstToken, "mode %q must normalize to semantic", mode)
				require.Less(t, *firstToken, int(delay.Milliseconds()), "mode %q must normalize to semantic", mode)
			}
		})
	}
}

func TestOpenAIResponsesTTFTDoesNotRecordOnFailure(t *testing.T) {
	failed := `{"type":"response.failed","response":{"id":"resp_fail","status":"failed","error":{"code":"invalid_request","message":"invalid field"}}}`
	errorPayload := `{"type":"error","error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"slow down"}}`
	for _, mode := range []string{OpenAITTFTModeSemantic, OpenAITTFTModeVisible} {
		require.False(t, openAIStreamDataStartsTTFT(failed, "response.failed", false, mode), "failed responses never mark a normal first token")
		if mode == OpenAITTFTModeSemantic {
			require.False(t, openAIStreamDataStartsTTFT(errorPayload, "error", false, mode), "failover errors never mark a normal first token")
		}
	}
}
func TestNormalizeOpenAITTFTMode(t *testing.T) {
	require.Equal(t, OpenAITTFTModeSemantic, normalizeOpenAITTFTMode(""))
	require.Equal(t, OpenAITTFTModeSemantic, normalizeOpenAITTFTMode("bogus"))
	require.Equal(t, OpenAITTFTModeSemantic, normalizeOpenAITTFTMode(" semantic "))
	require.Equal(t, OpenAITTFTModeVisible, normalizeOpenAITTFTMode("VISIBLE"))
	require.Equal(t, OpenAITTFTModeVisible, normalizeOpenAITTFTMode(" visible "))
}

func TestParseSettingsNormalizesOpenAITTFTMode(t *testing.T) {
	svc := &SettingService{cfg: &config.Config{}}
	require.Equal(t, OpenAITTFTModeSemantic, svc.parseSettings(map[string]string{}).OpenAITTFTMode)
	require.Equal(t, OpenAITTFTModeSemantic, svc.parseSettings(map[string]string{SettingKeyOpenAITTFTMode: "invalid"}).OpenAITTFTMode)
	require.Equal(t, OpenAITTFTModeVisible, svc.parseSettings(map[string]string{SettingKeyOpenAITTFTMode: "visible"}).OpenAITTFTMode)
}

func TestBuildSystemSettingsUpdatesRejectsInvalidOpenAITTFTMode(t *testing.T) {
	svc := &SettingService{cfg: &config.Config{}}
	_, err := svc.buildSystemSettingsUpdates(context.Background(), &SystemSettings{OpenAITTFTMode: "bogus"})
	require.ErrorContains(t, err, SettingKeyOpenAITTFTMode)

	updates, err := svc.buildSystemSettingsUpdates(context.Background(), &SystemSettings{OpenAITTFTMode: "visible"})
	require.NoError(t, err)
	require.Equal(t, OpenAITTFTModeVisible, updates[SettingKeyOpenAITTFTMode])
}
