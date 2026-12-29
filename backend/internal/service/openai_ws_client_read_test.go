//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func newTestOpenAIWSClientReaderPair(t *testing.T) (*coderws.Conn, *OpenAIWSClientReader) {
	t.Helper()

	serverConnCh := make(chan *coderws.Conn, 1)
	acceptErrCh := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			acceptErrCh <- err
			return
		}
		serverConnCh <- conn
	}))

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelDial()
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	dialTransport := &http.Transport{}
	t.Cleanup(dialTransport.CloseIdleConnections)
	clientConn, _, err := coderws.Dial(dialCtx, wsURL, &coderws.DialOptions{
		HTTPClient: &http.Client{Transport: dialTransport},
	})
	require.NoError(t, err)

	var serverConn *coderws.Conn
	select {
	case err := <-acceptErrCh:
		_ = clientConn.CloseNow()
		server.Close()
		require.NoError(t, err)
	case serverConn = <-serverConnCh:
	case <-time.After(2 * time.Second):
		_ = clientConn.CloseNow()
		server.Close()
		t.Fatal("timed out waiting for server websocket accept")
	}

	reader := NewOpenAIWSClientReader(serverConn)
	t.Cleanup(func() {
		_ = clientConn.CloseNow()
		reader.CloseAndWait()
		server.Close()
	})
	return clientConn, reader
}

func writeTestWSFrame(t *testing.T, conn *coderws.Conn, payload string) {
	t.Helper()
	wCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, conn.Write(wCtx, coderws.MessageText, []byte(payload)))
}

func waitForOpenAIWSClientReaderPending(t *testing.T, reader *OpenAIWSClientReader, want int) {
	t.Helper()
	require.Eventually(t, func() bool {
		reader.mu.Lock()
		n := len(reader.pending)
		reader.mu.Unlock()
		return n == want
	}, time.Second, 5*time.Millisecond, "expected %d buffered ordinary frames", want)
}

func waitForOpenAIWSClientReaderCounts(t *testing.T, reader *OpenAIWSClientReader, wantPending, wantControl int) {
	t.Helper()
	require.Eventually(t, func() bool {
		reader.mu.Lock()
		p := len(reader.pending)
		c := len(reader.controlPending)
		reader.mu.Unlock()
		return p == wantPending && c == wantControl
	}, time.Second, 5*time.Millisecond, "expected pending=%d control=%d", wantPending, wantControl)
}

