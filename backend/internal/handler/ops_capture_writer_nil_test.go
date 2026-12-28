package handler

import (
	"net/http"
	"net/http/httptest"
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
