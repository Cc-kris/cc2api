package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
)

// ollamaRateLimitSpy records the order of cooldown writes and probe fetches, so
// tests can assert that the cooldown is persisted before the probe runs.
type ollamaRateLimitSpy struct {
	AccountRepository
	mu     sync.Mutex
	events []string
	reset  time.Time
}

func (s *ollamaRateLimitSpy) record(event string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

func (s *ollamaRateLimitSpy) SetRateLimited(_ context.Context, _ int64, resetAt time.Time) error {
	s.mu.Lock()
	s.reset = resetAt
	s.mu.Unlock()
	s.record("rate_limited")
	return nil
}

func (s *ollamaRateLimitSpy) UpdateSessionWindow(context.Context, int64, *time.Time, *time.Time, string) error {
	return nil
}

func (s *ollamaRateLimitSpy) snapshotEvents() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.events...)
}

// ollamaOrderedFetcher records a fetch and can hold it until the test releases it.
type ollamaOrderedFetcher struct {
	spy     *ollamaRateLimitSpy
	started chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (f *ollamaOrderedFetcher) FetchUsage(context.Context, *Account) (*OllamaCloudUsageData, error) {
	f.calls.Add(1)
	if f.spy != nil {
		f.spy.record("fetch")
	}
	if f.started != nil {
		select {
		case f.started <- struct{}{}:
		default:
		}
	}
	if f.release != nil {
		<-f.release
	}
	return &OllamaCloudUsageData{FiveHour: &OllamaCloudUsageWindow{UsedPercent: 1}}, nil
}

func ollamaAccountWithKey(id int64, platform, baseURL, key string) *Account {
	return &Account{
		ID:          id,
		Type:        AccountTypeAPIKey,
		Platform:    platform,
		Concurrency: 1,
		Credentials: map[string]any{"base_url": baseURL, "api_key": key},
	}
}

func ollamaProbeIsPending(q *OllamaCloudUsageProbeQueue, account *Account) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	_, ok := q.pending[OllamaCloudUsageKeyGroup(account)]
	return ok
}

func ollamaRateLimitHeaders() http.Header {
	h := http.Header{}
	h.Set("anthropic-ratelimit-unified-reset", strconv.FormatInt(time.Now().Add(30*time.Second).Unix(), 10))
	return h
}

func TestOllamaCloud429PersistsCooldownBeforeProbe(t *testing.T) {
	spy := &ollamaRateLimitSpy{}
	fetcher := &ollamaOrderedFetcher{spy: spy, started: make(chan struct{}, 1)}
	q := NewOllamaCloudUsageProbeQueue(fetcher, &ollamaProbeTestRepo{}, 8, 0, 0)
	q.wait = func(context.Context, time.Duration) bool { return true }
	runtime := ProvideOllamaCloudUsageProbeRuntime(q)
	defer runtime.Stop()

	svc := &RateLimitService{accountRepo: spy, cfg: &config.Config{}}
	svc.SetOllamaCloudUsageProbeQueue(q)
	account := ollamaAccountWithKey(31, PlatformAnthropic, "https://ollama.com", "key-429")

	svc.HandleUpstreamError(context.Background(), account, http.StatusTooManyRequests, ollamaRateLimitHeaders(), nil)

	select {
	case <-fetcher.started:
	case <-time.After(5 * time.Second):
		t.Fatal("probe was not scheduled after the 429")
	}
	events := spy.snapshotEvents()
	if len(events) < 2 || events[0] != "rate_limited" || events[1] != "fetch" {
		t.Fatalf("cooldown must be persisted before the probe, got %v", events)
	}
	spy.mu.Lock()
	reset := spy.reset
	spy.mu.Unlock()
	if !reset.After(time.Now()) {
		t.Fatalf("cooldown reset must be in the future, got %v", reset)
	}
}

func TestOllamaCloud429NonOllamaAccountDoesNotEnqueue(t *testing.T) {
	spy := &ollamaRateLimitSpy{}
	q := NewOllamaCloudUsageProbeQueue(&ollamaOrderedFetcher{}, &ollamaProbeTestRepo{}, 8, 0, 0)
	svc := &RateLimitService{accountRepo: spy, cfg: &config.Config{}}
	svc.SetOllamaCloudUsageProbeQueue(q)
	account := ollamaAccountWithKey(32, PlatformAnthropic, "https://api.anthropic.com", "key-other")

	svc.HandleUpstreamError(context.Background(), account, http.StatusTooManyRequests, ollamaRateLimitHeaders(), nil)

	if ollamaProbeIsPending(q, account) {
		t.Fatal("a non-Ollama account must not queue an official usage probe")
	}
}