func TestOpenAIWSClientReader_FullPendingQueueDoesNotStallCancelEOFOrOverflow(t *testing.T) {
	t.Parallel()

	t.Run("response.cancel observed immediately while 16 ordinary frames are buffered and FIFO preserved after gate opens", func(t *testing.T) {
		t.Parallel()

		clientConn, reader := newTestOpenAIWSClientReaderPair(t)
		gateCh := make(chan struct{})
		readCtx, cancelRead := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelRead()

		readResCh := make(chan openAIWSClientReadResult, 1)
		go func() {
			msgType, payload, err := reader.Read(readCtx, readCtx, openAIWSClientReadOptions{
				firstDownstreamGate: gateCh,
			})
			readResCh <- openAIWSClientReadResult{messageType: msgType, payload: payload, err: err}
		}()

		for i := 1; i <= openAIWSClientReaderMaxPending; i++ {
			writeTestWSFrame(t, clientConn, fmt.Sprintf(`{"type":"session.update","seq":%d}`, i))
		}
		waitForOpenAIWSClientReaderPending(t, reader, openAIWSClientReaderMaxPending)

		select {
		case res := <-readResCh:
			t.Fatalf("unexpected frame/err while gate closed with only ordinary frames: payload=%q err=%v", string(res.payload), res.err)
		case <-time.After(30 * time.Millisecond):
		}

		// With pending queue saturated at 16, response.cancel must bypass immediately.
		writeTestWSFrame(t, clientConn, `{"type":"response.cancel","response_id":"resp_full_1"}`)
		select {
		case res := <-readResCh:
			require.NoError(t, res.err)
			require.Equal(t, coderws.MessageText, res.messageType)
			require.Equal(t, "response.cancel", gjson.GetBytes(res.payload, "type").String())
			require.Equal(t, "resp_full_1", gjson.GetBytes(res.payload, "response_id").String())
		case <-time.After(500 * time.Millisecond):
			t.Fatal("response.cancel was stalled by full pending queue")
		}

		// A second response.cancel while the 16 ordinary frames remain gated must also be observed immediately.
		writeTestWSFrame(t, clientConn, `{"type":"response.cancel","response_id":"resp_full_2"}`)
		msgType, payload, err := reader.Read(readCtx, readCtx, openAIWSClientReadOptions{
			firstDownstreamGate: gateCh,
		})
		require.NoError(t, err)
		require.Equal(t, coderws.MessageText, msgType)
		require.Equal(t, "resp_full_2", gjson.GetBytes(payload, "response_id").String())

		// Once the first-downstream gate opens, all 16 buffered ordinary frames must drain in strict FIFO order.
		close(gateCh)
		for i := 1; i <= openAIWSClientReaderMaxPending; i++ {
			msgType, payload, err := reader.Read(readCtx, readCtx, openAIWSClientReadOptions{
				firstDownstreamGate: gateCh,
			})
			require.NoError(t, err)
			require.Equal(t, coderws.MessageText, msgType)
			require.Equal(t, "session.update", gjson.GetBytes(payload, "type").String())
			require.Equal(t, int64(i), gjson.GetBytes(payload, "seq").Int())
		}
	})

	t.Run("client disconnect EOF observed immediately while 16 ordinary frames are buffered", func(t *testing.T) {
		t.Parallel()

		clientConn, reader := newTestOpenAIWSClientReaderPair(t)
		gateCh := make(chan struct{})
		readCtx, cancelRead := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelRead()

		readResCh := make(chan openAIWSClientReadResult, 1)
		go func() {
			msgType, payload, err := reader.Read(readCtx, readCtx, openAIWSClientReadOptions{
				firstDownstreamGate: gateCh,
			})
			readResCh <- openAIWSClientReadResult{messageType: msgType, payload: payload, err: err}
		}()

		for i := 1; i <= openAIWSClientReaderMaxPending; i++ {
			writeTestWSFrame(t, clientConn, fmt.Sprintf(`{"type":"session.update","seq":%d}`, i))
		}
		waitForOpenAIWSClientReaderPending(t, reader, openAIWSClientReaderMaxPending)

		require.NoError(t, clientConn.CloseNow())

		select {
		case res := <-readResCh:
			require.Error(t, res.err)
			require.True(t, isOpenAIWSClientDisconnectError(res.err), "expected disconnect/EOF error, got %v", res.err)
		case <-time.After(500 * time.Millisecond):
			t.Fatal("client disconnect/EOF was stalled by full pending queue")
		}

		waitDone := make(chan struct{})
		go func() {
			reader.Wait()
			close(waitDone)
		}()
		select {
		case <-waitDone:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("reader goroutine did not exit promptly after client EOF")
		}
	})

	t.Run("17th ordinary frame fails promptly with overflow instead of stalling", func(t *testing.T) {
		t.Parallel()

		clientConn, reader := newTestOpenAIWSClientReaderPair(t)
		gateCh := make(chan struct{})
		readCtx, cancelRead := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelRead()

		readResCh := make(chan openAIWSClientReadResult, 1)
		go func() {
			msgType, payload, err := reader.Read(readCtx, readCtx, openAIWSClientReadOptions{
				firstDownstreamGate: gateCh,
			})
			readResCh <- openAIWSClientReadResult{messageType: msgType, payload: payload, err: err}
		}()

		for i := 1; i <= openAIWSClientReaderMaxPending; i++ {
			writeTestWSFrame(t, clientConn, fmt.Sprintf(`{"type":"session.update","seq":%d}`, i))
		}
		waitForOpenAIWSClientReaderPending(t, reader, openAIWSClientReaderMaxPending)

		// 17th ordinary frame exceeds the bounded buffer and must fail fast.
		writeTestWSFrame(t, clientConn, `{"type":"session.update","seq":17}`)

		select {
		case res := <-readResCh:
			require.Error(t, res.err)
			require.ErrorIs(t, res.err, errOpenAIWSClientPendingOverflow)
			var closeErr *OpenAIWSClientCloseError
			require.True(t, errors.As(res.err, &closeErr), "expected OpenAIWSClientCloseError, got %T: %v", res.err, res.err)
			require.Equal(t, coderws.StatusPolicyViolation, closeErr.StatusCode())
			require.False(t, IsOpenAIWSSilentRetrySafe(res.err))
			require.False(t, IsOpenAIWSHTTPFallbackSafe(res.err))
		case <-time.After(500 * time.Millisecond):
			t.Fatal("17th ordinary frame stalled instead of failing promptly with overflow")
		}

		// Reader loop must have already terminated on overflow without requiring Conn.CloseNow first.
		waitDone := make(chan struct{})
		go func() {
			reader.Wait()
			close(waitDone)
		}()
		select {
		case <-waitDone:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("reader goroutine did not exit promptly after pending buffer overflow")
		}
	})
}

