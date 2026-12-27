//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestBuildGrokVoiceURL_UsesAPIDefaultForCLIProxyBase(t *testing.T) {
	account := &Account{
		Platform: PlatformGrok,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"base_url": xai.DefaultCLIBaseURL,
		},
	}
	u, err := buildGrokVoiceURL(account, nil, "tts")
	require.NoError(t, err)
	require.Equal(t, xai.DefaultBaseURL+"/tts", u)

	u, err = buildGrokVoiceURL(account, nil, "realtime")
	require.NoError(t, err)
	require.Equal(t, xai.DefaultBaseURL+"/realtime", u)
}

func TestBuildGrokVoiceURL_EmptyBaseFallsBackToAPI(t *testing.T) {
	account := &Account{
		Platform:    PlatformGrok,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{},
	}
	u, err := buildGrokVoiceURL(account, nil, "stt")
	require.NoError(t, err)
	require.Equal(t, xai.DefaultBaseURL+"/stt", u)
}

func TestBuildGrokVoiceURL_RequiresEndpoint(t *testing.T) {
	account := &Account{Platform: PlatformGrok, Type: AccountTypeOAuth}
	_, err := buildGrokVoiceURL(account, nil, "  ")
	require.Error(t, err)
}

func TestBuildGrokVoiceURL_EncodesCustomVoicePathSegments(t *testing.T) {
	account := &Account{Platform: PlatformGrok, Type: AccountTypeOAuth}
	got, err := buildGrokVoiceURL(account, nil, "custom-voices/nlbqfwie/audio")
	require.NoError(t, err)
	require.Equal(t, xai.DefaultBaseURL+"/custom-voices/nlbqfwie/audio", got)

	_, err = buildGrokVoiceURL(account, nil, "custom-voices/../audio")
	require.Error(t, err)
}

func TestForwardGrokVoice_RejectsNonGrok(t *testing.T) {
	svc := &OpenAIGatewayService{}
	_, err := svc.ForwardGrokVoice(context.Background(), nil, &Account{Platform: PlatformOpenAI}, "tts", []byte(`{}`), "application/json")
	require.Error(t, err)
	require.Contains(t, err.Error(), "not supported")
}

func TestForwardGrokVoice_RejectsUnknownEndpoint(t *testing.T) {
	svc := &OpenAIGatewayService{}
	_, err := svc.ForwardGrokVoice(context.Background(), nil, &Account{Platform: PlatformGrok}, "unknown", []byte(`{}`), "application/json")
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsupported")
}

func TestAwaitGrokRealtimeAudioObservedReadsFlagAfterRelayExits(t *testing.T) {
	errCh := make(chan error, 1)
	var observed atomic.Bool
	go func() {
		observed.Store(true)
		errCh <- io.EOF
	}()
	got, err := awaitGrokRealtimeAudioObserved(errCh, &observed)
	require.ErrorIs(t, err, io.EOF)
	require.True(t, got, "audioObserved must be read after the relay returns, not before <-errCh")
}

func TestGrokRealtimeEventHasAudio(t *testing.T) {
	require.False(t, grokRealtimeEventHasAudio([]byte(`not-json`)))
	require.False(t, grokRealtimeEventHasAudio([]byte(`{"type":"session.created"}`)))
	require.False(t, grokRealtimeEventHasAudio([]byte(`{"type":"response.audio_transcript.delta","delta":"hi"}`)))
	require.False(t, grokRealtimeEventHasAudio([]byte(`{"type":"response.audio.delta","delta":""}`)))
	require.False(t, grokRealtimeEventHasAudio([]byte(`{"type":"response.audio.delta","delta":"   "}`)))
	require.False(t, grokRealtimeEventHasAudio([]byte(`{"type":123,"audio":"abc"}`)))
	require.False(t, grokRealtimeEventHasAudio([]byte(`{"type":{"nested":"audio"},"audio":"abc"}`)))
	require.False(t, grokRealtimeEventHasAudio([]byte(`{"type":["audio"],"audio":"abc"}`)))
	require.False(t, grokRealtimeEventHasAudio([]byte(`{"type":true,"audio":"abc"}`)))
	require.False(t, grokRealtimeEventHasAudio([]byte(`{"type":null,"audio":"abc"}`)))
	require.True(t, grokRealtimeEventHasAudio([]byte(`{"type":"response.audio.delta","delta":"abc"}`)))
	require.True(t, grokRealtimeEventHasAudio([]byte(`{"type":"response.output_audio.delta","audio":"abc"}`)))
	require.True(t, grokRealtimeEventHasAudio([]byte(`{"type":"input_audio_buffer.append","data":"pcm"}`)))
}

