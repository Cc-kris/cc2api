package openai_ws_v2

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

type FrameConn interface {
	ReadFrame(ctx context.Context) (coderws.MessageType, []byte, error)
	WriteFrame(ctx context.Context, msgType coderws.MessageType, payload []byte) error
	Close() error
}

type Usage struct {
	InputTokens              int
	ImageInputTokens         int // InputTokens 中图片部分的数量（上游 b6a157c19）
	OutputTokens             int
	CacheCreationInputTokens int
	CacheReadInputTokens     int
}

type RelayResult struct {
	RequestModel string
	// ResponseServiceTier is the raw service_tier declared by the last terminal
	// response event; "" when that turn never declared one (V03-T13, 75faedda9).
	ResponseServiceTier     string
	Usage                   Usage
	UnfinishedTurnUsage     Usage
	RequestID               string
	TerminalEventType       string
	FirstTokenMs            *int
	Duration                time.Duration
	ClientToUpstreamFrames  int64
	UpstreamToClientFrames  int64
	DroppedDownstreamFrames int64
}

type RelayTurnResult struct {
	RequestStartedAt time.Time
	RequestModel     string
	// ResponseServiceTier is the raw service_tier declared by this turn's
	// terminal event. Non-terminal events echo the requested tier and are ignored.
	ResponseServiceTier string
	Usage               Usage
	RequestID           string
	TerminalEventType   string
	Duration            time.Duration
	FirstTokenMs        *int
}

type RelayExit struct {
	Stage           string
	Err             error
	Graceful        bool
	WroteDownstream bool
}

type RelayOptions struct {
	WriteTimeout                    time.Duration
	ShutdownWriteGrace              time.Duration
	IdleTimeout                     time.Duration
	UpstreamDrainTimeout            time.Duration
	FirstTurnStartedAt              time.Time
	TakeNextTurnStartedAt           func() time.Time
	FirstMessageType                coderws.MessageType
	FirstMessageSent                bool
	StartClientAfterFirstDownstream bool
	OnUsageParseFailure             func(eventType string, usageRaw string)
	OnTurnComplete                  func(turn RelayTurnResult)
	BeforeWriteClient               func(msgType coderws.MessageType, payload []byte, wroteDownstream bool) error
	BeforeClientWrite               func(msgType coderws.MessageType, payload []byte)
	AfterClientWrite                func(msgType coderws.MessageType, payload []byte, writeErr error)
	BeforeRelayCancel               func(exit RelayExit)
	ReadClientFrame                 func(ctx context.Context, clientConn FrameConn) (coderws.MessageType, []byte, error)
	// OnClientWrite fires after a frame is successfully delivered downstream.
	// It lets the caller record client-visible terminal/error evidence per turn.
	OnClientWrite func(msgType coderws.MessageType, payload []byte)
	OnTrace       func(event RelayTraceEvent)
	// IsFirstTokenEvent decides which upstream event marks the first token.
	// Nil keeps the built-in delta-based rule.
	IsFirstTokenEvent func(eventType string, message []byte) bool
	Now               func() time.Time
}

type RelayTraceEvent struct {
	Stage           string
	Direction       string
	MessageType     string
	PayloadBytes    int
	Graceful        bool
	WroteDownstream bool
	Error           string
}

type relayState struct {
	mu                      sync.Mutex
	usage                   Usage
	turnUsage               Usage
	turnWroteDownstream     atomic.Bool
	pendingBareError        *observedUpstreamEvent
	requestModel            string
	lastResponseID          string
	lastResponseServiceTier string
	terminalEventType       string
	firstTokenMs            *int
	turnTimingByID          map[string]*relayTurnTiming
	activeTurn              *relayTurnTiming
	isFirstTokenEvent       func(eventType string, message []byte) bool
	pendingTurnStart        atomic.Pointer[time.Time]
}

type relayExitSignal struct {
	stage           string
	err             error
	graceful        bool
	wroteDownstream bool
	beforeShutdown  bool
}

type observedUpstreamEvent struct {
	terminal            bool
	eventType           string
	responseID          string
	responseServiceTier string
	usage               Usage
	duration            time.Duration
	requestStartedAt    time.Time
	firstToken          *int
}

type relayTurnTiming struct {
	startAt      time.Time
	firstTokenMs *int
}

