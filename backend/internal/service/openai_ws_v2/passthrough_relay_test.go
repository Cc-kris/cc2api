package openai_ws_v2

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

type passthroughTestFrame struct {
	msgType coderws.MessageType
	payload []byte
}

type passthroughTestFrameConn struct {
	mu     sync.Mutex
	writes []passthroughTestFrame
	readCh chan passthroughTestFrame
	once   sync.Once
}

type delayedReadFrameConn struct {
	base       FrameConn
	firstDelay time.Duration
	once       sync.Once
}

type readStartSpyFrameConn struct {
	base      FrameConn
	started   chan struct{}
	startOnce sync.Once
}

func (c *readStartSpyFrameConn) ReadFrame(ctx context.Context) (coderws.MessageType, []byte, error) {
	c.startOnce.Do(func() { close(c.started) })
	return c.base.ReadFrame(ctx)
}

func (c *readStartSpyFrameConn) WriteFrame(ctx context.Context, msgType coderws.MessageType, payload []byte) error {
	return c.base.WriteFrame(ctx, msgType, payload)
}

func (c *readStartSpyFrameConn) Close() error {
	return c.base.Close()
}

type closeSpyFrameConn struct {
	closeCalls atomic.Int32
}

// eofReplacementFrameConn 把底层 EOF 替换为指定的错误，用来模拟上游
// 以特定关闭码（例如 1000 正常关闭）结束连接。
type eofReplacementFrameConn struct {
	FrameConn
	err error
}

func newPassthroughTestFrameConn(frames []passthroughTestFrame, autoClose bool) *passthroughTestFrameConn {
	c := &passthroughTestFrameConn{
		readCh: make(chan passthroughTestFrame, len(frames)+1),
	}
	for _, frame := range frames {
		copied := passthroughTestFrame{msgType: frame.msgType, payload: append([]byte(nil), frame.payload...)}
		c.readCh <- copied
	}
	if autoClose {
		close(c.readCh)
	}
	return c
}

func (c *eofReplacementFrameConn) ReadFrame(ctx context.Context) (coderws.MessageType, []byte, error) {
	msgType, payload, err := c.FrameConn.ReadFrame(ctx)
	if errors.Is(err, io.EOF) {
		return msgType, payload, c.err
	}
	return msgType, payload, err
}

func (c *passthroughTestFrameConn) ReadFrame(ctx context.Context) (coderws.MessageType, []byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-ctx.Done():
		return coderws.MessageText, nil, ctx.Err()
	case frame, ok := <-c.readCh:
		if !ok {
			return coderws.MessageText, nil, io.EOF
		}
		return frame.msgType, append([]byte(nil), frame.payload...), nil
	}
}

func (c *passthroughTestFrameConn) WriteFrame(ctx context.Context, msgType coderws.MessageType, payload []byte) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes = append(c.writes, passthroughTestFrame{msgType: msgType, payload: append([]byte(nil), payload...)})
	return nil
}

func (c *passthroughTestFrameConn) Close() error {
	c.once.Do(func() {
		defer func() { _ = recover() }()
		close(c.readCh)
	})
	return nil
}

func (c *passthroughTestFrameConn) Writes() []passthroughTestFrame {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]passthroughTestFrame, len(c.writes))
	copy(out, c.writes)
	return out
}

func (c *delayedReadFrameConn) ReadFrame(ctx context.Context) (coderws.MessageType, []byte, error) {
	if c == nil || c.base == nil {
		return coderws.MessageText, nil, io.EOF
	}
	c.once.Do(func() {
		if c.firstDelay > 0 {
			timer := time.NewTimer(c.firstDelay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
			case <-timer.C:
			}
		}
	})
	return c.base.ReadFrame(ctx)
}

func (c *delayedReadFrameConn) WriteFrame(ctx context.Context, msgType coderws.MessageType, payload []byte) error {
	if c == nil || c.base == nil {
		return io.EOF
	}
	return c.base.WriteFrame(ctx, msgType, payload)
}

func (c *delayedReadFrameConn) Close() error {
	if c == nil || c.base == nil {
		return nil
	}
	return c.base.Close()
}

func (c *closeSpyFrameConn) ReadFrame(ctx context.Context) (coderws.MessageType, []byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	<-ctx.Done()
	return coderws.MessageText, nil, ctx.Err()
}

func (c *closeSpyFrameConn) WriteFrame(ctx context.Context, _ coderws.MessageType, _ []byte) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}

func (c *closeSpyFrameConn) Close() error {
	if c != nil {
		c.closeCalls.Add(1)
	}
	return nil
}

func (c *closeSpyFrameConn) CloseCalls() int32 {
	if c == nil {
		return 0
	}
	return c.closeCalls.Load()
}

func TestRelay_BasicRelayAndUsage(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.completed","response":{"id":"resp_123","usage":{"input_tokens":7,"output_tokens":3,"input_tokens_details":{"cached_tokens":2,"cache_write_tokens":4}}}}`),
		},
	}, true)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-5.3-codex","input":[{"type":"input_text","text":"hello"}]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
	require.Nil(t, relayExit)
	require.Equal(t, "gpt-5.3-codex", result.RequestModel)
	require.Equal(t, "resp_123", result.RequestID)
	require.Equal(t, "response.completed", result.TerminalEventType)
	require.Equal(t, 7, result.Usage.InputTokens)
	require.Equal(t, 3, result.Usage.OutputTokens)
	require.Equal(t, 2, result.Usage.CacheReadInputTokens)
	require.Equal(t, 4, result.Usage.CacheCreationInputTokens)
	require.Nil(t, result.FirstTokenMs, "a terminal-only stream must not stamp a first token")
	require.Equal(t, int64(1), result.ClientToUpstreamFrames)
	require.Equal(t, int64(1), result.UpstreamToClientFrames)
	require.Equal(t, int64(0), result.DroppedDownstreamFrames)

	upstreamWrites := upstreamConn.Writes()
	require.Len(t, upstreamWrites, 1)
	require.Equal(t, coderws.MessageText, upstreamWrites[0].msgType)
	require.JSONEq(t, string(firstPayload), string(upstreamWrites[0].payload))

	clientWrites := clientConn.Writes()
	require.Len(t, clientWrites, 1)
	require.Equal(t, coderws.MessageText, clientWrites[0].msgType)
	require.JSONEq(t, `{"type":"response.completed","response":{"id":"resp_123","usage":{"input_tokens":7,"output_tokens":3,"input_tokens_details":{"cached_tokens":2,"cache_write_tokens":4}}}}`, string(clientWrites[0].payload))
}