type grokVoiceTestHTTPUpstream struct {
	mu           sync.Mutex
	lastReq      *http.Request
	lastProxyURL string
	lastBody     []byte
	lastProfile  HTTPUpstreamProfile
	responseCode int
	responseBody []byte
	responseHdr  http.Header
	err          error
}

func (u *grokVoiceTestHTTPUpstream) Do(req *http.Request, proxyURL string, _ int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.lastReq = req.Clone(req.Context())
	u.lastProxyURL = proxyURL
	u.lastProfile = HTTPUpstreamProfileFromContext(req.Context())
	if req.Body != nil {
		u.lastBody, _ = io.ReadAll(req.Body)
	} else {
		u.lastBody = nil
	}
	if u.err != nil {
		return nil, u.err
	}
	code := u.responseCode
	if code == 0 {
		code = http.StatusOK
	}
	hdr := u.responseHdr.Clone()
	if hdr == nil {
		hdr = http.Header{"Content-Type": []string{"application/json"}}
	}
	return &http.Response{
		StatusCode: code,
		Header:     hdr,
		Body:       io.NopCloser(strings.NewReader(string(u.responseBody))),
	}, nil
}

func (u *grokVoiceTestHTTPUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func TestForwardGrokVoice_CustomVoicesMethodPassthroughEmptyBodyAndNoGrokProfile(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	proxyID := int64(42)
	account := &Account{
		ID:       77,
		Platform: PlatformGrok,
		Type:     AccountTypeAPIKey,
		ProxyID:  &proxyID,
		Proxy:    &Proxy{ID: proxyID, Protocol: "socks5", Host: "127.0.0.1", Port: 1080},
		Credentials: map[string]any{
			"api_key":  "xai-secret-key",
			"base_url": "https://custom.relay.invalid/v1",
		},
	}

	for _, tc := range []struct {
		name           string
		method         string
		endpoint       string
		body           []byte
		contentType    string
		wantURL        string
		wantBodyEmpty  bool
		wantNoBodyRead bool
	}{
		{
			name:           "GET custom-voices list sends no body and targets api.x.ai",
			method:         http.MethodGet,
			endpoint:       "custom-voices",
			body:           nil,
			wantURL:        xai.DefaultBaseURL + "/custom-voices",
			wantBodyEmpty:  true,
			wantNoBodyRead: true,
		},
		{
			name:           "GET custom-voice with spaces escapes voice id",
			method:         http.MethodGet,
			endpoint:       "custom-voices/voice 1",
			body:           []byte{},
			wantURL:        xai.DefaultBaseURL + "/custom-voices/voice%201",
			wantBodyEmpty:  true,
			wantNoBodyRead: true,
		},
		{
			name:           "GET custom-voice named audio hits profile not audio download",
			method:         http.MethodGet,
			endpoint:       "custom-voices/audio",
			body:           nil,
			wantURL:        xai.DefaultBaseURL + "/custom-voices/audio",
			wantBodyEmpty:  true,
			wantNoBodyRead: true,
		},
		{
			name:           "GET custom-voice audio download escapes special chars without double encoding",
			method:         http.MethodGet,
			endpoint:       "custom-voices/voice+a[1] 音/audio",
			body:           nil,
			wantURL:        xai.DefaultBaseURL + "/custom-voices/voice+a%5B1%5D%20%E9%9F%B3/audio",
			wantBodyEmpty:  true,
			wantNoBodyRead: true,
		},
		{
			name:           "DELETE custom-voice sends no empty object body",
			method:         http.MethodDelete,
			endpoint:       "custom-voices/v-99",
			body:           nil,
			wantURL:        xai.DefaultBaseURL + "/custom-voices/v-99",
			wantBodyEmpty:  true,
			wantNoBodyRead: true,
		},
		{
			name:        "PATCH custom-voice forwards body and method",
			method:      http.MethodPatch,
			endpoint:    "custom-voices/v-99",
			body:        []byte(`{"name":"warm"}`),
			contentType: "application/json",
			wantURL:     xai.DefaultBaseURL + "/custom-voices/v-99",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &grokVoiceTestHTTPUpstream{
				responseCode: http.StatusOK,
				responseBody: []byte(`{"id":"v-99"}`),
				responseHdr:  http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req-cv-1"}},
			}
			svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(tc.method, "/v1/custom-voices", nil)

			result, err := svc.ForwardGrokVoice(context.Background(), c, account, tc.endpoint, tc.body, tc.contentType)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, tc.method, upstream.lastReq.Method)
			require.Equal(t, tc.wantURL, upstream.lastReq.URL.String())
			require.Equal(t, "socks5://127.0.0.1:1080", upstream.lastProxyURL, "account proxy must apply independently while Voice host stays api.x.ai")
			require.NotEqual(t, HTTPUpstreamProfileGrok, upstream.lastProfile, "Voice forwarding must not use Grok response-header HTTP profile")
			require.Equal(t, "custom-voices", result.Model, "base usage model must be normalized")
			require.Equal(t, "custom-voices", result.UpstreamModel)
			require.Nil(t, result.AudioUsage, "custom-voices must not generate audio billing units")
			require.Equal(t, "grok_audio:req-cv-1", result.RequestID)
			require.Equal(t, "grok_audio:req-cv-1", result.ForcedBillingRequestID)
			if tc.wantBodyEmpty {
				require.Empty(t, upstream.lastBody)
				require.Zero(t, upstream.lastReq.ContentLength)
			} else {
				require.Equal(t, tc.body, upstream.lastBody)
			}
			if tc.wantNoBodyRead {
				require.Nil(t, upstream.lastReq.Body)
				require.Empty(t, upstream.lastReq.Header.Get("Content-Type"))
			}
		})
	}
}

