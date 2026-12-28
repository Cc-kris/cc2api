package handler

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

const (
	opsModelKey                  = "ops_model"
	opsStreamKey                 = "ops_stream"
	opsAccountIDKey              = "ops_account_id"
	opsRoutingCapacityLimitedKey = "ops_routing_capacity_limited"

	opsUpstreamModelKey = "ops_upstream_model"
	opsRequestTypeKey   = "ops_request_type"

	// 错误过滤匹配常量 — shouldSkipOpsErrorLog 和错误分类共用
	opsErrContextCanceled            = "context canceled"
	opsErrNoAvailableAccounts        = "no available accounts"
	opsErrInvalidAPIKey              = "invalid_api_key"
	opsErrAPIKeyRequired             = "api_key_required"
	opsErrInsufficientBalance        = "insufficient balance"
	opsErrInsufficientAccountBalance = "insufficient account balance"
	opsErrInsufficientQuota          = "insufficient_quota"

	// 上游错误码常量 — 错误分类 (normalizeOpsErrorType / classifyOpsPhase / classifyOpsIsBusinessLimited)
	opsCodeInsufficientBalance   = "INSUFFICIENT_BALANCE"
	opsCodeUsageLimitExceeded    = "USAGE_LIMIT_EXCEEDED"
	opsCodeSubscriptionNotFound  = "SUBSCRIPTION_NOT_FOUND"
	opsCodeSubscriptionInvalid   = "SUBSCRIPTION_INVALID"
	opsCodeUserInactive          = "USER_INACTIVE"
	opsCodeInvalidAPIKey         = "INVALID_API_KEY"
	opsCodeAPIKeyRequired        = "API_KEY_REQUIRED"
	opsCodeAPIKeyExpired         = "API_KEY_EXPIRED"
	opsCodeAPIKeyDisabled        = "API_KEY_DISABLED"
	opsCodeUserNotFound          = "USER_NOT_FOUND"
	opsCodeAPIKeyQuotaExhausted  = "API_KEY_QUOTA_EXHAUSTED"
	opsCodeAPIKeyQueryDeprecated = "api_key_in_query_deprecated"
	opsCodeGroupDeleted          = "GROUP_DELETED"
	opsCodeGroupDisabled         = "GROUP_DISABLED"
)

const (
	opsErrorLogTimeout      = 5 * time.Second
	opsErrorLogDrainTimeout = 10 * time.Second
	opsErrorLogBatchWindow  = 200 * time.Millisecond

	opsErrorLogMinWorkerCount = 4
	opsErrorLogMaxWorkerCount = 32

	opsErrorLogQueueSizePerWorker = 128
	opsErrorLogMinQueueSize       = 256
	opsErrorLogMaxQueueSize       = 8192
	opsErrorLogBatchSize          = 32
)

type opsErrorLogJob struct {
	ops   *service.OpsService
	entry *service.OpsInsertErrorLogInput
}

var (
	opsErrorLogOnce  sync.Once
	opsErrorLogQueue chan opsErrorLogJob

	opsErrorLogStopOnce  sync.Once
	opsErrorLogWorkersWg sync.WaitGroup
	opsErrorLogMu        sync.RWMutex
	opsErrorLogStopping  bool
	opsErrorLogQueueLen  atomic.Int64
	opsErrorLogEnqueued  atomic.Int64
	opsErrorLogDropped   atomic.Int64
	opsErrorLogProcessed atomic.Int64
	opsErrorLogSanitized atomic.Int64

	opsErrorLogLastDropLogAt atomic.Int64

	opsErrorLogShutdownCh   = make(chan struct{})
	opsErrorLogShutdownOnce sync.Once
	opsErrorLogDrained      atomic.Bool
)

func startOpsErrorLogWorkers() {
	opsErrorLogMu.Lock()
	defer opsErrorLogMu.Unlock()

	if opsErrorLogStopping {
		return
	}

	workerCount, queueSize := opsErrorLogConfig()
	queue := make(chan opsErrorLogJob, queueSize)
	opsErrorLogQueue = queue
	opsErrorLogQueueLen.Store(0)

	opsErrorLogWorkersWg.Add(workerCount)
	for i := 0; i < workerCount; i++ {
		go func(queue <-chan opsErrorLogJob) {
			defer opsErrorLogWorkersWg.Done()
			for {
				job, ok := <-queue
				if !ok {
					return
				}
				opsErrorLogQueueLen.Add(-1)
				batch := make([]opsErrorLogJob, 0, opsErrorLogBatchSize)
				batch = append(batch, job)

				timer := time.NewTimer(opsErrorLogBatchWindow)
			batchLoop:
				for len(batch) < opsErrorLogBatchSize {
					select {
					case nextJob, ok := <-queue:
						if !ok {
							if !timer.Stop() {
								select {
								case <-timer.C:
								default:
								}
							}
							flushOpsErrorLogBatch(batch)
							return
						}
						opsErrorLogQueueLen.Add(-1)
						batch = append(batch, nextJob)
					case <-timer.C:
						break batchLoop
					}
				}
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				flushOpsErrorLogBatch(batch)
			}
		}(queue)
	}
}

func flushOpsErrorLogBatch(batch []opsErrorLogJob) {
	if len(batch) == 0 {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[OpsErrorLogger] worker panic: %v\n%s", r, debug.Stack())
		}
	}()

	grouped := make(map[*service.OpsService][]*service.OpsInsertErrorLogInput, len(batch))
	var processed int64
	for _, job := range batch {
		if job.ops == nil || job.entry == nil {
			continue
		}
		grouped[job.ops] = append(grouped[job.ops], job.entry)
		processed++
	}
	if processed == 0 {
		return
	}

	for opsSvc, entries := range grouped {
		if opsSvc == nil || len(entries) == 0 {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), opsErrorLogTimeout)
		_ = opsSvc.RecordErrorBatch(ctx, entries)
		cancel()
	}
	opsErrorLogProcessed.Add(processed)
}

const (
	opsErrorLogMaxUserAgentBytes = 512
)

func normalizeOpsPersistentUserAgent(value string) string {
	return truncateString(strings.TrimSpace(strings.ToValidUTF8(value, "")), opsErrorLogMaxUserAgentBytes)
}

func enqueueOpsErrorLog(ops *service.OpsService, entry *service.OpsInsertErrorLogInput) {
	if ops == nil || entry == nil {
		return
	}
	entry.UserAgent = normalizeOpsPersistentUserAgent(entry.UserAgent)
	select {
	case <-opsErrorLogShutdownCh:
		return
	default:
	}

	opsErrorLogMu.RLock()
	stopping := opsErrorLogStopping
	opsErrorLogMu.RUnlock()
	if stopping {
		return
	}

	opsErrorLogOnce.Do(startOpsErrorLogWorkers)

	opsErrorLogMu.RLock()
	defer opsErrorLogMu.RUnlock()
	if opsErrorLogStopping || opsErrorLogQueue == nil {
		return
	}

	select {
	case opsErrorLogQueue <- opsErrorLogJob{ops: ops, entry: entry}:
		opsErrorLogQueueLen.Add(1)
		opsErrorLogEnqueued.Add(1)
	default:
		// Queue is full; drop to avoid blocking request handling.
		opsErrorLogDropped.Add(1)
		maybeLogOpsErrorLogDrop()
	}
}

func StopOpsErrorLogWorkers() bool {
	opsErrorLogStopOnce.Do(func() {
		opsErrorLogShutdownOnce.Do(func() {
			close(opsErrorLogShutdownCh)
		})
		opsErrorLogDrained.Store(stopOpsErrorLogWorkers())
	})
	return opsErrorLogDrained.Load()
}

