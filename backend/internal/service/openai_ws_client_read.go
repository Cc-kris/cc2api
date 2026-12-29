package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

var (
	ErrOpenAIWSIngressLeaseLost      = errors.New("openai websocket ingress lease lost")
	errOpenAIWSClientPendingOverflow = errors.New("openai websocket client pending frame buffer overflow")
)

const (
	openAIWSClientReaderMaxPending        = 16
	openAIWSClientReaderMaxControlPending = 16
)

type openAIWSClientReadResult struct {
	messageType coderws.MessageType
	payload     []byte
	err         error
}

type openAIWSClientFrame struct {
	seq         uint64
	messageType coderws.MessageType
	payload     []byte
}

type openAIWSClientReaderContextKey struct{}

// OpenAIWSClientReader owns the single Conn.Read goroutine for a downstream
// WebSocket connection. Callers may cancel individual reads (such as an
// uncommitted retryable relay attempt) without closing the underlying socket
// or losing buffered frames, and the reader exits cleanly when the socket closes.
type OpenAIWSClientReader struct {
	conn *coderws.Conn

	mu             sync.Mutex
	started        bool
	nextSeq        uint64
	pending        []openAIWSClientFrame
	controlPending []openAIWSClientFrame
	readErr        error
	overflowErr    error
	notifyCh       chan struct{}
	doneCh         chan struct{}

	stopCh   chan struct{}
	stopOnce sync.Once
}

// NewOpenAIWSClientReader creates a connection-scoped single-owner reader for conn.
func NewOpenAIWSClientReader(conn *coderws.Conn) *OpenAIWSClientReader {
	return &OpenAIWSClientReader{
		conn:     conn,
		notifyCh: make(chan struct{}),
		stopCh:   make(chan struct{}),
	}
}

// WithOpenAIWSClientReader binds a connection-scoped reader to ctx so retries
// and ingress modes reuse the same single-owner socket reader.
func WithOpenAIWSClientReader(ctx context.Context, reader *OpenAIWSClientReader) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if reader == nil {
		return ctx
	}
	return context.WithValue(ctx, openAIWSClientReaderContextKey{}, reader)
}

func openAIWSClientReaderFromContext(ctx context.Context, conn *coderws.Conn) *OpenAIWSClientReader {
	if ctx == nil || conn == nil {
		return nil
	}
	reader, _ := ctx.Value(openAIWSClientReaderContextKey{}).(*OpenAIWSClientReader)
	if reader == nil || reader.conn != conn {
		return nil
	}
	return reader
}

func (r *OpenAIWSClientReader) start() {
	if r == nil || r.conn == nil {
		return
	}
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return
	}
	r.started = true
	r.doneCh = make(chan struct{})
	r.mu.Unlock()
	go r.readLoop()
}

// Close signals the background reader to stop reading additional frames.
func (r *OpenAIWSClientReader) Close() {
	if r == nil {
		return
	}
	r.stopOnce.Do(func() {
		close(r.stopCh)
	})
}

// ReadErr returns the terminal read error observed by the background client
// reader (for example a peer WebSocket CloseError such as 1000 or 1001), or
// nil if the reader has not observed an error yet.
func (r *OpenAIWSClientReader) ReadErr() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	err := r.readErr
	r.mu.Unlock()
	return err
}

// Wait stops the reader and waits for its background goroutine to exit.
// Callers must close the underlying connection before calling Wait so an
// in-progress Conn.Read returns promptly.
func (r *OpenAIWSClientReader) Wait() {
	if r == nil {
		return
	}
	r.Close()
	r.mu.Lock()
	doneCh := r.doneCh
	r.mu.Unlock()
	if doneCh != nil {
		<-doneCh
	}
}

// CloseAndWait aborts the underlying connection and joins the reader goroutine.
func (r *OpenAIWSClientReader) CloseAndWait() {
	if r == nil {
		return
	}
	if r.conn != nil {
		_ = r.conn.CloseNow()
	}
	r.Wait()
}

func (r *OpenAIWSClientReader) signalLocked() {
	close(r.notifyCh)
	r.notifyCh = make(chan struct{})
}

func newOpenAIWSClientPendingOverflowError() error {
	return NewOpenAIWSClientCloseError(
		coderws.StatusPolicyViolation,
		"too many buffered client websocket frames",
		errOpenAIWSClientPendingOverflow,
	)
}

func popFrontOpenAIWSClientFrame(queue *[]openAIWSClientFrame) openAIWSClientFrame {
	q := *queue
	frame := q[0]
	copy(q, q[1:])
	q[len(q)-1] = openAIWSClientFrame{}
	*queue = q[:len(q)-1]
	return frame
}

func (r *OpenAIWSClientReader) popNextLocked() (openAIWSClientFrame, bool) {
	hasPending := len(r.pending) > 0
	hasControl := len(r.controlPending) > 0
	switch {
	case hasPending && hasControl:
		if r.controlPending[0].seq < r.pending[0].seq {
			return popFrontOpenAIWSClientFrame(&r.controlPending), true
		}
		return popFrontOpenAIWSClientFrame(&r.pending), true
	case hasPending:
		return popFrontOpenAIWSClientFrame(&r.pending), true
	case hasControl:
		return popFrontOpenAIWSClientFrame(&r.controlPending), true
	default:
		return openAIWSClientFrame{}, false
	}
}

