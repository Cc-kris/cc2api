package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// anthropicCompatDisconnectDrainInterval 是 gateway.stream_data_interval_timeout
// 未启用时，客户端断开后继续读取上游的读间隔上限，与该配置项的默认值一致。
var anthropicCompatDisconnectDrainInterval = 180 * time.Second

// anthropicCompatStream 是 Anthropic 上游经 chat/responses 兼容入口流式转发时的
// 上游读取状态。上游请求 ctx 与客户端解绑，客户端断开后调用方停止向下游写入、
// 继续读取上游以合并最终 usage。逐行读间隔受 gateway.stream_data_interval_timeout
// 限制；该配置未启用时，客户端断开后以 anthropicCompatDisconnectDrainInterval 限制。
type anthropicCompatStream struct {
	pump        *anthropicNativeLinePump
	body        io.Closer
	maxLineSize int
	logPrefix   string
	requestID   string
	// clientGone 是请求 ctx 的 Done，客户端断开后为 nil。
	clientGone <-chan struct{}

	// Opt-in total budget for callers that must bound even a busy drain.
	maxDisconnectDrain time.Duration
	drainDeadline      time.Time
	clientDisconnected bool
	sawMessageStart    bool
	// sawEvent 表示上游至少返回过一个有意义的事件（ping 与 SSE 注释只是心跳，不计）；
	// 用于识别只有心跳即正常关闭的流。
	sawEvent bool
	// sawTerminal 表示上游已发出 message_stop、带 stop_reason 的 message_delta 或 [DONE]。
	sawTerminal bool
	// upstreamErr* 记录上游流内的 error 事件；收到后调用方结束读取。
	upstreamErrType    string
	upstreamErrMessage string
	upstreamErrPayload string
	// readErr 是上游流结束的原因（io.EOF、读错误或 ErrAnthropicNativeStreamIdle）。
	readErr error
}

// anthropicCompatStreamFailure 描述客户端在线时上游流未正常结束的原因：
// err 返回给调用方，errType / message 写入下游的终止错误事件。
type anthropicCompatStreamFailure struct {
	err     error
	errType string
	message string
}

// newAnthropicCompatStream 启动上游行泵；调用方 defer stop()。
func newAnthropicCompatStream(cfg *config.Config, c *gin.Context, resp *http.Response, logPrefix, requestID string) *anthropicCompatStream {
	scanner := bufio.NewScanner(resp.Body)
	maxLineSize := defaultMaxLineSize
	if cfg != nil && cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = cfg.Gateway.MaxLineSize
	}
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	scanner.Split(newBoundedSSESplit(cfg, maxLineSize, scanSSELinesPreservingEndings))
	stream := &anthropicCompatStream{
		pump:        newAnthropicNativeLinePump(scanner, resp.Body, anthropicNativeStreamInterval(cfg), cfg),
		body:        resp.Body,
		maxLineSize: maxLineSize,
		logPrefix:   logPrefix,
		requestID:   requestID,
	}
	if c.Request != nil {
		stream.clientGone = c.Request.Context().Done()
	}
	return stream
}

func (st *anthropicCompatStream) stop() {
	st.pump.stop()
}

// markClientDisconnected 标记客户端已断开，此后调用方不再向下游写入；读间隔上限
// 未启用时以 anthropicCompatDisconnectDrainInterval 启用。
func (st *anthropicCompatStream) markClientDisconnected() {
	if st.clientDisconnected {
		return
	}
	st.clientDisconnected = true
	st.clientGone = nil
	st.pump.enableInterval(anthropicCompatDisconnectDrainInterval)
	if st.maxDisconnectDrain > 0 {
		st.drainDeadline = time.Now().Add(st.maxDisconnectDrain)
	}
	logger.L().Info(st.logPrefix+" stream: client disconnected, continuing to drain upstream for billing",
		zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(st.requestID)),
	)
}