func Relay(
	ctx context.Context,
	clientConn FrameConn,
	upstreamConn FrameConn,
	firstClientMessage []byte,
	options RelayOptions,
) (RelayResult, *RelayExit) {
	result := RelayResult{RequestModel: strings.TrimSpace(gjson.GetBytes(firstClientMessage, "model").String())}
	if clientConn == nil || upstreamConn == nil {
		return result, &RelayExit{Stage: "relay_init", Err: errors.New("relay connection is nil")}
	}
	if ctx == nil {
		ctx = context.Background()
	}

	rawNowFn := options.Now
	if rawNowFn == nil {
		rawNowFn = time.Now
	}
	var nowMu sync.Mutex
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return rawNowFn()
	}
	writeTimeout := options.WriteTimeout
	if writeTimeout <= 0 {
		writeTimeout = 2 * time.Minute
	}
	shutdownWriteGrace := options.ShutdownWriteGrace
	if shutdownWriteGrace <= 0 {
		shutdownWriteGrace = minDuration(writeTimeout, 500*time.Millisecond)
	}
	drainTimeout := options.UpstreamDrainTimeout
	if drainTimeout <= 0 {
		drainTimeout = 1200 * time.Millisecond
	}
	firstMessageType := options.FirstMessageType
	if firstMessageType != coderws.MessageBinary {
		firstMessageType = coderws.MessageText
	}
	startAt := nowFn()
	state := &relayState{requestModel: result.RequestModel, isFirstTokenEvent: options.IsFirstTokenEvent}
	if isClientResponseCreateFrame(firstMessageType, firstClientMessage) {
		firstTurnStartedAt := options.FirstTurnStartedAt
		if firstTurnStartedAt.IsZero() {
			firstTurnStartedAt = startAt
		}
		state.setPendingTurnStartedAt(firstTurnStartedAt)
	}
	onTrace := options.OnTrace

	relayCtx, relayCancel := context.WithCancel(ctx)
	defer relayCancel()

	// Dedicated write lifecycle context detached from relayCtx/ctx so normal
	// outer/relay cancellation lets an already-in-flight downstream frame finish
	// cleanly before any control-plane close frame, while the shutdown
	// coordinator can still abort a genuinely wedged write after
	// shutdownWriteGrace so both workers are always joined before Relay returns.
	clientWriteCtx, clientWriteCancel := context.WithCancel(context.Background())
	defer clientWriteCancel()

	lastActivity := atomic.Int64{}
	lastActivity.Store(nowFn().UnixNano())
	markActivity := func() {
		lastActivity.Store(nowFn().UnixNano())
	}

	writeUpstream := func(msgType coderws.MessageType, payload []byte) error {
		writeCtx, cancel := context.WithTimeout(relayCtx, writeTimeout)
		defer cancel()
		return upstreamConn.WriteFrame(writeCtx, msgType, payload)
	}
	writeClientFrameUpstream := func(msgType coderws.MessageType, payload []byte) error {
		isResponseCreate := isClientResponseCreateFrame(msgType, payload)
		if isResponseCreate {
			if model := strings.TrimSpace(gjson.GetBytes(payload, "model").String()); model != "" {
				state.setRequestModel(model)
			}
			turnStartedAt := time.Time{}
			if options.TakeNextTurnStartedAt != nil {
				turnStartedAt = options.TakeNextTurnStartedAt()
			}
			if turnStartedAt.IsZero() {
				turnStartedAt = nowFn()
			}
			state.setPendingTurnStartedAt(turnStartedAt)
			// The policy-enforcing client connection has accepted this turn.
			// Reset before the write so an immediate upstream response cannot race
			// with the transport returning from WriteFrame.
			state.turnWroteDownstream.Store(false)
		}
		err := writeUpstream(msgType, payload)
		if err != nil && isResponseCreate {
			// The relay exits on this error, but retain the previous turn's state
			// for accurate diagnostics while the two relay goroutines settle.
			state.turnWroteDownstream.Store(true)
		}
		return err
	}
	writeClient := func(msgType coderws.MessageType, payload []byte) error {
		writeCtx, cancel := context.WithTimeout(clientWriteCtx, writeTimeout)
		defer cancel()
		return clientConn.WriteFrame(writeCtx, msgType, payload)
	}

	clientToUpstreamFrames := &atomic.Int64{}
	upstreamToClientFrames := &atomic.Int64{}
	droppedDownstreamFrames := &atomic.Int64{}
	emitRelayTrace(onTrace, RelayTraceEvent{
		Stage:        "relay_start",
		PayloadBytes: len(firstClientMessage),
		MessageType:  relayMessageTypeString(firstMessageType),
	})

	if options.FirstMessageSent {
		emitRelayTrace(onTrace, RelayTraceEvent{
			Stage:        "write_first_message_skipped",
			Direction:    "client_to_upstream",
			MessageType:  relayMessageTypeString(firstMessageType),
			PayloadBytes: len(firstClientMessage),
		})
	} else {
		if err := writeUpstream(firstMessageType, firstClientMessage); err != nil {
			result.Duration = nowFn().Sub(startAt)
			emitRelayTrace(onTrace, RelayTraceEvent{
				Stage:        "write_first_message_failed",
				Direction:    "client_to_upstream",
				MessageType:  relayMessageTypeString(firstMessageType),
				PayloadBytes: len(firstClientMessage),
				Error:        err.Error(),
			})
			return result, &RelayExit{Stage: "write_upstream", Err: err}
		}
		emitRelayTrace(onTrace, RelayTraceEvent{
			Stage:        "write_first_message_ok",
			Direction:    "client_to_upstream",
			MessageType:  relayMessageTypeString(firstMessageType),
			PayloadBytes: len(firstClientMessage),
		})
	}
	clientToUpstreamFrames.Add(1)
	markActivity()

	exitCh := make(chan relayExitSignal, 3)
	dropDownstreamWrites := atomic.Bool{}
	shuttingDown := atomic.Bool{}
	inClientWrite := atomic.Bool{}

	var firstDownstreamCh chan struct{}
	var firstDownstreamOnce sync.Once
	if options.StartClientAfterFirstDownstream {
		firstDownstreamCh = make(chan struct{})
	}
	markFirstDownstream := func() {
		if firstDownstreamCh == nil {
			return
		}
		firstDownstreamOnce.Do(func() {
			close(firstDownstreamCh)
		})
	}

	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		runClientToUpstream(
			relayCtx,
			clientConn,
			options.ReadClientFrame,
			firstDownstreamCh,
			writeClientFrameUpstream,
			markActivity,
			clientToUpstreamFrames,
			&shuttingDown,
			onTrace,
			exitCh,
		)
	}()

	upstreamDone := make(chan struct{})
	go func() {
		defer close(upstreamDone)
		runUpstreamToClient(
			relayCtx,
			upstreamConn,
			func(msgType coderws.MessageType, payload []byte) error {
				inClientWrite.Store(true)
				defer inClientWrite.Store(false)
				return writeClient(msgType, payload)
			},
			startAt,
			nowFn,
			state,
			options.OnUsageParseFailure,
			options.OnTurnComplete,
			options.BeforeWriteClient,
			options.BeforeClientWrite,
			options.AfterClientWrite,
			func(msgType coderws.MessageType, payload []byte) {
				if options.OnClientWrite != nil {
					options.OnClientWrite(msgType, payload)
				}
				markFirstDownstream()
			},
			&dropDownstreamWrites,
			&shuttingDown,
			upstreamToClientFrames,
			droppedDownstreamFrames,
			markActivity,
			onTrace,
			exitCh,
		)
	}()
	watchdogDone := make(chan struct{})
	go func() {
		defer close(watchdogDone)
		runIdleWatchdog(relayCtx, nowFn, options.IdleTimeout, &lastActivity, &shuttingDown, onTrace, exitCh)
	}()

	firstExit := <-exitCh
	unfinishedAtClientDisconnect := firstExit.stage == "read_client" && firstExit.graceful && state.hasUnfinishedTurn()
	// An outer ingress cancellation is a control-plane close, not a graceful
	// upstream disconnect. Leave the client connection open here so the
	// adapter can emit the precise lease/request close code. Internal
	// relayCancel does not cancel ctx and therefore does not take this path.
	if ctx.Err() != nil {
		firstExit.graceful = false
	}
	emitRelayTrace(onTrace, RelayTraceEvent{
		Stage:           "first_exit",
		Direction:       relayDirectionFromStage(firstExit.stage),
		Graceful:        firstExit.graceful,
		WroteDownstream: firstExit.wroteDownstream,
		Error:           relayErrorString(firstExit.err),
	})
	combinedWroteDownstream := firstExit.wroteDownstream
	secondExit := relayExitSignal{graceful: true}
	hasSecondExit := false

	// 客户端在回合未终态时断开后，尽力继续读取上游短窗口，捕获延迟 usage/terminal 事件用于计费。
	if firstExit.stage == "read_client" && firstExit.graceful {
		dropDownstreamWrites.Store(true)
		if unfinishedAtClientDisconnect {
			secondExit, hasSecondExit = waitRelayExit(exitCh, drainTimeout)
		}
	}

	// Dedicated shutdown coordinator: cancel relayCtx, close upstream, allow an
	// already-in-flight downstream write a bounded grace to finish cleanly
	// without aborting the socket, then abort any wedged write and ALWAYS join
	// both directional workers + watchdog before closing client or returning.
	shuttingDown.Store(true)
	relayCancel()
	_ = upstreamConn.Close()
	select {
	case <-upstreamDone:
	case <-time.After(shutdownWriteGrace):
		clientWriteCancel()
		select {
		case <-upstreamDone:
		case <-time.After(200 * time.Millisecond):
			if inClientWrite.Load() {
				_ = clientConn.Close()
			}
			<-upstreamDone
		}
	}
	<-clientDone
	<-watchdogDone

	if options.BeforeRelayCancel != nil {
		options.BeforeRelayCancel(RelayExit{
			Stage:           firstExit.stage,
			Err:             firstExit.err,
			Graceful:        firstExit.graceful,
			WroteDownstream: firstExit.wroteDownstream,
		})
	}

	if !hasSecondExit {
		for {
			select {
			case sig := <-exitCh:
				if sig.beforeShutdown && !hasSecondExit {
					secondExit = sig
					hasSecondExit = true
				} else if sig.wroteDownstream {
					combinedWroteDownstream = true
				}
			default:
				goto drainedExitCh
			}
		}
	}