func TestForwardGrokVoice_TTSAndSTTUsageEstimation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	account := &Account{
		ID:       88,
		Platform: PlatformGrok,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "xai-secret-key",
			"base_url": "https://custom.relay.invalid/v1",
		},
	}

	t.Run("TTS bills by input rune count and always targets api.x.ai", func(t *testing.T) {
		upstream := &grokVoiceTestHTTPUpstream{
			responseCode: http.StatusOK,
			responseBody: []byte("AUDIOBYTES"),
			responseHdr:  http.Header{"Content-Type": []string{"audio/mpeg"}, "Xai-Request-Id": []string{"xai-tts-1"}},
		}
		svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/tts", nil)

		res, err := svc.ForwardGrokVoice(context.Background(), c, account, "tts", []byte(`{"input":"你好世界1234"}`), "application/json")
		require.NoError(t, err)
		require.Equal(t, xai.DefaultBaseURL+"/tts", upstream.lastReq.URL.String())
		require.Equal(t, "grok_audio:xai-tts-1", res.RequestID)
		require.Equal(t, "tts", res.Model)
		require.NotNil(t, res.AudioUsage)
		require.Equal(t, "tts", res.AudioUsage.Mode)
		require.InDelta(t, 8.0/1_000_000.0, res.AudioUsage.DurationOrUnits, 1e-12)
		require.NotEqual(t, HTTPUpstreamProfileGrok, upstream.lastProfile)
	})

	t.Run("STT prioritizes upstream duration, never falls back to HTTP elapsed wall clock", func(t *testing.T) {
		// 1. Trusted upstream duration wins over payload size and HTTP elapsed time.
		usage := estimateGrokVoiceAudioUsage("stt", make([]byte, 32000), "audio/wav", []byte(`{"duration":36}`), 2*time.Minute)
		require.NotNil(t, usage)
		require.Equal(t, "stt", usage.Mode)
		require.InDelta(t, 36.0/3600.0, usage.DurationOrUnits, 1e-12)

		// 2. Missing upstream duration with large elapsed (30s) falls back to payload size (~2s for 32KB), NOT 30s.
		sizeFallback := estimateGrokVoiceAudioUsage("stt", make([]byte, 32000), "audio/wav", []byte(`{"text":"hello"}`), 30*time.Second)
		require.NotNil(t, sizeFallback)
		require.InDelta(t, 2.0/3600.0, sizeFallback.DurationOrUnits, 1e-12)

		// 3. Explicit client duration honored when above size floor, ignoring elapsed=45s.
		clientDur := estimateGrokVoiceAudioUsage("stt", []byte(`{"duration_seconds":12}`), "application/json", []byte(`{"text":"ok"}`), 45*time.Second)
		require.NotNil(t, clientDur)
		require.InDelta(t, 12.0/3600.0, clientDur.DurationOrUnits, 1e-12)

		// 4. Client claims 0.1s while payload is 160KB (~10s at 16KB/s) and elapsed is 45s -> floored to sizeFloor, NOT elapsed.
		bigBody := []byte(`{"duration_seconds":0.1,"pad":"` + strings.Repeat("a", 160000) + `"}`)
		antiUnderbill := estimateGrokVoiceAudioUsage("stt", bigBody, "application/json", []byte(`{"text":"ok"}`), 45*time.Second)
		require.NotNil(t, antiUnderbill)
		wantFloor := float64(len(bigBody)) / 16000.0 / 3600.0
		require.InDelta(t, wantFloor, antiUnderbill.DurationOrUnits, 1e-12)

		// 5. Empty body + no upstream duration + non-zero elapsed -> nil (never bills wall-clock latency).
		require.Nil(t, estimateGrokVoiceAudioUsage("stt", nil, "audio/wav", []byte(`{"text":""}`), 30*time.Second))
	})
}

