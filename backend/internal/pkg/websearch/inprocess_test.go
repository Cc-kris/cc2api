package websearch

import (
	"fmt"
	"net/http"
	"net/http/httptest"
)

const inProcessHost = "in-process.invalid"

// inProcessServer replaces httptest.NewServer in these tests. It never opens a
// listener: requests from its private client are served by calling the handler
// directly through a per-instance RoundTripper.
type inProcessServer struct {
	URL    string
	client *http.Client
}

// newInProcessServer returns a server whose client is private to this instance.
func newInProcessServer(handler http.Handler) *inProcessServer {
	return &inProcessServer{
		URL:    "http://" + inProcessHost,
		client: &http.Client{Transport: inProcessTransport{handler: handler}},
	}
}

// Client returns the private in-process client for this server.
func (s *inProcessServer) Client() *http.Client { return s.client }

// Close is a no-op because no listener or goroutine is created.
func (s *inProcessServer) Close() {}

type inProcessTransport struct {
	handler http.Handler
}

// RoundTrip records the handler's response without network I/O.
func (t inProcessTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	if req.URL.Scheme != "http" || req.URL.Host != inProcessHost {
		return nil, fmt.Errorf("unexpected in-process fixture URL: %s", req.URL.Redacted())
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
