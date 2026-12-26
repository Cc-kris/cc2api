package service

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
)

const (
	openAISelectionAcquireBudget = 64
	openAISelectionRecheckBudget = 64
)

var errOpenAISelectionBudgetExhausted = errors.New("OpenAI selection attempt budget exhausted")

type openAISelectionBudgetContextKey struct{}

type openAISelectionBudget struct {
	acquires atomic.Int32
	rechecks atomic.Int32
	failure  atomic.Pointer[openAISelectionBudgetFailure]
}

type openAISelectionBudgetFailure struct {
	err error
}

func rememberOpenAISelectionFailure(ctx context.Context, err error) {
	if ctx == nil || err == nil {
		return
	}
	budget, _ := ctx.Value(openAISelectionBudgetContextKey{}).(*openAISelectionBudget)
	if budget != nil {
		budget.failure.CompareAndSwap(nil, &openAISelectionBudgetFailure{err: err})
	}
}

func openAISelectionFailure(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	budget, _ := ctx.Value(openAISelectionBudgetContextKey{}).(*openAISelectionBudget)
	if budget == nil {
		return nil
	}
	failure := budget.failure.Load()
	if failure == nil {
		return nil
	}
	return failure.err
}

func withOpenAISelectionBudget(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Value(openAISelectionBudgetContextKey{}).(*openAISelectionBudget); ok {
		return ctx
	}
	return context.WithValue(ctx, openAISelectionBudgetContextKey{}, &openAISelectionBudget{})
}

func reserveOpenAISelectionAttempt(ctx context.Context, recheck bool) error {
	if ctx == nil {
		return nil
	}
	budget, _ := ctx.Value(openAISelectionBudgetContextKey{}).(*openAISelectionBudget)
	if budget == nil {
		return nil
	}
	counter, limit := &budget.acquires, int32(openAISelectionAcquireBudget)
	if recheck {
		counter, limit = &budget.rechecks, int32(openAISelectionRecheckBudget)
	}
	for {
		current := counter.Load()
		if current >= limit {
			return fmt.Errorf("%w (rechecks=%t, limit=%d)", errOpenAISelectionBudgetExhausted, recheck, limit)
		}
		if counter.CompareAndSwap(current, current+1) {
			return nil
		}
	}
}