func stopOpsErrorLogWorkers() bool {
	opsErrorLogMu.Lock()
	opsErrorLogStopping = true
	ch := opsErrorLogQueue
	if ch != nil {
		close(ch)
	}
	opsErrorLogQueue = nil
	opsErrorLogMu.Unlock()

	if ch == nil {
		opsErrorLogQueueLen.Store(0)
		return true
	}

	done := make(chan struct{})
	go func() {
		opsErrorLogWorkersWg.Wait()
		close(done)
	}()

	select {
	case <-done:
		opsErrorLogQueueLen.Store(0)
		return true
	case <-time.After(opsErrorLogDrainTimeout):
		return false
	}
}

func OpsErrorLogQueueLength() int64 {
	return opsErrorLogQueueLen.Load()
}

func OpsErrorLogQueueCapacity() int {
	opsErrorLogMu.RLock()
	ch := opsErrorLogQueue
	opsErrorLogMu.RUnlock()
	if ch == nil {
		return 0
	}
	return cap(ch)
}

func OpsErrorLogDroppedTotal() int64 {
	return opsErrorLogDropped.Load()
}

func OpsErrorLogEnqueuedTotal() int64 {
	return opsErrorLogEnqueued.Load()
}

func OpsErrorLogProcessedTotal() int64 {
	return opsErrorLogProcessed.Load()
}

func OpsErrorLogSanitizedTotal() int64 {
	return opsErrorLogSanitized.Load()
}

func maybeLogOpsErrorLogDrop() {
	now := time.Now().Unix()

	for {
		last := opsErrorLogLastDropLogAt.Load()
		if last != 0 && now-last < 60 {
			return
		}
		if opsErrorLogLastDropLogAt.CompareAndSwap(last, now) {
			break
		}
	}

	queued := opsErrorLogQueueLen.Load()
	queueCap := OpsErrorLogQueueCapacity()

	log.Printf(
		"[OpsErrorLogger] queue is full; dropping logs (queued=%d cap=%d enqueued_total=%d dropped_total=%d processed_total=%d sanitized_total=%d)",
		queued,
		queueCap,
		opsErrorLogEnqueued.Load(),
		opsErrorLogDropped.Load(),
		opsErrorLogProcessed.Load(),
		opsErrorLogSanitized.Load(),
	)
}

func opsErrorLogConfig() (workerCount int, queueSize int) {
	workerCount = runtime.GOMAXPROCS(0) * 2
	if workerCount < opsErrorLogMinWorkerCount {
		workerCount = opsErrorLogMinWorkerCount
	}
	if workerCount > opsErrorLogMaxWorkerCount {
		workerCount = opsErrorLogMaxWorkerCount
	}

	queueSize = workerCount * opsErrorLogQueueSizePerWorker
	if queueSize < opsErrorLogMinQueueSize {
		queueSize = opsErrorLogMinQueueSize
	}
	if queueSize > opsErrorLogMaxQueueSize {
		queueSize = opsErrorLogMaxQueueSize
	}

	return workerCount, queueSize
}

func setOpsRequestContext(c *gin.Context, model string, stream bool) {
	if c == nil {
		return
	}
	model = strings.TrimSpace(model)
	c.Set(opsModelKey, model)
	c.Set(opsStreamKey, stream)
	if c.Request != nil && model != "" {
		ctx := context.WithValue(c.Request.Context(), ctxkey.Model, model)
		c.Request = c.Request.WithContext(ctx)
	}
}

// setOpsEndpointContext stores upstream model and request type for ops error logging.
// Called by handlers after model mapping and request type determination.
func setOpsEndpointContext(c *gin.Context, upstreamModel string, requestType int16) {
	if c == nil {
		return
	}
	if upstreamModel = strings.TrimSpace(upstreamModel); upstreamModel != "" {
		c.Set(opsUpstreamModelKey, upstreamModel)
	}
	c.Set(opsRequestTypeKey, requestType)
}

func fillOpsAccountFromUpstreamEvents(entry *service.OpsInsertErrorLogInput, events []*service.OpsUpstreamErrorEvent) {
	if entry == nil || entry.AccountID != nil || len(events) == 0 {
		return
	}
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev == nil || ev.AccountID <= 0 {
			continue
		}
		v := ev.AccountID
		entry.AccountID = &v
		if strings.TrimSpace(entry.Platform) == "" {
			entry.Platform = strings.TrimSpace(ev.Platform)
		}
		return
	}
}

func setOpsSelectedAccount(c *gin.Context, accountID int64, platform ...string) {
	if c == nil || accountID <= 0 {
		return
	}
	c.Set(opsAccountIDKey, accountID)
	if c.Request != nil {
		ctx := context.WithValue(c.Request.Context(), ctxkey.AccountID, accountID)
		if len(platform) > 0 {
			p := strings.TrimSpace(platform[0])
			if p != "" {
				ctx = context.WithValue(ctx, ctxkey.Platform, p)
			}
		}
		c.Request = c.Request.WithContext(ctx)
	}
}

func markOpsRoutingCapacityLimited(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(opsRoutingCapacityLimitedKey, true)
}

func markOpsRoutingCapacityLimitedIfNoAvailable(c *gin.Context, err error) {
	if !isOpsNoAvailableAccountError(err) {
		return
	}
	markOpsRoutingCapacityLimited(c)
}

func isOpsRoutingCapacityLimited(c *gin.Context) bool {
	if c == nil {
		return false
	}
	v, ok := c.Get(opsRoutingCapacityLimitedKey)
	if !ok {
		return false
	}
	marked, _ := v.(bool)
	return marked
}

func isOpsNoAvailableAccountError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, service.ErrNoAvailableAccounts) || errors.Is(err, service.ErrNoAvailableCompactAccounts) {
		return true
	}
	return isOpsNoAvailableAccountMessage(err.Error())
}

type opsCaptureWriter struct {
	// Only state is pooled. A handle always retains its original generation.
	state      *opsCaptureWriterState
	generation uint64
	pool       opsCaptureStatePool
}

type opsCaptureWriterState struct {
	mu         sync.Mutex
	pending    sync.WaitGroup
	generation uint64
	delegate   gin.ResponseWriter
	buf        bytes.Buffer
}

const opsCaptureWriterLimit = 64 * 1024

type opsCaptureStatePool interface {
	Get() any
	Put(any)
}

var opsCaptureWriterPool sync.Pool
var errOpsWriterReleased = errors.New("ops response writer released")
var _ gin.ResponseWriter = (*opsCaptureWriter)(nil)

func acquireOpsCaptureWriter(rw gin.ResponseWriter) *opsCaptureWriter {
	return acquireOpsCaptureWriterFromPool(&opsCaptureWriterPool, rw)
}

func acquireOpsCaptureWriterFromPool(pool opsCaptureStatePool, rw gin.ResponseWriter) *opsCaptureWriter {
	state, _ := pool.Get().(*opsCaptureWriterState)
	if state == nil {
		state = &opsCaptureWriterState{}
	}
	state.mu.Lock()
	state.delegate = rw
	w := &opsCaptureWriter{state: state, generation: state.generation, pool: pool}
	state.mu.Unlock()
	return w
}

