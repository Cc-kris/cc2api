package httputil

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

func TestBodyReadTimeoutReleasesStalledUpload(t *testing.T) {
	readDone := make(chan error, 1)
	srv := httptest.NewServer(WithBodyReadTimeout(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.ReadAll(r.Body)
		readDone <- err
	}), 100*time.Millisecond))
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 1024\r\n\r\nx"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-readDone:
		var timeout net.Error
		if !errors.As(err, &timeout) || !timeout.Timeout() {
			t.Fatalf("want upload timeout, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stalled upload retained handler")
	}
}

func TestBodyReadTimeoutAllowsSlowProgressingUpload(t *testing.T) {
	const (
		timeout = 120 * time.Millisecond
		total   = 32 << 10
		pieces  = 6
	)
	srv := httptest.NewServer(WithBodyReadTimeout(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusRequestTimeout)
			return
		}
		if len(body) != total {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	}), timeout))
	defer srv.Close()

	pr, pw := io.Pipe()
	go func() {
		defer func() { _ = pw.Close() }()
		chunk := bytes.Repeat([]byte("a"), total/pieces)
		for i := 0; i < pieces; i++ {
			if i > 0 {
				time.Sleep(timeout / 3)
			}
			if _, err := pw.Write(chunk); err != nil {
				return
			}
		}
		if rem := total - (total/pieces)*pieces; rem > 0 {
			_, _ = pw.Write(bytes.Repeat([]byte("a"), rem))
		}
	}()

	req, err := http.NewRequest(http.MethodPost, srv.URL, pr)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = total
	start := time.Now()
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("slow progressing upload failed: %s", resp.Status)
	}
	if time.Since(start) <= timeout {
		t.Fatalf("test did not outlive per-read timeout: elapsed=%s timeout=%s", time.Since(start), timeout)
	}
}

func TestBodyReadTimeoutClosesStalledHTTP1Connection(t *testing.T) {
	closed := make(chan struct{}, 1)
	handlerDone := make(chan struct{})
	srv := httptest.NewUnstartedServer(WithBodyReadTimeout(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			w.WriteHeader(http.StatusRequestTimeout)
		}
		close(handlerDone)
	}), 100*time.Millisecond))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case closed <- struct{}{}:
			default:
			}
		}
	}
	srv.Start()
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// Keep the remainder small enough for net/http's automatic post-handler
	// drain. Clearing the failed read's deadline would strand that drain even
	// though the application handler itself has already returned.
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 1024\r\n\r\nx"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-handlerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("stalled upload retained handler")
	}
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed-out upload retained the connection while net/http drained the unread body")
	}
}

func TestBodyReadTimeoutClosesRejectedHTTP1Upload(t *testing.T) {
	for _, partialRead := range []bool{false, true} {
		for _, response := range []string{"buffered", "flush", "large_write", "close_body"} {
			name := response + "/unread"
			if partialRead {
				name = response + "/partial_read"
			}
			t.Run(name, func(t *testing.T) {
				handlerDone := make(chan error, 1)
				closed := make(chan struct{}, 1)
				handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if partialRead {
						if _, err := io.ReadFull(r.Body, make([]byte, 1)); err != nil {
							handlerDone <- err
							return
						}
					}
					w.WriteHeader(http.StatusServiceUnavailable)
					switch response {
					case "flush":
						_ = http.NewResponseController(w).Flush()
					case "large_write":
						_, _ = w.Write([]byte(strings.Repeat("x", 8192)))
					case "close_body":
						_ = r.Body.Close()
					default:
						_, _ = io.WriteString(w, "busy")
					}
					handlerDone <- nil
				})
				srv := httptest.NewUnstartedServer(WithBodyReadTimeout(handler, 50*time.Millisecond))
				srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
					if state == http.StateClosed {
						select {
						case closed <- struct{}{}:
						default:
						}
					}
				}
				srv.Start()
				defer srv.Close()
				conn, err := net.Dial("tcp", srv.Listener.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close() }()
				if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 1024\r\n\r\nx"); err != nil {
					t.Fatal(err)
				}
				select {
				case err := <-handlerDone:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("rejection blocked while writing the response or closing the body")
				}
				select {
				case <-closed:
				case <-time.After(2 * time.Second):
					t.Fatal("rejected upload retained its HTTP/1 connection")
				}
			})
		}
	}
}

