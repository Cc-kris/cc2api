package httputil

import (
	"context"
	"errors"
	"sync"
)

// ErrRequestBodyMemoryBudget means this instance cannot buffer another request
// body yet. It is transient overload, not a malformed or oversized request.
var ErrRequestBodyMemoryBudget = errors.New("request body memory budget exhausted")

// BodyMemoryBudget bounds buffered ingress allocations across requests. It
// counts chunks, their contiguous copy, decoded output and the decoder window;
// it is not a bound on the application's total heap or protocol conversion.
type BodyMemoryBudget struct {
	mu    sync.Mutex
	limit int64
	used  int64
}

func NewBodyMemoryBudget(limit int64) *BodyMemoryBudget {
	return &BodyMemoryBudget{limit: limit}
}

type bodyMemoryReservation struct {
	mu     sync.Mutex
	budget *BodyMemoryBudget
	bytes  int64
	closed bool
}

type bodyMemoryReservationKey struct{}

// WithRequestBodyMemoryBudget retains final body reservations until the HTTP
// handler returns, including while a buffered request waits for a user slot.
// Read/decode/normalize helpers release temporary allocations when no longer
// owned. No goroutines or wait queue are created on exhaustion.
func WithRequestBodyMemoryBudget(ctx context.Context, budget *BodyMemoryBudget) (context.Context, func()) {
	if budget == nil || budget.limit <= 0 || ctx.Value(bodyMemoryReservationKey{}) != nil {
		return ctx, func() {}
	}
	r := &bodyMemoryReservation{budget: budget}
	return context.WithValue(ctx, bodyMemoryReservationKey{}, r), func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.closed {
			return
		}
		r.closed = true
		budget.mu.Lock()
		budget.used -= r.bytes
		budget.mu.Unlock()
		r.bytes = 0
	}
}

func reserveRequestBodyMemory(ctx context.Context, n int64) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if ctx == nil || n <= 0 {
		return nil
	}
	r, _ := ctx.Value(bodyMemoryReservationKey{}).(*bodyMemoryReservation)
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return ErrRequestBodyMemoryBudget
	}
	r.budget.mu.Lock()
	defer r.budget.mu.Unlock()
	if n > r.budget.limit-r.budget.used {
		return ErrRequestBodyMemoryBudget
	}
	r.budget.used += n
	r.bytes += n
	return nil
}

// releaseRequestBodyMemory refunds storage that a helper no longer owns. Each
// allocation must be released once, or left for the handler's final cleanup.
// Cleanup may race with a cancelled read, so a closed reservation is a no-op.
func releaseRequestBodyMemory(ctx context.Context, n int64) {
	if ctx == nil || n <= 0 {
		return
	}
	r, _ := ctx.Value(bodyMemoryReservationKey{}).(*bodyMemoryReservation)
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.budget.mu.Lock()
	r.budget.used -= n
	r.budget.mu.Unlock()
	r.bytes -= n
}

// detachedBodyMemoryReservation holds an in-flight allocation directly against
// the shared BodyMemoryBudget, independent of the request's bodyMemoryReservation.
// Because it is not counted in r.bytes, middleware cleanup on handler exit
// cannot prematurely refund memory still held by a background reader goroutine
// blocked in body.Read(buf). Ownership is either refunded directly to the
// shared budget on reader exit (Release) or atomically adopted into the
// request's reservation on handoff (Adopt).
type detachedBodyMemoryReservation struct {
	mu     sync.Mutex
	budget *BodyMemoryBudget
	bytes  int64
	done   bool
}

func reserveDetachedRequestBodyMemory(ctx context.Context, n int64) (*detachedBodyMemoryReservation, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if ctx == nil || n <= 0 {
		return nil, nil
	}
	r, _ := ctx.Value(bodyMemoryReservationKey{}).(*bodyMemoryReservation)
	if r == nil {
		return nil, nil
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, ErrRequestBodyMemoryBudget
	}
	budget := r.budget
	budget.mu.Lock()
	if n > budget.limit-budget.used {
		budget.mu.Unlock()
		r.mu.Unlock()
		return nil, ErrRequestBodyMemoryBudget
	}
	budget.used += n
	budget.mu.Unlock()
	r.mu.Unlock()
	return &detachedBodyMemoryReservation{budget: budget, bytes: n}, nil
}

// Release refunds an unadopted detached reservation directly to the shared
// BodyMemoryBudget. Idempotent: safe to call multiple times or after Adopt.
func (d *detachedBodyMemoryReservation) Release() {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.done {
		d.mu.Unlock()
		return
	}
	d.done = true
	bytes := d.bytes
	budget := d.budget
	d.bytes = 0
	d.mu.Unlock()
	if budget != nil && bytes > 0 {
		budget.mu.Lock()
		budget.used -= bytes
		budget.mu.Unlock()
	}
}

// Adopt atomically transfers an in-flight detached reservation into the
// request's bodyMemoryReservation. If the request reservation is already closed
// (handler middleware already ran cleanup), the bytes are refunded directly to
// the shared budget and ErrRequestBodyMemoryBudget is returned.
func (d *detachedBodyMemoryReservation) Adopt(ctx context.Context) (int64, error) {
	if d == nil {
		return 0, nil
	}
	d.mu.Lock()
	if d.done {
		d.mu.Unlock()
		return 0, nil
	}
	d.done = true
	bytes := d.bytes
	budget := d.budget
	d.bytes = 0
	d.mu.Unlock()

	if bytes <= 0 || budget == nil {
		return 0, nil
	}
	var r *bodyMemoryReservation
	if ctx != nil {
		r, _ = ctx.Value(bodyMemoryReservationKey{}).(*bodyMemoryReservation)
	}
	if r == nil {
		budget.mu.Lock()
		budget.used -= bytes
		budget.mu.Unlock()
		return 0, nil
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		budget.mu.Lock()
		budget.used -= bytes
		budget.mu.Unlock()
		return 0, ErrRequestBodyMemoryBudget
	}
	r.bytes += bytes
	r.mu.Unlock()
	return bytes, nil
}