// nextLine 返回上游下一行；ok=false 表示上游流已结束，原因记入 readErr。
// 读间隔超时时关闭 body，解除泵 goroutine 阻塞中的读并释放上游连接。
// 上游流结束时请求 ctx 已取消的，按客户端已断开收尾。
func (st *anthropicCompatStream) nextLine() (string, bool) {
	for {
		if !st.drainDeadline.IsZero() {
			remaining := time.Until(st.drainDeadline)
			if remaining <= 0 {
				st.readErr = ErrAnthropicNativeStreamIdle
				_ = st.body.Close()
				return "", false
			}
			if st.pump.interval <= 0 || remaining < st.pump.interval {
				st.pump.interval = remaining
			}
		}
		line, err := st.pump.nextOrClientGone(st.clientGone)
		if err == nil {
			terminated := strings.HasSuffix(line, "\n") || strings.HasSuffix(line, "\r")
			if terminated {
				if payload, ok := extractOpenAISSEDataLine(strings.TrimRight(line, "\r\n")); ok && strings.TrimSpace(payload) == "[DONE]" {
					st.sawTerminal = true
				}
			}
			return line, true
		}
		if errors.Is(err, errAnthropicNativeClientGone) {
			st.markClientDisconnected()
			continue
		}
		if st.clientGone != nil {
			select {
			case <-st.clientGone:
				st.clientDisconnected = true
				st.clientGone = nil
			default:
			}
		}
		st.readErr = err
		switch {
		case errors.Is(err, ErrAnthropicNativeStreamIdle):
			logger.L().Warn(st.logPrefix+" stream: data interval timeout",
				zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(st.requestID)),
				zap.Duration("interval", st.pump.interval),
				zap.Bool("client_disconnected", st.clientDisconnected),
			)
		case errors.Is(err, io.EOF), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			// 正常收流或取消：不记日志。
		default:
			logger.L().Warn(st.logPrefix+" stream: read error",
				zap.Error(err),
				zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(st.requestID)),
			)
		}
		return "", false
	}
}

// observe 记录决定收尾方式的上游事件。收到上游 error 事件时关闭上游 body，
// 调用方不再处理该事件并结束读取。
func (st *anthropicCompatStream) observe(event *apicompat.AnthropicStreamEvent, payload string) {
	if event.Type != "" && event.Type != "ping" {
		st.sawEvent = true
	}
	switch event.Type {
	case "message_start":
		st.sawMessageStart = true
		st.sawTerminal = false
	case "message_stop":
		st.sawTerminal = true
	case "message_delta":
		if event.Delta != nil && event.Delta.StopReason != "" {
			st.sawTerminal = true
		}
	case "error":
		st.upstreamErrPayload = payload
		st.upstreamErrType = firstNonEmpty(gjson.Get(payload, "error.type").String(), "upstream_error")
		st.upstreamErrMessage = firstNonEmpty(sanitizeUpstreamErrorMessage(gjson.Get(payload, "error.message").String()), "upstream stream error")
		_ = st.body.Close()
		logger.L().Warn(st.logPrefix+" stream: upstream error event",
			zap.String("request_id", summarizeOptionalOpenAIWSIdentifierForLog(st.requestID)),
			zap.String("error_type", st.upstreamErrType),
			zap.String("error_message", st.upstreamErrMessage),
			zap.Bool("client_disconnected", st.clientDisconnected),
		)
	}
}

