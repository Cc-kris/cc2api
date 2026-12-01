package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type singleOpsCaptureStatePool struct{ state any }

func (p *singleOpsCaptureStatePool) Get() any {
	state := p.state
	p.state = nil
	return state
}

func (p *singleOpsCaptureStatePool) Put(state any) { p.state = state }

func TestOpsCaptureWriterStaleLeaseCannotReachNextRequest(t *testing.T) {
	first, _ := gin.CreateTestContext(httptest.NewRecorder())
	pool := &singleOpsCaptureStatePool{}
	old := acquireOpsCaptureWriterFromPool(pool, first.Writer)
	old.WriteHeader(http.StatusBadRequest)
	_, err := old.WriteString("previous error")
	require.NoError(t, err)
	releaseOpsCaptureWriter(old)

	recorder := httptest.NewRecorder()
	next, _ := gin.CreateTestContext(recorder)
	active := acquireOpsCaptureWriterFromPool(pool, next.Writer)
	defer releaseOpsCaptureWriter(active)

	require.Same(t, old.state, active.state, "force reuse of exactly the old pooled state")
	require.NotSame(t, old, active, "the externally held lease must never be recycled")
	require.Empty(t, active.capturedBytes())
	old.WriteHeader(http.StatusBadGateway)
	old.Header().Set("X-Stale", "ignored")
	n, err := old.WriteString("stale")
	require.Zero(t, n)
	require.Error(t, err)
	releaseOpsCaptureWriter(old)

	active.WriteHeader(http.StatusBadRequest)
	_, err = active.Write([]byte("current"))
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Empty(t, recorder.Header().Get("X-Stale"))
	require.Equal(t, "current", recorder.Body.String())
}

type blockingOpsCaptureDelegate struct {
	gin.ResponseWriter
	entered chan struct{}
	resume  chan struct{}
}

func (d *blockingOpsCaptureDelegate) WriteString(s string) (int, error) {
	close(d.entered)
	<-d.resume
	return d.ResponseWriter.WriteString(s)
}

func TestOpsCaptureWriterInvalidatesBeforeWaitingForDelegatedWrite(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	delegate := &blockingOpsCaptureDelegate{ResponseWriter: c.Writer, entered: make(chan struct{}), resume: make(chan struct{})}
	w := acquireOpsCaptureWriter(delegate)
	var resumed bool
	defer func() {
		if !resumed {
			close(delegate.resume)
		}
	}()

	writeResult := make(chan error, 1)
	go func() {
		_, err := w.WriteString("in flight")
		writeResult <- err
	}()
	select {
	case <-delegate.entered:
	case <-time.After(time.Second):
		t.Fatal("write did not reach the delegate")
	}

	released := make(chan struct{})
	go func() {
		releaseOpsCaptureWriter(w)
		close(released)
	}()
	// Status must remain callable while the delegate blocks, and report
	// inactive without servicing new operations on the old writer.
	require.Eventually(t, func() bool { return w.Status() == 0 }, time.Second, time.Millisecond)
	select {
	case <-released:
		t.Fatal("lease returned before an in-flight write finished")
	default:
	}
	_, err := w.Write([]byte("too late"))
	require.Error(t, err)
	close(delegate.resume)
	resumed = true
	select {
	case err := <-writeResult:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("delegated write did not finish")
	}
	select {
	case <-released:
	case <-time.After(time.Second):
		t.Fatal("lease release did not finish")
	}
	require.Equal(t, "in flight", recorder.Body.String())
}