func TestBodyReadTimeoutDoesNotLimitHTTP1ResponseLifetime(t *testing.T) {
	for _, readAll := range []bool{false, true} {
		name := "implicit_drain"
		if readAll {
			name = "complete_body"
		}
		t.Run(name, func(t *testing.T) {
			handlerErr := make(chan error, 1)
			srv := httptest.NewServer(WithBodyReadTimeout(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var err error
				if readAll {
					_, err = io.Copy(io.Discard, r.Body)
				} else {
					_, err = io.ReadFull(r.Body, make([]byte, 1))
				}
				if err != nil {
					handlerErr <- err
					return
				}
				_, _ = io.WriteString(w, "first\n")
				if err = http.NewResponseController(w).Flush(); err != nil {
					handlerErr <- err
					return
				}
				// The first flush implicitly consumes any unread body. Its read
				// deadline must not cancel the response during upstream thinking.
				timer := time.NewTimer(300 * time.Millisecond)
				defer timer.Stop()
				select {
				case <-r.Context().Done():
					handlerErr <- r.Context().Err()
					return
				case <-timer.C:
				}
				_, err = io.WriteString(w, "last\n")
				handlerErr <- err
			}), 100*time.Millisecond))
			defer srv.Close()
			client := srv.Client()
			client.Timeout = 3 * time.Second
			resp, err := client.Post(srv.URL, "application/json", strings.NewReader(`{"input":"hello"}`))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil || string(body) != "first\nlast\n" {
				t.Fatalf("response was truncated: %q, %v", body, err)
			}
			if err := <-handlerErr; err != nil {
				t.Fatalf("response lifetime was limited by the upload deadline: %v", err)
			}
		})
	}
}

func TestBodyReadTimeoutHTTP2DoesNotCancelOtherStreams(t *testing.T) {
	readDone := make(chan error, 1)
	slowEntered := make(chan string, 1)
	var newConns atomic.Int32
	srv := httptest.NewUnstartedServer(WithBodyReadTimeout(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			slowEntered <- r.RemoteAddr
			_, err := io.ReadAll(r.Body)
			readDone <- err
			return
		}
		w.Header().Set("X-Remote-Addr", r.RemoteAddr)
		w.WriteHeader(http.StatusNoContent)
	}), 150*time.Millisecond))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	reader, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	slow, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/slow", reader)
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		resp, err := srv.Client().Do(slow)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	defer func() {
		cancel()
		_ = writer.Close()
		<-clientDone
	}()

	var slowAddr string
	select {
	case slowAddr = <-slowEntered:
	case <-ctx.Done():
		t.Fatal("slow HTTP/2 stream never reached handler")
	}

	// While /slow is actively stalled on the connection, run /fast concurrently
	// over the exact same HTTP/2 connection.
	fastDuring, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/fast", nil)
	respDuring, err := srv.Client().Do(fastDuring)
	if err != nil {
		t.Fatalf("concurrent fast stream failed: %v", err)
	}
	_ = respDuring.Body.Close()
	if respDuring.ProtoMajor != 2 || respDuring.StatusCode != http.StatusNoContent {
		t.Fatalf("concurrent fast stream unexpected response: %s %s", respDuring.Proto, respDuring.Status)
	}
	if gotAddr := respDuring.Header.Get("X-Remote-Addr"); gotAddr != slowAddr {
		t.Fatalf("concurrent fast stream used different connection: fast=%s slow=%s", gotAddr, slowAddr)
	}

	select {
	case err := <-readDone:
		if err == nil {
			t.Fatal("stalled HTTP/2 upload accepted")
		}
		if !IsRequestBodyReadTimeout(err) {
			t.Fatalf("want HTTP/2 read timeout error, got %v", err)
		}
	case <-ctx.Done():
		t.Fatal("stalled HTTP/2 upload retained handler")
	}

	// After /slow timed out, the shared HTTP/2 connection must still serve new streams.
	fastAfter, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/fast", nil)
	respAfter, err := srv.Client().Do(fastAfter)
	if err != nil {
		t.Fatalf("post-timeout fast stream failed: %v", err)
	}
	_ = respAfter.Body.Close()
	if respAfter.ProtoMajor != 2 || respAfter.StatusCode != http.StatusNoContent {
		t.Fatalf("post-timeout stream failed: %s %s", respAfter.Proto, respAfter.Status)
	}
	if gotAddr := respAfter.Header.Get("X-Remote-Addr"); gotAddr != slowAddr {
		t.Fatalf("post-timeout stream reopened connection instead of reusing HTTP/2 conn: after=%s slow=%s", gotAddr, slowAddr)
	}
	if conns := newConns.Load(); conns != 1 {
		t.Fatalf("expected all HTTP/2 streams to multiplex over 1 connection, got %d", conns)
	}
}

type deadlineTrackingResponseWriter struct {
	*httptest.ResponseRecorder
	mu        sync.Mutex
	deadlines []time.Time
}

func (w *deadlineTrackingResponseWriter) SetReadDeadline(d time.Time) error {
	w.mu.Lock()
	w.deadlines = append(w.deadlines, d)
	w.mu.Unlock()
	return nil
}

func (w *deadlineTrackingResponseWriter) recordedDeadlines() []time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]time.Time, len(w.deadlines))
	copy(out, w.deadlines)
	return out
}