func releaseOpsCaptureWriter(w *opsCaptureWriter) {
	if w == nil || w.state == nil {
		return
	}
	s := w.state
	s.mu.Lock()
	if s.generation != w.generation || s.delegate == nil {
		s.mu.Unlock()
		return
	}
	// Invalidate first so no new operation can join the old lease. Wait
	// without holding mu so blocked delegates and in-flight capture can finish.
	s.generation++
	s.delegate = nil
	s.mu.Unlock()
	s.pending.Wait()
	s.mu.Lock()
	s.buf.Reset()
	s.mu.Unlock()
	w.pool.Put(s)
}

func (w *opsCaptureWriter) begin() (gin.ResponseWriter, *opsCaptureWriterState) {
	if w == nil || w.state == nil {
		return nil, nil
	}
	s := w.state
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation != w.generation || s.delegate == nil {
		return nil, nil
	}
	s.pending.Add(1)
	return s.delegate, s
}

func (w *opsCaptureWriter) capturedBytes() []byte {
	if w == nil || w.state == nil {
		return nil
	}
	s := w.state
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generation != w.generation || s.delegate == nil {
		return nil
	}
	return bytes.Clone(s.buf.Bytes())
}

func (w *opsCaptureWriter) Write(b []byte) (int, error) {
	rw, s := w.begin()
	if rw == nil {
		return 0, errOpsWriterReleased
	}
	defer s.pending.Done()
	if rw.Status() >= 400 {
		s.mu.Lock()
		_, _ = s.buf.Write(b[:min(len(b), opsCaptureWriterLimit-s.buf.Len())])
		s.mu.Unlock()
	}
	return rw.Write(b)
}

func (w *opsCaptureWriter) WriteString(text string) (int, error) {
	rw, s := w.begin()
	if rw == nil {
		return 0, errOpsWriterReleased
	}
	defer s.pending.Done()
	if rw.Status() >= 400 {
		s.mu.Lock()
		_, _ = s.buf.WriteString(text[:min(len(text), opsCaptureWriterLimit-s.buf.Len())])
		s.mu.Unlock()
	}
	return rw.WriteString(text)
}

func (w *opsCaptureWriter) Header() http.Header {
	if rw, s := w.begin(); rw != nil {
		defer s.pending.Done()
		return rw.Header()
	}
	return http.Header{}
}

func (w *opsCaptureWriter) WriteHeader(code int) {
	if rw, s := w.begin(); rw != nil {
		defer s.pending.Done()
		rw.WriteHeader(code)
	}
}

func (w *opsCaptureWriter) WriteHeaderNow() {
	if rw, s := w.begin(); rw != nil {
		defer s.pending.Done()
		rw.WriteHeaderNow()
	}
}

func (w *opsCaptureWriter) Status() int {
	if rw, s := w.begin(); rw != nil {
		defer s.pending.Done()
		return rw.Status()
	}
	return 0
}

func (w *opsCaptureWriter) Size() int {
	if rw, s := w.begin(); rw != nil {
		defer s.pending.Done()
		return rw.Size()
	}
	return -1
}

func (w *opsCaptureWriter) Written() bool {
	if rw, s := w.begin(); rw != nil {
		defer s.pending.Done()
		return rw.Written()
	}
	return false
}

func (w *opsCaptureWriter) Flush() {
	if rw, s := w.begin(); rw != nil {
		defer s.pending.Done()
		rw.Flush()
	}
}

func (w *opsCaptureWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if rw, s := w.begin(); rw != nil {
		defer s.pending.Done()
		return rw.Hijack()
	}
	return nil, nil, errOpsWriterReleased
}

func (w *opsCaptureWriter) CloseNotify() <-chan bool {
	if rw, s := w.begin(); rw != nil {
		defer s.pending.Done()
		return rw.CloseNotify()
	}
	ch := make(chan bool)
	close(ch)
	return ch
}

func (w *opsCaptureWriter) Pusher() http.Pusher {
	if rw, s := w.begin(); rw != nil {
		defer s.pending.Done()
		return rw.Pusher()
	}
	return nil
}

// SetReadDeadline forwards ResponseController.SetReadDeadline through the
// pooled capture wrapper while preserving its generation-checked lease.
func (w *opsCaptureWriter) SetReadDeadline(deadline time.Time) error {
	rw, s := w.begin()
	if rw == nil {
		return errOpsWriterReleased
	}
	defer s.pending.Done()
	return http.NewResponseController(rw).SetReadDeadline(deadline)
}

// OpsErrorLoggerMiddleware records error responses (status >= 400) into ops_error_logs.
//
// Notes:
// - It buffers response bodies only when status >= 400 to avoid overhead for successful traffic.
// - Streaming errors after the response has started (SSE) may still need explicit logging.
func OpsErrorLoggerMiddleware(ops *service.OpsService) gin.HandlerFunc {
	return func(c *gin.Context) {
		originalWriter := c.Writer
		w := acquireOpsCaptureWriter(originalWriter)
		defer func() {
			// Restore the original writer before returning so outer middlewares
			// don't observe a pooled wrapper that has been released.
			if c.Writer == w {
				c.Writer = originalWriter
			}
			releaseOpsCaptureWriter(w)
		}()
		c.Writer = w
		c.Next()

		if ops == nil {
			return
		}
		if !ops.IsMonitoringEnabled(c.Request.Context()) {
			return
		}
		// Dedicated entries (cyber hits / local session blocks) own Ops
		// semantics for this request; skip the generic status-based record.
		if entries := takeOpsDedicatedErrorEntries(c); len(entries) > 0 {
			for _, entry := range entries {
				enqueueOpsErrorLog(ops, entry)
			}
			return
		}

		status := c.Writer.Status()
		if status < 400 {
			if streamErrs := service.GetOpsStreamErrors(c); len(streamErrs) > 0 {
				logOpsStreamError(c, ops, status)
				if opsStreamErrorsAllRequestScoped(streamErrs) {
					logOpsRecoveredUpstream(c, ops, status)
				}
				return
			}
			logOpsRecoveredUpstream(c, ops, status)
			return
		}
		logOpsResponseError(c, ops, status, w.capturedBytes())
	}
}