func (r *OpenAIWSClientReader) readLoop() {
	defer close(r.doneCh)
	for {
		select {
		case <-r.stopCh:
			r.mu.Lock()
			if r.readErr == nil && r.overflowErr == nil {
				r.readErr = errOpenAIWSConnClosed
			}
			r.signalLocked()
			r.mu.Unlock()
			return
		default:
		}

		// Keep calling Conn.Read even when r.pending is full so disconnects/EOF
		// and response.cancel control frames are observed immediately while
		// bounding buffered frames via fail-fast overflow.
		messageType, payload, err := r.conn.Read(context.Background())
		isCancel := err == nil && isOpenAIWSClientCancelFrame(messageType, payload)
		r.mu.Lock()
		if err != nil {
			r.readErr = err
			r.signalLocked()
			r.mu.Unlock()
			return
		}
		r.nextSeq++
		frame := openAIWSClientFrame{
			seq:         r.nextSeq,
			messageType: messageType,
			payload:     payload,
		}
		if isCancel {
			if len(r.controlPending) >= openAIWSClientReaderMaxControlPending {
				r.overflowErr = newOpenAIWSClientPendingOverflowError()
				r.pending = nil
				r.controlPending = nil
				r.signalLocked()
				r.mu.Unlock()
				return
			}
			r.controlPending = append(r.controlPending, frame)
		} else {
			if len(r.pending) >= openAIWSClientReaderMaxPending {
				r.overflowErr = newOpenAIWSClientPendingOverflowError()
				r.pending = nil
				r.controlPending = nil
				r.signalLocked()
				r.mu.Unlock()
				return
			}
			r.pending = append(r.pending, frame)
		}
		r.signalLocked()
		r.mu.Unlock()
	}
}

type openAIWSClientReadOptions struct {
	timeout              time.Duration
	timeoutStatus        coderws.StatusCode
	timeoutReason        string
	timeoutStart         <-chan struct{}
	timeoutActive        func() bool
	firstDownstreamGate  <-chan struct{}
	closeOnControlCancel bool
}

func (r *OpenAIWSClientReader) Read(
	readCtx context.Context,
	controlCtx context.Context,
	opts openAIWSClientReadOptions,
) (coderws.MessageType, []byte, error) {
	if r == nil || r.conn == nil {
		return 0, nil, errors.New("openai websocket client connection is nil")
	}
	if readCtx == nil {
		readCtx = context.Background()
	}
	if controlCtx == nil {
		controlCtx = context.Background()
	}
	r.start()

	var timer *time.Timer
	var timeoutCh <-chan time.Time
	startTimeout := func() {
		if opts.timeout <= 0 || (opts.timeoutActive != nil && !opts.timeoutActive()) {
			return
		}
		if timer == nil {
			timer = time.NewTimer(opts.timeout)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(opts.timeout)
		}
		timeoutCh = timer.C
	}
	if opts.timeoutActive == nil || opts.timeoutActive() {
		startTimeout()
	}
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	closeAndJoin := func(status coderws.StatusCode, reason string, cause error) (coderws.MessageType, []byte, error) {
		_ = r.conn.Close(status, reason)
		_ = r.conn.CloseNow()
		r.Wait()
		return 0, nil, NewOpenAIWSClientCloseError(status, reason, cause)
	}
	handleControlCancel := func() (coderws.MessageType, []byte, error) {
		cause := context.Cause(controlCtx)
		if !opts.closeOnControlCancel {
			if cause != nil {
				return 0, nil, cause
			}
			return 0, nil, controlCtx.Err()
		}
		if errors.Is(cause, ErrOpenAIWSIngressLeaseLost) {
			return closeAndJoin(
				coderws.StatusTryAgainLater,
				"websocket ingress capacity lease lost; please reconnect",
				cause,
			)
		}
		return closeAndJoin(coderws.StatusGoingAway, "websocket request canceled", cause)
	}

	for {
		gateCh := opts.firstDownstreamGate
		gateOpen := gateCh == nil
		if !gateOpen {
			select {
			case <-gateCh:
				gateOpen = true
				gateCh = nil
			default:
			}
		}

		// Honor cancellation before consuming another buffered frame so an
		// uncommitted retryable attempt leaves buffered frames intact.
		if controlCtx.Err() != nil {
			return handleControlCancel()
		}
		if readCtx.Err() != nil {
			return 0, nil, readCtx.Err()
		}

		r.mu.Lock()
		if r.overflowErr != nil {
			err := r.overflowErr
			r.mu.Unlock()
			return 0, nil, err
		}
		if gateOpen {
			if frame, ok := r.popNextLocked(); ok {
				r.mu.Unlock()
				return frame.messageType, frame.payload, nil
			}
			if r.readErr != nil {
				err := r.readErr
				r.mu.Unlock()
				return 0, nil, err
			}
		} else {
			// Before the first downstream frame, observe disconnects and
			// response.cancel immediately while keeping ordinary frames buffered.
			if len(r.controlPending) > 0 {
				frame := popFrontOpenAIWSClientFrame(&r.controlPending)
				r.mu.Unlock()
				return frame.messageType, frame.payload, nil
			}
			if r.readErr != nil {
				err := r.readErr
				r.mu.Unlock()
				return 0, nil, err
			}
		}
		notifyCh := r.notifyCh
		r.mu.Unlock()

		select {
		case <-notifyCh:
		case <-gateCh:
		case <-opts.timeoutStart:
			startTimeout()
		case <-timeoutCh:
			if opts.timeoutActive != nil && !opts.timeoutActive() {
				timeoutCh = nil
				continue
			}
			return closeAndJoin(opts.timeoutStatus, opts.timeoutReason, context.DeadlineExceeded)
		case <-controlCtx.Done():
			return handleControlCancel()
		case <-readCtx.Done():
			if controlCtx.Err() != nil {
				return handleControlCancel()
			}
			return 0, nil, readCtx.Err()
		}
	}
}