func TestRelay_FunctionCallOutputBytesPreserved(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.completed","response":{"id":"resp_func","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}, true)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-5.3-codex","input":[{"type":"function_call_output","call_id":"call_abc123","output":"{\"ok\":true}"}]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
	require.Nil(t, relayExit)

	upstreamWrites := upstreamConn.Writes()
	require.Len(t, upstreamWrites, 1)
	require.Equal(t, coderws.MessageText, upstreamWrites[0].msgType)
	require.Equal(t, firstPayload, upstreamWrites[0].payload)
}

func TestRelay_UpstreamDisconnect(t *testing.T) {
	t.Parallel()

	// 上游立即关闭（EOF），客户端不发送额外帧
	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn(nil, true) // 立即 close -> EOF

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
	require.NotNil(t, relayExit)
	require.Equal(t, "read_upstream", relayExit.Stage)
	require.False(t, relayExit.Graceful)
	require.ErrorContains(t, relayExit.Err, "upstream websocket closed before terminal event")
	require.Equal(t, "gpt-4o", result.RequestModel)
}

func TestRelay_UpstreamNormalCloseBeforeResponseIDIsFailure(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := &eofReplacementFrameConn{
		FrameConn: newPassthroughTestFrameConn([]passthroughTestFrame{
			{
				msgType: coderws.MessageText,
				payload: []byte(`{"type":"response.created","status":"in_progress"}`),
			},
			{
				msgType: coderws.MessageText,
				payload: []byte(`{"type":"response.in_progress","status":"in_progress"}`),
			},
		}, true),
		err: coderws.CloseError{Code: coderws.StatusNormalClosure},
	}

	firstPayload := []byte(`{"type":"response.create","model":"gpt-5.6-sol","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
	require.NotNil(t, relayExit)
	require.Equal(t, "read_upstream", relayExit.Stage)
	require.False(t, relayExit.Graceful)
	require.True(t, relayExit.WroteDownstream)
	require.ErrorContains(t, relayExit.Err, "upstream websocket closed before terminal event")
	require.Empty(t, result.RequestID)
	require.Empty(t, result.TerminalEventType)
	require.Len(t, clientConn.Writes(), 2)
}

// TestRelay_UpstreamNormalCloseBeforeTerminalIsFailure 覆盖 V04-AC100：
// 上游以 1000 正常关闭时，只要 Responses 回合已经开始且尚未读到终止事件，
// 这次关闭就只是传输层握手，不能算 relay 成功，必须以 read_upstream 失败退出。
func TestRelay_UpstreamNormalCloseBeforeTerminalIsFailure(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := &eofReplacementFrameConn{
		FrameConn: newPassthroughTestFrameConn([]passthroughTestFrame{
			{
				msgType: coderws.MessageText,
				payload: []byte(`{"type":"response.created","response":{"id":"resp_incomplete","status":"in_progress"}}`),
			},
			{
				msgType: coderws.MessageText,
				payload: []byte(`{"type":"response.in_progress","response":{"id":"resp_incomplete","status":"in_progress"}}`),
			},
		}, true),
		err: coderws.CloseError{Code: coderws.StatusNormalClosure},
	}

	firstPayload := []byte(`{"type":"response.create","model":"gpt-5.6-sol","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var traceMu sync.Mutex
	failedGraceful := []bool{}
	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{
		OnTrace: func(event RelayTraceEvent) {
			if event.Stage != "read_upstream_failed" {
				return
			}
			traceMu.Lock()
			failedGraceful = append(failedGraceful, event.Graceful)
			traceMu.Unlock()
		},
	})
	require.NotNil(t, relayExit)
	require.Equal(t, "read_upstream", relayExit.Stage)
	require.True(t, relayExit.WroteDownstream)
	require.ErrorContains(t, relayExit.Err, "upstream websocket closed before terminal event")
	require.Empty(t, result.TerminalEventType)
	require.Len(t, clientConn.Writes(), 2)

	traceMu.Lock()
	capturedGraceful := append([]bool(nil), failedGraceful...)
	traceMu.Unlock()
	require.Equal(t, []bool{false}, capturedGraceful)
}

// TestRelay_UpstreamEOFBeforeTerminalIsFailure 覆盖同一规则的 EOF 分支：
// 上游在读帧时返回 EOF（而非 1000 帧）同样会在回合未终态时被判为失败。
func TestRelay_UpstreamEOFBeforeTerminalIsFailure(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.created","response":{"id":"resp_eof_incomplete","status":"in_progress"}}`),
		},
	}, true)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-5.6-sol","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
	require.NotNil(t, relayExit)
	require.Equal(t, "read_upstream", relayExit.Stage)
	require.True(t, relayExit.WroteDownstream)
	require.ErrorContains(t, relayExit.Err, "upstream websocket closed before terminal event")
	require.Empty(t, result.TerminalEventType)
	require.Len(t, clientConn.Writes(), 1)
}