func logOpsRecoveredUpstream(c *gin.Context, ops *service.OpsService, status int) {
	// Even when the client request succeeds, we still want to persist upstream error attempts
	// (retries/failover) so ops can observe upstream instability that gets "covered" by retries.
	var events []*service.OpsUpstreamErrorEvent
	if v, ok := c.Get(service.OpsUpstreamErrorsKey); ok {
		if arr, ok := v.([]*service.OpsUpstreamErrorEvent); ok && len(arr) > 0 {
			events = arr
		}
	}
	// Also accept single upstream fields set by gateway services (rare for successful requests).
	hasUpstreamContext := len(events) > 0
	if !hasUpstreamContext {
		if v, ok := c.Get(service.OpsUpstreamStatusCodeKey); ok {
			switch t := v.(type) {
			case int:
				hasUpstreamContext = t > 0
			case int64:
				hasUpstreamContext = t > 0
			}
		}
	}
	if !hasUpstreamContext {
		if v, ok := c.Get(service.OpsUpstreamErrorMessageKey); ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				hasUpstreamContext = true
			}
		}
	}
	if !hasUpstreamContext {
		if v, ok := c.Get(service.OpsUpstreamErrorDetailKey); ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				hasUpstreamContext = true
			}
		}
	}
	if !hasUpstreamContext {
		return
	}

	apiKey := getOpsAPIKey(c)
	clientRequestID, _ := c.Request.Context().Value(ctxkey.ClientRequestID).(string)

	model, _ := c.Get(opsModelKey)
	streamV, _ := c.Get(opsStreamKey)
	accountIDV, _ := c.Get(opsAccountIDKey)

	var modelName string
	if s, ok := model.(string); ok {
		modelName = s
	}
	stream := false
	if b, ok := streamV.(bool); ok {
		stream = b
	}

	// Prefer showing the account that experienced the upstream error (if we have events),
	// otherwise fall back to the final selected account (best-effort).
	var accountID *int64
	if len(events) > 0 {
		if last := events[len(events)-1]; last != nil && last.AccountID > 0 {
			v := last.AccountID
			accountID = &v
		}
	}
	if accountID == nil {
		if v, ok := accountIDV.(int64); ok && v > 0 {
			accountID = &v
		}
	}

	fallbackPlatform := guessPlatformFromPath(c.Request.URL.Path)
	platform := resolveOpsPlatform(apiKey, fallbackPlatform)

	requestID := c.Writer.Header().Get("X-Request-Id")
	if requestID == "" {
		requestID = c.Writer.Header().Get("x-request-id")
	}

	// Best-effort backfill single upstream fields from the last event (if present).
	var upstreamStatusCode *int
	var upstreamErrorMessage *string
	var upstreamErrorDetail *string
	if len(events) > 0 {
		last := events[len(events)-1]
		if last != nil {
			if last.UpstreamStatusCode > 0 {
				code := last.UpstreamStatusCode
				upstreamStatusCode = &code
			}
			if msg := strings.TrimSpace(last.Message); msg != "" {
				upstreamErrorMessage = &msg
			}
			if detail := strings.TrimSpace(last.Detail); detail != "" {
				upstreamErrorDetail = &detail
			}
		}
	}

	if upstreamStatusCode == nil {
		if v, ok := c.Get(service.OpsUpstreamStatusCodeKey); ok {
			switch t := v.(type) {
			case int:
				if t > 0 {
					code := t
					upstreamStatusCode = &code
				}
			case int64:
				if t > 0 {
					code := int(t)
					upstreamStatusCode = &code
				}
			}
		}
	}
	if upstreamErrorMessage == nil {
		if v, ok := c.Get(service.OpsUpstreamErrorMessageKey); ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				msg := strings.TrimSpace(s)
				upstreamErrorMessage = &msg
			}
		}
	}
	if upstreamErrorDetail == nil {
		if v, ok := c.Get(service.OpsUpstreamErrorDetailKey); ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				detail := strings.TrimSpace(s)
				upstreamErrorDetail = &detail
			}
		}
	}

	// If we still have nothing meaningful, skip.
	if upstreamStatusCode == nil && upstreamErrorMessage == nil && upstreamErrorDetail == nil && len(events) == 0 {
		return
	}

	effectiveUpstreamStatus := 0
	if upstreamStatusCode != nil {
		effectiveUpstreamStatus = *upstreamStatusCode
	}

	recoveredMsg := "Recovered upstream error"
	if effectiveUpstreamStatus > 0 {
		recoveredMsg += " " + strconvItoa(effectiveUpstreamStatus)
	}
	if upstreamErrorMessage != nil && strings.TrimSpace(*upstreamErrorMessage) != "" {
		recoveredMsg += ": " + strings.TrimSpace(*upstreamErrorMessage)
	}
	recoveredMsg = truncateString(recoveredMsg, 2048)

	entry := &service.OpsInsertErrorLogInput{
		RequestID:       requestID,
		ClientRequestID: clientRequestID,

		AccountID: accountID,
		Platform:  platform,
		Model:     modelName,
		RequestPath: func() string {
			if c.Request != nil && c.Request.URL != nil {
				return c.Request.URL.Path
			}
			return ""
		}(),
		Stream:           stream,
		InboundEndpoint:  GetInboundEndpoint(c),
		UpstreamEndpoint: GetUpstreamEndpoint(c, platform),
		RequestedModel:   modelName,
		UpstreamModel: func() string {
			if v, ok := c.Get(opsUpstreamModelKey); ok {
				if s, ok := v.(string); ok {
					return strings.TrimSpace(s)
				}
			}
			return ""
		}(),
		RequestType: func() *int16 {
			if v, ok := c.Get(opsRequestTypeKey); ok {
				switch t := v.(type) {
				case int16:
					return &t
				case int:
					v16 := int16(t)
					return &v16
				}
			}
			return nil
		}(),
		UserAgent: c.GetHeader("User-Agent"),

		ErrorPhase: "upstream",
		ErrorType:  "upstream_error",
		// Severity should reflect the upstream failure, not the final client status (200).
		Severity:          classifyOpsSeverity("upstream_error", effectiveUpstreamStatus),
		StatusCode:        status,
		IsBusinessLimited: false,
		IsCountTokens:     isCountTokensRequest(c),

		ErrorMessage: recoveredMsg,
		ErrorBody:    "",

		ErrorSource: "upstream_http",
		ErrorOwner:  "provider",

		UpstreamStatusCode:   upstreamStatusCode,
		UpstreamErrorMessage: upstreamErrorMessage,
		UpstreamErrorDetail:  upstreamErrorDetail,
		UpstreamErrors:       events,

		CreatedAt: time.Now(),
	}
	applyOpsLatencyFieldsFromContext(c, entry)

	applyOpsAPIKeyAttribution(entry, apiKey)

	var clientIP string
	if ip := strings.TrimSpace(middleware2.SecurityClientIP(c)); ip != "" {
		clientIP = ip
		entry.ClientIP = &clientIP
	}

	// Skip logging if a passthrough rule with skip_monitoring=true matched.
	if v, ok := c.Get(service.OpsSkipPassthroughKey); ok {
		if skip, _ := v.(bool); skip {
			return
		}
	}

	enqueueOpsErrorLog(ops, entry)
}