drainedExitCh:
	if hasSecondExit {
		combinedWroteDownstream = combinedWroteDownstream || secondExit.wroteDownstream
		emitRelayTrace(onTrace, RelayTraceEvent{
			Stage:           "second_exit",
			Direction:       relayDirectionFromStage(secondExit.stage),
			Graceful:        secondExit.graceful,
			WroteDownstream: secondExit.wroteDownstream,
			Error:           relayErrorString(secondExit.err),
		})
	}

	emitTurnComplete(options.OnTurnComplete, state, finalizePendingBareError(state, nowFn()))
	stillUnfinished := state.hasUnfinishedTurn()
	if stillUnfinished {
		result.UnfinishedTurnUsage = state.takeUnfinishedTurnUsage()
	}
	enrichResult(&result, state, nowFn().Sub(startAt))
	result.ClientToUpstreamFrames = clientToUpstreamFrames.Load()
	result.UpstreamToClientFrames = upstreamToClientFrames.Load()
	result.DroppedDownstreamFrames = droppedDownstreamFrames.Load()

	if firstExit.stage == "read_client" && firstExit.graceful {
		if options.FirstMessageSent && !unfinishedAtClientDisconnect && !stillUnfinished && (!hasSecondExit || secondExit.graceful) {
			emitRelayTrace(onTrace, RelayTraceEvent{
				Stage:           "relay_client_closed",
				Graceful:        true,
				WroteDownstream: combinedWroteDownstream,
			})
			return result, nil
		}
		stage := "client_disconnected"
		exitErr := firstExit.err
		if hasSecondExit && !secondExit.graceful {
			stage = secondExit.stage
			exitErr = secondExit.err
		}
		if exitErr == nil {
			exitErr = io.EOF
		}
		emitRelayTrace(onTrace, RelayTraceEvent{
			Stage:           "relay_exit",
			Direction:       relayDirectionFromStage(stage),
			Graceful:        false,
			WroteDownstream: combinedWroteDownstream,
			Error:           relayErrorString(exitErr),
		})
		return result, &RelayExit{
			Stage:           stage,
			Err:             exitErr,
			Graceful:        false,
			WroteDownstream: combinedWroteDownstream,
		}
	}
	if firstExit.graceful && (!hasSecondExit || secondExit.graceful) {
		if stillUnfinished {
			exitErr := errors.New("upstream websocket closed before terminal event")
			emitRelayTrace(onTrace, RelayTraceEvent{
				Stage:           "relay_exit",
				Direction:       relayDirectionFromStage(firstExit.stage),
				Graceful:        false,
				WroteDownstream: combinedWroteDownstream,
				Error:           relayErrorString(exitErr),
			})
			return result, &RelayExit{
				Stage:           firstExit.stage,
				Err:             exitErr,
				Graceful:        false,
				WroteDownstream: combinedWroteDownstream,
			}
		}
		emitRelayTrace(onTrace, RelayTraceEvent{
			Stage:           "relay_complete",
			Graceful:        true,
			WroteDownstream: combinedWroteDownstream,
		})
		_ = clientConn.Close()
		return result, nil
	}
	if !firstExit.graceful {
		emitRelayTrace(onTrace, RelayTraceEvent{
			Stage:           "relay_exit",
			Direction:       relayDirectionFromStage(firstExit.stage),
			Graceful:        false,
			WroteDownstream: combinedWroteDownstream,
			Error:           relayErrorString(firstExit.err),
		})
		return result, &RelayExit{
			Stage:           firstExit.stage,
			Err:             firstExit.err,
			Graceful:        false,
			WroteDownstream: combinedWroteDownstream,
		}
	}
	if hasSecondExit && !secondExit.graceful {
		emitRelayTrace(onTrace, RelayTraceEvent{
			Stage:           "relay_exit",
			Direction:       relayDirectionFromStage(secondExit.stage),
			Graceful:        false,
			WroteDownstream: combinedWroteDownstream,
			Error:           relayErrorString(secondExit.err),
		})
		return result, &RelayExit{
			Stage:           secondExit.stage,
			Err:             secondExit.err,
			Graceful:        false,
			WroteDownstream: combinedWroteDownstream,
		}
	}
	emitRelayTrace(onTrace, RelayTraceEvent{
		Stage:           "relay_complete",
		Graceful:        true,
		WroteDownstream: combinedWroteDownstream,
	})
	_ = clientConn.Close()
	return result, nil
}