// TestRelay_UpstreamNormalCloseAfterTerminalIsGraceful 防止上面的收窄过度：
// 回合已经读到终止事件后再收到 1000 正常关闭，仍然是 graceful 完成。
func TestRelay_UpstreamNormalCloseAfterTerminalIsGraceful(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := &eofReplacementFrameConn{
		FrameConn: newPassthroughTestFrameConn([]passthroughTestFrame{
			{
				msgType: coderws.MessageText,
				payload: []byte(`{"type":"response.created","response":{"id":"resp_done","status":"in_progress"}}`),
			},
			{
				msgType: coderws.MessageText,
				payload: []byte(`{"type":"response.completed","response":{"id":"resp_done","usage":{"input_tokens":5,"output_tokens":2}}}`),
			},
		}, true),
		err: coderws.CloseError{Code: coderws.StatusNormalClosure},
	}

	firstPayload := []byte(`{"type":"response.create","model":"gpt-5.6-sol","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
	require.Nil(t, relayExit)
	require.Equal(t, "resp_done", result.RequestID)
	require.Equal(t, "response.completed", result.TerminalEventType)
	require.Equal(t, 5, result.Usage.InputTokens)
	require.Equal(t, 2, result.Usage.OutputTokens)
	require.Len(t, clientConn.Writes(), 2)
}

// TestRelay_UpstreamNormalCloseWithLaterActiveTurnIsFailure 确认判定依据是
// "当前回合是否已终态"，而不是"是否曾经读到过终止事件"：上一轮已 completed
// 时，新一轮已开始但未终态的 1000 关闭仍必须判失败。
func TestRelay_UpstreamNormalCloseWithLaterActiveTurnIsFailure(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := &eofReplacementFrameConn{
		FrameConn: newPassthroughTestFrameConn([]passthroughTestFrame{
			{
				msgType: coderws.MessageText,
				payload: []byte(`{"type":"response.created","response":{"id":"resp_first","status":"in_progress"}}`),
			},
			{
				msgType: coderws.MessageText,
				payload: []byte(`{"type":"response.completed","response":{"id":"resp_first","usage":{"input_tokens":3,"output_tokens":1}}}`),
			},
			{
				msgType: coderws.MessageText,
				payload: []byte(`{"type":"response.created","response":{"id":"resp_second","status":"in_progress"}}`),
			},
		}, true),
		err: coderws.CloseError{Code: coderws.StatusNormalClosure},
	}

	firstPayload := []byte(`{"type":"response.create","model":"gpt-5.6-sol","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
	require.NotNil(t, relayExit)
	require.Equal(t, "read_upstream", relayExit.Stage)
	require.ErrorContains(t, relayExit.Err, "upstream websocket closed before terminal event")
	// 第一轮的终止事件仍然被保留用于观测，但 relay 整体必须报失败。
	require.Equal(t, "response.completed", result.TerminalEventType)
	require.Len(t, clientConn.Writes(), 3)
}

// TestRelay_ClientDisconnect_DrainStaysBoundedWhenUpstreamClosesMidTurn 覆盖
// V04-AC99 与 V04-AC100 的交界：客户端取消后的有界 drain 依旧按
// UpstreamDrainTimeout 结束，不会因为上游 1000 关闭时回合未终态而挂住。
func TestRelay_ClientDisconnect_DrainStaysBoundedWhenUpstreamClosesMidTurn(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, true)
	upstreamBase := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.created","response":{"id":"resp_drain_open","status":"in_progress"}}`),
		},
	}, true)
	upstreamConn := &eofReplacementFrameConn{
		FrameConn: &delayedReadFrameConn{base: upstreamBase, firstDelay: 80 * time.Millisecond},
		err:       coderws.CloseError{Code: coderws.StatusNormalClosure},
	}

	firstPayload := []byte(`{"type":"response.create","model":"gpt-5.6-sol","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	drainTimeout := 400 * time.Millisecond
	startedAt := time.Now()
	_, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{
		UpstreamDrainTimeout: drainTimeout,
	})
	elapsed := time.Since(startedAt)

	require.Less(t, elapsed, drainTimeout+2*time.Second, "有界 drain 不应无限等待")
	require.NotNil(t, relayExit)
	require.Equal(t, "read_upstream", relayExit.Stage)
	require.ErrorContains(t, relayExit.Err, "upstream websocket closed before terminal event")
}

func TestRelay_ClientDisconnect(t *testing.T) {
	t.Parallel()

	// 客户端立即关闭（EOF），上游阻塞读取直到 context 取消
	clientConn := newPassthroughTestFrameConn(nil, true) // 立即 close -> EOF
	upstreamConn := newPassthroughTestFrameConn(nil, false)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
	require.NotNil(t, relayExit, "客户端 EOF 应返回可观测的中断状态")
	require.Equal(t, "client_disconnected", relayExit.Stage)
	require.Equal(t, "gpt-4o", result.RequestModel)
}

func TestRelay_ClientDisconnect_DrainCapturesLateUsage(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, true)
	upstreamBase := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.completed","response":{"id":"resp_drain","usage":{"input_tokens":6,"output_tokens":4,"input_tokens_details":{"cached_tokens":1}}}}`),
		},
	}, true)
	upstreamConn := &delayedReadFrameConn{
		base:       upstreamBase,
		firstDelay: 80 * time.Millisecond,
	}

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{
		UpstreamDrainTimeout: 400 * time.Millisecond,
	})
	require.NotNil(t, relayExit)
	require.Equal(t, "client_disconnected", relayExit.Stage)
	require.Equal(t, "resp_drain", result.RequestID)
	require.Equal(t, "response.completed", result.TerminalEventType)
	require.Equal(t, 6, result.Usage.InputTokens)
	require.Equal(t, 4, result.Usage.OutputTokens)
	require.Equal(t, 1, result.Usage.CacheReadInputTokens)
	require.Equal(t, int64(1), result.ClientToUpstreamFrames)
	require.Equal(t, int64(0), result.UpstreamToClientFrames)
	require.Equal(t, int64(1), result.DroppedDownstreamFrames)
}

func TestRelay_IdleTimeout(t *testing.T) {
	t.Parallel()

	// 客户端和上游都不发送帧，idle timeout 应触发
	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn(nil, false)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 使用快进时间来加速 idle timeout
	now := time.Now()
	callCount := 0
	nowFn := func() time.Time {
		callCount++
		// 前几次调用返回正常时间（初始化阶段），之后快进
		if callCount <= 5 {
			return now
		}
		return now.Add(time.Hour) // 快进到超时
	}

	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{
		IdleTimeout: 2 * time.Second,
		Now:         nowFn,
	})
	require.NotNil(t, relayExit, "应因 idle timeout 退出")
	require.Equal(t, "idle_timeout", relayExit.Stage)
	require.Equal(t, "gpt-4o", result.RequestModel)
}

func TestRelay_IdleTimeoutDoesNotCloseClientOnError(t *testing.T) {
	t.Parallel()

	clientConn := &closeSpyFrameConn{}
	upstreamConn := &closeSpyFrameConn{}

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	now := time.Now()
	callCount := 0
	nowFn := func() time.Time {
		callCount++
		if callCount <= 5 {
			return now
		}
		return now.Add(time.Hour)
	}

	_, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{
		IdleTimeout: 2 * time.Second,
		Now:         nowFn,
	})
	require.NotNil(t, relayExit, "应因 idle timeout 退出")
	require.Equal(t, "idle_timeout", relayExit.Stage)
	require.Zero(t, clientConn.CloseCalls(), "错误路径不应提前关闭客户端连接，交给上层决定 close code")
	require.GreaterOrEqual(t, upstreamConn.CloseCalls(), int32(1))
}