func TestBodyReadTimeoutDisabledReturnsOriginalHandler(t *testing.T) {
	readHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if HasBodyReadTimeout(r) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	})

	disabled := WithBodyReadTimeout(readHandler, 0)
	rec := &deadlineTrackingResponseWriter{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader("hello-disabled"))
	disabled.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Body.String() != "hello-disabled" {
		t.Fatalf("unexpected response when disabled: status=%d body=%q", rec.Code, rec.Body.String())
	}
	if got := rec.recordedDeadlines(); len(got) != 0 {
		t.Fatalf("timeout=0 must not call SetReadDeadline, got %d calls: %v", len(got), got)
	}

	// Sanity check: enabling timeout on the same spy writer does record deadline calls.
	enabledRec := &deadlineTrackingResponseWriter{ResponseRecorder: httptest.NewRecorder()}
	enabled := WithBodyReadTimeout(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !HasBodyReadTimeout(r) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}), 100*time.Millisecond)
	enabled.ServeHTTP(enabledRec, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader("hello-enabled")))
	if enabledRec.Code != http.StatusOK {
		t.Fatalf("enabled handler returned %d", enabledRec.Code)
	}
	if got := enabledRec.recordedDeadlines(); len(got) == 0 {
		t.Fatal("expected SetReadDeadline calls when timeout > 0")
	}
}

func TestBodyReadTimeoutProtocolDeadlineLifecycle(t *testing.T) {
	t.Run("http2_pairs_deadline_on_non_eof_error_and_skips_close_drain", func(t *testing.T) {
		rec := &deadlineTrackingResponseWriter{ResponseRecorder: httptest.NewRecorder()}
		var afterReadCount, afterCloseCount int
		h := WithBodyReadTimeout(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			buf := make([]byte, 16)
			_, err := r.Body.Read(buf)
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf("want ErrUnexpectedEOF, got %v", err)
			}
			afterReadCount = len(rec.recordedDeadlines())
			_ = r.Body.Close()
			afterCloseCount = len(rec.recordedDeadlines())
			w.WriteHeader(http.StatusBadRequest)
		}), 200*time.Millisecond)

		req := httptest.NewRequest(http.MethodPost, "/v1/messages", io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF)))
		req.Proto = "HTTP/2.0"
		req.ProtoMajor = 2
		req.ProtoMinor = 0
		h.ServeHTTP(rec, req)

		deadlines := rec.recordedDeadlines()
		if afterReadCount != 2 {
			t.Fatalf("HTTP/2 Read must pair set+clear even on error, got %d calls: %v", afterReadCount, deadlines)
		}
		if deadlines[0].IsZero() || !deadlines[1].IsZero() {
			t.Fatalf("HTTP/2 Read must arm non-zero deadline then clear to zero, got %v", deadlines[:2])
		}
		if afterCloseCount != afterReadCount || len(deadlines) != 2 {
			t.Fatalf("HTTP/2 Close and handler exit must not call SetReadDeadline, got %v", deadlines)
		}
	})

	t.Run("http1_keeps_deadline_until_eof_and_retains_on_error", func(t *testing.T) {
		// Partial read keeps non-zero deadline; EOF clears it to zero.
		recOK := &deadlineTrackingResponseWriter{ResponseRecorder: httptest.NewRecorder()}
		var afterPartial []time.Time
		var afterEOF []time.Time
		hOK := WithBodyReadTimeout(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			buf := make([]byte, 3)
			n, err := r.Body.Read(buf)
			if err != nil || n != 3 {
				t.Errorf("partial read failed: n=%d err=%v", n, err)
			}
			afterPartial = recOK.recordedDeadlines()
			_, err = io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read remainder failed: %v", err)
			}
			afterEOF = recOK.recordedDeadlines()
			w.WriteHeader(http.StatusOK)
		}), 200*time.Millisecond)

		reqOK := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader("abcdef"))
		hOK.ServeHTTP(recOK, reqOK)

		if len(afterPartial) == 0 || afterPartial[len(afterPartial)-1].IsZero() {
			t.Fatalf("HTTP/1 must keep non-zero deadline while body is unfinished, got %v", afterPartial)
		}
		if len(afterEOF) == 0 || !afterEOF[len(afterEOF)-1].IsZero() {
			t.Fatalf("HTTP/1 must clear deadline to zero at EOF, got %v", afterEOF)
		}

		// Non-EOF read failure must keep the non-zero deadline (never clear to zero).
		recErr := &deadlineTrackingResponseWriter{ResponseRecorder: httptest.NewRecorder()}
		hErr := WithBodyReadTimeout(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = r.Body.Read(make([]byte, 8))
			w.WriteHeader(http.StatusRequestTimeout)
		}), 200*time.Millisecond)
		reqErr := httptest.NewRequest(http.MethodPost, "/v1/messages", io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF)))
		hErr.ServeHTTP(recErr, reqErr)

		errDeadlines := recErr.recordedDeadlines()
		if len(errDeadlines) == 0 {
			t.Fatal("expected HTTP/1 deadline calls")
		}
		for i, d := range errDeadlines {
			if d.IsZero() {
				t.Fatalf("HTTP/1 failed read must not clear deadline (call #%d was zero): %v", i, errDeadlines)
			}
		}
	})
}