func TestForwardGrokVoice_UpstreamErrorsNeverLeakBodyToOpsOrResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const secretTTS = "SECRET_SPOKEN_TTS_PAYLOAD_DO_NOT_RECORD"

	cfg := &config.Config{}
	cfg.Gateway.LogUpstreamErrorBody = true
	account := &Account{
		ID:       89,
		Name:     "grok-voice-err-test",
		Platform: PlatformGrok,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "xai-secret-key",
		},
	}

	for _, statusCode := range []int{http.StatusBadRequest, http.StatusInternalServerError} {
		t.Run(http.StatusText(statusCode), func(t *testing.T) {
			upstream := &grokVoiceTestHTTPUpstream{
				responseCode: statusCode,
				responseBody: []byte(`{"error":{"message":"failed to synthesize: ` + secretTTS + `"}}`),
				responseHdr:  http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"xai-err-1"}},
			}
			svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/tts", nil)

			_, err := svc.ForwardGrokVoice(context.Background(), c, account, "tts", []byte(`{"input":"`+secretTTS+`"}`), "application/json")
			require.Error(t, err)
			require.NotContains(t, err.Error(), secretTTS)
			require.NotContains(t, rec.Body.String(), secretTTS)

			require.Equal(t, statusCode, c.GetInt(OpsUpstreamStatusCodeKey))
			require.NotContains(t, c.GetString(OpsUpstreamErrorMessageKey), secretTTS)
			require.Empty(t, c.GetString(OpsUpstreamErrorDetailKey))

			rawEvents, exists := c.Get(OpsUpstreamErrorsKey)
			require.True(t, exists)
			events, ok := rawEvents.([]*OpsUpstreamErrorEvent)
			require.True(t, ok)
			require.NotEmpty(t, events)
			for _, ev := range events {
				require.Equal(t, statusCode, ev.UpstreamStatusCode)
				require.Equal(t, "xai-err-1", ev.UpstreamRequestID)
				require.Empty(t, ev.UpstreamResponseBody)
				require.Empty(t, ev.Detail)
				require.NotContains(t, ev.Message, secretTTS)
			}
		})
	}
}