func TestRelay_NilConnections(t *testing.T) {
	t.Parallel()

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)
	ctx := context.Background()

	t.Run("nil client conn", func(t *testing.T) {
		upstreamConn := newPassthroughTestFrameConn(nil, true)
		_, relayExit := Relay(ctx, nil, upstreamConn, firstPayload, RelayOptions{})
		require.NotNil(t, relayExit)
		require.Equal(t, "relay_init", relayExit.Stage)
		require.Contains(t, relayExit.Err.Error(), "nil")
	})

	t.Run("nil upstream conn", func(t *testing.T) {
		clientConn := newPassthroughTestFrameConn(nil, true)
		_, relayExit := Relay(ctx, clientConn, nil, firstPayload, RelayOptions{})
		require.NotNil(t, relayExit)
		require.Equal(t, "relay_init", relayExit.Stage)
		require.Contains(t, relayExit.Err.Error(), "nil")
	})
}

func TestRelay_MultipleUpstreamMessages(t *testing.T) {
	t.Parallel()

	// 上游发送多个事件（delta + completed），验证多帧中继和 usage 聚合
	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.output_text.delta","delta":"Hello"}`),
		},
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.output_text.delta","delta":" world"}`),
		},
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.completed","response":{"id":"resp_multi","usage":{"input_tokens":10,"output_tokens":5,"input_tokens_details":{"cached_tokens":3}}}}`),
		},
	}, true)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[{"type":"input_text","text":"hi"}]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
	require.Nil(t, relayExit)
	require.Equal(t, "resp_multi", result.RequestID)
	require.Equal(t, "response.completed", result.TerminalEventType)
	require.Equal(t, 10, result.Usage.InputTokens)
	require.Equal(t, 5, result.Usage.OutputTokens)
	require.Equal(t, 3, result.Usage.CacheReadInputTokens)
	require.NotNil(t, result.FirstTokenMs)

	// 验证所有 3 个上游帧都转发给了客户端
	clientWrites := clientConn.Writes()
	require.Len(t, clientWrites, 3)
}

func TestRelay_OnTurnComplete_PerTerminalEvent(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.completed","response":{"id":"resp_turn_1","usage":{"input_tokens":2,"output_tokens":1}}}`),
		},
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.failed","response":{"id":"resp_turn_2","usage":{"input_tokens":3,"output_tokens":4}}}`),
		},
	}, true)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-5.3-codex","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	turns := make([]RelayTurnResult, 0, 2)
	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{
		OnTurnComplete: func(turn RelayTurnResult) {
			turns = append(turns, turn)
		},
	})
	require.Nil(t, relayExit)
	require.Len(t, turns, 2)
	require.Equal(t, "resp_turn_1", turns[0].RequestID)
	require.Equal(t, "response.completed", turns[0].TerminalEventType)
	require.Equal(t, 2, turns[0].Usage.InputTokens)
	require.Equal(t, 1, turns[0].Usage.OutputTokens)
	require.Equal(t, "resp_turn_2", turns[1].RequestID)
	require.Equal(t, "response.failed", turns[1].TerminalEventType)
	require.Equal(t, 3, turns[1].Usage.InputTokens)
	require.Equal(t, 4, turns[1].Usage.OutputTokens)
	require.Equal(t, 5, result.Usage.InputTokens)
	require.Equal(t, 5, result.Usage.OutputTokens)
}

func TestRelay_OnTurnComplete_ProvidesTurnMetrics(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.output_text.delta","response_id":"resp_metric","delta":"hi"}`),
		},
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.completed","response":{"id":"resp_metric","usage":{"input_tokens":2,"output_tokens":1}}}`),
		},
	}, true)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-5.3-codex","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	base := time.Unix(0, 0)
	var nowTick atomic.Int64
	nowFn := func() time.Time {
		step := nowTick.Add(1)
		return base.Add(time.Duration(step) * 5 * time.Millisecond)
	}

	var turn RelayTurnResult
	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{
		Now: nowFn,
		OnTurnComplete: func(current RelayTurnResult) {
			turn = current
		},
	})
	require.Nil(t, relayExit)
	require.Equal(t, "resp_metric", turn.RequestID)
	require.Equal(t, "response.completed", turn.TerminalEventType)
	require.NotNil(t, turn.FirstTokenMs)
	require.GreaterOrEqual(t, *turn.FirstTokenMs, 0)
	require.Greater(t, turn.Duration.Milliseconds(), int64(0))
	require.NotNil(t, result.FirstTokenMs)
	require.Greater(t, result.Duration.Milliseconds(), int64(0))
}

func TestRelay_BinaryFramePassthrough(t *testing.T) {
	t.Parallel()

	// 验证 binary frame 被透传但不进行 usage 解析
	binaryPayload := []byte{0x00, 0x01, 0x02, 0x03}
	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageBinary,
			payload: binaryPayload,
		},
	}, true)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
	require.NotNil(t, relayExit)
	require.Equal(t, "read_upstream", relayExit.Stage)
	require.False(t, relayExit.Graceful)
	require.ErrorContains(t, relayExit.Err, "upstream websocket closed before terminal event")
	// binary frame 不解析 usage
	require.Equal(t, 0, result.Usage.InputTokens)

	clientWrites := clientConn.Writes()
	require.Len(t, clientWrites, 1)
	require.Equal(t, coderws.MessageBinary, clientWrites[0].msgType)
	require.Equal(t, binaryPayload, clientWrites[0].payload)
}

func TestRelay_BinaryJSONTerminalObservedConsistently(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageBinary,
			payload: []byte(`{"type":"response.completed","response":{"id":"resp_binary","usage":{"input_tokens":7,"output_tokens":3}}}`),
		},
	}, true)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var turns []RelayTurnResult
	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{
		OnTurnComplete: func(turn RelayTurnResult) {
			turns = append(turns, turn)
		},
	})
	require.Nil(t, relayExit)
	require.Equal(t, 7, result.Usage.InputTokens)
	require.Equal(t, 3, result.Usage.OutputTokens)
	require.Equal(t, "resp_binary", result.RequestID)
	require.Equal(t, "response.completed", result.TerminalEventType)
	require.Len(t, turns, 1)
	require.Equal(t, "resp_binary", turns[0].RequestID)
	require.Equal(t, 7, turns[0].Usage.InputTokens)
	require.Equal(t, 3, turns[0].Usage.OutputTokens)

	clientWrites := clientConn.Writes()
	require.Len(t, clientWrites, 1)
	require.Equal(t, coderws.MessageBinary, clientWrites[0].msgType)
}