func TestOllamaCloudNon2xxCountsAsActivity(t *testing.T) {
	spy := &ollamaRateLimitSpy{}
	q := NewOllamaCloudUsageProbeQueue(&ollamaOrderedFetcher{}, &ollamaProbeTestRepo{}, 8, 0, 0)
	svc := &RateLimitService{accountRepo: spy, cfg: &config.Config{}}
	svc.SetOllamaCloudUsageProbeQueue(q)
	account := ollamaAccountWithKey(33, PlatformAnthropic, "https://ollama.com", "key-500")

	svc.HandleUpstreamError(context.Background(), account, http.StatusInternalServerError, http.Header{}, nil)

	if !ollamaProbeIsPending(q, account) {
		t.Fatal("a non-2xx response from an Ollama key must count as activity")
	}
}

func TestOllamaCloudCanceledRequestIsNotActivity(t *testing.T) {
	spy := &ollamaRateLimitSpy{}
	q := NewOllamaCloudUsageProbeQueue(&ollamaOrderedFetcher{}, &ollamaProbeTestRepo{}, 8, 0, 0)
	svc := &RateLimitService{accountRepo: spy, cfg: &config.Config{}}
	svc.SetOllamaCloudUsageProbeQueue(q)
	account := ollamaAccountWithKey(34, PlatformAnthropic, "https://ollama.com", "key-cancel")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.HandleUpstreamError(ctx, account, http.StatusInternalServerError, http.Header{}, nil)

	if ollamaProbeIsPending(q, account) {
		t.Fatal("a canceled request must not count as activity")
	}
}

func TestOllamaCloudTransportErrorsCountAsActivity(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{"timeout", context.DeadlineExceeded, true},
		{"cancellation", fmt.Errorf("wrapped: %w", context.Canceled), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := NewOllamaCloudUsageProbeQueue(&ollamaOrderedFetcher{}, &ollamaProbeTestRepo{}, 8, 0, 0)
			svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{ollamaCloudProbe: q}}
			account := ollamaAccountWithKey(35, PlatformKimi, "https://ollama.com", "key-transport")
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			_ = svc.handleOpenAIUpstreamTransportError(context.Background(), c, account, tt.err, false)
			if got := ollamaProbeIsPending(q, account); got != tt.want {
				t.Fatalf("probe pending = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestOllamaCloudProbeQueueFullReturnsFalseWithoutBlocking(t *testing.T) {
	q := NewOllamaCloudUsageProbeQueue(&ollamaOrderedFetcher{}, &ollamaProbeTestRepo{}, 1, 0, 0)
	first := ollamaAccountWithKey(41, PlatformAnthropic, "https://ollama.com", "key-first")
	second := ollamaAccountWithKey(42, PlatformAnthropic, "https://ollama.com", "key-second")

	if !q.Enqueue(first) {
		t.Fatal("first enqueue should fit the buffer")
	}
	done := make(chan bool, 1)
	go func() { done <- q.Enqueue(second) }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("enqueue into a full buffer must return false")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("enqueue blocked on a full buffer")
	}
	if ollamaProbeIsPending(q, second) {
		t.Fatal("a rejected key group must be released so a later enqueue can retry")
	}
}

func TestOllamaCloudProbeQueueMergesSameKeyGroup(t *testing.T) {
	q := NewOllamaCloudUsageProbeQueue(&ollamaOrderedFetcher{}, &ollamaProbeTestRepo{}, 8, 0, 0)
	a := ollamaAccountWithKey(51, PlatformAnthropic, "https://ollama.com", "shared-key")
	b := ollamaAccountWithKey(52, PlatformOpenAI, "https://ollama.com/v1", "shared-key")

	if !q.Enqueue(a) {
		t.Fatal("first enqueue for the key group should succeed")
	}
	if q.Enqueue(b) {
		t.Fatal("a second account on the same key must merge into the pending probe")
	}
}

func TestOllamaCloudProbeQueueSkipsCNAccounts(t *testing.T) {
	q := NewOllamaCloudUsageProbeQueue(&ollamaOrderedFetcher{}, &ollamaProbeTestRepo{}, 8, 0, 0)
	cn := ollamaAccountWithKey(61, PlatformKimi, "https://api.moonshot.cn", "key-cn")

	if q.Enqueue(cn) {
		t.Fatal("CN accounts must never enter the official Ollama probe")
	}
	if ollamaProbeIsPending(q, cn) {
		t.Fatal("CN account must not hold a pending slot")
	}
}

func TestOllamaCloudProbeStaleWriteLosesToNewerCooldown(t *testing.T) {
	base := &ollamaProbeTestRepo{snap: &OllamaCloudUsageSnapshot{AccountID: 71, Generation: 5, KeyGroup: "g", Status: OllamaCloudUsageStatusOK}}
	racing := &ollamaRaceRepo{ollamaProbeTestRepo: base}
	fetcher := &ollamaProbeTestFetcher{data: &OllamaCloudUsageData{FiveHour: &OllamaCloudUsageWindow{UsedPercent: 2}}}
	q := NewOllamaCloudUsageProbeQueue(fetcher, racing, 8, 0, 0)
	q.wait = func(context.Context, time.Duration) bool { return true }
	account := ollamaAccountWithKey(71, PlatformAnthropic, "https://ollama.com", "key-stale")

	job := ollamaCloudUsageProbeJob{account: cloneOllamaCloudAccount(account), keyGroup: OllamaCloudUsageKeyGroup(account), activityAt: time.Now()}
	q.run(context.Background(), job)

	base.mu.Lock()
	defer base.mu.Unlock()
	if base.swaps != 0 {
		t.Fatalf("stale probe must not write over a newer snapshot, swaps=%d", base.swaps)
	}
	if base.snap.Generation != 6 || base.snap.Status != OllamaCloudUsageStatusFailed {
		t.Fatalf("newer writer state must survive, got gen=%d status=%s", base.snap.Generation, base.snap.Status)
	}
}

// ollamaRaceRepo bumps the stored generation after the probe reads it, so the
// probe's compare-and-swap loses to a writer that landed in between.
type ollamaRaceRepo struct {
	*ollamaProbeTestRepo
	once sync.Once
}

func (r *ollamaRaceRepo) Get(ctx context.Context, accountID int64) (*OllamaCloudUsageSnapshot, error) {
	//nolint:staticcheck // QF1008: the embedded qualifier is required; ollamaRaceRepo defines its own Get, so r.Get would recurse infinitely.
	snap, err := r.ollamaProbeTestRepo.Get(ctx, accountID)
	r.once.Do(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.snap.Generation++
		r.snap.Status = OllamaCloudUsageStatusFailed
	})
	return snap, err
}

