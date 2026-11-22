package service

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

// Only result-bearing terminal image calls in text frames are normalized.
func TestOpenAIWSClientFrameConn_WriteFrameImageNormalizationBoundary(t *testing.T) {
	const (
		withResult     = `{"type":"response.completed","response":{"id":"resp_img","output":[{"id":"ig_img","type":"image_generation_call","status":"in_progress","result":"inert-final"}]}}`
		doneWithResult = `{"type":"response.done","response":{"id":"resp_done","output":[{"id":"ig_done","type":"image_generation_call","status":"in_progress","result":"inert-done"}]}}`
		partial        = `{"type":"response.image_generation_call.partial_image","partial_image_b64":"inert-partial","partial_image_index":0}`
		withoutResult  = `{"type":"response.completed","response":{"output":[{"type":"image_generation_call","status":"in_progress"}]}}`
		message        = `{"type":"response.completed","response":{"output":[{"type":"message","status":"in_progress","content":[]}]}}`
	)

	accepted := make(chan *coderws.Conn, 1)
	clientConn := dialFastPolicyIngress(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		accepted <- conn
	}))
	defer clientConn.CloseNow()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var serverConn *coderws.Conn
	select {
	case serverConn = <-accepted:
	case <-ctx.Done():
		t.Fatal("fixture did not hand off its WebSocket")
	}
	defer serverConn.CloseNow()
	frameConn := &openAIWSClientFrameConn{conn: serverConn}

	completed := strings.Replace(withResult, `"status":"in_progress"`, `"status":"completed"`, 1)
	doneCompleted := strings.Replace(doneWithResult, `"status":"in_progress"`, `"status":"completed"`, 1)
	for _, tc := range []struct {
		name        string
		kind        coderws.MessageType
		frame, want string
	}{
		{"binary unchanged", coderws.MessageBinary, withResult, withResult},
		{"result-bearing terminal normalized", coderws.MessageText, withResult, completed},
		{"result-bearing response.done normalized", coderws.MessageText, doneWithResult, doneCompleted},
		{"partial unchanged", coderws.MessageText, partial, partial},
		{"no result unchanged", coderws.MessageText, withoutResult, withoutResult},
		{"non-image unchanged", coderws.MessageText, message, message},
	} {
		require.NoError(t, frameConn.WriteFrame(ctx, tc.kind, []byte(tc.frame)), tc.name)
		kind, got, err := clientConn.Read(ctx)
		require.NoError(t, err, tc.name)
		require.Equal(t, tc.kind, kind, tc.name)
		require.Equal(t, tc.want, string(got), tc.name)
	}
}