func TestRelay_UpstreamErrorEventPassthroughRaw(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	errorEvent := []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"No tool call found"}}`)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageText,
			payload: errorEvent,
		},
	}, true)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
	require.Nil(t, relayExit)

	clientWrites := clientConn.Writes()
	require.Len(t, clientWrites, 1)
	require.Equal(t, coderws.MessageText, clientWrites[0].msgType)
	require.Equal(t, errorEvent, clientWrites[0].payload)
}

func TestRelay_PreservesFirstMessageType(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageBinary,
			payload: []byte(`{"type":"response.completed","response":{"id":"resp_binary_first_type"}}`),
		},
	}, true)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{
		FirstMessageType: coderws.MessageBinary,
	})
	require.Nil(t, relayExit)

	upstreamWrites := upstreamConn.Writes()
	require.Len(t, upstreamWrites, 1)
	require.Equal(t, coderws.MessageBinary, upstreamWrites[0].msgType)
	require.Equal(t, firstPayload, upstreamWrites[0].payload)
	clientWrites := clientConn.Writes()
	require.Len(t, clientWrites, 1)
	require.Equal(t, coderws.MessageBinary, clientWrites[0].msgType)
}

func TestRelay_UsageParseFailureDoesNotBlockRelay(t *testing.T) {
	baseline := SnapshotMetrics().UsageParseFailureTotal

	// 上游发送无效 JSON（非 usage 格式），不应影响透传
	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.completed","response":{"id":"resp_bad","usage":"not_an_object"}}`),
		},
	}, true)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
	require.Nil(t, relayExit)
	// usage 解析失败，值为 0 但不影响透传
	require.Equal(t, 0, result.Usage.InputTokens)
	require.Equal(t, "response.completed", result.TerminalEventType)

	// 帧仍然被转发
	clientWrites := clientConn.Writes()
	require.Len(t, clientWrites, 1)
	require.GreaterOrEqual(t, SnapshotMetrics().UsageParseFailureTotal, baseline+1)
}

func TestRelay_WriteUpstreamFirstMessageFails(t *testing.T) {
	t.Parallel()

	// 上游连接立即关闭，首包写入失败
	upstreamConn := newPassthroughTestFrameConn(nil, true)
	_ = upstreamConn.Close()

	// 覆盖 WriteFrame 使其返回错误
	errConn := &errorOnWriteFrameConn{}
	clientConn := newPassthroughTestFrameConn(nil, false)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_, relayExit := Relay(ctx, clientConn, errConn, firstPayload, RelayOptions{})
	require.NotNil(t, relayExit)
	require.Equal(t, "write_upstream", relayExit.Stage)
}

func TestRelay_ContextCanceled(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn(nil, false)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)

	// 立即取消 context
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
	// context 取消导致写首包失败
	require.NotNil(t, relayExit)
}

func TestRelay_TraceEvents_ContainsLifecycleStages(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.completed","response":{"id":"resp_trace","usage":{"input_tokens":1,"output_tokens":1}}}`),
		},
	}, true)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	stages := make([]string, 0, 8)
	var stagesMu sync.Mutex
	_, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{
		OnTrace: func(event RelayTraceEvent) {
			stagesMu.Lock()
			stages = append(stages, event.Stage)
			stagesMu.Unlock()
		},
	})
	require.Nil(t, relayExit)
	stagesMu.Lock()
	capturedStages := append([]string(nil), stages...)
	stagesMu.Unlock()
	require.Contains(t, capturedStages, "relay_start")
	require.Contains(t, capturedStages, "write_first_message_ok")
	require.Contains(t, capturedStages, "first_exit")
	require.Contains(t, capturedStages, "relay_complete")
}

func TestRelay_TraceEvents_IdleTimeout(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn(nil, false)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-4o","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	now := time.Now()
	callCount := 0
	nowFn := func() time.Time {
		callCount++
		if callCount <= 5 {
			return now
		}
		return now.Add(time.Hour)
	}

	stages := make([]string, 0, 8)
	var stagesMu sync.Mutex
	_, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{
		IdleTimeout: 2 * time.Second,
		Now:         nowFn,
		OnTrace: func(event RelayTraceEvent) {
			stagesMu.Lock()
			stages = append(stages, event.Stage)
			stagesMu.Unlock()
		},
	})
	require.NotNil(t, relayExit)
	require.Equal(t, "idle_timeout", relayExit.Stage)
	stagesMu.Lock()
	capturedStages := append([]string(nil), stages...)
	stagesMu.Unlock()
	require.Contains(t, capturedStages, "idle_timeout_triggered")
	require.Contains(t, capturedStages, "relay_exit")
}

// errorOnWriteFrameConn 是一个写入总是失败的 FrameConn 实现，用于测试首包写入失败。
type errorOnWriteFrameConn struct{}

func (c *errorOnWriteFrameConn) ReadFrame(ctx context.Context) (coderws.MessageType, []byte, error) {
	<-ctx.Done()
	return coderws.MessageText, nil, ctx.Err()
}

func (c *errorOnWriteFrameConn) WriteFrame(_ context.Context, _ coderws.MessageType, _ []byte) error {
	return errors.New("write failed: connection refused")
}

func (c *errorOnWriteFrameConn) Close() error {
	return nil
}

func TestRelay_OnTurnComplete_RealOpenAIStream_FirstTokenMs(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.created","response":{"id":"resp_real"}}`),
		},
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.output_text.delta","delta":"He"}`),
		},
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.output_text.delta","delta":"llo"}`),
		},
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.output_text.delta","delta":" world"}`),
		},
		{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.completed","response":{"id":"resp_real","usage":{"input_tokens":2,"output_tokens":3}}}`),
		},
	}, true)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-5.3-codex","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	base := time.Unix(0, 0)
	var nowTick atomic.Int64
	nowFn := func() time.Time {
		step := nowTick.Add(1)
		return base.Add(time.Duration(step) * 10 * time.Millisecond)
	}

	var turn RelayTurnResult
	result, relayExit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{
		Now: nowFn,
		OnTurnComplete: func(current RelayTurnResult) {
			turn = current
		},
	})
	require.Nil(t, relayExit)
	require.Equal(t, "resp_real", turn.RequestID)
	require.Equal(t, "response.completed", turn.TerminalEventType)

	require.NotNil(t, turn.FirstTokenMs, "per-turn FirstTokenMs must be captured for real OpenAI streams")
	require.Greater(t, turn.Duration.Milliseconds(), int64(0))

	require.Less(t,
		int64(*turn.FirstTokenMs),
		turn.Duration.Milliseconds(),
		"per-turn FirstTokenMs (%dms) should be strictly less than Duration (%dms); "+
			"equality indicates the bug where first_token is mistakenly stamped on the terminal event",
		*turn.FirstTokenMs, turn.Duration.Milliseconds(),
	)

	require.NotNil(t, result.FirstTokenMs)
	require.Greater(t, *result.FirstTokenMs, 0)
}