func logOpsResponseError(c *gin.Context, ops *service.OpsService, status int, body []byte) {
	parsed := parseOpsErrorResponse(body)

	// Skip logging if a passthrough rule with skip_monitoring=true matched.
	if v, ok := c.Get(service.OpsSkipPassthroughKey); ok {
		if skip, _ := v.(bool); skip {
			return
		}
	}

	// Skip logging if the error should be filtered based on settings
	if shouldSkipOpsErrorLog(c.Request.Context(), ops, parsed.Message, string(body), c.Request.URL.Path) {
		return
	}

	apiKey := getOpsAPIKey(c)

	clientRequestID, _ := c.Request.Context().Value(ctxkey.ClientRequestID).(string)

	model, _ := c.Get(opsModelKey)
	streamV, _ := c.Get(opsStreamKey)
	accountIDV, _ := c.Get(opsAccountIDKey)

	var modelName string
	if s, ok := model.(string); ok {
		modelName = s
	}
	stream := false
	if b, ok := streamV.(bool); ok {
		stream = b
	}
	var accountID *int64
	if v, ok := accountIDV.(int64); ok && v > 0 {
		accountID = &v
	}

	fallbackPlatform := guessPlatformFromPath(c.Request.URL.Path)
	platform := resolveOpsPlatform(apiKey, fallbackPlatform)

	requestID := c.Writer.Header().Get("X-Request-Id")
	if requestID == "" {
		requestID = c.Writer.Header().Get("x-request-id")
	}

	// Google 格式错误体没有 type 字段：按网关回写时登记的错误类型补齐。
	if errType, code := service.OpsLocalErrorType(c); errType != "" &&
		(parsed.ErrorType == "" || parsed.ErrorType == "api_error") {
		parsed.ErrorType = errType
		if code != "" {
			parsed.Code = code
		}
	}
	normalizedType := normalizeOpsErrorType(parsed.ErrorType, parsed.Code)

	phase, isBusinessLimited, errorOwner, errorSource := classifyOpsErrorLog(c, normalizedType, parsed.Message, parsed.Code, status)

	errorBody := string(body)
	if diagnostics, ok := c.Get(opsRequestBodyDiagnosticsKey); ok {
		errorBody = requestBodyDiagnosticsErrorBody(errorBody, diagnostics)
	}

	entry := &service.OpsInsertErrorLogInput{
		RequestID:       requestID,
		ClientRequestID: clientRequestID,

		AccountID: accountID,
		Platform:  platform,
		Model:     modelName,
		RequestPath: func() string {
			if c.Request != nil && c.Request.URL != nil {
				return c.Request.URL.Path
			}
			return ""
		}(),
		Stream:           stream,
		InboundEndpoint:  GetInboundEndpoint(c),
		UpstreamEndpoint: GetUpstreamEndpoint(c, platform),
		RequestedModel:   modelName,
		UpstreamModel: func() string {
			if v, ok := c.Get(opsUpstreamModelKey); ok {
				if s, ok := v.(string); ok {
					return strings.TrimSpace(s)
				}
			}
			return ""
		}(),
		RequestType: func() *int16 {
			if v, ok := c.Get(opsRequestTypeKey); ok {
				switch t := v.(type) {
				case int16:
					return &t
				case int:
					v16 := int16(t)
					return &v16
				}
			}
			return nil
		}(),
		UserAgent: c.GetHeader("User-Agent"),

		ErrorPhase:        phase,
		ErrorType:         normalizedType,
		Severity:          classifyOpsSeverity(normalizedType, status),
		StatusCode:        status,
		IsBusinessLimited: isBusinessLimited,
		IsCountTokens:     isCountTokensRequest(c),

		ErrorMessage: parsed.Message,
		// Keep the full captured error body (capture is already capped at 64KB) so the
		// service layer can sanitize JSON before truncating for storage. Request body
		// read failures attach internal diagnostics here without changing the client
		// response shape.
		ErrorBody:   errorBody,
		ErrorSource: errorSource,
		ErrorOwner:  errorOwner,

		CreatedAt: time.Now(),
	}
	applyOpsLatencyFieldsFromContext(c, entry)

	// Capture upstream error context set by gateway services (if present).
	// This does NOT affect the client response; it enriches Ops troubleshooting data.
	{
		if v, ok := c.Get(service.OpsUpstreamStatusCodeKey); ok {
			switch t := v.(type) {
			case int:
				if t > 0 {
					code := t
					entry.UpstreamStatusCode = &code
				}
			case int64:
				if t > 0 {
					code := int(t)
					entry.UpstreamStatusCode = &code
				}
			}
		}
		if v, ok := c.Get(service.OpsUpstreamErrorMessageKey); ok {
			if s, ok := v.(string); ok {
				if msg := strings.TrimSpace(s); msg != "" {
					entry.UpstreamErrorMessage = &msg
				}
			}
		}
		if v, ok := c.Get(service.OpsUpstreamErrorDetailKey); ok {
			if s, ok := v.(string); ok {
				if detail := strings.TrimSpace(s); detail != "" {
					entry.UpstreamErrorDetail = &detail
				}
			}
		}
		if v, ok := c.Get(service.OpsUpstreamErrorsKey); ok {
			if events, ok := v.([]*service.OpsUpstreamErrorEvent); ok && len(events) > 0 {
				entry.UpstreamErrors = events
				fillOpsAccountFromUpstreamEvents(entry, events)
				// Best-effort backfill the single upstream fields from the last event when missing.
				last := events[len(events)-1]
				if last != nil {
					if entry.UpstreamStatusCode == nil && last.UpstreamStatusCode > 0 {
						code := last.UpstreamStatusCode
						entry.UpstreamStatusCode = &code
					}
					if entry.UpstreamErrorMessage == nil && strings.TrimSpace(last.Message) != "" {
						msg := strings.TrimSpace(last.Message)
						entry.UpstreamErrorMessage = &msg
					}
					if entry.UpstreamErrorDetail == nil && strings.TrimSpace(last.Detail) != "" {
						detail := strings.TrimSpace(last.Detail)
						entry.UpstreamErrorDetail = &detail
					}
				}
			}
		}
		suppressOpsUpstreamAttributionForLocalModelConfiguration(c, entry)
	}

	applyOpsAPIKeyAttribution(entry, apiKey)

	var clientIP string
	if ip := strings.TrimSpace(middleware2.SecurityClientIP(c)); ip != "" {
		clientIP = ip
		entry.ClientIP = &clientIP
	}

	enqueueOpsErrorLog(ops, entry)
}

func logOpsStreamError(c *gin.Context, ops *service.OpsService, wireStatus int) {
	for _, streamErr := range service.GetOpsStreamErrors(c) {
		logOpsStreamErrorValue(c, ops, wireStatus, streamErr)
	}
}

func opsStreamErrorsAllRequestScoped(streamErrs []service.OpsStreamError) bool {
	if len(streamErrs) == 0 {
		return false
	}
	for _, streamErr := range streamErrs {
		if !streamErr.RequestScoped {
			return false
		}
	}
	return true
}

