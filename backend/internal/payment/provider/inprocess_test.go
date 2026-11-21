package provider

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// inProcessSeq gives each in-process server its own synthetic host. Process-wide
// caches keyed by base URL (for example the Airwallex token cache) then stay
// isolated between tests, as they did when each httptest server had its own port.
var inProcessSeq atomic.Uint64

// inProcessHost returns a unique reserved host (RFC 2606 .invalid) for one server.
// Nothing resolves it, so a request that escapes the transport fails.
func inProcessHost() string {
	return fmt.Sprintf("in-process-%d.invalid", inProcessSeq.Add(1))
}

// inProcessServer replaces httptest.NewServer and httptest.NewTLSServer in tests.
// It never opens a listener: requests from its private client are served by
// calling the handler directly through a per-instance RoundTripper.
type inProcessServer struct {
	URL    string
	client *http.Client
}

// newInProcessServer returns a plain-HTTP in-process server.
func newInProcessServer(handler http.Handler) *inProcessServer {
	return newInProcessServerScheme(handler, "http")
}

// newInProcessTLSServer returns an in-process server that uses the https scheme,
// matching the URLs that httptest.NewTLSServer produced.
func newInProcessTLSServer(handler http.Handler) *inProcessServer {
	return newInProcessServerScheme(handler, "https")
}

func newInProcessServerScheme(handler http.Handler, scheme string) *inProcessServer {
	host := inProcessHost()
	return &inProcessServer{
		URL: scheme + "://" + host,
		client: &http.Client{Transport: inProcessTransport{
			handler: handler,
			scheme:  scheme,
			host:    host,
		}},
	}
}

// Client returns the private in-process client for this server.
func (s *inProcessServer) Client() *http.Client { return s.client }

// Close is a no-op because no listener or goroutine is created.
func (s *inProcessServer) Close() {}

type inProcessTransport struct {
	handler http.Handler
	scheme  string
	host    string
}

var errInProcessURL = errors.New("in-process transport: request URL is not the synthetic server URL")

// RoundTrip serves the request with the handler and returns the recorded response.
// It rejects any request whose scheme or host differs from the synthetic server,
// including requests that carry a port. It also fails fast when the request
// context is already done, and it closes the request body on every path.
func (t inProcessTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer func() { _ = req.Body.Close() }()
	}
	if req.URL == nil || req.URL.Scheme != t.scheme || req.URL.Host != t.host {
		return nil, errInProcessURL
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	t.handler.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

// newTestEasyPayServer builds a test EasyPay bound to the in-process server's client.
func newTestEasyPayServer(t *testing.T, server *inProcessServer, apiBase string) *EasyPay {
	t.Helper()
	provider := newTestEasyPay(t, apiBase)
	provider.httpClient = server.Client()
	return provider
}