// blockingDownstreamFrameConn 卡住一次客户端写帧，直到测试放行，或写上下文被取消；
// 同时可以让客户端读 goroutine 以指定错误退出，从而触发 relay 的非优雅收尾。
type blockingDownstreamFrameConn struct {
	writeStarted  chan struct{}
	writeRelease  chan struct{}
	clientReadErr chan struct{}
	writeCanceled chan struct{}
	readErr       error

	startOnce  sync.Once
	cancelOnce sync.Once

	mu        sync.Mutex
	cancelErr error
	wroteOK   bool
}

func (c *blockingDownstreamFrameConn) ReadFrame(ctx context.Context) (coderws.MessageType, []byte, error) {
	select {
	case <-c.clientReadErr:
		return coderws.MessageText, nil, c.readErr
	case <-ctx.Done():
		return coderws.MessageText, nil, ctx.Err()
	}
}

func (c *blockingDownstreamFrameConn) WriteFrame(ctx context.Context, _ coderws.MessageType, _ []byte) error {
	c.startOnce.Do(func() { close(c.writeStarted) })
	select {
	case <-ctx.Done():
		c.mu.Lock()
		c.cancelErr = ctx.Err()
		c.mu.Unlock()
		c.cancelOnce.Do(func() { close(c.writeCanceled) })
		return ctx.Err()
	case <-c.writeRelease:
		c.mu.Lock()
		c.wroteOK = true
		c.mu.Unlock()
		return nil
	}
}

func (c *blockingDownstreamFrameConn) Close() error { return nil }

func (c *blockingDownstreamFrameConn) WriteCancelErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cancelErr
}

func (c *blockingDownstreamFrameConn) WriteSucceeded() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wroteOK
}

// TestRelay_TeardownKeepsInFlightClientWriteAlive 固化一次真实竞态：relay 收尾时
// 若取消了一个仍在进行的客户端写帧上下文，coder/websocket 会直接关闭连接，
// 使调用方随后发送的关闭帧（1013 等）丢失。这里要求收尾不得取消在途写，
// 写帧应正常完成，由调用方关闭连接。
func TestRelay_TeardownKeepsInFlightClientWriteAlive(t *testing.T) {
	t.Parallel()

	clientConn := &blockingDownstreamFrameConn{
		writeStarted:  make(chan struct{}),
		writeRelease:  make(chan struct{}),
		clientReadErr: make(chan struct{}),
		writeCanceled: make(chan struct{}),
		readErr:       errors.New("client read failed"),
	}
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{{
		msgType: coderws.MessageText,
		payload: []byte(`{"type":"response.completed","response":{"id":"resp_teardown"}}`),
	}}, false)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-5.6-terra","input":[]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	relayDone := make(chan *RelayExit, 1)
	go func() {
		_, exit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
		relayDone <- exit
	}()

	select {
	case <-clientConn.writeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("客户端写帧没有开始")
	}
	close(clientConn.clientReadErr)

	// Teardown must neither cancel the in-flight write during the grace window
	// nor return before the upstream worker finishes and joins.
	select {
	case <-clientConn.writeCanceled:
		t.Fatalf("relay 收尾不得在宽限期内取消在途客户端写帧（err=%v）", clientConn.WriteCancelErr())
	case <-relayDone:
		t.Fatal("relay must not return before joining the in-flight downstream writer")
	case <-time.After(150 * time.Millisecond):
	}

	close(clientConn.writeRelease)

	var relayExit *RelayExit
	select {
	case relayExit = <-relayDone:
	case <-time.After(3 * time.Second):
		t.Fatal("relay 收尾超时")
	}
	require.NotNil(t, relayExit)
	require.Equal(t, "read_client", relayExit.Stage)
	require.True(t, clientConn.WriteSucceeded())
}

func TestRelay_DownstreamWriteDetachedFromOuterContextCancel(t *testing.T) {
	t.Parallel()

	clientConn := &blockingDownstreamFrameConn{
		writeStarted:  make(chan struct{}),
		writeRelease:  make(chan struct{}),
		clientReadErr: make(chan struct{}),
		writeCanceled: make(chan struct{}),
		readErr:       context.Canceled,
	}
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{{
		msgType: coderws.MessageText,
		payload: []byte(`{"type":"response.completed","response":{"id":"resp_outer_cancel"}}`),
	}}, false)

	firstPayload := []byte(`{"type":"response.create","model":"gpt-5.6-terra","input":[]}`)
	ctx, cancel := context.WithCancel(context.Background())

	relayDone := make(chan *RelayExit, 1)
	go func() {
		_, exit := Relay(ctx, clientConn, upstreamConn, firstPayload, RelayOptions{})
		relayDone <- exit
	}()

	select {
	case <-clientConn.writeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("downstream write did not start")
	}
	// Cancel the outer relay context (e.g. ingress lease loss).
	cancel()

	select {
	case <-clientConn.writeCanceled:
		t.Fatalf("outer context cancel must not cancel downstream write during grace window (err=%v)", clientConn.WriteCancelErr())
	case <-relayDone:
		t.Fatal("relay must not return while downstream write worker is still active")
	case <-time.After(150 * time.Millisecond):
	}

	close(clientConn.writeRelease)

	select {
	case relayExit := <-relayDone:
		require.NotNil(t, relayExit)
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not exit after outer context cancellation")
	}
	require.True(t, clientConn.WriteSucceeded())
}