type fakeGrokRealtimeDialer struct {
	mu      sync.Mutex
	urls    []string
	headers []http.Header
	conn    openAIWSClientConn
	status  int
	err     error
}

func (d *fakeGrokRealtimeDialer) Dial(_ context.Context, wsURL string, headers http.Header, _ string) (openAIWSClientConn, int, http.Header, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.urls = append(d.urls, wsURL)
	d.headers = append(d.headers, headers.Clone())
	if d.err != nil {
		return nil, d.status, nil, d.err
	}
	return d.conn, 0, nil, nil
}

type fakeGrokRealtimeWSConn struct {
	mu       sync.Mutex
	incoming [][]byte
	written  []json.RawMessage
	closed   atomic.Bool
}

func (c *fakeGrokRealtimeWSConn) WriteJSON(_ context.Context, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.written = append(c.written, raw)
	c.mu.Unlock()
	return nil
}

func (c *fakeGrokRealtimeWSConn) ReadMessage(ctx context.Context) ([]byte, error) {
	c.mu.Lock()
	if len(c.incoming) > 0 {
		msg := c.incoming[0]
		c.incoming = c.incoming[1:]
		c.mu.Unlock()
		return msg, nil
	}
	c.mu.Unlock()
	<-ctx.Done()
	return nil, io.EOF
}

func (c *fakeGrokRealtimeWSConn) Ping(context.Context) error { return nil }
func (c *fakeGrokRealtimeWSConn) Close() error {
	c.closed.Store(true)
	return nil
}

func TestOpenGrokRealtime_PreservesNonModelQueryAndPreUpgradeStatus(t *testing.T) {
	account := &Account{
		ID:       91,
		Platform: PlatformGrok,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"base_url": xai.DefaultCLIBaseURL,
		},
	}
	fakeConn := &fakeGrokRealtimeWSConn{}
	dialer := &fakeGrokRealtimeDialer{conn: fakeConn}
	svc := &OpenAIGatewayService{openaiWSPassthroughDialer: dialer}
	svc.openaiWSPassthroughDialerOnce.Do(func() {})

	extra := url.Values{
		"voice":  []string{"Ara"},
		"intent": []string{"realtime"},
		"model":  []string{"stale-model"},
	}
	upstream, err := svc.OpenGrokRealtime(context.Background(), account, "tok-1", "grok-voice-2", extra)
	require.NoError(t, err)
	require.NotNil(t, upstream)
	require.NoError(t, upstream.Close())
	require.True(t, fakeConn.closed.Load())

	require.Len(t, dialer.urls, 1)
	parsed, err := url.Parse(dialer.urls[0])
	require.NoError(t, err)
	require.Equal(t, "wss", parsed.Scheme)
	require.Equal(t, "api.x.ai", parsed.Host)
	require.Equal(t, "/v1/realtime", parsed.Path)
	require.Equal(t, "grok-voice-2", parsed.Query().Get("model"))
	require.Equal(t, "Ara", parsed.Query().Get("voice"))
	require.Equal(t, "realtime", parsed.Query().Get("intent"))
	require.Equal(t, "Bearer tok-1", dialer.headers[0].Get("Authorization"))

	// ProbeGrokRealtime preserves pre-upgrade HTTP status via GrokRealtimeDialError.
	dialer.err = errors.New("upstream rate limited")
	dialer.status = http.StatusTooManyRequests
	probeErr := svc.ProbeGrokRealtime(context.Background(), account, "tok-1", "")
	var dialErr *GrokRealtimeDialError
	require.ErrorAs(t, probeErr, &dialErr)
	require.Equal(t, http.StatusTooManyRequests, dialErr.StatusCode)
}