// failure returns the cause of an upstream interruption before the terminal
// event. Explicit upstream error events and SSE transport limit violations
// always take precedence over an earlier stop_reason/terminal marker. A clean
// EOF after any non-heartbeat event, even a usage-only delta before
// message_start, must not synthesize successful completion. Callers separately
// handle an empty or heartbeat-only EOF.
func (st *anthropicCompatStream) failure() *anthropicCompatStreamFailure {
	if st.clientDisconnected {
		return nil
	}
	if st.upstreamErrType != "" {
		return st.explicitErrorFailure()
	}
	if errors.Is(st.readErr, errSSETransportLimit) || errors.Is(st.readErr, bufio.ErrTooLong) {
		return &anthropicCompatStreamFailure{
			err:     fmt.Errorf("stream usage incomplete: %w", st.readErr),
			errType: "response_too_large",
			message: fmt.Sprintf("upstream SSE line exceeded %d bytes", st.maxLineSize),
		}
	}
	if st.sawTerminal {
		return nil
	}
	switch {
	case errors.Is(st.readErr, ErrAnthropicNativeStreamIdle):
		var interval time.Duration
		if st.pump != nil {
			interval = st.pump.interval
		}
		return &anthropicCompatStreamFailure{
			err:     ErrAnthropicNativeStreamIdle,
			errType: "stream_timeout",
			message: fmt.Sprintf("upstream stream idle for %s", interval),
		}
	case st.readErr != nil && !errors.Is(st.readErr, io.EOF):
		return &anthropicCompatStreamFailure{
			err:     fmt.Errorf("stream usage incomplete: %w", st.readErr),
			errType: "stream_read_error",
			message: "upstream stream disconnected: " + sanitizeStreamError(st.readErr),
		}
	case st.sawMessageStart || (st.sawEvent && errors.Is(st.readErr, io.EOF)):
		return &anthropicCompatStreamFailure{
			err:     errors.New("stream usage incomplete: missing terminal event"),
			errType: "stream_incomplete",
			message: "upstream stream ended without a terminal event",
		}
	default:
		return nil
	}
}

// anthropicSSEFrameAccumulator collects event:/data: lines until an SSE blank
// line closes the frame, preventing unclosed or transport-limited frames from
// dispatching or marking sawTerminal prematurely.
type anthropicSSEFrameAccumulator struct {
	eventType      string
	dataLines      []string
	lastTerminated bool
}

func (a *anthropicSSEFrameAccumulator) addLine(rawLine string) (eventType, payload string, ready bool) {
	terminated := strings.HasSuffix(rawLine, "\n") || strings.HasSuffix(rawLine, "\r")
	line := strings.TrimRight(rawLine, "\r\n")
	if strings.TrimSpace(line) == "" {
		return a.flush()
	}
	a.lastTerminated = terminated
	if ev, ok := extractOpenAISSEEventLine(line); ok {
		a.eventType = ev
		return "", "", false
	}
	if data, ok := extractOpenAISSEDataLine(line); ok {
		a.dataLines = append(a.dataLines, data)
	}
	return "", "", false
}

func (a *anthropicSSEFrameAccumulator) flush() (eventType, payload string, ok bool) {
	if len(a.dataLines) == 0 {
		a.reset()
		return "", "", false
	}
	eventType = a.eventType
	payload = strings.Join(a.dataLines, "\n")
	a.reset()
	return eventType, payload, true
}

// flushOnCleanEOF delivers a trailing frame at clean io.EOF only when its
// final line had a newline terminator (rejecting mid-line/unterminated tails).
func (a *anthropicSSEFrameAccumulator) flushOnCleanEOF() (eventType, payload string, ok bool) {
	if !a.lastTerminated {
		a.reset()
		return "", "", false
	}
	return a.flush()
}

// flushNonTerminalOnReadError delivers a newline-terminated non-terminal frame
// that arrived immediately before an ordinary read error (so continuation and
// client-disconnect detection observe already-delivered deltas), while always
// discarding frames on SSE transport limit/idle errors and never delivering
// terminal frames (message_stop / stop_reason) on an errored stream.
func (a *anthropicSSEFrameAccumulator) flushNonTerminalOnReadError(readErr error) (eventType, payload string, ok bool) {
	if !a.lastTerminated || errors.Is(readErr, errSSETransportLimit) || errors.Is(readErr, bufio.ErrTooLong) || errors.Is(readErr, ErrAnthropicNativeStreamIdle) {
		a.reset()
		return "", "", false
	}
	eventType, payload, ok = a.flush()
	if !ok {
		return "", "", false
	}
	effectiveType := eventType
	if parsedType := gjson.Get(payload, "type").String(); parsedType != "" {
		effectiveType = parsedType
	}
	if effectiveType == "message_stop" || (effectiveType == "message_delta" && gjson.Get(payload, "delta.stop_reason").String() != "") {
		return "", "", false
	}
	return eventType, payload, true
}