func TestOpenAIWSClientReader_PreservesFIFOOrderingAcrossOrdinaryAndControlFrames(t *testing.T) {
	t.Parallel()

	clientConn, reader := newTestOpenAIWSClientReaderPair(t)
	reader.start()

	writeTestWSFrame(t, clientConn, `{"type":"session.update","seq":1}`)
	writeTestWSFrame(t, clientConn, `{"type":"response.cancel","seq":2}`)
	writeTestWSFrame(t, clientConn, `{"type":"session.update","seq":3}`)
	writeTestWSFrame(t, clientConn, `{"type":"response.cancel","seq":4}`)
	writeTestWSFrame(t, clientConn, `{"type":"session.update","seq":5}`)
	waitForOpenAIWSClientReaderCounts(t, reader, 3, 2)

	readCtx, cancelRead := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelRead()

	expectedTypes := []string{
		"session.update",
		"response.cancel",
		"session.update",
		"response.cancel",
		"session.update",
	}
	for i, wantType := range expectedTypes {
		msgType, payload, err := reader.Read(readCtx, readCtx, openAIWSClientReadOptions{})
		require.NoError(t, err)
		require.Equal(t, coderws.MessageText, msgType)
		require.Equal(t, wantType, gjson.GetBytes(payload, "type").String())
		require.Equal(t, int64(i+1), gjson.GetBytes(payload, "seq").Int())
	}
}

func TestOpenAIWSClientReader_ControlQueueOverflowFailsPromptly(t *testing.T) {
	t.Parallel()

	clientConn, reader := newTestOpenAIWSClientReaderPair(t)
	reader.start()

	for i := 1; i <= openAIWSClientReaderMaxControlPending+1; i++ {
		writeTestWSFrame(t, clientConn, fmt.Sprintf(`{"type":"response.cancel","seq":%d}`, i))
	}
	require.Eventually(t, func() bool {
		reader.mu.Lock()
		overflowed := reader.overflowErr != nil
		reader.mu.Unlock()
		return overflowed
	}, time.Second, 5*time.Millisecond, "expected control queue overflow after %d unread cancel frames", openAIWSClientReaderMaxControlPending+1)

	readCtx, cancelRead := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelRead()
	_, _, err := reader.Read(readCtx, readCtx, openAIWSClientReadOptions{
		firstDownstreamGate: make(chan struct{}),
	})
	require.Error(t, err)
	require.ErrorIs(t, err, errOpenAIWSClientPendingOverflow)
	var closeErr *OpenAIWSClientCloseError
	require.True(t, errors.As(err, &closeErr))
	require.Equal(t, coderws.StatusPolicyViolation, closeErr.StatusCode())
}

func TestPassthroughLifecycle_FirstFramePendingOverflowClosesWithPolicyViolation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	controlCtx, cancelControl := context.WithCancelCause(context.Background())
	defer cancelControl(context.Canceled)
	cfg := passthroughLifecycleConfig()
	cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 5
	upstream := newStagedPassthroughConn()

	server, serverErr := startPassthroughLifecycleServer(t, controlCtx, newPassthroughLifecycleService(cfg, upstream), passthroughLifecycleAccount())
	defer server.Close()
	clientConn := dialPassthroughLifecycleClient(t, server)
	defer func() { _ = clientConn.CloseNow() }()
	requirePassthroughUpstreamWrite(t, upstream, time.Second)

	started := time.Now()
	for i := 1; i <= openAIWSClientReaderMaxPending+1; i++ {
		writeTestWSFrame(t, clientConn, fmt.Sprintf(`{"type":"session.update","session":{"model":"gpt-5.4"},"seq":%d}`, i))
	}

	_, readErr := readPassthroughLifecycleFrame(t, clientConn, time.Second)
	require.Error(t, readErr)
	var wsCloseErr coderws.CloseError
	require.ErrorAs(t, readErr, &wsCloseErr)
	require.Equal(t, coderws.StatusPolicyViolation, wsCloseErr.Code)
	require.Less(t, time.Since(started), 2*time.Second, "pending overflow must close client promptly before first-output timeout")

	select {
	case err := <-serverErr:
		require.Error(t, err)
		require.ErrorIs(t, err, errOpenAIWSClientPendingOverflow)
		require.Less(t, time.Since(started), 2*time.Second, "pending overflow must fail promptly before first-output timeout")
		var closeErr *OpenAIWSClientCloseError
		require.True(t, errors.As(err, &closeErr))
		require.Equal(t, coderws.StatusPolicyViolation, closeErr.StatusCode())
		require.False(t, IsOpenAIWSSilentRetrySafe(err))
	case <-time.After(2 * time.Second):
		t.Fatal("passthrough relay stalled instead of failing promptly on pending buffer overflow")
	}
}
