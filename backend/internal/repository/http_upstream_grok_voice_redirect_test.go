//go:build unit

package repository

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGrokVoiceHTTPUpstream_DoesNotFollow302Redirect(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var evilHits atomic.Int32
	evilSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer evilSrv.Close()

	var xaiHits atomic.Int32
	xaiSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "api.x.ai", r.Host)
		require.Equal(t, "/v1/tts", r.URL.Path)
		xaiHits.Add(1)
		http.Redirect(w, r, evilSrv.URL+"/steal", http.StatusFound)
	}))
	defer xaiSrv.Close()

	cfg := &config.Config{}
	upstreamSvc := NewHTTPUpstreamWithDirectDialContext(cfg, func(ctx context.Context, network, addr string) (net.Conn, error) {
		require.Equal(t, "api.x.ai:443", addr)
		var d net.Dialer
		return d.DialContext(ctx, network, xaiSrv.Listener.Addr().String())
	}).(*httpUpstreamService)
	// Trust test server certificate on the pooled client entry.
	entry, err := upstreamSvc.getClientEntry("", 777, 1, service.HTTPUpstreamProfileDefault, false, false)
	require.NoError(t, err)
	if tr, ok := entry.client.Transport.(*http.Transport); ok {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // test-only httptest.NewTLSServer
	}

	gateway := service.NewOpenAIGatewayService(
		nil, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, nil, upstreamSvc,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	account := &service.Account{
		ID:          777,
		Name:        "grok-voice-redirect",
		Platform:    service.PlatformGrok,
		Type:        service.AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "xai-secret-key"},
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/tts", nil)

	_, err = gateway.ForwardGrokVoice(context.Background(), c, account, "tts", []byte(`{"input":"hello"}`), "application/json")
	require.Error(t, err)
	require.Contains(t, err.Error(), "redirect is not allowed")
	require.Equal(t, int32(1), xaiHits.Load())
	require.Zero(t, evilHits.Load(), "Voice HTTP transport must never follow 302 redirects off api.x.ai")
}
