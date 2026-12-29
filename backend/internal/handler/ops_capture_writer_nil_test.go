package handler

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpsCaptureWriter_NilAndReleasedGuardsNoPanic(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// 1. Nil receiver must never panic.
	var nilWriter *opsCaptureWriter
	require.NotPanics(t, func() {
		require.Equal(t, 0, nilWriter.Status())
		require.Equal(t, -1, nilWriter.Size())
		require.False(t, nilWriter.Written())
		require.NotNil(t, nilWriter.Header())
		nilWriter.WriteHeader(http.StatusOK)
		nilWriter.WriteHeaderNow()
		nilWriter.Flush()
		_, _, err := nilWriter.Hijack()
		require.Error(t, err)
		<-nilWriter.CloseNotify()
		require.Nil(t, nilWriter.Pusher())
		_, err = nilWriter.Write([]byte("hello"))
		require.Error(t, err)
		_, err = nilWriter.WriteString("hello")
		require.Error(t, err)
		require.Error(t, nilWriter.SetReadDeadline(time.Now().Add(time.Second)))
		require.Nil(t, nilWriter.capturedBytes())
	})

	// 2. Released writer must never panic on any gin.ResponseWriter method or capturedBytes.
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	w := acquireOpsCaptureWriter(c.Writer)
	releaseOpsCaptureWriter(w)

	require.NotPanics(t, func() {
		require.Equal(t, 0, w.Status())
		require.Equal(t, -1, w.Size())
		require.False(t, w.Written())
		require.NotNil(t, w.Header())
		w.WriteHeader(http.StatusInternalServerError)
		w.WriteHeaderNow()
		w.Flush()
		_, _, err := w.Hijack()
		require.Error(t, err)
		<-w.CloseNotify()
		require.Nil(t, w.Pusher())
		_, err = w.Write([]byte("after release"))
		require.Error(t, err)
		_, err = w.WriteString("after release")
		require.Error(t, err)
		require.Error(t, w.SetReadDeadline(time.Now().Add(time.Second)))
		require.Nil(t, w.capturedBytes())
	})
}

type deterministicOpsCaptureWriterStatePool struct {
	mu    sync.Mutex
	items []any
}

func (p *deterministicOpsCaptureWriterStatePool) Get() any {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.items) == 0 {
		return nil
	}
	last := p.items[len(p.items)-1]
	p.items = p.items[:len(p.items)-1]
	return last
}

func (p *deterministicOpsCaptureWriterStatePool) Put(v any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.items = append(p.items, v)
}

type blockingOpsResponseWriter struct {
	gin.ResponseWriter
	writeEntered chan struct{}
	unblockWrite chan struct{}
}

func (w *blockingOpsResponseWriter) Write(p []byte) (int, error) {
	close(w.writeEntered)
	<-w.unblockWrite
	return w.ResponseWriter.Write(p)
}

func TestOpsCaptureWriter_StaleLeaseCannotReachReacquiredState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pool := &deterministicOpsCaptureWriterStatePool{}

	rec1 := httptest.NewRecorder()
	c1, _ := gin.CreateTestContext(rec1)
	w1 := acquireOpsCaptureWriterFromPool(pool, c1.Writer)
	statePtr := w1.state
	releaseOpsCaptureWriter(w1)

	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	w2 := acquireOpsCaptureWriterFromPool(pool, c2.Writer)
	defer releaseOpsCaptureWriter(w2)
	require.Same(t, statePtr, w2.state, "pool must deterministically reuse state")
	require.NotEqual(t, w1.generation, w2.generation)

	_, err := w1.Write([]byte("stale-write"))
	require.ErrorIs(t, err, errOpsWriterReleased)
	_, err = w1.WriteString("stale-string")
	require.ErrorIs(t, err, errOpsWriterReleased)
	w1.WriteHeader(http.StatusInternalServerError)
	w1.Flush()
	require.Empty(t, rec2.Body.String(), "stale lease must never touch reacquired request response")

	w2.WriteHeader(http.StatusBadGateway)
	_, err = w2.WriteString("fresh-error")
	require.NoError(t, err)
	require.Equal(t, "fresh-error", rec2.Body.String())
	require.Equal(t, "fresh-error", string(w2.capturedBytes()))
}

func TestOpsCaptureWriter_ReleaseWaitsForDelegatedWriteWithoutHoldingStateMutex(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pool := &deterministicOpsCaptureWriterStatePool{}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	blocker := &blockingOpsResponseWriter{
		ResponseWriter: c.Writer,
		writeEntered:   make(chan struct{}),
		unblockWrite:   make(chan struct{}),
	}
	w := acquireOpsCaptureWriterFromPool(pool, blocker)
	state := w.state

	writeDone := make(chan error, 1)
	go func() {
		_, err := w.Write([]byte("slow-body"))
		writeDone <- err
	}()

	<-blocker.writeEntered
	// Delegated Write must NOT hold state.mu while writing to the underlying ResponseWriter.
	require.True(t, state.mu.TryLock(), "state.mu must be unlocked during delegated Write")
	state.mu.Unlock()

	releaseDone := make(chan struct{})
	go func() {
		releaseOpsCaptureWriter(w)
		close(releaseDone)
	}()

	// Wait until release has invalidated the lease (generation incremented).
	require.Eventually(t, func() bool {
		state.mu.Lock()
		defer state.mu.Unlock()
		return state.generation != w.generation
	}, time.Second, 2*time.Millisecond)

	// New writes on the invalidated lease must fail immediately even while the in-flight write is still blocked.
	_, err := w.Write([]byte("late-write"))
	require.ErrorIs(t, err, errOpsWriterReleased)

	select {
	case <-releaseDone:
		t.Fatal("releaseOpsCaptureWriter returned before in-flight delegated Write finished")
	case <-time.After(20 * time.Millisecond):
	}

	close(blocker.unblockWrite)
	require.NoError(t, <-writeDone)
	select {
	case <-releaseDone:
	case <-time.After(time.Second):
		t.Fatal("releaseOpsCaptureWriter did not return after delegated Write finished")
	}
}