func logOpsStreamErrorValue(c *gin.Context, ops *service.OpsService, wireStatus int, streamErr service.OpsStreamError) {
	if streamErr.SkipMonitoring {
		return
	}
	if _, isWebSocketTurn := c.Get(service.OpsStreamTurnKey); !isWebSocketTurn && !streamErr.RequestScoped {
		if v, ok := c.Get(service.OpsSkipPassthroughKey); ok {
			if skip, _ := v.(bool); skip {
				return
			}
		}
	}
	if shouldSkipOpsErrorLog(c.Request.Context(), ops, streamErr.Message, streamErr.Message, c.Request.URL.Path) {
		return
	}
	classifyStatus := streamErr.IntendedStatus
	if classifyStatus <= 0 {
		classifyStatus = wireStatus
	}
	normalizedType := normalizeOpsErrorType(streamErr.ErrType, streamErr.Code)
	var phase, errorOwner, errorSource string
	var isBusinessLimited bool
	if streamErr.RequestScoped {
		phase = classifyOpsPhase(normalizedType, streamErr.Message, streamErr.Code)
		isBusinessLimited = true
		errorOwner = classifyOpsErrorOwner(phase, streamErr.Message)
		errorSource = classifyOpsErrorSource(phase, streamErr.Message)
	} else {
		phase, isBusinessLimited, errorOwner, errorSource = classifyOpsErrorLog(c, normalizedType, streamErr.Message, streamErr.Code, classifyStatus)
	}
	recordedStatus := wireStatus
	if streamErr.IntendedStatus >= 400 && (streamErr.CountTowardsSLA || streamErr.RequestScoped) {
		recordedStatus = streamErr.IntendedStatus
	}
	errorBody := ""
	if streamErr.Code != "" {
		if payload, err := json.Marshal(gin.H{"error": gin.H{"type": normalizedType, "code": streamErr.Code, "message": streamErr.Message}}); err == nil {
			errorBody = string(payload)
		}
	}
	apiKey := getOpsAPIKey(c)
	clientRequestID, _ := c.Request.Context().Value(ctxkey.ClientRequestID).(string)
	modelName := c.GetString(opsModelKey)
	var accountID *int64
	// A WS connection can switch accounts/models between turns. Prefer the
	// snapshot captured with this failure over the live (latest) attempt state.
	if streamErr.AccountID > 0 {
		id := streamErr.AccountID
		accountID = &id
	} else if value, ok := c.Get(opsAccountIDKey); ok {
		if id, ok := value.(int64); ok && id > 0 {
			accountID = &id
		}
	}
	upstreamModel := streamErr.UpstreamModel
	if upstreamModel == "" {
		upstreamModel = c.GetString(opsUpstreamModelKey)
	}
	platform := resolveOpsPlatform(apiKey, guessPlatformFromPath(c.Request.URL.Path))
	entry := &service.OpsInsertErrorLogInput{
		RequestID:         c.Writer.Header().Get("X-Request-Id"),
		ClientRequestID:   clientRequestID,
		AccountID:         accountID,
		Platform:          platform,
		Model:             modelName,
		RequestPath:       c.Request.URL.Path,
		Stream:            !streamErr.NonStream,
		InboundEndpoint:   GetInboundEndpoint(c),
		UpstreamEndpoint:  GetUpstreamEndpoint(c, platform),
		RequestedModel:    modelName,
		UpstreamModel:     upstreamModel,
		RequestType:       opsRequestTypeFromContextLocal(c),
		UserAgent:         c.GetHeader("User-Agent"),
		ErrorPhase:        phase,
		ErrorType:         normalizedType,
		Severity:          classifyOpsSeverity(normalizedType, classifyStatus),
		StatusCode:        recordedStatus,
		IsBusinessLimited: isBusinessLimited,
		IsCountTokens:     isCountTokensRequest(c),
		ErrorMessage:      streamErr.Message,
		ErrorBody:         errorBody,
		ErrorSource:       errorSource,
		ErrorOwner:        errorOwner,
		CreatedAt:         time.Now(),
	}
	applyOpsLatencyFieldsFromContext(c, entry)
	if !streamErr.RequestScoped {
		if streamErr.UpstreamStatus > 0 {
			entry.UpstreamStatusCode = &streamErr.UpstreamStatus
		}
		if streamErr.UpstreamMessage != "" {
			entry.UpstreamErrorMessage = &streamErr.UpstreamMessage
		}
		if streamErr.UpstreamDetail != "" {
			entry.UpstreamErrorDetail = &streamErr.UpstreamDetail
		}
		entry.UpstreamErrors = streamErr.UpstreamErrors
		fillOpsAccountFromUpstreamEvents(entry, streamErr.UpstreamErrors)
	}
	applyOpsAPIKeyAttribution(entry, apiKey)
	if clientIP := strings.TrimSpace(middleware2.SecurityClientIP(c)); clientIP != "" {
		entry.ClientIP = &clientIP
	}
	enqueueOpsErrorLog(ops, entry)
}

func opsRequestTypeFromContextLocal(c *gin.Context) *int16 {
	value, ok := c.Get(opsRequestTypeKey)
	if !ok {
		return nil
	}
	switch typed := value.(type) {
	case int16:
		return &typed
	case int:
		converted := int16(typed)
		return &converted
	}
	return nil
}

// isCountTokensRequest checks if the request is a token-counting request
func isCountTokensRequest(c *gin.Context) bool {
	if c == nil || c.Request == nil || c.Request.URL == nil {
		return false
	}
	return isTokenCountRequestPath(c.Request.URL.Path)
}

// isTokenCountRequestPath covers both the Anthropic-compatible count_tokens
// endpoint and the native OpenAI Responses input_tokens preflight.
func isTokenCountRequestPath(path string) bool {
	return strings.Contains(path, "/count_tokens") || strings.Contains(path, "/responses/input_tokens")
}

func applyOpsLatencyFieldsFromContext(c *gin.Context, entry *service.OpsInsertErrorLogInput) {
	if c == nil || entry == nil {
		return
	}
	entry.AuthLatencyMs = getContextLatencyMs(c, service.OpsAuthLatencyMsKey)
	entry.RoutingLatencyMs = getContextLatencyMs(c, service.OpsRoutingLatencyMsKey)
	entry.UpstreamLatencyMs = getContextLatencyMs(c, service.OpsUpstreamLatencyMsKey)
	entry.ResponseLatencyMs = getContextLatencyMs(c, service.OpsResponseLatencyMsKey)
	entry.TimeToFirstTokenMs = getContextLatencyMs(c, service.OpsTimeToFirstTokenMsKey)
}

func getContextLatencyMs(c *gin.Context, key string) *int64 {
	if c == nil || strings.TrimSpace(key) == "" {
		return nil
	}
	v, ok := c.Get(key)
	if !ok {
		return nil
	}
	var ms int64
	switch t := v.(type) {
	case int:
		ms = int64(t)
	case int32:
		ms = int64(t)
	case int64:
		ms = t
	case float64:
		ms = int64(t)
	default:
		return nil
	}
	if ms < 0 {
		return nil
	}
	return &ms
}

type parsedOpsError struct {
	ErrorType string
	Message   string
	Code      string
}

func parseOpsErrorResponse(body []byte) parsedOpsError {
	if len(body) == 0 {
		return parsedOpsError{}
	}

	// Fast path: attempt to decode into a generic map.
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return parsedOpsError{Message: truncateString(string(body), 1024)}
	}

	// Claude/OpenAI-style gateway error: { type:"error", error:{ type, message } }
	if errObj, ok := m["error"].(map[string]any); ok {
		t, _ := errObj["type"].(string)
		msg, _ := errObj["message"].(string)
		// Gemini googleError also uses "error": { code, message, status }
		if msg == "" {
			if v, ok := errObj["message"]; ok {
				msg, _ = v.(string)
			}
		}
		if t == "" {
			// Gemini error does not have "type" field.
			t = "api_error"
		}
		// For gemini error, capture numeric code as string for business-limited mapping if needed.
		var code string
		if v, ok := errObj["code"]; ok {
			switch n := v.(type) {
			case string:
				code = strings.TrimSpace(n)
			case float64:
				code = strconvItoa(int(n))
			case int:
				code = strconvItoa(n)
			}
		}
		return parsedOpsError{ErrorType: t, Message: msg, Code: code}
	}

	// APIKeyAuth-style: { code:"INSUFFICIENT_BALANCE", message:"..." }
	code, _ := m["code"].(string)
	msg, _ := m["message"].(string)
	if code != "" || msg != "" {
		return parsedOpsError{ErrorType: "api_error", Message: msg, Code: code}
	}

	return parsedOpsError{Message: truncateString(string(body), 1024)}
}

const maxOpsAPIKeyPrefixLen = 8

// keyPrefix 返回脱敏前缀（最多前 n 个字符）；空或不足 n 则原样返回。
func keyPrefix(key string, n int) string {
	key = strings.TrimSpace(key)
	if key == "" || n <= 0 {
		return ""
	}
	runes := []rune(key)
	if len(runes) <= n {
		return key
	}
	return string(runes[:n])
}

// getOpsAPIKey 返回用于 Ops 错误日志的 API Key：优先取已鉴权写入的正式 key；
// 鉴权早退（分组停用/删除、Key 停用/过期/额度、用户停用、IP 限制等）时，
// 正式 key 尚未写入，回退到 middleware 写入的 ops fallback key
// （含 User/Group/Platform），从而让日志能展示用户/分组/平台。
func getOpsAPIKey(c *gin.Context) *service.APIKey {
	if apiKey, ok := middleware2.GetAPIKeyFromContext(c); ok && apiKey != nil {
		return apiKey
	}
	if apiKey, ok := middleware2.GetOpsFallbackAPIKey(c); ok && apiKey != nil {
		return apiKey
	}
	return nil
}