func TestProxyGrokRealtimeConn_ObservesBidirectionalAudio(t *testing.T) {
	t.Run("observes audio delta from upstream", func(t *testing.T) {
		fakeUpstream := &fakeGrokRealtimeWSConn{
			incoming: [][]byte{
				[]byte(`{"type":"session.created"}`),
				[]byte(`{"type":"response.audio.delta","delta":"AQID"}`),
			},
		}
		var observed atomic.Bool
		var proxyErr error
		done := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			svc := &OpenAIGatewayService{}
			var got bool
			got, proxyErr = svc.ProxyGrokRealtimeConn(r.Context(), nil, conn, &GrokRealtimeUpstream{conn: fakeUpstream})
			observed.Store(got)
			close(done)
		}))
		defer srv.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		require.NoError(t, err)
		_, msg1, err := client.Read(ctx)
		require.NoError(t, err)
		require.Contains(t, string(msg1), "session.created")
		_, msg2, err := client.Read(ctx)
		require.NoError(t, err)
		require.Contains(t, string(msg2), "response.audio.delta")
		require.NoError(t, client.Close(coderws.StatusNormalClosure, "bye"))

		<-done
		require.True(t, observed.Load())
		require.Equal(t, coderws.StatusNormalClosure, coderws.CloseStatus(proxyErr))
	})

	t.Run("transcript-only session does not mark audio observed", func(t *testing.T) {
		fakeUpstream := &fakeGrokRealtimeWSConn{
			incoming: [][]byte{
				[]byte(`{"type":"response.audio_transcript.delta","delta":"hello"}`),
			},
		}
		var observed atomic.Bool
		done := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := coderws.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.CloseNow() }()
			svc := &OpenAIGatewayService{}
			got, _ := svc.ProxyGrokRealtimeConn(r.Context(), nil, conn, &GrokRealtimeUpstream{conn: fakeUpstream})
			observed.Store(got)
			close(done)
		}))
		defer srv.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		require.NoError(t, err)
		_, _, err = client.Read(ctx)
		require.NoError(t, err)
		require.NoError(t, client.Close(coderws.StatusNormalClosure, "bye"))

		<-done
		require.False(t, observed.Load())
	})
}

