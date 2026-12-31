package handler

import (
	"context"
	"sync"
	"time"
)

type imageConcurrencyLimiter struct {
	mu      sync.Mutex
	notify  chan struct{}
	limit   int
	active  int
	waiting int
	enabled bool
}

func (l *imageConcurrencyLimiter) TryAcquire(enabled bool, limit int) (func(), bool) {
	release, err := l.acquire(context.Background(), enabled, limit, false, 0, 0)
	return release, err == nil
}

func (l *imageConcurrencyLimiter) Acquire(ctx context.Context, enabled bool, limit int, wait bool, timeout time.Duration, maxWaiting int) (func(), bool) {
	release, err := l.acquire(ctx, enabled, limit, wait, timeout, maxWaiting)
	return release, err == nil
}

// AcquireWithErr returns typed admission errors:
//   - context.Canceled (or parent ctx.Err()) when the caller cancels
//   - *WaitQueueFullError when the wait queue is saturated
//   - *ConcurrencyError when concurrency is exhausted or wait times out
func (l *imageConcurrencyLimiter) AcquireWithErr(ctx context.Context, enabled bool, limit int, wait bool, timeout time.Duration, maxWaiting int) (func(), error) {
	return l.acquire(ctx, enabled, limit, wait, timeout, maxWaiting)
}

func (l *imageConcurrencyLimiter) acquire(ctx context.Context, enabled bool, limit int, wait bool, timeout time.Duration, maxWaiting int) (func(), error) {
	if !enabled || limit <= 0 {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	parentCtx := ctx
	if parentErr := parentCtx.Err(); parentErr != nil {
		return nil, parentErr
	}
	if wait {
		if timeout <= 0 {
			return nil, &ConcurrencyError{SlotType: "image", IsTimeout: true}
		}
		waitCtx, cancel := context.WithTimeout(parentCtx, timeout)
		defer cancel()
		ctx = waitCtx
	}
	if maxWaiting < 0 {
		maxWaiting = 0
	}
	for {
		if parentErr := parentCtx.Err(); parentErr != nil {
			return nil, parentErr
		}
		release, acquired, waitRelease, notify, acquireErr := l.tryAcquireLocked(enabled, limit, wait, maxWaiting)
		if acquired {
			return release, nil
		}
		if acquireErr != nil {
			return nil, acquireErr
		}
		if !wait || notify == nil {
			return nil, &ConcurrencyError{SlotType: "image"}
		}
		if !l.waitForSlot(ctx, notify) {
			if waitRelease != nil {
				waitRelease()
			}
			if parentErr := parentCtx.Err(); parentErr != nil {
				return nil, parentErr
			}
			return nil, &ConcurrencyError{SlotType: "image", IsTimeout: true}
		}
		if waitRelease != nil {
			waitRelease()
		}
	}
}

func (l *imageConcurrencyLimiter) tryAcquireLocked(enabled bool, limit int, wait bool, maxWaiting int) (func(), bool, func(), <-chan struct{}, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.notify == nil {
		l.notify = make(chan struct{})
	}
	if l.enabled != enabled || l.limit != limit {
		l.enabled = enabled
		l.limit = limit
	}
	if l.active < l.limit {
		l.active++
		return l.releaseFunc(), true, nil, nil, nil
	}
	if !wait {
		return nil, false, nil, nil, &ConcurrencyError{SlotType: "image"}
	}
	if maxWaiting > 0 && l.waiting >= maxWaiting {
		return nil, false, nil, nil, &WaitQueueFullError{SlotType: "image"}
	}
	l.waiting++
	return nil, false, l.waiterReleaseFunc(), l.notify, nil
}

func (l *imageConcurrencyLimiter) waitForSlot(ctx context.Context, notify <-chan struct{}) bool {
	select {
	case <-notify:
		return true
	case <-ctx.Done():
		return false
	}
}

func (l *imageConcurrencyLimiter) releaseFunc() func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			if l.active > 0 {
				l.active--
			}
			if l.notify != nil {
				close(l.notify)
				l.notify = make(chan struct{})
			}
			l.mu.Unlock()
		})
	}
}

func (l *imageConcurrencyLimiter) waiterReleaseFunc() func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			if l.waiting > 0 {
				l.waiting--
			}
			l.mu.Unlock()
		})
	}
}