func TestOllamaCloudProbeStopWaitsForInFlightProbe(t *testing.T) {
	fetcher := &ollamaOrderedFetcher{started: make(chan struct{}, 1), release: make(chan struct{})}
	repo := &ollamaProbeTestRepo{}
	q := NewOllamaCloudUsageProbeQueue(fetcher, repo, 8, 0, 0)
	q.wait = func(context.Context, time.Duration) bool { return true }
	runtime := ProvideOllamaCloudUsageProbeRuntime(q)
	var release sync.Once
	unblock := func() { release.Do(func() { close(fetcher.release) }) }
	defer func() {
		unblock()
		runtime.Stop()
	}()

	account := ollamaAccountWithKey(81, PlatformAnthropic, "https://ollama.com", "key-stop")
	if !q.Enqueue(account) {
		t.Fatal("enqueue should succeed")
	}
	select {
	case <-fetcher.started:
	case <-time.After(5 * time.Second):
		t.Fatal("probe never started")
	}

	stopped := make(chan struct{})
	go func() {
		runtime.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("Stop returned while a probe was still running")
	case <-time.After(20 * time.Millisecond):
	}
	unblock()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not return after the probe finished")
	}
	if repo.swaps != 0 {
		t.Fatal("a canceled probe wrote a snapshot")
	}
}

func TestOllamaCloudProbeRuntimeNilStopIsSafe(t *testing.T) {
	var runtime *OllamaCloudUsageProbeRuntime
	runtime.Stop()
	if runtime.Queue() != nil {
		t.Fatal("nil runtime must expose a nil queue")
	}
}

func TestRedactAuditQueryKeepsSessionIDAndMasksSession(t *testing.T) {
	out := RedactAuditQuery("session_id=sess-keep-1&session=cookie-secret-9")
	if !strings.Contains(out, "session_id=sess-keep-1") {
		t.Fatalf("session_id must stay readable, got %q", out)
	}
	if strings.Contains(out, "cookie-secret-9") {
		t.Fatalf("bare session value leaked: %q", out)
	}
}