func runClientToUpstream(
	ctx context.Context,
	clientConn FrameConn,
	readClientFrame func(context.Context, FrameConn) (coderws.MessageType, []byte, error),
	firstDownstreamCh <-chan struct{},
	writeUpstream func(msgType coderws.MessageType, payload []byte) error,
	markActivity func(),
	forwardedFrames *atomic.Int64,
	shuttingDown *atomic.Bool,
	onTrace func(event RelayTraceEvent),
	exitCh chan<- relayExitSignal,
) {
	if readClientFrame == nil {
		readClientFrame = func(ctx context.Context, conn FrameConn) (coderws.MessageType, []byte, error) {
			return conn.ReadFrame(ctx)
		}
	}
	for {
		msgType, payload, err := readClientFrame(ctx, clientConn)
		if err != nil {
			beforeShutdown := shuttingDown == nil || !shuttingDown.Load()
			emitRelayTrace(onTrace, RelayTraceEvent{
				Stage:     "read_client_failed",
				Direction: "client_to_upstream",
				Error:     err.Error(),
				Graceful:  isDisconnectError(err),
			})
			exitCh <- relayExitSignal{
				stage:          "read_client",
				err:            err,
				graceful:       isDisconnectError(err),
				beforeShutdown: beforeShutdown,
			}
			return
		}
		markActivity()
		if firstDownstreamCh != nil && !isClientResponseCancelFrame(msgType, payload) {
			select {
			case <-firstDownstreamCh:
				firstDownstreamCh = nil
			case <-ctx.Done():
				return
			}
		}
		if err := writeUpstream(msgType, payload); err != nil {
			beforeShutdown := shuttingDown == nil || !shuttingDown.Load()
			emitRelayTrace(onTrace, RelayTraceEvent{
				Stage:        "write_upstream_failed",
				Direction:    "client_to_upstream",
				MessageType:  relayMessageTypeString(msgType),
				PayloadBytes: len(payload),
				Error:        err.Error(),
			})
			exitCh <- relayExitSignal{
				stage:          "write_upstream",
				err:            err,
				beforeShutdown: beforeShutdown,
			}
			return
		}
		if forwardedFrames != nil {
			forwardedFrames.Add(1)
		}
		markActivity()
	}
}

func runUpstreamToClient(
	ctx context.Context,
	upstreamConn FrameConn,
	writeClient func(msgType coderws.MessageType, payload []byte) error,
	startAt time.Time,
	nowFn func() time.Time,
	state *relayState,
	onUsageParseFailure func(eventType string, usageRaw string),
	onTurnComplete func(turn RelayTurnResult),
	beforeWriteClient func(msgType coderws.MessageType, payload []byte, wroteDownstream bool) error,
	beforeClientWrite func(msgType coderws.MessageType, payload []byte),
	afterClientWrite func(msgType coderws.MessageType, payload []byte, writeErr error),
	afterWriteClient func(msgType coderws.MessageType, payload []byte),
	dropDownstreamWrites *atomic.Bool,
	shuttingDown *atomic.Bool,
	forwardedFrames *atomic.Int64,
	droppedFrames *atomic.Int64,
	markActivity func(),
	onTrace func(event RelayTraceEvent),
	exitCh chan<- relayExitSignal,
) {
	wroteDownstream := false
	for {
		if shuttingDown != nil && shuttingDown.Load() {
			return
		}
		msgType, payload, err := upstreamConn.ReadFrame(ctx)
		if err != nil {
			beforeShutdown := shuttingDown == nil || !shuttingDown.Load()
			emitTurnComplete(onTurnComplete, state, finalizePendingBareError(state, nowFn()))
			graceful := isDisconnectError(err)
			// 正常关闭/EOF 只描述传输层握手。一旦客户端已经发起 Responses 回合
			//（含尚未收到 response.id 的 pendingTurnStart 与活跃回合 activeTurn），
			// 成功仍要求读到终止协议事件；回合未终态时的 1000/EOF 必须按 relay
			// 失败处理，避免 adapter 误报 relay_completed（V04-AC100 / V12-R83）。
			if graceful && state.hasUnfinishedTurn() {
				graceful = false
				err = errors.New("upstream websocket closed before terminal event: " + err.Error())
			}
			emitRelayTrace(onTrace, RelayTraceEvent{
				Stage:           "read_upstream_failed",
				Direction:       "upstream_to_client",
				Error:           err.Error(),
				Graceful:        graceful,
				WroteDownstream: wroteDownstream,
			})
			exitCh <- relayExitSignal{
				stage:           "read_upstream",
				err:             err,
				graceful:        graceful,
				wroteDownstream: wroteDownstream,
				beforeShutdown:  beforeShutdown,
			}
			return
		}
		markActivity()
		if beforeWriteClient != nil {
			wroteDownstreamInTurn := wroteDownstream
			if state != nil {
				wroteDownstreamInTurn = state.turnWroteDownstream.Load()
			}
			if err := beforeWriteClient(msgType, payload, wroteDownstreamInTurn); err != nil {
				beforeShutdown := shuttingDown == nil || !shuttingDown.Load()
				emitRelayTrace(onTrace, RelayTraceEvent{
					Stage:           "upstream_message_rejected",
					Direction:       "upstream_to_client",
					MessageType:     relayMessageTypeString(msgType),
					PayloadBytes:    len(payload),
					WroteDownstream: wroteDownstream,
					Error:           err.Error(),
				})
				exitCh <- relayExitSignal{
					stage:           "upstream_message",
					err:             err,
					wroteDownstream: wroteDownstream,
					beforeShutdown:  beforeShutdown,
				}
				return
			}
		}
		observedEvent := observedUpstreamEvent{}
		if isProtocolJSONFrame(msgType, payload) {
			eventType := strings.TrimSpace(gjson.GetBytes(payload, "type").String())
			if shouldFinalizePendingBareError(state, payload, eventType) {
				emitTurnComplete(onTurnComplete, state, finalizePendingBareError(state, nowFn()))
			}
			observedEvent = observeUpstreamMessage(state, payload, startAt, nowFn, onUsageParseFailure)
		}
		emitTurnComplete(onTurnComplete, state, observedEvent)
		if dropDownstreamWrites != nil && dropDownstreamWrites.Load() {
			if droppedFrames != nil {
				droppedFrames.Add(1)
			}
			emitRelayTrace(onTrace, RelayTraceEvent{
				Stage:           "drop_downstream_frame",
				Direction:       "upstream_to_client",
				MessageType:     relayMessageTypeString(msgType),
				PayloadBytes:    len(payload),
				WroteDownstream: wroteDownstream,
			})
			if observedEvent.terminal {
				beforeShutdown := shuttingDown == nil || !shuttingDown.Load()
				exitCh <- relayExitSignal{
					stage:           "drain_terminal",
					graceful:        true,
					wroteDownstream: wroteDownstream,
					beforeShutdown:  beforeShutdown,
				}
				return
			}
			markActivity()
			continue
		}
		if shuttingDown != nil && shuttingDown.Load() {
			return
		}
		if beforeClientWrite != nil {
			beforeClientWrite(msgType, payload)
		}
		writeErr := writeClient(msgType, payload)
		if afterClientWrite != nil {
			afterClientWrite(msgType, payload, writeErr)
		}
		if writeErr != nil {
			beforeShutdown := shuttingDown == nil || !shuttingDown.Load()
			emitRelayTrace(onTrace, RelayTraceEvent{
				Stage:           "write_client_failed",
				Direction:       "upstream_to_client",
				MessageType:     relayMessageTypeString(msgType),
				PayloadBytes:    len(payload),
				WroteDownstream: wroteDownstream,
				Error:           writeErr.Error(),
			})
			exitCh <- relayExitSignal{
				stage:           "write_client",
				err:             writeErr,
				wroteDownstream: wroteDownstream,
				beforeShutdown:  beforeShutdown,
			}
			return
		}
		wroteDownstream = true
		if state != nil {
			state.turnWroteDownstream.Store(true)
		}
		if afterWriteClient != nil {
			afterWriteClient(msgType, payload)
		}
		if forwardedFrames != nil {
			forwardedFrames.Add(1)
		}
		markActivity()
		if shuttingDown != nil && shuttingDown.Load() {
			return
		}
	}
}