func TestRelay_DownstreamPreambleStartsClientReader(t *testing.T) {
	t.Parallel()

	clientBase := newPassthroughTestFrameConn(nil, false)
	clientConn := &readStartSpyFrameConn{base: clientBase, started: make(chan struct{})}
	upstreamConn := newPassthroughTestFrameConn(nil, false)
	resultCh := make(chan *RelayExit, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() {
		_, relayExit := Relay(
			ctx,
			clientConn,
			upstreamConn,
			[]byte(`{"type":"response.create","model":"gpt-5.1"}`),
			RelayOptions{
				StartClientAfterFirstDownstream: true,
			},
		)
		resultCh <- relayExit
	}()

	upstreamConn.readCh <- passthroughTestFrame{
		msgType: coderws.MessageText,
		payload: []byte(`{"type":"response.created","response":{"id":"resp_semantic_gate"}}`),
	}
	require.Eventually(t, func() bool { return len(clientBase.Writes()) == 1 }, time.Second, 10*time.Millisecond)
	select {
	case <-clientConn.started:
	case <-time.After(time.Second):
		t.Fatal("response.created did not start the client reader")
	}

	upstreamConn.readCh <- passthroughTestFrame{
		msgType: coderws.MessageText,
		payload: []byte(`{"type":"response.completed","response":{"id":"resp_semantic_gate","usage":{"input_tokens":1,"output_tokens":1}}}`),
	}
	_ = upstreamConn.Close()
	select {
	case relayExit := <-resultCh:
		require.Nil(t, relayExit)
	case <-time.After(time.Second):
		t.Fatal("relay did not finish after terminal event and upstream close")
	}
}

func TestRelay_BeforeWriteClientTracksDownstreamPerTurn(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn(nil, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	wroteStates := make(chan bool, 3)
	done := make(chan *RelayExit, 1)
	stopErr := errors.New("stop after second-turn error")
	go func() {
		_, relayExit := Relay(
			ctx,
			clientConn,
			upstreamConn,
			[]byte(`{"type":"response.create","model":"gpt-5.3-codex","input":[]}`),
			RelayOptions{BeforeWriteClient: func(_ coderws.MessageType, payload []byte, wroteDownstream bool) error {
				wroteStates <- wroteDownstream
				if strings.Contains(string(payload), `"type":"error"`) {
					return stopErr
				}
				return nil
			}},
		)
		done <- relayExit
	}()

	require.Eventually(t, func() bool { return len(upstreamConn.Writes()) == 1 }, time.Second, time.Millisecond)
	upstreamConn.readCh <- passthroughTestFrame{
		msgType: coderws.MessageText,
		payload: []byte(`{"type":"response.completed","response":{"id":"resp_first","usage":{"input_tokens":1,"output_tokens":1}}}`),
	}
	require.False(t, <-wroteStates)
	require.Eventually(t, func() bool { return len(clientConn.Writes()) == 1 }, time.Second, time.Millisecond)

	clientConn.readCh <- passthroughTestFrame{
		msgType: coderws.MessageText,
		payload: []byte(`{"type":"response.create","model":"gpt-5.3-codex","input":[]}`),
	}
	require.Eventually(t, func() bool { return len(upstreamConn.Writes()) == 2 }, time.Second, time.Millisecond)
	upstreamConn.readCh <- passthroughTestFrame{
		msgType: coderws.MessageText,
		payload: []byte(`{"type":"error","error":{"type":"usage_limit_reached"}}`),
	}
	require.False(t, <-wroteStates, "the next turn must not inherit the first turn's downstream write")

	select {
	case relayExit := <-done:
		require.NotNil(t, relayExit)
		require.ErrorIs(t, relayExit.Err, stopErr)
		require.True(t, relayExit.WroteDownstream, "connection-wide diagnostics must retain prior output")
	case <-time.After(time.Second):
		t.Fatal("relay did not stop after the rejected second-turn event")
	}
}

func TestRelay_AlwaysJoinsWorkersUnderWedgedDownstreamWrite(t *testing.T) {
	t.Parallel()

	clientConn := &blockingDownstreamFrameConn{
		writeStarted:  make(chan struct{}),
		writeRelease:  make(chan struct{}), // never closed: simulates wedged peer
		clientReadErr: make(chan struct{}),
		writeCanceled: make(chan struct{}),
		readErr:       errors.New("client read failed"),
	}
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{{
		msgType: coderws.MessageText,
		payload: []byte(`{"type":"response.completed","response":{"id":"resp_wedged","usage":{"input_tokens":2,"output_tokens":3}}}`),
	}}, false)

	var relayReturned atomic.Bool
	var callbacksAfterReturn atomic.Int32
	checkCallback := func() {
		if relayReturned.Load() {
			callbacksAfterReturn.Add(1)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	relayDone := make(chan *RelayExit, 1)
	go func() {
		_, exit := Relay(ctx, clientConn, upstreamConn, []byte(`{"type":"response.create","model":"gpt-5.4","input":[]}`), RelayOptions{
			ShutdownWriteGrace: 80 * time.Millisecond,
			OnTurnComplete:     func(RelayTurnResult) { checkCallback() },
			BeforeClientWrite:  func(coderws.MessageType, []byte) { checkCallback() },
			AfterClientWrite:   func(coderws.MessageType, []byte, error) { checkCallback() },
			OnClientWrite:      func(coderws.MessageType, []byte) { checkCallback() },
			OnTrace:            func(RelayTraceEvent) { checkCallback() },
		})
		relayReturned.Store(true)
		relayDone <- exit
	}()

	select {
	case <-clientConn.writeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("wedged downstream write did not start")
	}
	close(clientConn.clientReadErr)

	select {
	case relayExit := <-relayDone:
		require.NotNil(t, relayExit)
		require.Equal(t, "read_client", relayExit.Stage)
	case <-time.After(2 * time.Second):
		t.Fatal("relay did not abort wedged write and join workers")
	}
	select {
	case <-clientConn.writeCanceled:
	default:
		t.Fatal("shutdown coordinator must cancel wedged downstream write before returning")
	}
	time.Sleep(50 * time.Millisecond)
	require.Zero(t, callbacksAfterReturn.Load(), "no relay callback may run after Relay returns")
}

func TestRelay_FirstMessageSent_ClientDisconnectUnfinishedReportsFailureAndPreservesUsage(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{{
		msgType: coderws.MessageText,
		payload: []byte(`{"type":"response.in_progress","response":{"id":"resp_interim","usage":{"input_tokens":15,"output_tokens":5}}}`),
	}}, false)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	done := make(chan struct{})
	var (
		result    RelayResult
		relayExit *RelayExit
	)
	go func() {
		defer close(done)
		result, relayExit = Relay(ctx, clientConn, upstreamConn, []byte(`{"type":"response.create","model":"gpt-5.4","input":[]}`), RelayOptions{
			FirstMessageSent:     true,
			UpstreamDrainTimeout: 80 * time.Millisecond,
		})
	}()

	require.Eventually(t, func() bool { return len(clientConn.Writes()) == 1 }, time.Second, 10*time.Millisecond)
	require.NoError(t, clientConn.Close())

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("relay did not exit after client disconnect")
	}
	require.NotNil(t, relayExit, "unfinished turn on graceful client disconnect must not return nil")
	require.Equal(t, "client_disconnected", relayExit.Stage)
	require.False(t, relayExit.Graceful)
	require.Equal(t, 15, result.Usage.InputTokens)
	require.Equal(t, 5, result.Usage.OutputTokens)
	require.Equal(t, 15, result.UnfinishedTurnUsage.InputTokens)
	require.Equal(t, 5, result.UnfinishedTurnUsage.OutputTokens)
}

func TestRelay_FirstMessageSent_ClientDisconnectPreservesDrainFailure(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, true) // immediate graceful EOF
	upstreamConn := &eofReplacementFrameConn{
		FrameConn: newPassthroughTestFrameConn(nil, true),
		err:       errors.New("upstream protocol reset"),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	_, relayExit := Relay(ctx, clientConn, upstreamConn, []byte(`{"type":"response.create","model":"gpt-5.4","input":[]}`), RelayOptions{
		FirstMessageSent:     true,
		UpstreamDrainTimeout: 200 * time.Millisecond,
	})
	require.NotNil(t, relayExit, "non-graceful drain failure must not be masked by FirstMessageSent")
	require.Equal(t, "read_upstream", relayExit.Stage)
	require.ErrorContains(t, relayExit.Err, "upstream protocol reset")
}

func TestRelay_FirstMessageSent_ClientDisconnectAfterSettledTurnReturnsNil(t *testing.T) {
	t.Parallel()

	clientConn := newPassthroughTestFrameConn(nil, false)
	upstreamConn := newPassthroughTestFrameConn([]passthroughTestFrame{{
		msgType: coderws.MessageText,
		payload: []byte(`{"type":"response.completed","response":{"id":"resp_settled","usage":{"input_tokens":3,"output_tokens":2}}}`),
	}}, false)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	done := make(chan *RelayExit, 1)
	go func() {
		_, exit := Relay(ctx, clientConn, upstreamConn, []byte(`{"type":"response.create","model":"gpt-5.4","input":[]}`), RelayOptions{
			FirstMessageSent: true,
		})
		done <- exit
	}()

	require.Eventually(t, func() bool { return len(clientConn.Writes()) == 1 }, time.Second, 10*time.Millisecond)
	require.NoError(t, clientConn.Close())

	select {
	case exit := <-done:
		require.Nil(t, exit, "graceful inter-turn client disconnect after settled turn should return nil")
	case <-time.After(time.Second):
		t.Fatal("relay did not exit promptly after inter-turn client disconnect")
	}
}

func TestRelay_StartClientAfterFirstDownstream_ObservesDisconnectAndCancelImmediately(t *testing.T) {
	t.Parallel()

	t.Run("disconnect observed immediately before first downstream frame", func(t *testing.T) {
		t.Parallel()

		clientConn := newPassthroughTestFrameConn(nil, false)
		upstreamConn := newPassthroughTestFrameConn(nil, false)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		done := make(chan *RelayExit, 1)
		go func() {
			_, exit := Relay(ctx, clientConn, upstreamConn, []byte(`{"type":"response.create","model":"gpt-5.4","input":[]}`), RelayOptions{
				StartClientAfterFirstDownstream: true,
				UpstreamDrainTimeout:            50 * time.Millisecond,
			})
			done <- exit
		}()

		require.NoError(t, clientConn.Close())
		select {
		case exit := <-done:
			require.NotNil(t, exit)
			require.Equal(t, "client_disconnected", exit.Stage)
		case <-time.After(500 * time.Millisecond):
			t.Fatal("client disconnect during first-frame wait was not observed promptly")
		}
	})

	t.Run("response.cancel forwarded immediately while non-cancel frame is gated", func(t *testing.T) {
		t.Parallel()

		clientConn := newPassthroughTestFrameConn(nil, false)
		upstreamConn := newPassthroughTestFrameConn(nil, false)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		done := make(chan *RelayExit, 1)
		go func() {
			_, exit := Relay(ctx, clientConn, upstreamConn, []byte(`{"type":"response.create","model":"gpt-5.4","input":[]}`), RelayOptions{
				StartClientAfterFirstDownstream: true,
			})
			done <- exit
		}()

		require.Eventually(t, func() bool { return len(upstreamConn.Writes()) == 1 }, time.Second, 5*time.Millisecond)
		clientConn.readCh <- passthroughTestFrame{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.cancel","response_id":"resp_pending"}`),
		}
		require.Eventually(t, func() bool {
			writes := upstreamConn.Writes()
			return len(writes) == 2 && strings.Contains(string(writes[1].payload), `"response.cancel"`)
		}, 500*time.Millisecond, 5*time.Millisecond)

		clientConn.readCh <- passthroughTestFrame{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"session.update","session":{"model":"gpt-5.4"}}`),
		}
		time.Sleep(60 * time.Millisecond)
		require.Len(t, upstreamConn.Writes(), 2, "non-cancel application frame must stay gated before first downstream frame")

		upstreamConn.readCh <- passthroughTestFrame{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.created","response":{"id":"resp_pending"}}`),
		}
		require.Eventually(t, func() bool {
			writes := upstreamConn.Writes()
			return len(writes) == 3 && strings.Contains(string(writes[2].payload), `"session.update"`)
		}, 500*time.Millisecond, 5*time.Millisecond)

		upstreamConn.readCh <- passthroughTestFrame{
			msgType: coderws.MessageText,
			payload: []byte(`{"type":"response.completed","response":{"id":"resp_pending","usage":{"input_tokens":1,"output_tokens":1}}}`),
		}
		_ = upstreamConn.Close()
		select {
		case exit := <-done:
			require.Nil(t, exit)
		case <-time.After(time.Second):
			t.Fatal("relay did not complete after terminal frame")
		}
	})
}