func isOpenAIWSClientCancelFrame(msgType coderws.MessageType, payload []byte) bool {
	if msgType != coderws.MessageText && msgType != coderws.MessageBinary {
		return false
	}
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return false
	}
	return strings.TrimSpace(gjson.GetBytes(payload, "type").String()) == "response.cancel"
}

func readOpenAIWSIngressClientMessage(
	controlCtx context.Context,
	conn *coderws.Conn,
	timeout time.Duration,
	timeoutStatus coderws.StatusCode,
	timeoutReason string,
) (coderws.MessageType, []byte, error) {
	if reader := openAIWSClientReaderFromContext(controlCtx, conn); reader != nil {
		return reader.Read(controlCtx, controlCtx, openAIWSClientReadOptions{
			timeout:              timeout,
			timeoutStatus:        timeoutStatus,
			timeoutReason:        timeoutReason,
			closeOnControlCancel: true,
		})
	}
	return ReadOpenAIWSClientMessage(controlCtx, conn, timeout, timeoutStatus, timeoutReason)
}

// ReadOpenAIWSClientMessage keeps one reader alive while control events send
// their close frame, then closes the transport and joins that reader.
func ReadOpenAIWSClientMessage(
	controlCtx context.Context,
	conn *coderws.Conn,
	timeout time.Duration,
	timeoutStatus coderws.StatusCode,
	timeoutReason string,
) (coderws.MessageType, []byte, error) {
	return readOpenAIWSClientMessageWithTimeoutStart(
		controlCtx,
		conn,
		timeout,
		timeoutStatus,
		timeoutReason,
		nil,
		nil,
	)
}

// readOpenAIWSClientMessageWithTimeoutStart supports readers whose timeout
// starts after a state transition, such as a completed passthrough turn. When
// timeoutActive is nil, a positive timeout starts immediately.
func readOpenAIWSClientMessageWithTimeoutStart(
	controlCtx context.Context,
	conn *coderws.Conn,
	timeout time.Duration,
	timeoutStatus coderws.StatusCode,
	timeoutReason string,
	timeoutStart <-chan struct{},
	timeoutActive func() bool,
) (coderws.MessageType, []byte, error) {
	if conn == nil {
		return 0, nil, errors.New("openai websocket client connection is nil")
	}
	if controlCtx == nil {
		controlCtx = context.Background()
	}

	readDone := make(chan openAIWSClientReadResult, 1)
	go func() {
		messageType, payload, err := conn.Read(context.Background())
		readDone <- openAIWSClientReadResult{messageType: messageType, payload: payload, err: err}
	}()

	var timer *time.Timer
	var timeoutCh <-chan time.Time
	startTimeout := func() {
		if timeout <= 0 || (timeoutActive != nil && !timeoutActive()) {
			return
		}
		if timer == nil {
			timer = time.NewTimer(timeout)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(timeout)
		}
		timeoutCh = timer.C
	}
	if timeoutActive == nil || timeoutActive() {
		startTimeout()
	}
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	closeAndJoin := func(status coderws.StatusCode, reason string, cause error) (coderws.MessageType, []byte, error) {
		_ = conn.Close(status, reason)
		_ = conn.CloseNow()
		<-readDone
		return 0, nil, NewOpenAIWSClientCloseError(status, reason, cause)
	}

	for {
		select {
		case result := <-readDone:
			return result.messageType, result.payload, result.err
		case <-timeoutStart:
			startTimeout()
		case <-timeoutCh:
			if timeoutActive != nil && !timeoutActive() {
				timeoutCh = nil
				continue
			}
			return closeAndJoin(timeoutStatus, timeoutReason, context.DeadlineExceeded)
		case <-controlCtx.Done():
			cause := context.Cause(controlCtx)
			if errors.Is(cause, ErrOpenAIWSIngressLeaseLost) {
				return closeAndJoin(
					coderws.StatusTryAgainLater,
					"websocket ingress capacity lease lost; please reconnect",
					cause,
				)
			}
			return closeAndJoin(coderws.StatusGoingAway, "websocket request canceled", cause)
		}
	}
}