func (a *anthropicSSEFrameAccumulator) reset() {
	a.eventType = ""
	clear(a.dataLines)
	a.dataLines = a.dataLines[:0]
	a.lastTerminated = false
}

// errAnthropicCompatEmptyStream 是上游只有心跳或没有任何事件即正常关闭时，返回给调用方的错误。
var errAnthropicCompatEmptyStream = errors.New("stream usage incomplete: upstream stream ended without events")

// newAnthropicCompatEmptyStreamFailure 返回上游只有心跳（ping 或 SSE 注释）或完全
// 没有事件即正常关闭时的失败描述。
func newAnthropicCompatEmptyStreamFailure() *anthropicCompatStreamFailure {
	return &anthropicCompatStreamFailure{
		err:     errAnthropicCompatEmptyStream,
		errType: "stream_incomplete",
		message: "upstream stream ended without events",
	}
}

// emptyUpstreamEOF 表示客户端在线时上游没有任何有意义的事件、也没有终止事件即正常关闭。
// ping 与 SSE 注释只是心跳，不算事件；仅有心跳的流不得合成 [DONE] 或 response.completed
// 成功收尾。调用方在尚未写出内容时写单个 JSON 502；已写出心跳注释时写协议内的终止错误帧。
func (st *anthropicCompatStream) emptyUpstreamEOF() bool {
	return !st.clientDisconnected && !st.sawEvent && !st.sawTerminal && errors.Is(st.readErr, io.EOF)
}

func (st *anthropicCompatStream) explicitErrorFailure() *anthropicCompatStreamFailure {
	return &anthropicCompatStreamFailure{
		err:     &sseStreamErrorEventError{RawData: st.upstreamErrPayload},
		errType: st.upstreamErrType,
		message: st.upstreamErrMessage,
	}
}

// finishAnthropicCompatStreamFailure 按失败原因收尾，返回交给调用方的结果与错误。
// 上游流内 error 事件与 /v1/messages 一致：不计费，返回 sseStreamErrorEventError
// 由调用方转为 UpstreamFailoverError；尚未向客户端写出内容时不写终止错误，由
// handler 换号重试。其余失败写出终止错误，并带上已观测到的 usage；未观测到任何
// usage 时结果为 nil。
func finishAnthropicCompatStreamFailure(c *gin.Context, writerSizeBeforeStream int, failure *anthropicCompatStreamFailure, result *ForwardResult, writeFailure func()) (*ForwardResult, error) {
	var sseErr *sseStreamErrorEventError
	if errors.As(failure.err, &sseErr) {
		if c.Writer.Size() != writerSizeBeforeStream {
			writeFailure()
		}
		return nil, failure.err
	}
	writeFailure()
	if !result.Usage.hasObservedTokens() {
		return nil, failure.err
	}
	return result, failure.err
}

// writeAnthropicCompatCCStreamFailure 向 Chat Completions 流写出终止错误帧，
// 并标记响应已提交，handler 不再追加兜底错误。
func writeAnthropicCompatCCStreamFailure(c *gin.Context, failure *anthropicCompatStreamFailure) {
	payload, _ := json.Marshal(map[string]any{
		"error": map[string]string{
			"type":    failure.errType,
			"message": failure.message,
		},
	})
	commitAnthropicCompatStreamFailure(c, failure, "data: "+string(payload)+"\n\n")
}