func runIdleWatchdog(
	ctx context.Context,
	nowFn func() time.Time,
	idleTimeout time.Duration,
	lastActivity *atomic.Int64,
	shuttingDown *atomic.Bool,
	onTrace func(event RelayTraceEvent),
	exitCh chan<- relayExitSignal,
) {
	if idleTimeout <= 0 {
		return
	}
	checkInterval := minDuration(idleTimeout/4, 5*time.Second)
	if checkInterval < time.Second {
		checkInterval = time.Second
	}
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			last := time.Unix(0, lastActivity.Load())
			if nowFn().Sub(last) < idleTimeout {
				continue
			}
			beforeShutdown := shuttingDown == nil || !shuttingDown.Load()
			emitRelayTrace(onTrace, RelayTraceEvent{
				Stage:     "idle_timeout_triggered",
				Direction: "watchdog",
				Error:     context.DeadlineExceeded.Error(),
			})
			exitCh <- relayExitSignal{
				stage:          "idle_timeout",
				err:            context.DeadlineExceeded,
				beforeShutdown: beforeShutdown,
			}
			return
		}
	}
}

func emitRelayTrace(onTrace func(event RelayTraceEvent), event RelayTraceEvent) {
	if onTrace == nil {
		return
	}
	onTrace(event)
}

func relayMessageTypeString(msgType coderws.MessageType) string {
	switch msgType {
	case coderws.MessageText:
		return "text"
	case coderws.MessageBinary:
		return "binary"
	default:
		return "unknown(" + strconv.Itoa(int(msgType)) + ")"
	}
}

func relayDirectionFromStage(stage string) string {
	switch stage {
	case "read_client", "write_upstream":
		return "client_to_upstream"
	case "read_upstream", "write_client", "drain_terminal":
		return "upstream_to_client"
	case "idle_timeout":
		return "watchdog"
	default:
		return ""
	}
}

func relayErrorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func observeUpstreamMessage(
	state *relayState,
	message []byte,
	startAt time.Time,
	nowFn func() time.Time,
	onUsageParseFailure func(eventType string, usageRaw string),
) observedUpstreamEvent {
	if state == nil || len(message) == 0 {
		return observedUpstreamEvent{}
	}
	values := gjson.GetManyBytes(message, "type", "response.id", "response_id", "id")
	eventType := strings.TrimSpace(values[0].String())
	if eventType == "" {
		return observedUpstreamEvent{}
	}
	responseID := strings.TrimSpace(values[1].String())
	if responseID == "" {
		responseID = strings.TrimSpace(values[2].String())
	}
	// 仅 terminal 事件兜底读取顶层 id，避免把 event_id 当成 response_id 关联到 turn。
	if responseID == "" && isTerminalEvent(eventType) {
		responseID = strings.TrimSpace(values[3].String())
	}
	now := nowFn()

	var failedEventType, failedUsageRaw string
	state.mu.Lock()
	if state.firstTokenMs == nil && state.startsFirstToken(eventType, message) {
		ms := int(now.Sub(startAt).Milliseconds())
		if ms >= 0 {
			state.firstTokenMs = &ms
		}
	}
	parsedUsage := parseUsageAndAccumulate(state, message, eventType, func(evType string, raw string) {
		failedEventType = evType
		failedUsageRaw = raw
	})
	observed := observedUpstreamEvent{
		eventType:  eventType,
		responseID: responseID,
		usage:      parsedUsage,
	}
	var turnTiming *relayTurnTiming
	if responseID != "" {
		turnTiming = openAIWSRelayGetOrInitTurnTiming(state, responseID, now)
	} else {
		// delta 等 token 事件不携带 response.id，归属当前活跃 turn。
		turnTiming = state.activeTurn
	}
	// 每个 turn 独立记录首 token；连接级 firstTokenMs 只反映整条连接的第一个 token。
	if turnTiming != nil && turnTiming.firstTokenMs == nil && state.startsFirstToken(eventType, message) {
		ms := int(now.Sub(turnTiming.startAt).Milliseconds())
		if ms >= 0 {
			turnTiming.firstTokenMs = &ms
		}
	}
	if !isTerminalEvent(eventType) {
		state.mu.Unlock()
		if failedEventType != "" && onUsageParseFailure != nil {
			onUsageParseFailure(failedEventType, failedUsageRaw)
		}
		return observed
	}
	state.terminalEventType = eventType
	if eventType == "error" {
		// Some Responses servers emit error immediately before response.failed.
		// Defer turn settlement so the authoritative failed usage can replace
		// this fallback instead of billing both terminal frames.
		if observed.responseID == "" {
			observed.responseID = openAIWSRelayActiveTurnID(state)
		}
		pending := observed
		state.pendingBareError = &pending
		state.mu.Unlock()
		if failedEventType != "" && onUsageParseFailure != nil {
			onUsageParseFailure(failedEventType, failedUsageRaw)
		}
		return observed
	}
	state.pendingBareError = nil
	// 只取终止事件声明的档位；每轮重新赋值，未声明的轮次不继承上一轮。
	observed.responseServiceTier = terminalRelayResponseServiceTier(message)
	state.lastResponseServiceTier = observed.responseServiceTier
	finalized := finalizeObservedRelayTerminal(state, observed, now)
	state.mu.Unlock()
	if failedEventType != "" && onUsageParseFailure != nil {
		onUsageParseFailure(failedEventType, failedUsageRaw)
	}
	return finalized
}