func TestGrokAudioRecordUsage_BillingFinanceAndForcedRequestID(t *testing.T) {
	groupID := int64(501)
	upstreamMult := decimal.RequireFromString("0.7500")
	rtPrice := 0.12
	zeroPrice := 0.0

	for _, tc := range []struct {
		name           string
		group          *Group
		audio          *AudioUsage
		wantTotalCost  float64
		wantActualCost float64
	}{
		{
			name: "custom group realtime price ignores peak multiplier",
			group: &Group{
				ID:                       groupID,
				Platform:                 PlatformGrok,
				RateMultiplier:           1.5,
				PeakRateEnabled:          true,
				PeakStart:                "00:00",
				PeakEnd:                  "23:59",
				PeakRateMultiplier:       3.0,
				AudioRealtimePricePerMin: &rtPrice,
			},
			audio:          &AudioUsage{Mode: "realtime", DurationOrUnits: 2.0},
			wantTotalCost:  0.24,
			wantActualCost: 0.36,
		},
		{
			name: "nil group TTS price falls back to official $15/M default",
			group: &Group{
				ID:             groupID,
				Platform:       PlatformGrok,
				RateMultiplier: 2.0,
			},
			audio:          &AudioUsage{Mode: "tts", DurationOrUnits: 0.2},
			wantTotalCost:  3.0,
			wantActualCost: 6.0,
		},
		{
			name: "explicit 0 group STT price is free",
			group: &Group{
				ID:                   groupID,
				Platform:             PlatformGrok,
				RateMultiplier:       2.0,
				AudioSTTPricePerHour: &zeroPrice,
			},
			audio:          &AudioUsage{Mode: "stt", DurationOrUnits: 1.5},
			wantTotalCost:  0.0,
			wantActualCost: 0.0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
			svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(
				usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil,
			)
			// Attach a channel with ApplyPricingToAccountStats=true to verify AccountStatsCost propagation.
			svc.channelService = newTestChannelServiceForStats(t, &Channel{ID: 99, Status: StatusActive, ApplyPricingToAccountStats: true}, groupID, PlatformGrok)

			forcedID := StableGrokAudioBillingRequestID("upstream-voice-1")
			ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, "reused-client-id")
			err := svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
				Result: &OpenAIForwardResult{
					RequestID:              forcedID,
					ForcedBillingRequestID: forcedID,
					Model:                  tc.audio.Mode,
					UpstreamModel:          tc.audio.Mode,
					Duration:               500 * time.Millisecond,
					AudioUsage:             tc.audio,
				},
				APIKey:                 &APIKey{ID: 11, GroupID: &groupID, Group: tc.group},
				User:                   &User{ID: 22},
				Account:                &Account{ID: 33, Platform: PlatformGrok, Type: AccountTypeAPIKey, UpstreamCostMultiplier: &upstreamMult},
				UpstreamCostMultiplier: CloneDecimalSnapshot(&upstreamMult),
			})
			require.NoError(t, err)
			require.Equal(t, 1, usageRepo.calls)
			require.NotNil(t, usageRepo.lastLog)
			require.Equal(t, forcedID, usageRepo.lastLog.RequestID, "forced grok_audio ID must win over reused client request ID")
			require.InDelta(t, tc.wantTotalCost, usageRepo.lastLog.TotalCost, 1e-9)
			require.InDelta(t, tc.wantActualCost, usageRepo.lastLog.ActualCost, 1e-9)
			require.NotNil(t, usageRepo.lastLog.UpstreamCostMultiplier)
			require.True(t, usageRepo.lastLog.UpstreamCostMultiplier.Equal(upstreamMult))
			if tc.wantTotalCost > 0 {
				require.NotNil(t, usageRepo.lastLog.AccountStatsCost)
				require.InDelta(t, tc.wantTotalCost, *usageRepo.lastLog.AccountStatsCost, 1e-9)
			} else {
				require.Nil(t, usageRepo.lastLog.AccountStatsCost)
			}
		})
	}
}

func TestGrokAudioInflightEstimate(t *testing.T) {
	groupID := int64(502)
	zero := 0.0
	svc := &OpenAIGatewayService{
		cfg:            &config.Config{Default: config.DefaultConfig{RateMultiplier: 1.0}},
		billingService: NewBillingService(&config.Config{}, nil),
	}
	user := &User{ID: 1}

	// Default realtime: $0.05/min * 1 min * 1.5x = $0.075
	est, priced := svc.EstimateInflightReservation(context.Background(), &APIKey{
		User: user, GroupID: &groupID,
		Group: &Group{ID: groupID, Platform: PlatformGrok, RateMultiplier: 1.5},
	}, InflightEstimateRequest{Model: "grok-voice-latest", Kind: InflightEstimateAudio, AudioMode: "realtime", AudioUnits: 1})
	require.True(t, priced)
	require.InDelta(t, 0.075, est, 1e-9)

	// Explicit 0 price -> $0 (free, still priced)
	est, priced = svc.EstimateInflightReservation(context.Background(), &APIKey{
		User: user, GroupID: &groupID,
		Group: &Group{ID: groupID, Platform: PlatformGrok, RateMultiplier: 1.5, AudioRealtimePricePerMin: &zero},
	}, InflightEstimateRequest{Model: "grok-voice-latest", Kind: InflightEstimateAudio, AudioMode: "realtime", AudioUnits: 1})
	require.True(t, priced)
	require.Equal(t, 0.0, est)
}