// writeAnthropicCompatResponsesStreamFailure 向 Responses 流写出 response.failed
// 终止事件，沿用流内的 response id；restorer 和续写状态保证 sequence_number
// 与客户端已收到的事件连续。写出后标记响应已提交。
func writeAnthropicCompatResponsesStreamFailure(c *gin.Context, state *apicompat.AnthropicEventToResponsesState, restorer *apicompat.ResponsesClientToolStreamRestorer, streamCont *StreamContinuation, failure *anthropicCompatStreamFailure) {
	responseID := state.ResponseID
	if responseID == "" {
		responseID = "resp_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	evt := apicompat.ResponsesStreamEvent{
		Type:           "response.failed",
		SequenceNumber: state.SequenceNumber,
		Response: &apicompat.ResponsesResponse{
			ID:        responseID,
			Object:    "response",
			CreatedAt: state.Created,
			Model:     state.Model,
			Status:    "failed",
			Output:    []apicompat.ResponsesOutput{},
			Error:     &apicompat.ResponsesError{Code: failure.errType, Message: failure.message},
		},
	}
	state.SequenceNumber++
	payload, err := json.Marshal(evt)
	if err != nil {
		return
	}
	payloads, _, err := restorer.RestoreEvent(payload)
	if err != nil {
		return
	}
	var frames strings.Builder
	for _, restored := range payloads {
		eventType := gjson.GetBytes(restored, "type").String()
		data, keep := streamCont.RewriteResponsesData(string(restored), true)
		if keep {
			fmt.Fprintf(&frames, "event: %s\ndata: %s\n\n", eventType, data)
		}
	}
	commitAnthropicCompatStreamFailure(c, failure, frames.String())
}

// commitUncommittedAnthropicCompatIdle writes the JSON error for an idle timeout
// that happened before any body bytes were sent. The stream path sets SSE headers
// and a 200 status before reading upstream, so this replaces the content type and
// drops the SSE-only cache headers. Call only when c.Writer.Written() is false.
func commitUncommittedAnthropicCompatIdle(c *gin.Context, writeError func()) {
	resetUncommittedAnthropicCompatJSONHeaders(c)
	writeError()
	MarkResponseCommitted(c)
}

// resetUncommittedAnthropicCompatJSONHeaders replaces the SSE headers set before the
// upstream read with a JSON content type. gin's JSON renderer keeps an existing
// Content-Type, so any JSON error written later would otherwise be labeled as an event stream.
// Call only when c.Writer.Written() is false.
func resetUncommittedAnthropicCompatJSONHeaders(c *gin.Context) {
	h := c.Writer.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Del("Cache-Control")
	h.Del("Connection")
	h.Del("X-Accel-Buffering")
}

func (f *anthropicCompatStreamFailure) canRetryBeforeOutput() bool {
	var upstreamEvent *sseStreamErrorEventError
	if errors.As(f.err, &upstreamEvent) {
		return false
	}
	return f.errType == "stream_read_error" || f.errType == "stream_incomplete"
}

// anthropicCompatPreFrameFailover converts an uncommitted transport failure (empty EOF,
// read error or idle) into a typed failover so the handler can try the next account.
// It applies only while nothing has been written, the client is still connected, and no
// usage was observed; observed usage keeps the single-settlement behavior. It returns nil
// otherwise, and the caller keeps its existing response.
func anthropicCompatPreFrameFailover(c *gin.Context, stream *anthropicCompatStream, usage *ClaudeUsage, message string) *UpstreamFailoverError {
	if c.Writer.Written() || stream.clientDisconnected || usage.hasObservedTokens() ||
		(c.Request != nil && c.Request.Context().Err() != nil) {
		return nil
	}
	// The exhausted writer may emit the JSON 502 from this uncommitted state, so drop the SSE headers now.
	resetUncommittedAnthropicCompatJSONHeaders(c)
	body, _ := json.Marshal(gin.H{"error": gin.H{"code": "empty_upstream", "message": message}})
	return &UpstreamFailoverError{
		StatusCode:   http.StatusBadGateway,
		Reason:       GatewayFailureReasonPreOutput,
		ResponseBody: body,
	}
}

func commitAnthropicCompatStreamFailure(c *gin.Context, failure *anthropicCompatStreamFailure, frame string) {
	MarkOpsStreamFailure(c, failure.errType, failure.errType, failure.message, http.StatusBadGateway)
	MarkResponseCommitted(c)
	if _, err := io.WriteString(c.Writer, frame); err != nil {
		return
	}
	c.Writer.Flush()
}