func shouldFinalizePendingBareError(state *relayState, payload []byte, eventType string) bool {
	if state == nil {
		return false
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.pendingBareError == nil {
		return false
	}
	eventType = strings.TrimSpace(eventType)
	if eventType == "" || eventType == "error" || eventType == "response.failed" {
		return false
	}
	if isTerminalEvent(eventType) || eventType == "response.created" {
		return true
	}
	// Auxiliary provider frames may be interleaved between error and its
	// authoritative response.failed. Only a response event identifying a
	// different turn closes the pending error.
	responseID := strings.TrimSpace(gjson.GetBytes(payload, "response.id").String())
	if responseID == "" || state.pendingBareError.responseID == "" {
		return false
	}
	return responseID != state.pendingBareError.responseID
}

func finalizePendingBareError(state *relayState, now time.Time) observedUpstreamEvent {
	if state == nil {
		return observedUpstreamEvent{}
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.pendingBareError == nil {
		return observedUpstreamEvent{}
	}
	observed := *state.pendingBareError
	state.pendingBareError = nil
	return finalizeObservedRelayTerminal(state, observed, now)
}

func finalizeObservedRelayTerminal(state *relayState, observed observedUpstreamEvent, now time.Time) observedUpstreamEvent {
	if state == nil || strings.TrimSpace(observed.eventType) == "" {
		return observedUpstreamEvent{}
	}
	observed.usage = finalizeRelayTurnUsage(state)
	observed.terminal = true
	responseID := strings.TrimSpace(observed.responseID)
	if responseID != "" {
		state.lastResponseID = responseID
		if turnTiming, ok := openAIWSRelayDeleteTurnTiming(state, responseID); ok {
			duration := now.Sub(turnTiming.startAt)
			if duration < 0 {
				duration = 0
			}
			observed.duration = duration
			observed.requestStartedAt = turnTiming.startAt
			observed.firstToken = openAIWSRelayCloneIntPtr(turnTiming.firstTokenMs)
		}
	} else {
		state.consumePendingTurnStartedAt()
		openAIWSRelayDiscardActiveTurnTiming(state)
	}
	return observed
}

func emitTurnComplete(
	onTurnComplete func(turn RelayTurnResult),
	state *relayState,
	observed observedUpstreamEvent,
) {
	if onTurnComplete == nil || !observed.terminal {
		return
	}
	responseID := strings.TrimSpace(observed.responseID)
	if responseID == "" && strings.TrimSpace(observed.eventType) != "error" {
		return
	}
	requestModel := ""
	if state != nil {
		requestModel = state.currentRequestModel()
	}
	onTurnComplete(RelayTurnResult{
		RequestModel:        requestModel,
		RequestStartedAt:    observed.requestStartedAt,
		ResponseServiceTier: observed.responseServiceTier,
		Usage:               observed.usage,
		RequestID:           responseID,
		TerminalEventType:   observed.eventType,
		Duration:            observed.duration,
		FirstTokenMs:        openAIWSRelayCloneIntPtr(observed.firstToken),
	})
}

func terminalRelayResponseServiceTier(message []byte) string {
	if len(message) == 0 {
		return ""
	}
	values := gjson.GetManyBytes(message, "response.service_tier", "service_tier")
	for _, value := range values {
		if value.Type != gjson.String {
			continue
		}
		if tier := strings.TrimSpace(value.String()); tier != "" {
			return tier
		}
	}
	return ""
}

func isProtocolJSONFrame(msgType coderws.MessageType, payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	switch msgType {
	case coderws.MessageText:
		return true
	case coderws.MessageBinary:
		return gjson.ValidBytes(payload)
	default:
		return false
	}
}

func isClientResponseCreateFrame(msgType coderws.MessageType, payload []byte) bool {
	if !isProtocolJSONFrame(msgType, payload) {
		return false
	}
	return strings.TrimSpace(gjson.GetBytes(payload, "type").String()) == "response.create"
}

func isClientResponseCancelFrame(msgType coderws.MessageType, payload []byte) bool {
	if !isProtocolJSONFrame(msgType, payload) {
		return false
	}
	return strings.TrimSpace(gjson.GetBytes(payload, "type").String()) == "response.cancel"
}

func (s *relayState) setRequestModel(model string) {
	if s == nil {
		return
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	s.mu.Lock()
	s.requestModel = model
	s.mu.Unlock()
}

func (s *relayState) currentRequestModel() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	model := s.requestModel
	s.mu.Unlock()
	return model
}

func (s *relayState) hasUnfinishedTurn() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	unfinished := s.pendingTurnStart.Load() != nil || s.activeTurn != nil || s.pendingBareError != nil
	s.mu.Unlock()
	return unfinished
}

func (s *relayState) takeUnfinishedTurnUsage() Usage {
	if s == nil {
		return Usage{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !relayUsageHasTokens(s.turnUsage) {
		return Usage{}
	}
	return finalizeRelayTurnUsage(s)
}

func (s *relayState) setPendingTurnStartedAt(startedAt time.Time) {
	if s == nil || startedAt.IsZero() {
		return
	}
	startedAtCopy := startedAt
	s.pendingTurnStart.Store(&startedAtCopy)
}

func (s *relayState) consumePendingTurnStartedAt() time.Time {
	if s == nil {
		return time.Time{}
	}
	startedAt := s.pendingTurnStart.Swap(nil)
	if startedAt == nil {
		return time.Time{}
	}
	return *startedAt
}

func openAIWSRelayGetOrInitTurnTiming(state *relayState, responseID string, now time.Time) *relayTurnTiming {
	if state == nil {
		return nil
	}
	if state.turnTimingByID == nil {
		state.turnTimingByID = make(map[string]*relayTurnTiming, 8)
	}
	timing, ok := state.turnTimingByID[responseID]
	if !ok || timing == nil || timing.startAt.IsZero() {
		startAt := state.consumePendingTurnStartedAt()
		if startAt.IsZero() {
			startAt = now
		}
		timing = &relayTurnTiming{startAt: startAt}
		state.turnTimingByID[responseID] = timing
		state.activeTurn = timing
		return timing
	}
	return timing
}

func openAIWSRelayDeleteTurnTiming(state *relayState, responseID string) (relayTurnTiming, bool) {
	if state == nil || state.turnTimingByID == nil {
		return relayTurnTiming{}, false
	}
	timing, ok := state.turnTimingByID[responseID]
	if !ok || timing == nil {
		return relayTurnTiming{}, false
	}
	delete(state.turnTimingByID, responseID)
	if state.activeTurn == timing {
		state.activeTurn = nil
	}
	return *timing, true
}

func openAIWSRelayDiscardActiveTurnTiming(state *relayState) {
	if state == nil || state.activeTurn == nil {
		return
	}
	active := state.activeTurn
	for responseID, timing := range state.turnTimingByID {
		if timing == active {
			delete(state.turnTimingByID, responseID)
		}
	}
	state.activeTurn = nil
}

func openAIWSRelayActiveTurnID(state *relayState) string {
	if state == nil || state.activeTurn == nil {
		return ""
	}
	for responseID, timing := range state.turnTimingByID {
		if timing == state.activeTurn {
			return responseID
		}
	}
	return ""
}

func openAIWSRelayCloneIntPtr(v *int) *int {
	if v == nil {
		return nil
	}
	cloned := *v
	return &cloned
}

func parseUsageAndAccumulate(
	state *relayState,
	message []byte,
	eventType string,
	onParseFailure func(eventType string, usageRaw string),
) Usage {
	if state == nil || len(message) == 0 || !shouldParseUsage(eventType) || !bytes.Contains(message, []byte(`"usage"`)) {
		return Usage{}
	}
	usageResult := gjson.GetBytes(message, "response.usage")
	if !usageResult.Exists() {
		usageResult = gjson.GetBytes(message, "usage")
	}
	if !usageResult.Exists() {
		return Usage{}
	}
	usageRaw := strings.TrimSpace(usageResult.Raw)
	if usageRaw == "" || !strings.HasPrefix(usageRaw, "{") {
		recordUsageParseFailure()
		if onParseFailure != nil {
			onParseFailure(eventType, usageRaw)
		}
		return Usage{}
	}

	inputResult := usageResult.Get("input_tokens")
	if !inputResult.Exists() {
		inputResult = usageResult.Get("prompt_tokens")
	}
	outputResult := usageResult.Get("output_tokens")
	if !outputResult.Exists() {
		outputResult = usageResult.Get("completion_tokens")
	}
	cachedResult := firstUsageResult(usageResult,
		"input_tokens_details.cached_tokens",
		"prompt_tokens_details.cached_tokens",
		"cache_read_input_tokens",
		"cache_read_tokens",
	)
	cacheCreationResult := firstUsageResult(usageResult,
		"cache_creation_input_tokens",
		"cache_creation_tokens",
		"cache_write_tokens",
		"input_tokens_details.cache_write_tokens",
		"prompt_tokens_details.cache_write_tokens",
	)

	requireTotals := isTerminalEvent(strings.TrimSpace(eventType))
	inputTokens, inputOK := parseUsageIntField(inputResult, requireTotals)
	outputTokens, outputOK := parseUsageIntField(outputResult, requireTotals)
	cachedTokens, cachedOK := parseUsageIntField(cachedResult, false)
	cacheCreationTokens, cacheCreationOK := parseUsageIntField(cacheCreationResult, false)
	if !inputOK || !outputOK || !cachedOK || !cacheCreationOK {
		recordUsageParseFailure()
		if onParseFailure != nil {
			onParseFailure(eventType, usageRaw)
		}
		// 解析失败时不做部分字段累加，避免计费 usage 出现“半有效”状态。
		return Usage{}
	}
	imageInputTokens := usageResult.Get("input_tokens_details.image_tokens").Int()
	if imageInputTokens <= 0 {
		imageInputTokens = usageResult.Get("prompt_tokens_details.image_tokens").Int()
	}
	parsedUsage := Usage{
		InputTokens:              inputTokens,
		ImageInputTokens:         int(max(imageInputTokens, 0)),
		OutputTokens:             outputTokens,
		CacheCreationInputTokens: cacheCreationTokens,
		CacheReadInputTokens:     cachedTokens,
	}

	if requireTotals {
		// A terminal snapshot with any tokens is authoritative as a whole; an
		// all-zero terminal never erases counters observed earlier in the turn.
		if relayUsageHasTokens(parsedUsage) || !relayUsageHasTokens(state.turnUsage) {
			state.turnUsage = parsedUsage
		}
		return parsedUsage
	}
	mergeRelayUsageNonZero(&state.turnUsage, parsedUsage)
	return Usage{}
}

func relayUsageHasTokens(usage Usage) bool {
	return usage.InputTokens > 0 || usage.ImageInputTokens > 0 || usage.OutputTokens > 0 ||
		usage.CacheCreationInputTokens > 0 || usage.CacheReadInputTokens > 0
}

func mergeRelayUsageNonZero(dst *Usage, src Usage) {
	if dst == nil {
		return
	}
	if src.InputTokens > 0 {
		dst.InputTokens = src.InputTokens
	}
	if src.ImageInputTokens > 0 {
		dst.ImageInputTokens = src.ImageInputTokens
	}
	if src.OutputTokens > 0 {
		dst.OutputTokens = src.OutputTokens
	}
	if src.CacheCreationInputTokens > 0 {
		dst.CacheCreationInputTokens = src.CacheCreationInputTokens
	}
	if src.CacheReadInputTokens > 0 {
		dst.CacheReadInputTokens = src.CacheReadInputTokens
	}
}

// finalizeRelayTurnUsage folds the settled turn snapshot into the connection
// total exactly once. Both bare error and a following response.failed route
// through here, so a turn is never billed twice.
func finalizeRelayTurnUsage(state *relayState) Usage {
	if state == nil {
		return Usage{}
	}
	turnUsage := state.turnUsage
	state.usage.InputTokens += turnUsage.InputTokens
	state.usage.ImageInputTokens += turnUsage.ImageInputTokens
	state.usage.OutputTokens += turnUsage.OutputTokens
	state.usage.CacheCreationInputTokens += turnUsage.CacheCreationInputTokens
	state.usage.CacheReadInputTokens += turnUsage.CacheReadInputTokens
	state.turnUsage = Usage{}
	return turnUsage
}

func firstUsageResult(usage gjson.Result, paths ...string) gjson.Result {
	for _, path := range paths {
		result := usage.Get(path)
		if result.Exists() {
			return result
		}
	}
	return gjson.Result{}
}

func parseUsageIntField(value gjson.Result, required bool) (int, bool) {
	if !value.Exists() {
		return 0, !required
	}
	if value.Type != gjson.Number {
		return 0, false
	}
	return int(value.Int()), true
}

func enrichResult(result *RelayResult, state *relayState, duration time.Duration) {
	if result == nil {
		return
	}
	result.Duration = duration
	if state == nil {
		return
	}
	state.mu.Lock()
	result.RequestModel = state.requestModel
	result.ResponseServiceTier = state.lastResponseServiceTier
	result.Usage = state.usage
	result.RequestID = state.lastResponseID
	result.TerminalEventType = state.terminalEventType
	result.FirstTokenMs = openAIWSRelayCloneIntPtr(state.firstTokenMs)
	state.mu.Unlock()
}

func isDisconnectError(err error) bool {
	if err == nil {
		return false
	}
	if status := coderws.CloseStatus(err); status != -1 {
		switch status {
		case coderws.StatusNormalClosure, coderws.StatusGoingAway, coderws.StatusNoStatusRcvd, coderws.StatusAbnormalClosure:
			return true
		default:
			return false
		}
	}
	var closeErrPtr *coderws.CloseError
	if errors.As(err, &closeErrPtr) && closeErrPtr != nil {
		switch closeErrPtr.Code {
		case coderws.StatusNormalClosure, coderws.StatusGoingAway, coderws.StatusNoStatusRcvd, coderws.StatusAbnormalClosure:
			return true
		default:
			return false
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, context.Canceled) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	message := strings.ToLower(strings.TrimSpace(err.Error()))
	if message == "" {
		return false
	}
	return strings.Contains(message, "failed to read frame header: eof") ||
		strings.Contains(message, "unexpected eof") ||
		strings.Contains(message, "use of closed network connection") ||
		strings.Contains(message, "connection reset by peer") ||
		strings.Contains(message, "broken pipe") ||
		strings.Contains(message, "an established connection was aborted") ||
		strings.Contains(message, "an existing connection was forcibly closed by the remote host") ||
		strings.Contains(message, "wsaeconnreset") ||
		strings.Contains(message, "wsaeconnaborted")
}

func isTerminalEvent(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "response.completed", "response.done", "response.failed", "response.incomplete", "response.cancelled", "response.canceled", "error":
		return true
	default:
		return false
	}
}

func shouldParseUsage(eventType string) bool {
	eventType = strings.TrimSpace(eventType)
	if eventType == "error" || isTerminalEvent(eventType) {
		return true
	}
	return strings.HasPrefix(eventType, "response.") && !strings.HasSuffix(eventType, ".delta")
}

func (s *relayState) startsFirstToken(eventType string, message []byte) bool {
	if s.isFirstTokenEvent != nil {
		return !isTerminalEvent(eventType) && s.isFirstTokenEvent(eventType, message)
	}
	return isTokenEvent(eventType)
}

func isTokenEvent(eventType string) bool {
	eventType = strings.TrimSpace(eventType)
	return strings.HasSuffix(eventType, ".delta") ||
		eventType == "response.output_text.done" ||
		eventType == "response.function_call_arguments.done"
}

func minDuration(a, b time.Duration) time.Duration {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	if a < b {
		return a
	}
	return b
}

func waitRelayExit(exitCh <-chan relayExitSignal, timeout time.Duration) (relayExitSignal, bool) {
	if timeout <= 0 {
		timeout = 200 * time.Millisecond
	}
	select {
	case sig := <-exitCh:
		return sig, true
	case <-time.After(timeout):
		return relayExitSignal{}, false
	}
}