// applyOpsAPIKeyAttribution attaches API key ID, redacted prefix (at most 8 chars),
// and user/group/platform ownership to an ops error log entry.
func applyOpsAPIKeyAttribution(entry *service.OpsInsertErrorLogInput, apiKey *service.APIKey) {
	if entry == nil || apiKey == nil {
		return
	}
	entry.APIKeyID = &apiKey.ID
	entry.APIKeyPrefix = keyPrefix(apiKey.Key, maxOpsAPIKeyPrefixLen)
	if apiKey.User != nil {
		entry.UserID = &apiKey.User.ID
	}
	if apiKey.GroupID != nil {
		entry.GroupID = apiKey.GroupID
	}
	// Prefer group platform if present (more stable than inferring from path).
	if apiKey.Group != nil && apiKey.Group.Platform != "" {
		entry.Platform = apiKey.Group.Platform
	}
}

func resolveOpsPlatform(apiKey *service.APIKey, fallback string) string {
	if apiKey != nil && apiKey.Group != nil && apiKey.Group.Platform != "" {
		return apiKey.Group.Platform
	}
	return fallback
}

func guessPlatformFromPath(path string) string {
	p := strings.ToLower(path)
	switch {
	case strings.HasPrefix(p, "/antigravity/"):
		return service.PlatformAntigravity
	case strings.HasPrefix(p, "/v1beta/"):
		return service.PlatformGemini
	case strings.Contains(p, "/responses"), strings.Contains(p, "/images/"):
		return service.PlatformOpenAI
	default:
		return ""
	}
}

// isKnownOpsErrorType returns true if t is a recognized error type used by the
// ops classification pipeline.  Upstream proxies sometimes return garbage values
// (e.g. the Go-serialized literal "<nil>") which would pollute phase/severity
// classification if accepted blindly.
func isKnownOpsErrorType(t string) bool {
	switch t {
	case "invalid_request_error",
		"authentication_error",
		"rate_limit_error",
		"billing_error",
		"subscription_error",
		"upstream_error",
		"overloaded_error",
		"api_error",
		"not_found_error",
		"permission_error",
		"forbidden_error":
		return true
	}
	return false
}

func normalizeOpsErrorType(errType string, code string) string {
	if errType != "" && isKnownOpsErrorType(errType) {
		return errType
	}
	switch strings.TrimSpace(code) {
	case opsCodeInsufficientBalance:
		return "billing_error"
	case opsCodeUsageLimitExceeded, opsCodeSubscriptionNotFound, opsCodeSubscriptionInvalid:
		return "subscription_error"
	default:
		return "api_error"
	}
}

func classifyOpsPhase(errType, message, code string) string {
	msg := strings.ToLower(message)
	// Standardized phases: request|auth|routing|upstream|network|internal
	// Map billing/concurrency/response => request; scheduling => routing.
	if isOpsClientAuthError(code, msg) {
		return "auth"
	}
	if isOpsLocalBusinessLimitError(code, msg) {
		return "request"
	}

	switch errType {
	case "authentication_error", "permission_error", "forbidden_error":
		return "auth"
	case "billing_error", "subscription_error":
		return "request"
	case "rate_limit_error":
		if strings.Contains(msg, "concurrency") || strings.Contains(msg, "pending") || strings.Contains(msg, "queue") {
			return "request"
		}
		return "upstream"
	case "invalid_request_error":
		return "request"
	case "upstream_error", "overloaded_error":
		return "upstream"
	case "api_error":
		if isOpsNoAvailableAccountMessage(msg) {
			return "routing"
		}
		return "internal"
	default:
		return "internal"
	}
}

func classifyOpsSeverity(errType string, status int) string {
	switch errType {
	case "invalid_request_error", "authentication_error", "billing_error", "subscription_error":
		return "P3"
	}
	if status >= 500 {
		return "P1"
	}
	if status == 429 {
		return "P1"
	}
	if status >= 400 {
		return "P2"
	}
	return "P3"
}

func suppressOpsUpstreamAttributionForLocalModelConfiguration(c *gin.Context, entry *service.OpsInsertErrorLogInput) {
	if entry == nil || !service.HasOpsClientBusinessLimited(c) || service.OpsClientBusinessLimitedReason(c) != service.OpsClientBusinessLimitedReasonLocalModelConfiguration {
		return
	}
	entry.AccountID = nil
	entry.UpstreamEndpoint = ""
	entry.UpstreamModel = ""
	entry.UpstreamStatusCode = nil
	entry.UpstreamErrorMessage = nil
	entry.UpstreamErrorDetail = nil
	entry.UpstreamErrors = nil
}

func classifyOpsErrorLog(c *gin.Context, errType, message, code string, status int) (phase string, isBusinessLimited bool, errorOwner string, errorSource string) {
	phase = classifyOpsPhase(errType, message, code)
	if service.IsOpsRequestScopedError(c) {
		// 失败由请求内容决定：只按错误类型分类，上游错误上下文不参与归因。
		isBusinessLimited = classifyOpsIsBusinessLimited(errType, phase, code, status, message)
		return phase, isBusinessLimited, classifyOpsErrorOwner(phase, message), classifyOpsErrorSource(phase, message)
	}
	routingCapacityLimited := isOpsRoutingCapacityLimited(c)
	clientBusinessLimited := service.HasOpsClientBusinessLimited(c)
	localModelConfiguration := clientBusinessLimited && service.OpsClientBusinessLimitedReason(c) == service.OpsClientBusinessLimitedReasonLocalModelConfiguration
	upstreamError := hasOpsUpstreamErrorContext(c)
	if localModelConfiguration {
		phase = "routing"
	} else if upstreamError && !routingCapacityLimited {
		phase = "upstream"
	}
	if clientBusinessLimited && !upstreamError && !routingCapacityLimited && !localModelConfiguration {
		phase = "auth"
	}
	if routingCapacityLimited {
		phase = "routing"
	}
	msg := strings.ToLower(message)
	effectiveUpstreamError := upstreamError && !localModelConfiguration
	localClientAuthError := !effectiveUpstreamError && phase == "auth" && isOpsClientAuthError(code, msg)
	localBusinessLimited := !effectiveUpstreamError && classifyOpsIsBusinessLimited(errType, phase, code, status, message, localClientAuthError)
	isBusinessLimited = localModelConfiguration || routingCapacityLimited || (clientBusinessLimited && !effectiveUpstreamError) || localBusinessLimited
	errorOwner = classifyOpsErrorOwner(phase, message)
	errorSource = classifyOpsErrorSource(phase, message)
	return phase, isBusinessLimited, errorOwner, errorSource
}

func classifyOpsIsBusinessLimited(errType, phase, code string, status int, message string, localClientAuthError ...bool) bool {
	if len(localClientAuthError) > 0 && localClientAuthError[0] {
		return true
	}
	if isOpsLocalBusinessLimitError(code, strings.ToLower(message)) {
		return true
	}
	if phase == "billing" || phase == "concurrency" {
		// SLA/错误率排除“用户级业务限制”
		return true
	}
	// Avoid treating upstream rate limits as business-limited.
	if errType == "rate_limit_error" && strings.Contains(strings.ToLower(message), "upstream") {
		return false
	}
	_ = status
	return false
}

