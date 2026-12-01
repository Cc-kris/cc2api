package handler

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// inMemoryDialAddr is the only address the in-memory transport accepts.
const inMemoryDialAddr = "in-memory.invalid:80"

// errInMemoryForbiddenAddr is returned for any address other than inMemoryDialAddr.
// It is returned before any socket is created, so callers can match it with errors.Is.
var errInMemoryForbiddenAddr = errors.New("in-memory transport: forbidden address")

// errInMemoryClosed is returned by dial after the server listener has been closed.
var errInMemoryClosed = errors.New("in-memory transport: listener closed")

// pipeListener is a socketless net.Listener. Each dial creates a net.Pipe pair:
// one end is handed to Accept on the server side, the other is returned to the client.
type pipeListener struct {
	conns  chan net.Conn
	done   chan struct{}
	closeM sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.closeM.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr("in-memory") }

func (l *pipeListener) dial(ctx context.Context) (net.Conn, error) {
	server, client := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.done:
		_ = server.Close()
		_ = client.Close()
		return nil, errInMemoryClosed
	case <-ctx.Done():
		_ = server.Close()
		_ = client.Close()
		return nil, ctx.Err()
	}
}

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

// inMemoryHTTPServer serves a handler over pipeListener. Client dials only that
// listener and returns errInMemoryForbiddenAddr for every other address.
type inMemoryHTTPServer struct {
	Client *http.Client
	URL    string
	srv    *http.Server
	ln     *pipeListener
	served chan struct{} // closed when Serve returns
	once   sync.Once
}

// Close stops the server, closes its tracked connections, closes idle client
// connections, and waits for Serve to return. WebSocket connections are hijacked
// and no longer tracked by the server, so each caller closes its own client
// connection. It is safe to call more than once.
func (s *inMemoryHTTPServer) Close() {
	s.once.Do(func() {
		_ = s.srv.Close()
		_ = s.ln.Close()
		s.Client.CloseIdleConnections()
		<-s.served
	})
}

func newInMemoryHTTPServerHandle(t *testing.T, handler http.Handler) *inMemoryHTTPServer {
	t.Helper()
	ln := newPipeListener()
	srv := &http.Server{Handler: handler}
	s := &inMemoryHTTPServer{
		URL:    "http://in-memory.invalid",
		srv:    srv,
		ln:     ln,
		served: make(chan struct{}),
	}
	go func() {
		defer close(s.served)
		_ = srv.Serve(ln)
	}()
	s.Client = &http.Client{Transport: &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			if addr != inMemoryDialAddr {
				return nil, errInMemoryForbiddenAddr
			}
			return ln.dial(ctx)
		},
	}}
	t.Cleanup(s.Close)
	return s
}

// newInMemoryHTTPServer is the two-value form used by the converted compression test.
func newInMemoryHTTPServer(t *testing.T, handler http.Handler) (*http.Client, string) {
	t.Helper()
	s := newInMemoryHTTPServerHandle(t, handler)
	return s.Client, s.URL
}

// TestInMemoryHTTPServer_ForbiddenAddressAndDeterministicShutdown checks the
// exact forbidden-address sentinel, normal request completion, and that Close
// waits for Serve to finish. The wait is bounded by a fixed timeout so a
// regression fails instead of hanging.
func TestInMemoryHTTPServer_ForbiddenAddressAndDeterministicShutdown(t *testing.T) {
	s := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	tr, ok := s.Client.Transport.(*http.Transport)
	require.True(t, ok)

	_, err := tr.DialContext(context.Background(), "tcp", "127.0.0.1:1")
	require.ErrorIs(t, err, errInMemoryForbiddenAddr, "non-pipe address must map to the forbidden sentinel")

	resp, err := s.Client.Get(s.URL + "/")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusNoContent, resp.StatusCode)

	s.Close()
	s.Close() // idempotent
	select {
	case <-s.served:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after Close")
	}

	_, err = s.ln.dial(context.Background())
	require.ErrorIs(t, err, errInMemoryClosed, "dial after Close must fail with the closed sentinel")
}