func isOpsClientAuthError(code string, msg string) bool {
	switch strings.TrimSpace(code) {
	case opsCodeInvalidAPIKey,
		opsCodeAPIKeyRequired,
		opsCodeAPIKeyExpired,
		opsCodeAPIKeyDisabled,
		opsCodeUserNotFound,
		opsCodeUserInactive,
		opsCodeGroupDeleted,
		opsCodeGroupDisabled:
		return true
	}
	return strings.Contains(msg, "invalid api key") ||
		strings.Contains(msg, "api key is required") ||
		strings.Contains(msg, "api key is disabled") ||
		strings.Contains(msg, "user associated with api key not found") ||
		strings.Contains(msg, "user account is not active") ||
		strings.Contains(msg, "api key 所属分组已删除") ||
		strings.Contains(msg, "api key 所属分组已停用") ||
		strings.Contains(msg, "api key is not assigned to any group")
}

func isOpsLocalBusinessLimitError(code string, msg string) bool {
	switch strings.TrimSpace(code) {
	case opsCodeInsufficientBalance,
		opsCodeUsageLimitExceeded,
		opsCodeSubscriptionNotFound,
		opsCodeSubscriptionInvalid,
		opsCodeAPIKeyQuotaExhausted,
		opsCodeAPIKeyQueryDeprecated:
		return true
	}
	return strings.Contains(msg, "api key in query parameter is deprecated") ||
		strings.Contains(msg, "query parameter api_key is deprecated") ||
		strings.Contains(msg, "no active subscription found for this group") ||
		strings.Contains(msg, "subscription is invalid or expired") ||
		strings.Contains(msg, opsErrInsufficientBalance) ||
		strings.Contains(msg, "insufficient account balance") ||
		strings.Contains(msg, "api key group platform is not gemini") ||
		strings.Contains(msg, "api key 额度已用完") ||
		strings.Contains(msg, "api key 5小时限额已用完") ||
		strings.Contains(msg, "api key 日限额已用完") ||
		strings.Contains(msg, "api key 7天限额已用完") ||
		strings.Contains(msg, "daily usage limit exceeded") ||
		strings.Contains(msg, "weekly usage limit exceeded") ||
		strings.Contains(msg, "monthly usage limit exceeded") ||
		strings.Contains(msg, "usage quota exhausted for this platform") ||
		strings.Contains(msg, "requests-per-minute limit exceeded") ||
		strings.Contains(msg, "too many pending requests") ||
		strings.Contains(msg, "concurrency limit exceeded") ||
		strings.Contains(msg, "image generation concurrency limit exceeded") ||
		strings.Contains(msg, "this group is restricted to claude code clients") ||
		strings.Contains(msg, "this group does not allow /v1/messages dispatch") ||
		strings.Contains(msg, "image generation is not enabled for this group") ||
		strings.Contains(msg, "token counting is not supported for this platform") ||
		strings.Contains(msg, "images api is not supported for this platform") ||
		(strings.Contains(msg, "model ") && strings.Contains(msg, " not in whitelist")) ||
		(strings.Contains(msg, "beta feature ") && strings.Contains(msg, " is not allowed")) ||
		(strings.Contains(msg, "openai service_tier=") && strings.Contains(msg, " is not allowed for model")) ||
		strings.Contains(msg, "this account only allows codex official clients") ||
		strings.Contains(msg, "openai wsv1 is temporarily unsupported") ||
		strings.Contains(msg, "openai codex passthrough requires a non-empty instructions field")
}

func hasOpsUpstreamErrorContext(c *gin.Context) bool {
	if c == nil {
		return false
	}
	if v, ok := c.Get(service.OpsUpstreamStatusCodeKey); ok {
		switch code := v.(type) {
		case int:
			if code > 0 {
				return true
			}
		case int64:
			if code > 0 {
				return true
			}
		}
	}
	if v, ok := c.Get(service.OpsUpstreamErrorsKey); ok {
		if events, ok := v.([]*service.OpsUpstreamErrorEvent); ok && len(events) > 0 {
			return true
		}
	}
	return false
}

func isOpsNoAvailableAccountMessage(message string) bool {
	msg := strings.ToLower(message)
	return strings.Contains(msg, opsErrNoAvailableAccounts) ||
		strings.Contains(msg, "no available account") ||
		strings.Contains(msg, "no available gemini accounts") ||
		strings.Contains(msg, "no available openai accounts") ||
		strings.Contains(msg, "no available compatible accounts")
}

func classifyOpsErrorOwner(phase string, message string) string {
	// Standardized owners: client|provider|platform
	switch phase {
	case "upstream", "network":
		return "provider"
	case "request", "auth":
		return "client"
	case "routing", "internal":
		return "platform"
	default:
		if strings.Contains(strings.ToLower(message), "upstream") {
			return "provider"
		}
		return "platform"
	}
}

func classifyOpsErrorSource(phase string, message string) string {
	// Standardized sources: client_request|upstream_http|gateway
	switch phase {
	case "upstream":
		return "upstream_http"
	case "network":
		return "gateway"
	case "request", "auth":
		return "client_request"
	case "routing", "internal":
		return "gateway"
	default:
		if strings.Contains(strings.ToLower(message), "upstream") {
			return "upstream_http"
		}
		return "gateway"
	}
}

func truncateString(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	cut := s[:max]
	// Ensure truncation does not split multi-byte characters.
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

func strconvItoa(v int) string {
	return strconv.Itoa(v)
}

// shouldSkipOpsErrorLog determines if an error should be skipped from logging based on settings.
// Returns true for errors that should be filtered according to OpsAdvancedSettings.
func shouldSkipOpsErrorLog(ctx context.Context, ops *service.OpsService, message, body, requestPath string) bool {
	if ops == nil {
		return false
	}

	// Get advanced settings to check filter configuration
	settings, err := ops.GetOpsAdvancedSettings(ctx)
	if err != nil || settings == nil {
		// If we can't get settings, don't skip (fail open)
		return false
	}

	msgLower := strings.ToLower(message)
	bodyLower := strings.ToLower(body)

	// Check if count_tokens errors should be ignored
	if settings.IgnoreCountTokensErrors && isTokenCountRequestPath(requestPath) {
		return true
	}

	// Check if context canceled errors should be ignored (client disconnects)
	if settings.IgnoreContextCanceled {
		if strings.Contains(msgLower, opsErrContextCanceled) || strings.Contains(bodyLower, opsErrContextCanceled) {
			return true
		}
	}

	// Check if "no available accounts" errors should be ignored
	if settings.IgnoreNoAvailableAccounts {
		if strings.Contains(msgLower, opsErrNoAvailableAccounts) || strings.Contains(bodyLower, opsErrNoAvailableAccounts) {
			return true
		}
	}

	// Check if invalid/missing API key errors should be ignored (user misconfiguration)
	if settings.IgnoreInvalidApiKeyErrors {
		if strings.Contains(bodyLower, opsErrInvalidAPIKey) || strings.Contains(bodyLower, opsErrAPIKeyRequired) {
			return true
		}
	}

	// Check if insufficient balance errors should be ignored
	if settings.IgnoreInsufficientBalanceErrors {
		if strings.Contains(bodyLower, opsErrInsufficientBalance) || strings.Contains(bodyLower, opsErrInsufficientAccountBalance) ||
			strings.Contains(bodyLower, opsErrInsufficientQuota) ||
			strings.Contains(msgLower, opsErrInsufficientBalance) || strings.Contains(msgLower, opsErrInsufficientAccountBalance) {
			return true
		}
	}

	return false
}
